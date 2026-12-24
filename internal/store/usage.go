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

// AddDailyUsage suma deltaMinutes al consumo diario de la regla/equipo para usageDate (YYYY-MM-DD).
// En reglas con CountModeShared, deviceIP debe ser SharedDeviceIP ("").
func (s *Store) AddDailyUsage(ctx context.Context, ruleID int64, usageDate string, deviceIP string, deltaMinutes int) (DailyUsage, error) {
	if deltaMinutes < 0 {
		return DailyUsage{}, fmt.Errorf("%w: los minutos a sumar deben ser >= 0", ErrInvalidInput)
	}
	return s.upsertDailyUsage(ctx, ruleID, usageDate, deviceIP, deltaMinutes, true)
}

// SetDailyUsage fija el total de minutos consumidos en usageDate (YYYY-MM-DD) para la regla/equipo.
// En reglas con CountModeShared, deviceIP debe ser SharedDeviceIP ("").
func (s *Store) SetDailyUsage(ctx context.Context, ruleID int64, usageDate string, deviceIP string, usedMinutes int) (DailyUsage, error) {
	if usedMinutes < 0 {
		return DailyUsage{}, fmt.Errorf("%w: los minutos consumidos deben ser >= 0", ErrInvalidInput)
	}
	return s.upsertDailyUsage(ctx, ruleID, usageDate, deviceIP, usedMinutes, false)
}

func (s *Store) upsertDailyUsage(ctx context.Context, ruleID int64, usageDate string, deviceIP string, minutes int, additive bool) (DailyUsage, error) {
	normalizedDate, normalizedIP, err := s.validateBucketTarget(ctx, s.db, ruleID, usageDate, deviceIP)
	if err != nil {
		return DailyUsage{}, err
	}

	now := formatTimestamp(time.Now())
	query := `
		INSERT INTO daily_usage (rule_id, usage_date, device_ip, used_minutes, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (rule_id, usage_date, device_ip) DO UPDATE SET
			used_minutes = excluded.used_minutes,
			updated_at = excluded.updated_at`
	if additive {
		query = `
			INSERT INTO daily_usage (rule_id, usage_date, device_ip, used_minutes, updated_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (rule_id, usage_date, device_ip) DO UPDATE SET
				used_minutes = daily_usage.used_minutes + excluded.used_minutes,
				updated_at = excluded.updated_at`
	}

	if _, err := s.db.ExecContext(ctx, query, ruleID, normalizedDate, normalizedIP, minutes, now); err != nil {
		return DailyUsage{}, fmt.Errorf("error guardando consumo diario: %w", err)
	}

	return s.getDailyUsageRow(ctx, ruleID, normalizedDate, normalizedIP)
}

// GetDailyUsage devuelve el consumo diario para la regla y bolsa indicadas.
// Si no hay consumo registrado en la fecha, devuelve UsedMinutes = 0 sin error.
func (s *Store) GetDailyUsage(ctx context.Context, ruleID int64, usageDate string, deviceIP string) (DailyUsage, error) {
	normalizedDate, normalizedIP, err := s.validateBucketTarget(ctx, s.db, ruleID, usageDate, deviceIP)
	if err != nil {
		return DailyUsage{}, err
	}

	return s.getDailyUsageRow(ctx, ruleID, normalizedDate, normalizedIP)
}

