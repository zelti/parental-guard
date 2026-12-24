package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"
)

type dbQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// CreateRule crea una regla nueva junto con los servicios, equipos y horarios proporcionados.
// Si Status o CountMode están vacíos, usa draft y shared. Si MinQueriesPerMin es 0, usa DefaultMinQueriesPerMin.
func (s *Store) CreateRule(ctx context.Context, rule Rule) (Rule, error) {
	normalized, err := normalizeAndValidateRule(rule, true)
	if err != nil {
		return Rule{}, err
	}
	services, err := normalizeServices(rule.Services)
	if err != nil {
		return Rule{}, err
	}
	devices, err := normalizeDevices(rule.Devices)
	if err != nil {
		return Rule{}, err
	}
	schedules, err := normalizeSchedules(rule.Schedules)
	if err != nil {
		return Rule{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Rule{}, fmt.Errorf("error iniciando transacción: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	if err := ensureUniqueRuleName(ctx, tx, normalized.Name, 0); err != nil {
		return Rule{}, err
	}

	now := formatTimestamp(time.Now())
	res, err := tx.ExecContext(ctx, `
		INSERT INTO rules (
			name, status, count_mode, min_queries_per_min, max_gap_minutes, daily_limit_minutes, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		normalized.Name,
		string(normalized.Status),
		string(normalized.CountMode),
		normalized.MinQueriesPerMin,
		normalized.MaxGapMinutes,
		normalized.DailyLimitMinutes,
		now,
		now,
	)
	if err != nil {
		if isUniqueRuleNameErr(err) {
			return Rule{}, ErrDuplicateName
		}
		return Rule{}, fmt.Errorf("error insertando regla: %w", err)
	}

	ruleID, err := res.LastInsertId()
	if err != nil {
		return Rule{}, fmt.Errorf("error obteniendo ID de regla: %w", err)
	}

	if err := insertServicesTx(ctx, tx, ruleID, services); err != nil {
		return Rule{}, err
	}
	if err := insertDevicesTx(ctx, tx, ruleID, devices); err != nil {
		return Rule{}, err
	}
	if err := insertSchedulesTx(ctx, tx, ruleID, schedules); err != nil {
		return Rule{}, err
	}

	created, err := getRuleWithQuerier(ctx, tx, ruleID)
	if err != nil {
		return Rule{}, err
	}

	if err := tx.Commit(); err != nil {
		return Rule{}, fmt.Errorf("error confirmando creación de regla: %w", err)
	}

	return created, nil
}

// GetRule obtiene una regla por su ID con sus servicios, equipos y horarios.
func (s *Store) GetRule(ctx context.Context, id int64) (Rule, error) {
	if id <= 0 {
		return Rule{}, fmt.Errorf("%w: ID de regla inválido", ErrInvalidInput)
	}
	return getRuleWithQuerier(ctx, s.db, id)
}

// GetRuleByName busca una regla por nombre sin distinguir mayúsculas ni espacios extremos.
func (s *Store) GetRuleByName(ctx context.Context, name string) (Rule, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return Rule{}, fmt.Errorf("%w: el nombre de la regla no puede estar vacío", ErrInvalidInput)
	}

	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT id FROM rules WHERE name = ? COLLATE NOCASE`, trimmed).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Rule{}, ErrNotFound
	}
	if err != nil {
		return Rule{}, fmt.Errorf("error buscando regla por nombre: %w", err)
	}

	return getRuleWithQuerier(ctx, s.db, id)
}

// ListRules devuelve todas las reglas ordenadas alfabéticamente con sus hijos cargados.
func (s *Store) ListRules(ctx context.Context) ([]Rule, error) {
	return s.listRulesFiltered(ctx, "")
}

// ListRulesByStatus devuelve las reglas que coinciden con el estado indicado.
func (s *Store) ListRulesByStatus(ctx context.Context, status RuleStatus) ([]Rule, error) {
	if !status.Valid() {
		return nil, fmt.Errorf("%w: estado de regla inválido %q", ErrInvalidInput, status)
	}
	return s.listRulesFiltered(ctx, status)
}

func (s *Store) listRulesFiltered(ctx context.Context, status RuleStatus) ([]Rule, error) {
	query := `
		SELECT id, name, status, count_mode, min_queries_per_min, max_gap_minutes, daily_limit_minutes, created_at, updated_at
		FROM rules`
	var args []any
	if status != "" {
		query += ` WHERE status = ?`
		args = append(args, string(status))
	}
	query += ` ORDER BY name COLLATE NOCASE ASC, id ASC`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("error listando reglas: %w", err)
	}
	defer rows.Close()

	var rules []Rule
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			return nil, err
		}
		rules = append(rules, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterando reglas: %w", err)
	}

	for i := range rules {
		if err := loadRuleChildren(ctx, s.db, &rules[i]); err != nil {
			return nil, err
		}
	}

	return rules, nil
}