func (s *Store) getDailyUsageRow(ctx context.Context, ruleID int64, usageDate string, deviceIP string) (DailyUsage, error) {
	var (
		usage      DailyUsage
		updatedRaw string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT rule_id, usage_date, device_ip, used_minutes, updated_at
		FROM daily_usage
		WHERE rule_id = ? AND usage_date = ? AND device_ip = ?`,
		ruleID, usageDate, deviceIP,
	).Scan(&usage.RuleID, &usage.UsageDate, &usage.DeviceIP, &usage.UsedMinutes, &updatedRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return DailyUsage{
			RuleID:    ruleID,
			UsageDate: usageDate,
			DeviceIP:  deviceIP,
		}, nil
	}
	if err != nil {
		return DailyUsage{}, fmt.Errorf("error consultando consumo diario: %w", err)
	}

	usage.UpdatedAt, err = parseTimestamp(updatedRaw)
	if err != nil {
		return DailyUsage{}, err
	}
	return usage, nil
}

// ListDailyUsage lista todos los consumos registrados en usageDate para una regla.
func (s *Store) ListDailyUsage(ctx context.Context, ruleID int64, usageDate string) ([]DailyUsage, error) {
	normalizedDate, err := validateUsageDate(usageDate)
	if err != nil {
		return nil, err
	}
	if _, err := s.getRuleCountMode(ctx, s.db, ruleID); err != nil {
		return nil, err
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT rule_id, usage_date, device_ip, used_minutes, updated_at
		FROM daily_usage
		WHERE rule_id = ? AND usage_date = ?
		ORDER BY device_ip ASC`,
		ruleID, normalizedDate,
	)
	if err != nil {
		return nil, fmt.Errorf("error listando consumo diario: %w", err)
	}
	defer rows.Close()

	var result []DailyUsage
	for rows.Next() {
		var (
			u          DailyUsage
			updatedRaw string
		)
		if err := rows.Scan(&u.RuleID, &u.UsageDate, &u.DeviceIP, &u.UsedMinutes, &updatedRaw); err != nil {
			return nil, fmt.Errorf("error leyendo consumo diario: %w", err)
		}
		u.UpdatedAt, err = parseTimestamp(updatedRaw)
		if err != nil {
			return nil, err
		}
		result = append(result, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterando consumo diario: %w", err)
	}
	return result, nil
}

// AddDailyExtraMinutes acumula minutos extra (+15/+30/+60) para el día y levanta un eventual "Bloquear ya".
func (s *Store) AddDailyExtraMinutes(ctx context.Context, ruleID int64, usageDate string, deviceIP string, extraMinutes int) (DailyAdjustment, error) {
	if extraMinutes <= 0 {
		return DailyAdjustment{}, fmt.Errorf("%w: los minutos extra deben ser > 0", ErrInvalidInput)
	}
	normalizedDate, normalizedIP, err := s.validateBucketTarget(ctx, s.db, ruleID, usageDate, deviceIP)
	if err != nil {
		return DailyAdjustment{}, err
	}

	now := formatTimestamp(time.Now())
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO daily_adjustments (rule_id, usage_date, device_ip, extra_minutes, blocked_now, updated_at)
		VALUES (?, ?, ?, ?, 0, ?)
		ON CONFLICT (rule_id, usage_date, device_ip) DO UPDATE SET
			extra_minutes = CASE
				WHEN daily_adjustments.blocked_now = 1 THEN excluded.extra_minutes
				ELSE daily_adjustments.extra_minutes + excluded.extra_minutes
			END,
			blocked_now = 0,
			updated_at = excluded.updated_at`,
		ruleID, normalizedDate, normalizedIP, extraMinutes, now,
	)
	if err != nil {
		return DailyAdjustment{}, fmt.Errorf("error guardando minutos extra del día: %w", err)
	}

	return s.getDailyAdjustmentRow(ctx, ruleID, normalizedDate, normalizedIP)
}

// BlockDailyNow marca "Bloquear ya" en el día actual dejando el permitido efectivo en 0 minutos.
func (s *Store) BlockDailyNow(ctx context.Context, ruleID int64, usageDate string, deviceIP string) (DailyAdjustment, error) {
	normalizedDate, normalizedIP, err := s.validateBucketTarget(ctx, s.db, ruleID, usageDate, deviceIP)
	if err != nil {
		return DailyAdjustment{}, err
	}

	now := formatTimestamp(time.Now())
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO daily_adjustments (rule_id, usage_date, device_ip, extra_minutes, blocked_now, updated_at)
		VALUES (?, ?, ?, 0, 1, ?)
		ON CONFLICT (rule_id, usage_date, device_ip) DO UPDATE SET
			extra_minutes = 0,
			blocked_now = 1,
			updated_at = excluded.updated_at`,
		ruleID, normalizedDate, normalizedIP, now,
	)
	if err != nil {
		return DailyAdjustment{}, fmt.Errorf("error activando bloqueo inmediato del día: %w", err)
	}

	return s.getDailyAdjustmentRow(ctx, ruleID, normalizedDate, normalizedIP)
}