// UpdateRule actualiza los campos propios de una regla existente (sin modificar servicios, equipos ni horarios).
// Para reemplazar colecciones hijas use ReplaceRuleServices, ReplaceRuleDevices o ReplaceRuleSchedules.
func (s *Store) UpdateRule(ctx context.Context, rule Rule) (Rule, error) {
	if rule.ID <= 0 {
		return Rule{}, fmt.Errorf("%w: ID de regla inválido", ErrInvalidInput)
	}
	normalized, err := normalizeAndValidateRule(rule, false)
	if err != nil {
		return Rule{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Rule{}, fmt.Errorf("error iniciando transacción: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	if err := ensureRuleExistsTx(ctx, tx, rule.ID); err != nil {
		return Rule{}, err
	}
	if err := ensureUniqueRuleName(ctx, tx, normalized.Name, rule.ID); err != nil {
		return Rule{}, err
	}

	now := formatTimestamp(time.Now())
	res, err := tx.ExecContext(ctx, `
		UPDATE rules
		SET name = ?, status = ?, count_mode = ?, min_queries_per_min = ?, max_gap_minutes = ?, daily_limit_minutes = ?, updated_at = ?
		WHERE id = ?`,
		normalized.Name,
		string(normalized.Status),
		string(normalized.CountMode),
		normalized.MinQueriesPerMin,
		normalized.MaxGapMinutes,
		normalized.DailyLimitMinutes,
		now,
		rule.ID,
	)
	if err != nil {
		if isUniqueRuleNameErr(err) {
			return Rule{}, ErrDuplicateName
		}
		return Rule{}, fmt.Errorf("error actualizando regla: %w", err)
	}

	affected, err := res.RowsAffected()
	if err != nil {
		return Rule{}, fmt.Errorf("error verificando actualización de regla: %w", err)
	}
	if affected == 0 {
		return Rule{}, ErrNotFound
	}

	updated, err := getRuleWithQuerier(ctx, tx, rule.ID)
	if err != nil {
		return Rule{}, err
	}

	if err := tx.Commit(); err != nil {
		return Rule{}, fmt.Errorf("error confirmando actualización de regla: %w", err)
	}

	return updated, nil
}

// SetRuleStatus cambia el estado de una regla (draft, active o disabled).
func (s *Store) SetRuleStatus(ctx context.Context, id int64, status RuleStatus) error {
	if id <= 0 {
		return fmt.Errorf("%w: ID de regla inválido", ErrInvalidInput)
	}
	if !status.Valid() {
		return fmt.Errorf("%w: estado de regla inválido %q", ErrInvalidInput, status)
	}

	now := formatTimestamp(time.Now())
	res, err := s.db.ExecContext(ctx, `UPDATE rules SET status = ?, updated_at = ? WHERE id = ?`, string(status), now, id)
	if err != nil {
		return fmt.Errorf("error actualizando estado de regla: %w", err)
	}

	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("error verificando cambio de estado: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}

	return nil
}

// DeleteRule elimina una regla y, en cascada, sus servicios, equipos, horarios, consumos y ajustes.
func (s *Store) DeleteRule(ctx context.Context, id int64) error {
	if id <= 0 {
		return fmt.Errorf("%w: ID de regla inválido", ErrInvalidInput)
	}

	res, err := s.db.ExecContext(ctx, `DELETE FROM rules WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("error eliminando regla: %w", err)
	}

	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("error verificando eliminación de regla: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}

	return nil
}

// ReplaceRuleServices reemplaza de forma transaccional los servicios asociados a una regla.
func (s *Store) ReplaceRuleServices(ctx context.Context, ruleID int64, services []string) error {
	if ruleID <= 0 {
		return fmt.Errorf("%w: ID de regla inválido", ErrInvalidInput)
	}
	normalized, err := normalizeServices(services)
	if err != nil {
		return err
	}

	return s.replaceRuleChildren(ctx, ruleID, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM rule_services WHERE rule_id = ?`, ruleID); err != nil {
			return fmt.Errorf("error limpiando servicios de regla: %w", err)
		}
		return insertServicesTx(ctx, tx, ruleID, normalized)
	})
}

// ReplaceRuleDevices reemplaza de forma transaccional los equipos (IPs) asociados a una regla.
func (s *Store) ReplaceRuleDevices(ctx context.Context, ruleID int64, devices []RuleDevice) error {
	if ruleID <= 0 {
		return fmt.Errorf("%w: ID de regla inválido", ErrInvalidInput)
	}
	normalized, err := normalizeDevices(devices)
	if err != nil {
		return err
	}

	return s.replaceRuleChildren(ctx, ruleID, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM rule_devices WHERE rule_id = ?`, ruleID); err != nil {
			return fmt.Errorf("error limpiando equipos de regla: %w", err)
		}
		return insertDevicesTx(ctx, tx, ruleID, normalized)
	})
}

// ReplaceRuleSchedules reemplaza de forma transaccional las franjas horarias de una regla.
func (s *Store) ReplaceRuleSchedules(ctx context.Context, ruleID int64, schedules []RuleSchedule) error {
	if ruleID <= 0 {
		return fmt.Errorf("%w: ID de regla inválido", ErrInvalidInput)
	}
	normalized, err := normalizeSchedules(schedules)
	if err != nil {
		return err
	}

	return s.replaceRuleChildren(ctx, ruleID, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM rule_schedules WHERE rule_id = ?`, ruleID); err != nil {
			return fmt.Errorf("error limpiando horarios de regla: %w", err)
		}
		return insertSchedulesTx(ctx, tx, ruleID, normalized)
	})
}