// ClearDailyAdjustment elimina los ajustes del día ("Quitar ajustes") volviendo al límite normal.
func (s *Store) ClearDailyAdjustment(ctx context.Context, ruleID int64, usageDate string, deviceIP string) error {
	normalizedDate, normalizedIP, err := s.validateBucketTarget(ctx, s.db, ruleID, usageDate, deviceIP)
	if err != nil {
		return err
	}

	if _, err := s.db.ExecContext(ctx, `
		DELETE FROM daily_adjustments
		WHERE rule_id = ? AND usage_date = ? AND device_ip = ?`,
		ruleID, normalizedDate, normalizedIP,
	); err != nil {
		return fmt.Errorf("error limpiando ajuste diario: %w", err)
	}

	return nil
}

// GetDailyAdjustment consulta el ajuste del día para una regla y bolsa.
// Si no hay ajuste registrado en la fecha, devuelve un ajuste vacío sin error.
func (s *Store) GetDailyAdjustment(ctx context.Context, ruleID int64, usageDate string, deviceIP string) (DailyAdjustment, error) {
	normalizedDate, normalizedIP, err := s.validateBucketTarget(ctx, s.db, ruleID, usageDate, deviceIP)
	if err != nil {
		return DailyAdjustment{}, err
	}

	return s.getDailyAdjustmentRow(ctx, ruleID, normalizedDate, normalizedIP)
}

func (s *Store) getDailyAdjustmentRow(ctx context.Context, ruleID int64, usageDate string, deviceIP string) (DailyAdjustment, error) {
	var (
		adj        DailyAdjustment
		blockedInt int
		updatedRaw string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT rule_id, usage_date, device_ip, extra_minutes, blocked_now, updated_at
		FROM daily_adjustments
		WHERE rule_id = ? AND usage_date = ? AND device_ip = ?`,
		ruleID, usageDate, deviceIP,
	).Scan(&adj.RuleID, &adj.UsageDate, &adj.DeviceIP, &adj.ExtraMinutes, &blockedInt, &updatedRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return DailyAdjustment{
			RuleID:    ruleID,
			UsageDate: usageDate,
			DeviceIP:  deviceIP,
		}, nil
	}
	if err != nil {
		return DailyAdjustment{}, fmt.Errorf("error consultando ajuste diario: %w", err)
	}

	adj.BlockedNow = blockedInt == 1
	adj.UpdatedAt, err = parseTimestamp(updatedRaw)
	if err != nil {
		return DailyAdjustment{}, err
	}
	return adj, nil
}

// ListDailyAdjustments lista los ajustes registrados en usageDate para una regla.
func (s *Store) ListDailyAdjustments(ctx context.Context, ruleID int64, usageDate string) ([]DailyAdjustment, error) {
	normalizedDate, err := validateUsageDate(usageDate)
	if err != nil {
		return nil, err
	}
	if _, err := s.getRuleCountMode(ctx, s.db, ruleID); err != nil {
		return nil, err
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT rule_id, usage_date, device_ip, extra_minutes, blocked_now, updated_at
		FROM daily_adjustments
		WHERE rule_id = ? AND usage_date = ?
		ORDER BY device_ip ASC`,
		ruleID, normalizedDate,
	)
	if err != nil {
		return nil, fmt.Errorf("error listando ajustes diarios: %w", err)
	}
	defer rows.Close()

	var result []DailyAdjustment
	for rows.Next() {
		var (
			adj        DailyAdjustment
			blockedInt int
			updatedRaw string
		)
		if err := rows.Scan(&adj.RuleID, &adj.UsageDate, &adj.DeviceIP, &adj.ExtraMinutes, &blockedInt, &updatedRaw); err != nil {
			return nil, fmt.Errorf("error leyendo ajuste diario: %w", err)
		}
		adj.BlockedNow = blockedInt == 1
		adj.UpdatedAt, err = parseTimestamp(updatedRaw)
		if err != nil {
			return nil, err
		}
		result = append(result, adj)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterando ajustes diarios: %w", err)
	}
	return result, nil
}

// ResetDaily elimina los registros de consumo y ajustes correspondientes a usageDate (YYYY-MM-DD).
func (s *Store) ResetDaily(ctx context.Context, usageDate string) error {
	return s.deleteDailyByComparator(ctx, usageDate, "=")
}

// PurgeDailyBefore elimina consumos y ajustes de fechas estrictamente anteriores a usageDate (YYYY-MM-DD).
func (s *Store) PurgeDailyBefore(ctx context.Context, usageDate string) error {
	return s.deleteDailyByComparator(ctx, usageDate, "<")
}

func (s *Store) deleteDailyByComparator(ctx context.Context, usageDate string, op string) error {
	normalizedDate, err := validateUsageDate(usageDate)
	if err != nil {
		return err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("error iniciando transacción de reinicio diario: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	if _, err := tx.ExecContext(ctx, `DELETE FROM daily_usage WHERE usage_date `+op+` ?`, normalizedDate); err != nil {
		return fmt.Errorf("error reiniciando consumo diario: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM daily_adjustments WHERE usage_date `+op+` ?`, normalizedDate); err != nil {
		return fmt.Errorf("error reiniciando ajustes diarios: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("error confirmando reinicio diario: %w", err)
	}
	return nil
}

// GetQuerylogCursor lee el cursor persistido del querylog de AdGuard.
// Si aún no se ha guardado ninguno, devuelve un QuerylogCursor vacío sin error.
func (s *Store) GetQuerylogCursor(ctx context.Context) (QuerylogCursor, error) {
	var (
		lastTSRaw  string
		entryKey   string
		updatedRaw string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT last_timestamp, last_entry_key, updated_at
		FROM querylog_cursor
		WHERE id = 1`,
	).Scan(&lastTSRaw, &entryKey, &updatedRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return QuerylogCursor{}, nil
	}
	if err != nil {
		return QuerylogCursor{}, fmt.Errorf("error leyendo cursor de querylog: %w", err)
	}

	lastTS, err := parseTimestamp(lastTSRaw)
	if err != nil {
		return QuerylogCursor{}, err
	}
	updatedAt, err := parseTimestamp(updatedRaw)
	if err != nil {
		return QuerylogCursor{}, err
	}

	return QuerylogCursor{
		LastTimestamp: lastTS,
		LastEntryKey:  entryKey,
		UpdatedAt:     updatedAt,
	}, nil
}

// SaveQuerylogCursor guarda o actualiza el cursor incremental del querylog de AdGuard.
func (s *Store) SaveQuerylogCursor(ctx context.Context, cursor QuerylogCursor) error {
	var lastTS string
	if !cursor.LastTimestamp.IsZero() {
		lastTS = formatTimestamp(cursor.LastTimestamp)
	}
	entryKey := strings.TrimSpace(cursor.LastEntryKey)
	if lastTS == "" && entryKey != "" {
		return fmt.Errorf("%w: no se puede guardar last_entry_key sin last_timestamp", ErrInvalidInput)
	}

	now := formatTimestamp(time.Now())
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO querylog_cursor (id, last_timestamp, last_entry_key, updated_at)
		VALUES (1, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			last_timestamp = excluded.last_timestamp,
			last_entry_key = excluded.last_entry_key,
			updated_at = excluded.updated_at`,
		lastTS, entryKey, now,
	)
	if err != nil {
		return fmt.Errorf("error guardando cursor de querylog: %w", err)
	}
	return nil
}

func (s *Store) validateBucketTarget(ctx context.Context, q dbQuerier, ruleID int64, usageDate string, deviceIP string) (string, string, error) {
	if ruleID <= 0 {
		return "", "", fmt.Errorf("%w: ID de regla inválido", ErrInvalidInput)
	}
	normalizedDate, err := validateUsageDate(usageDate)
	if err != nil {
		return "", "", err
	}

	mode, err := s.getRuleCountMode(ctx, q, ruleID)
	if err != nil {
		return "", "", err
	}

	trimmedIP := strings.TrimSpace(deviceIP)
	switch mode {
	case CountModeShared:
		if trimmedIP != SharedDeviceIP {
			return "", "", fmt.Errorf("%w: una regla en modo compartido exige device_ip vacío", ErrInvalidInput)
		}
		return normalizedDate, SharedDeviceIP, nil
	case CountModePerDevice:
		addr, err := netip.ParseAddr(trimmedIP)
		if err != nil {
			return "", "", fmt.Errorf("%w: una regla por equipo exige una IP válida, recibido %q", ErrInvalidInput, deviceIP)
		}
		return normalizedDate, addr.String(), nil
	default:
		return "", "", fmt.Errorf("%w: modo de conteo inválido %q", ErrInvalidInput, mode)
	}
}

func (s *Store) getRuleCountMode(ctx context.Context, q dbQuerier, ruleID int64) (CountMode, error) {
	if ruleID <= 0 {
		return "", fmt.Errorf("%w: ID de regla inválido", ErrInvalidInput)
	}
	var raw string
	err := q.QueryRowContext(ctx, `SELECT count_mode FROM rules WHERE id = ?`, ruleID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("error consultando modo de conteo de regla: %w", err)
	}
	return CountMode(raw), nil
}

func validateUsageDate(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	t, err := time.Parse("2006-01-02", trimmed)
	if err != nil || t.Format("2006-01-02") != trimmed {
		return "", fmt.Errorf("%w: fecha inválida %q, se esperaba YYYY-MM-DD", ErrInvalidInput, raw)
	}
	return trimmed, nil
}

// UsageDelta es una suma de minutos para una regla, fecha y bolsa.
type UsageDelta struct {
	RuleID   int64
	Date     string
	DeviceIP string
	Minutes  int
}

// ApplyUsage suma todos los deltas y guarda el cursor del querylog en una sola transacción:
// si algo falla no se aplica nada, y un corte entre ambos pasos no duplica minutos.
func (s *Store) ApplyUsage(ctx context.Context, deltas []UsageDelta, cursor QuerylogCursor) error {
	if cursor.LastTimestamp.IsZero() && strings.TrimSpace(cursor.LastEntryKey) != "" {
		return fmt.Errorf("%w: no se puede guardar last_entry_key sin last_timestamp", ErrInvalidInput)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("error iniciando transacción de consumo: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	now := formatTimestamp(time.Now())
	for _, d := range deltas {
		if d.Minutes < 0 {
			return fmt.Errorf("%w: los minutos a sumar deben ser >= 0", ErrInvalidInput)
		}
		date, ip, err := s.validateBucketTarget(ctx, tx, d.RuleID, d.Date, d.DeviceIP)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO daily_usage (rule_id, usage_date, device_ip, used_minutes, updated_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (rule_id, usage_date, device_ip) DO UPDATE SET
				used_minutes = daily_usage.used_minutes + excluded.used_minutes,
				updated_at = excluded.updated_at`,
			d.RuleID, date, ip, d.Minutes, now,
		); err != nil {
			return fmt.Errorf("error guardando consumo diario: %w", err)
		}
	}

	var lastTS string
	if !cursor.LastTimestamp.IsZero() {
		lastTS = formatTimestamp(cursor.LastTimestamp)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO querylog_cursor (id, last_timestamp, last_entry_key, updated_at)
		VALUES (1, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			last_timestamp = excluded.last_timestamp,
			last_entry_key = excluded.last_entry_key,
			updated_at = excluded.updated_at`,
		lastTS, strings.TrimSpace(cursor.LastEntryKey), now,
	); err != nil {
		return fmt.Errorf("error guardando cursor de querylog: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("error confirmando consumo: %w", err)
	}
	return nil
}