func (s *Store) replaceRuleChildren(ctx context.Context, ruleID int64, fn func(context.Context, *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("error iniciando transacción: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	if err := ensureRuleExistsTx(ctx, tx, ruleID); err != nil {
		return err
	}
	if err := fn(ctx, tx); err != nil {
		return err
	}

	now := formatTimestamp(time.Now())
	if _, err := tx.ExecContext(ctx, `UPDATE rules SET updated_at = ? WHERE id = ?`, now, ruleID); err != nil {
		return fmt.Errorf("error actualizando marca temporal de regla: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("error confirmando cambios en regla: %w", err)
	}

	return nil
}

func getRuleWithQuerier(ctx context.Context, q dbQuerier, id int64) (Rule, error) {
	row := q.QueryRowContext(ctx, `
		SELECT id, name, status, count_mode, min_queries_per_min, max_gap_minutes, daily_limit_minutes, created_at, updated_at
		FROM rules
		WHERE id = ?`, id)

	rule, err := scanRule(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Rule{}, ErrNotFound
	}
	if err != nil {
		return Rule{}, err
	}

	if err := loadRuleChildren(ctx, q, &rule); err != nil {
		return Rule{}, err
	}

	return rule, nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanRule(s scanner) (Rule, error) {
	var (
		r          Rule
		status     string
		countMode  string
		createdRaw string
		updatedRaw string
	)
	err := s.Scan(
		&r.ID,
		&r.Name,
		&status,
		&countMode,
		&r.MinQueriesPerMin,
		&r.MaxGapMinutes,
		&r.DailyLimitMinutes,
		&createdRaw,
		&updatedRaw,
	)
	if err != nil {
		return Rule{}, err
	}

	r.Status = RuleStatus(status)
	r.CountMode = CountMode(countMode)

	r.CreatedAt, err = parseTimestamp(createdRaw)
	if err != nil {
		return Rule{}, err
	}
	r.UpdatedAt, err = parseTimestamp(updatedRaw)
	if err != nil {
		return Rule{}, err
	}

	return r, nil
}

func loadRuleChildren(ctx context.Context, q dbQuerier, rule *Rule) error {
	services, err := listServicesWithQuerier(ctx, q, rule.ID)
	if err != nil {
		return err
	}
	devices, err := listDevicesWithQuerier(ctx, q, rule.ID)
	if err != nil {
		return err
	}
	schedules, err := listSchedulesWithQuerier(ctx, q, rule.ID)
	if err != nil {
		return err
	}

	rule.Services = services
	rule.Devices = devices
	rule.Schedules = schedules
	return nil
}

func listServicesWithQuerier(ctx context.Context, q dbQuerier, ruleID int64) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT service_id FROM rule_services WHERE rule_id = ? ORDER BY service_id ASC`, ruleID)
	if err != nil {
		return nil, fmt.Errorf("error consultando servicios de regla: %w", err)
	}
	defer rows.Close()

	var services []string
	for rows.Next() {
		var serviceID string
		if err := rows.Scan(&serviceID); err != nil {
			return nil, fmt.Errorf("error leyendo servicio: %w", err)
		}
		services = append(services, serviceID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterando servicios: %w", err)
	}
	return services, nil
}

func listDevicesWithQuerier(ctx context.Context, q dbQuerier, ruleID int64) ([]RuleDevice, error) {
	rows, err := q.QueryContext(ctx, `SELECT rule_id, device_ip, label FROM rule_devices WHERE rule_id = ? ORDER BY device_ip ASC`, ruleID)
	if err != nil {
		return nil, fmt.Errorf("error consultando equipos de regla: %w", err)
	}
	defer rows.Close()

	var devices []RuleDevice
	for rows.Next() {
		var d RuleDevice
		if err := rows.Scan(&d.RuleID, &d.DeviceIP, &d.Label); err != nil {
			return nil, fmt.Errorf("error leyendo equipo: %w", err)
		}
		devices = append(devices, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterando equipos: %w", err)
	}
	return devices, nil
}

func listSchedulesWithQuerier(ctx context.Context, q dbQuerier, ruleID int64) ([]RuleSchedule, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT id, rule_id, weekday, start_minute, end_minute
		FROM rule_schedules
		WHERE rule_id = ?
		ORDER BY weekday ASC, start_minute ASC, end_minute ASC`, ruleID)
	if err != nil {
		return nil, fmt.Errorf("error consultando horarios de regla: %w", err)
	}
	defer rows.Close()

	var schedules []RuleSchedule
	for rows.Next() {
		var (
			sc      RuleSchedule
			weekday int
		)
		if err := rows.Scan(&sc.ID, &sc.RuleID, &weekday, &sc.StartMinute, &sc.EndMinute); err != nil {
			return nil, fmt.Errorf("error leyendo horario: %w", err)
		}
		sc.Weekday = time.Weekday(weekday)
		schedules = append(schedules, sc)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterando horarios: %w", err)
	}
	return schedules, nil
}

func insertServicesTx(ctx context.Context, tx *sql.Tx, ruleID int64, services []string) error {
	for _, serviceID := range services {
		if _, err := tx.ExecContext(ctx, `INSERT INTO rule_services (rule_id, service_id) VALUES (?, ?)`, ruleID, serviceID); err != nil {
			return fmt.Errorf("error insertando servicio %q: %w", serviceID, err)
		}
	}
	return nil
}

func insertDevicesTx(ctx context.Context, tx *sql.Tx, ruleID int64, devices []RuleDevice) error {
	for _, d := range devices {
		if _, err := tx.ExecContext(ctx, `INSERT INTO rule_devices (rule_id, device_ip, label) VALUES (?, ?, ?)`, ruleID, d.DeviceIP, d.Label); err != nil {
			return fmt.Errorf("error insertando equipo %q: %w", d.DeviceIP, err)
		}
	}
	return nil
}

func insertSchedulesTx(ctx context.Context, tx *sql.Tx, ruleID int64, schedules []RuleSchedule) error {
	for _, sc := range schedules {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO rule_schedules (rule_id, weekday, start_minute, end_minute) VALUES (?, ?, ?, ?)`,
			ruleID, int(sc.Weekday), sc.StartMinute, sc.EndMinute,
		); err != nil {
			return fmt.Errorf("error insertando horario: %w", err)
		}
	}
	return nil
}

func normalizeAndValidateRule(rule Rule, applyDefaults bool) (Rule, error) {
	rule.Name = strings.TrimSpace(rule.Name)
	if rule.Name == "" {
		return Rule{}, fmt.Errorf("%w: el nombre de la regla no puede estar vacío", ErrInvalidInput)
	}

	if applyDefaults {
		if rule.Status == "" {
			rule.Status = RuleStatusDraft
		}
		if rule.CountMode == "" {
			rule.CountMode = CountModeShared
		}
		if rule.MinQueriesPerMin == 0 {
			rule.MinQueriesPerMin = DefaultMinQueriesPerMin
		}
	}

	if !rule.Status.Valid() {
		return Rule{}, fmt.Errorf("%w: estado de regla inválido %q", ErrInvalidInput, rule.Status)
	}
	if !rule.CountMode.Valid() {
		return Rule{}, fmt.Errorf("%w: modo de conteo inválido %q", ErrInvalidInput, rule.CountMode)
	}
	if rule.MinQueriesPerMin < 1 {
		return Rule{}, fmt.Errorf("%w: min_queries_per_min debe ser >= 1", ErrInvalidInput)
	}
	if rule.MaxGapMinutes < 0 {
		return Rule{}, fmt.Errorf("%w: max_gap_minutes debe ser >= 0", ErrInvalidInput)
	}
	if rule.DailyLimitMinutes < 0 {
		return Rule{}, fmt.Errorf("%w: daily_limit_minutes debe ser >= 0", ErrInvalidInput)
	}

	return rule, nil
}

func normalizeServices(services []string) ([]string, error) {
	if len(services) == 0 {
		return nil, nil
	}

	seen := make(map[string]bool, len(services))
	out := make([]string, 0, len(services))
	for _, raw := range services {
		svc := strings.TrimSpace(raw)
		if svc == "" {
			return nil, fmt.Errorf("%w: el identificador del servicio no puede estar vacío", ErrInvalidInput)
		}
		if seen[svc] {
			continue
		}
		seen[svc] = true
		out = append(out, svc)
	}
	return out, nil
}

func normalizeDevices(devices []RuleDevice) ([]RuleDevice, error) {
	if len(devices) == 0 {
		return nil, nil
	}

	seen := make(map[string]bool, len(devices))
	out := make([]RuleDevice, 0, len(devices))
	for _, d := range devices {
		addr, err := netip.ParseAddr(strings.TrimSpace(d.DeviceIP))
		if err != nil {
			return nil, fmt.Errorf("%w: IP de equipo inválida %q", ErrInvalidInput, d.DeviceIP)
		}
		ip := addr.String()
		if seen[ip] {
			return nil, fmt.Errorf("%w: IP de equipo duplicada %q", ErrInvalidInput, ip)
		}
		seen[ip] = true
		out = append(out, RuleDevice{
			DeviceIP: ip,
			Label:    strings.TrimSpace(d.Label),
		})
	}
	return out, nil
}

func normalizeSchedules(schedules []RuleSchedule) ([]RuleSchedule, error) {
	if len(schedules) == 0 {
		return nil, nil
	}

	type scheduleKey struct {
		weekday time.Weekday
		start   int
		end     int
	}

	seen := make(map[scheduleKey]bool, len(schedules))
	out := make([]RuleSchedule, 0, len(schedules))
	for _, sc := range schedules {
		if sc.Weekday < time.Sunday || sc.Weekday > time.Saturday {
			return nil, fmt.Errorf("%w: día de semana inválido %d", ErrInvalidInput, sc.Weekday)
		}
		if sc.StartMinute < 0 || sc.StartMinute >= 1440 {
			return nil, fmt.Errorf("%w: minuto de inicio inválido %d", ErrInvalidInput, sc.StartMinute)
		}
		if sc.EndMinute <= sc.StartMinute || sc.EndMinute > 1440 {
			return nil, fmt.Errorf("%w: minuto de término inválido %d", ErrInvalidInput, sc.EndMinute)
		}
		key := scheduleKey{weekday: sc.Weekday, start: sc.StartMinute, end: sc.EndMinute}
		if seen[key] {
			return nil, fmt.Errorf("%w: franja horaria duplicada", ErrInvalidInput)
		}
		seen[key] = true
		out = append(out, RuleSchedule{
			Weekday:     sc.Weekday,
			StartMinute: sc.StartMinute,
			EndMinute:   sc.EndMinute,
		})
	}
	return out, nil
}

func ensureRuleExistsTx(ctx context.Context, tx *sql.Tx, ruleID int64) error {
	var exists int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM rules WHERE id = ?`, ruleID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("error verificando existencia de regla: %w", err)
	}
	return nil
}

func ensureUniqueRuleName(ctx context.Context, tx *sql.Tx, name string, excludeID int64) error {
	var existingID int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM rules WHERE name = ? COLLATE NOCASE AND id != ?`, name, excludeID).Scan(&existingID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("error verificando unicidad de nombre: %w", err)
	}
	return ErrDuplicateName
}

func isUniqueRuleNameErr(err error) bool {
	return strings.Contains(err.Error(), "UNIQUE constraint failed: rules.name")
}
