package store

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open(%q) falló: %v", dbPath, err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close() falló: %v", err)
		}
	})
	return s
}

func TestOpenPragmasAndIdempotentMigration(t *testing.T) {
	ctx := context.Background()

	t.Run("en memoria configura foreign_keys y busy_timeout", func(t *testing.T) {
		s, err := Open(":memory:")
		if err != nil {
			t.Fatalf("Open(:memory:) falló: %v", err)
		}
		defer s.Close()

		var fk int
		if err := s.db.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil {
			t.Fatalf("PRAGMA foreign_keys falló: %v", err)
		}
		if fk != 1 {
			t.Fatalf("foreign_keys = %d, esperaba 1", fk)
		}

		var busyTimeout int
		if err := s.db.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&busyTimeout); err != nil {
			t.Fatalf("PRAGMA busy_timeout falló: %v", err)
		}
		if busyTimeout != 5000 {
			t.Fatalf("busy_timeout = %d, esperaba 5000", busyTimeout)
		}
	})

	t.Run("en archivo configura WAL y reabrir es idempotente", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "sub", "guard.db")

		s1, err := Open(dbPath)
		if err != nil {
			t.Fatalf("primer Open falló: %v", err)
		}

		var journalMode string
		if err := s1.db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&journalMode); err != nil {
			t.Fatalf("PRAGMA journal_mode falló: %v", err)
		}
		if journalMode != "wal" {
			t.Fatalf("journal_mode = %q, esperaba %q", journalMode, "wal")
		}

		created, err := s1.CreateRule(ctx, NewRule("Saul"))
		if err != nil {
			t.Fatalf("CreateRule falló: %v", err)
		}
		if err := s1.Close(); err != nil {
			t.Fatalf("Close falló: %v", err)
		}

		// Reabrir la misma base de datos debe mantener datos y no duplicar migraciones.
		s2, err := Open(dbPath)
		if err != nil {
			t.Fatalf("segundo Open falló: %v", err)
		}
		defer s2.Close()

		var migCount int
		if err := s2.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations`).Scan(&migCount); err != nil {
			t.Fatalf("contando schema_migrations falló: %v", err)
		}
		if migCount != 1 {
			t.Fatalf("schema_migrations = %d, esperaba 1", migCount)
		}

		got, err := s2.GetRule(ctx, created.ID)
		if err != nil {
			t.Fatalf("GetRule tras reabrir falló: %v", err)
		}
		if got.Name != "Saul" {
			t.Fatalf("Name = %q, esperaba %q", got.Name, "Saul")
		}
	})
}

func TestRulesCRUDStatusAndCascade(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	// Creación con valores por defecto desde NewRule.
	draft := NewRule("  Saul  ")
	draft.Services = []string{"youtube", "tiktok", "youtube"}
	draft.Devices = []RuleDevice{
		{DeviceIP: "192.168.1.50", Label: "Tablet"},
		{DeviceIP: "2001:0db8:0000:0000:0000:0000:0000:0001", Label: "PC IPv6"},
	}
	draft.Schedules = []RuleSchedule{
		{Weekday: time.Monday, StartMinute: 900, EndMinute: 1200},
		{Weekday: time.Sunday, StartMinute: 600, EndMinute: 1140},
	}

	created, err := s.CreateRule(ctx, draft)
	if err != nil {
		t.Fatalf("CreateRule falló: %v", err)
	}
	if created.ID <= 0 {
		t.Fatalf("ID = %d, esperaba > 0", created.ID)
	}
	if created.Name != "Saul" {
		t.Errorf("Name = %q, esperaba %q", created.Name, "Saul")
	}
	if created.Status != RuleStatusDraft {
		t.Errorf("Status = %q, esperaba %q", created.Status, RuleStatusDraft)
	}
	if created.CountMode != CountModeShared {
		t.Errorf("CountMode = %q, esperaba %q", created.CountMode, CountModeShared)
	}
	if created.MinQueriesPerMin != DefaultMinQueriesPerMin {
		t.Errorf("MinQueriesPerMin = %d, esperaba %d", created.MinQueriesPerMin, DefaultMinQueriesPerMin)
	}
	if created.MaxGapMinutes != DefaultMaxGapMinutes {
		t.Errorf("MaxGapMinutes = %d, esperaba %d", created.MaxGapMinutes, DefaultMaxGapMinutes)
	}
	wantServices := []string{"tiktok", "youtube"}
	if !reflect.DeepEqual(created.Services, wantServices) {
		t.Errorf("Services = %v, esperaba %v", created.Services, wantServices)
	}
	if len(created.Devices) != 2 || created.Devices[1].DeviceIP != "2001:db8::1" {
		t.Errorf("Devices = %+v, esperaba IPv6 normalizada 2001:db8::1", created.Devices)
	}
	if len(created.Schedules) != 2 || created.Schedules[0].Weekday != time.Sunday {
		t.Errorf("Schedules = %+v, esperaba orden por weekday", created.Schedules)
	}

	// Búsqueda por nombre insensible a mayúsculas.
	byName, err := s.GetRuleByName(ctx, "  sAuL ")
	if err != nil {
		t.Fatalf("GetRuleByName falló: %v", err)
	}
	if byName.ID != created.ID {
		t.Errorf("GetRuleByName ID = %d, esperaba %d", byName.ID, created.ID)
	}

	// Transiciones de estado: draft -> active -> disabled.
	if err := s.SetRuleStatus(ctx, created.ID, RuleStatusActive); err != nil {
		t.Fatalf("SetRuleStatus(active) falló: %v", err)
	}
	activeList, err := s.ListRulesByStatus(ctx, RuleStatusActive)
	if err != nil {
		t.Fatalf("ListRulesByStatus(active) falló: %v", err)
	}
	if len(activeList) != 1 || activeList[0].ID != created.ID {
		t.Fatalf("ListRulesByStatus(active) = %+v, esperaba solo la regla %d", activeList, created.ID)
	}

	if err := s.SetRuleStatus(ctx, created.ID, RuleStatusDisabled); err != nil {
		t.Fatalf("SetRuleStatus(disabled) falló: %v", err)
	}
	got, err := s.GetRule(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetRule falló: %v", err)
	}
	if got.Status != RuleStatusDisabled {
		t.Errorf("Status = %q, esperaba %q", got.Status, RuleStatusDisabled)
	}

	// UpdateRule actualiza atributos propios sin perder hijos.
	got.Name = "Saul TV"
	got.CountMode = CountModePerDevice
	got.MinQueriesPerMin = 4
	got.MaxGapMinutes = 0
	got.DailyLimitMinutes = 90
	updated, err := s.UpdateRule(ctx, got)
	if err != nil {
		t.Fatalf("UpdateRule falló: %v", err)
	}
	if updated.Name != "Saul TV" || updated.CountMode != CountModePerDevice || updated.MinQueriesPerMin != 4 || updated.MaxGapMinutes != 0 || updated.DailyLimitMinutes != 90 {
		t.Errorf("UpdateRule devolvió %+v", updated)
	}
	if len(updated.Services) != 2 || len(updated.Devices) != 2 || len(updated.Schedules) != 2 {
		t.Errorf("UpdateRule alteró colecciones hijas inesperadamente: %+v", updated)
	}

	// Reemplazo transaccional de servicios, equipos y horarios.
	if err := s.ReplaceRuleServices(ctx, created.ID, []string{"netflix"}); err != nil {
		t.Fatalf("ReplaceRuleServices falló: %v", err)
	}
	if err := s.ReplaceRuleDevices(ctx, created.ID, []RuleDevice{{DeviceIP: "192.168.1.99", Label: "TV Sala"}}); err != nil {
		t.Fatalf("ReplaceRuleDevices falló: %v", err)
	}
	if err := s.ReplaceRuleSchedules(ctx, created.ID, []RuleSchedule{{Weekday: time.Friday, StartMinute: 1020, EndMinute: 1380}}); err != nil {
		t.Fatalf("ReplaceRuleSchedules falló: %v", err)
	}

	reloaded, err := s.GetRule(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetRule tras reemplazos falló: %v", err)
	}
	if !reflect.DeepEqual(reloaded.Services, []string{"netflix"}) {
		t.Errorf("Services = %v, esperaba [netflix]", reloaded.Services)
	}
	if len(reloaded.Devices) != 1 || reloaded.Devices[0].DeviceIP != "192.168.1.99" || reloaded.Devices[0].Label != "TV Sala" {
		t.Errorf("Devices = %+v", reloaded.Devices)
	}
	if len(reloaded.Schedules) != 1 || reloaded.Schedules[0].Weekday != time.Friday {
		t.Errorf("Schedules = %+v", reloaded.Schedules)
	}

	// Registrar consumo y ajuste para comprobar borrado en cascada al eliminar la regla.
	if _, err := s.AddDailyUsage(ctx, created.ID, "2026-12-24", "192.168.1.99", 25); err != nil {
		t.Fatalf("AddDailyUsage falló: %v", err)
	}
	if _, err := s.AddDailyExtraMinutes(ctx, created.ID, "2026-12-24", "192.168.1.99", 15); err != nil {
		t.Fatalf("AddDailyExtraMinutes falló: %v", err)
	}

	if err := s.DeleteRule(ctx, created.ID); err != nil {
		t.Fatalf("DeleteRule falló: %v", err)
	}

	if _, err := s.GetRule(ctx, created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetRule tras borrar = %v, esperaba ErrNotFound", err)
	}

	for _, table := range []string{"rule_services", "rule_devices", "rule_schedules", "daily_usage", "daily_adjustments"} {
		var count int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE rule_id = ?`, created.ID).Scan(&count); err != nil {
			t.Fatalf("contando %s falló: %v", table, err)
		}
		if count != 0 {
			t.Errorf("tabla %s aún tiene %d filas tras DeleteRule (cascada falló)", table, count)
		}
	}
}

func TestListRulesOrdering(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	for _, name := range []string{"tv-sala", "Ana", "saul"} {
		if _, err := s.CreateRule(ctx, NewRule(name)); err != nil {
			t.Fatalf("CreateRule(%q) falló: %v", name, err)
		}
	}

	rules, err := s.ListRules(ctx)
	if err != nil {
		t.Fatalf("ListRules falló: %v", err)
	}
	var got []string
	for _, r := range rules {
		got = append(got, r.Name)
	}
	want := []string{"Ana", "saul", "tv-sala"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ListRules orden = %v, esperaba %v", got, want)
	}
}

func TestDailyUsageAndAdjustmentsSharedAndPerDevice(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	sharedRule, err := s.CreateRule(ctx, Rule{
		Name:              "Saul",
		Status:            RuleStatusActive,
		CountMode:         CountModeShared,
		MinQueriesPerMin:  2,
		MaxGapMinutes:     3,
		DailyLimitMinutes: 60,
	})
	if err != nil {
		t.Fatalf("CreateRule(shared) falló: %v", err)
	}

	perDeviceRule, err := s.CreateRule(ctx, Rule{
		Name:              "TVs",
		Status:            RuleStatusActive,
		CountMode:         CountModePerDevice,
		MinQueriesPerMin:  2,
		MaxGapMinutes:     3,
		DailyLimitMinutes: 120,
	})
	if err != nil {
		t.Fatalf("CreateRule(per_device) falló: %v", err)
	}

	const day1 = "2026-12-24"
	const day2 = "2026-12-25"

	// Sin registros previos debe devolver 0 minutos.
	emptyUsage, err := s.GetDailyUsage(ctx, sharedRule.ID, day1, SharedDeviceIP)
	if err != nil {
		t.Fatalf("GetDailyUsage vacío falló: %v", err)
	}
	if emptyUsage.UsedMinutes != 0 {
		t.Fatalf("UsedMinutes = %d, esperaba 0", emptyUsage.UsedMinutes)
	}

	// Modo shared: suma incremental + fijación directa.
	u1, err := s.AddDailyUsage(ctx, sharedRule.ID, day1, SharedDeviceIP, 12)
	if err != nil {
		t.Fatalf("AddDailyUsage(shared) falló: %v", err)
	}
	u2, err := s.AddDailyUsage(ctx, sharedRule.ID, day1, SharedDeviceIP, 8)
	if err != nil {
		t.Fatalf("segundo AddDailyUsage(shared) falló: %v", err)
	}
	if u1.UsedMinutes != 12 || u2.UsedMinutes != 20 {
		t.Fatalf("consumo acumulado = %d luego %d, esperaba 12 y 20", u1.UsedMinutes, u2.UsedMinutes)
	}

	uSet, err := s.SetDailyUsage(ctx, sharedRule.ID, day1, SharedDeviceIP, 35)
	if err != nil {
		t.Fatalf("SetDailyUsage falló: %v", err)
	}
	if uSet.UsedMinutes != 35 {
		t.Fatalf("SetDailyUsage UsedMinutes = %d, esperaba 35", uSet.UsedMinutes)
	}

	// Modo per_device: bolsas aisladas por IP.
	if _, err := s.AddDailyUsage(ctx, perDeviceRule.ID, day1, "192.168.1.20", 40); err != nil {
		t.Fatalf("AddDailyUsage TV1 falló: %v", err)
	}
	if _, err := s.AddDailyUsage(ctx, perDeviceRule.ID, day1, "192.168.1.21", 15); err != nil {
		t.Fatalf("AddDailyUsage TV2 falló: %v", err)
	}

	listUsage, err := s.ListDailyUsage(ctx, perDeviceRule.ID, day1)
	if err != nil {
		t.Fatalf("ListDailyUsage falló: %v", err)
	}
	if len(listUsage) != 2 || listUsage[0].UsedMinutes != 40 || listUsage[1].UsedMinutes != 15 {
		t.Fatalf("ListDailyUsage = %+v", listUsage)
	}

	// Ajustes del día: +15 + +30 + +60 acumulables.
	adj, err := s.AddDailyExtraMinutes(ctx, sharedRule.ID, day1, SharedDeviceIP, 15)
	if err != nil {
		t.Fatalf("AddDailyExtraMinutes(+15) falló: %v", err)
	}
	adj, err = s.AddDailyExtraMinutes(ctx, sharedRule.ID, day1, SharedDeviceIP, 30)
	if err != nil {
		t.Fatalf("AddDailyExtraMinutes(+30) falló: %v", err)
	}
	adj, err = s.AddDailyExtraMinutes(ctx, sharedRule.ID, day1, SharedDeviceIP, 60)
	if err != nil {
		t.Fatalf("AddDailyExtraMinutes(+60) falló: %v", err)
	}
	if adj.ExtraMinutes != 105 || adj.BlockedNow {
		t.Fatalf("ajuste acumulado = %+v, esperaba ExtraMinutes=105, BlockedNow=false", adj)
	}
	if got := adj.EffectiveLimit(sharedRule.DailyLimitMinutes); got != 165 {
		t.Fatalf("EffectiveLimit = %d, esperaba 165", got)
	}

	// Bloquear ya deja el permitido hoy en 0.
	adj, err = s.BlockDailyNow(ctx, sharedRule.ID, day1, SharedDeviceIP)
	if err != nil {
		t.Fatalf("BlockDailyNow falló: %v", err)
	}
	if !adj.BlockedNow || adj.ExtraMinutes != 0 {
		t.Fatalf("BlockDailyNow = %+v, esperaba BlockedNow=true, ExtraMinutes=0", adj)
	}
	if got := adj.EffectiveLimit(sharedRule.DailyLimitMinutes); got != 0 {
		t.Fatalf("EffectiveLimit tras Bloquear ya = %d, esperaba 0", got)
	}

	// Sumar tiempo tras Bloquear ya levanta el bloqueo y aplica los nuevos minutos.
	adj, err = s.AddDailyExtraMinutes(ctx, sharedRule.ID, day1, SharedDeviceIP, 15)
	if err != nil {
		t.Fatalf("AddDailyExtraMinutes tras Bloquear ya falló: %v", err)
	}
	if adj.BlockedNow || adj.ExtraMinutes != 15 {
		t.Fatalf("tras +15 = %+v, esperaba BlockedNow=false, ExtraMinutes=15", adj)
	}

	// Quitar ajustes vuelve al límite normal.
	if err := s.ClearDailyAdjustment(ctx, sharedRule.ID, day1, SharedDeviceIP); err != nil {
		t.Fatalf("ClearDailyAdjustment falló: %v", err)
	}
	adj, err = s.GetDailyAdjustment(ctx, sharedRule.ID, day1, SharedDeviceIP)
	if err != nil {
		t.Fatalf("GetDailyAdjustment falló: %v", err)
	}
	if adj.ExtraMinutes != 0 || adj.BlockedNow {
		t.Fatalf("tras ClearDailyAdjustment = %+v, esperaba ajuste vacío", adj)
	}

	// Ajuste independiente por equipo y listado.
	if _, err := s.BlockDailyNow(ctx, perDeviceRule.ID, day1, "192.168.1.20"); err != nil {
		t.Fatalf("BlockDailyNow per_device falló: %v", err)
	}
	adjList, err := s.ListDailyAdjustments(ctx, perDeviceRule.ID, day1)
	if err != nil {
		t.Fatalf("ListDailyAdjustments falló: %v", err)
	}
	if len(adjList) != 1 || adjList[0].DeviceIP != "192.168.1.20" || !adjList[0].BlockedNow {
		t.Fatalf("ListDailyAdjustments = %+v", adjList)
	}

	// Reinicio natural al cambiar de día (America/Santiago).
	day2Usage, err := s.GetDailyUsage(ctx, sharedRule.ID, day2, SharedDeviceIP)
	if err != nil {
		t.Fatalf("GetDailyUsage(day2) falló: %v", err)
	}
	if day2Usage.UsedMinutes != 0 {
		t.Fatalf("day2 UsedMinutes = %d, esperaba 0", day2Usage.UsedMinutes)
	}

	// Reinicio explícito de un día y purga de días anteriores.
	if _, err := s.AddDailyUsage(ctx, sharedRule.ID, day2, SharedDeviceIP, 10); err != nil {
		t.Fatalf("AddDailyUsage(day2) falló: %v", err)
	}
	if err := s.PurgeDailyBefore(ctx, day2); err != nil {
		t.Fatalf("PurgeDailyBefore falló: %v", err)
	}
	day1AfterPurge, err := s.GetDailyUsage(ctx, sharedRule.ID, day1, SharedDeviceIP)
	if err != nil {
		t.Fatalf("GetDailyUsage(day1 tras purga) falló: %v", err)
	}
	if day1AfterPurge.UsedMinutes != 0 {
		t.Fatalf("day1 tras purga = %d, esperaba 0", day1AfterPurge.UsedMinutes)
	}
	day2StillThere, err := s.GetDailyUsage(ctx, sharedRule.ID, day2, SharedDeviceIP)
	if err != nil {
		t.Fatalf("GetDailyUsage(day2 tras purga) falló: %v", err)
	}
	if day2StillThere.UsedMinutes != 10 {
		t.Fatalf("day2 tras purga = %d, esperaba 10", day2StillThere.UsedMinutes)
	}

	if err := s.ResetDaily(ctx, day2); err != nil {
		t.Fatalf("ResetDaily(day2) falló: %v", err)
	}
	day2AfterReset, err := s.GetDailyUsage(ctx, sharedRule.ID, day2, SharedDeviceIP)
	if err != nil {
		t.Fatalf("GetDailyUsage(day2 tras reset) falló: %v", err)
	}
	if day2AfterReset.UsedMinutes != 0 {
		t.Fatalf("day2 tras reset = %d, esperaba 0", day2AfterReset.UsedMinutes)
	}
}

func TestQuerylogCursor(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	initial, err := s.GetQuerylogCursor(ctx)
	if err != nil {
		t.Fatalf("GetQuerylogCursor inicial falló: %v", err)
	}
	if !initial.LastTimestamp.IsZero() || initial.LastEntryKey != "" {
		t.Fatalf("cursor inicial = %+v, esperaba vacío", initial)
	}

	ts1 := time.Date(2026, 12, 24, 15, 4, 5, 123456789, time.UTC)
	if err := s.SaveQuerylogCursor(ctx, QuerylogCursor{
		LastTimestamp: ts1,
		LastEntryKey:  "192.168.1.50|youtube.com",
	}); err != nil {
		t.Fatalf("SaveQuerylogCursor 1 falló: %v", err)
	}

	got1, err := s.GetQuerylogCursor(ctx)
	if err != nil {
		t.Fatalf("GetQuerylogCursor 1 falló: %v", err)
	}
	if !got1.LastTimestamp.Equal(ts1) || got1.LastEntryKey != "192.168.1.50|youtube.com" || got1.UpdatedAt.IsZero() {
		t.Fatalf("cursor 1 = %+v", got1)
	}

	ts2 := ts1.Add(10 * time.Second)
	if err := s.SaveQuerylogCursor(ctx, QuerylogCursor{
		LastTimestamp: ts2,
		LastEntryKey:  "192.168.1.50|tiktok.com",
	}); err != nil {
		t.Fatalf("SaveQuerylogCursor 2 falló: %v", err)
	}

	got2, err := s.GetQuerylogCursor(ctx)
	if err != nil {
		t.Fatalf("GetQuerylogCursor 2 falló: %v", err)
	}
	if !got2.LastTimestamp.Equal(ts2) || got2.LastEntryKey != "192.168.1.50|tiktok.com" {
		t.Fatalf("cursor 2 = %+v", got2)
	}
}

func TestStoreErrorCases(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	if _, err := Open("   "); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("Open vacío = %v, esperaba ErrInvalidInput", err)
	}

	r1, err := s.CreateRule(ctx, NewRule("Saul"))
	if err != nil {
		t.Fatalf("CreateRule(Saul) falló: %v", err)
	}
	r2, err := s.CreateRule(ctx, NewRule("Ana"))
	if err != nil {
		t.Fatalf("CreateRule(Ana) falló: %v", err)
	}

	// Unicidad de nombre insensible a mayúsculas y espacios.
	if _, err := s.CreateRule(ctx, NewRule("  saul ")); !errors.Is(err, ErrDuplicateName) {
		t.Errorf("CreateRule duplicado = %v, esperaba ErrDuplicateName", err)
	}
	r2Rename := r2
	r2Rename.Name = "SAUL"
	if _, err := s.UpdateRule(ctx, r2Rename); !errors.Is(err, ErrDuplicateName) {
		t.Errorf("UpdateRule duplicado = %v, esperaba ErrDuplicateName", err)
	}

	// Casos ErrInvalidInput en reglas.
	invalidRules := []struct {
		name string
		rule Rule
	}{
		{name: "nombre vacío", rule: Rule{Name: "   "}},
		{name: "estado inválido", rule: Rule{Name: "X", Status: RuleStatus("unknown")}},
		{name: "modo inválido", rule: Rule{Name: "X", Status: RuleStatusDraft, CountMode: CountMode("other")}},
		{name: "min_queries negativo", rule: Rule{Name: "X", Status: RuleStatusDraft, CountMode: CountModeShared, MinQueriesPerMin: -1}},
		{name: "max_gap negativo", rule: Rule{Name: "X", Status: RuleStatusDraft, CountMode: CountModeShared, MinQueriesPerMin: 2, MaxGapMinutes: -1}},
		{name: "daily_limit negativo", rule: Rule{Name: "X", Status: RuleStatusDraft, CountMode: CountModeShared, MinQueriesPerMin: 2, DailyLimitMinutes: -10}},
		{name: "servicio vacío", rule: Rule{Name: "X", Services: []string{" "}}},
		{name: "IP inválida", rule: Rule{Name: "X", Devices: []RuleDevice{{DeviceIP: "no-es-ip"}}}},
		{name: "IP duplicada", rule: Rule{Name: "X", Devices: []RuleDevice{{DeviceIP: "192.168.1.10"}, {DeviceIP: "192.168.1.10"}}}},
		{name: "weekday inválido", rule: Rule{Name: "X", Schedules: []RuleSchedule{{Weekday: 7, StartMinute: 10, EndMinute: 20}}}},
		{name: "horario invertido", rule: Rule{Name: "X", Schedules: []RuleSchedule{{Weekday: time.Monday, StartMinute: 100, EndMinute: 100}}}},
		{name: "horario duplicado", rule: Rule{Name: "X", Schedules: []RuleSchedule{{Weekday: time.Monday, StartMinute: 10, EndMinute: 20}, {Weekday: time.Monday, StartMinute: 10, EndMinute: 20}}}},
	}
	for _, tc := range invalidRules {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.CreateRule(ctx, tc.rule); !errors.Is(err, ErrInvalidInput) {
				t.Errorf("CreateRule(%s) = %v, esperaba ErrInvalidInput", tc.name, err)
			}
		})
	}

	if err := s.SetRuleStatus(ctx, r1.ID, RuleStatus("bogus")); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("SetRuleStatus inválido = %v, esperaba ErrInvalidInput", err)
	}

	// Casos ErrInvalidInput en consumo, ajustes y cursor.
	if _, err := s.AddDailyUsage(ctx, r1.ID, "24-12-2026", SharedDeviceIP, 5); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("fecha inválida = %v, esperaba ErrInvalidInput", err)
	}
	if _, err := s.AddDailyUsage(ctx, r1.ID, "2026-12-24", SharedDeviceIP, -1); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("delta negativo = %v, esperaba ErrInvalidInput", err)
	}
	if _, err := s.AddDailyUsage(ctx, r1.ID, "2026-12-24", "192.168.1.50", 5); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("IP no vacía en regla shared = %v, esperaba ErrInvalidInput", err)
	}
	if _, err := s.AddDailyExtraMinutes(ctx, r1.ID, "2026-12-24", SharedDeviceIP, 0); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("extraMinutes 0 = %v, esperaba ErrInvalidInput", err)
	}

	perDev, err := s.CreateRule(ctx, Rule{Name: "TV", Status: RuleStatusActive, CountMode: CountModePerDevice, MinQueriesPerMin: 2})
	if err != nil {
		t.Fatalf("CreateRule(TV) falló: %v", err)
	}
	if _, err := s.AddDailyUsage(ctx, perDev.ID, "2026-12-24", SharedDeviceIP, 5); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("IP vacía en regla per_device = %v, esperaba ErrInvalidInput", err)
	}
	if err := s.SaveQuerylogCursor(ctx, QuerylogCursor{LastEntryKey: "solo-key"}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("cursor sin timestamp = %v, esperaba ErrInvalidInput", err)
	}

	// Casos ErrNotFound sobre regla inexistente.
	const missingID int64 = 99999
	if _, err := s.GetRule(ctx, missingID); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetRule inexistente = %v, esperaba ErrNotFound", err)
	}
	if _, err := s.GetRuleByName(ctx, "NoExiste"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetRuleByName inexistente = %v, esperaba ErrNotFound", err)
	}
	if _, err := s.UpdateRule(ctx, Rule{ID: missingID, Name: "X", Status: RuleStatusDraft, CountMode: CountModeShared, MinQueriesPerMin: 2}); !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateRule inexistente = %v, esperaba ErrNotFound", err)
	}
	if err := s.SetRuleStatus(ctx, missingID, RuleStatusActive); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetRuleStatus inexistente = %v, esperaba ErrNotFound", err)
	}
	if err := s.DeleteRule(ctx, missingID); !errors.Is(err, ErrNotFound) {
		t.Errorf("DeleteRule inexistente = %v, esperaba ErrNotFound", err)
	}
	if err := s.ReplaceRuleServices(ctx, missingID, []string{"youtube"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("ReplaceRuleServices inexistente = %v, esperaba ErrNotFound", err)
	}
	if err := s.ReplaceRuleDevices(ctx, missingID, []RuleDevice{{DeviceIP: "192.168.1.10"}}); !errors.Is(err, ErrNotFound) {
		t.Errorf("ReplaceRuleDevices inexistente = %v, esperaba ErrNotFound", err)
	}
	if err := s.ReplaceRuleSchedules(ctx, missingID, []RuleSchedule{{Weekday: time.Monday, StartMinute: 10, EndMinute: 20}}); !errors.Is(err, ErrNotFound) {
		t.Errorf("ReplaceRuleSchedules inexistente = %v, esperaba ErrNotFound", err)
	}
	if _, err := s.AddDailyUsage(ctx, missingID, "2026-12-24", SharedDeviceIP, 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("AddDailyUsage inexistente = %v, esperaba ErrNotFound", err)
	}
	if _, err := s.GetDailyUsage(ctx, missingID, "2026-12-24", SharedDeviceIP); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetDailyUsage inexistente = %v, esperaba ErrNotFound", err)
	}
	if _, err := s.BlockDailyNow(ctx, missingID, "2026-12-24", SharedDeviceIP); !errors.Is(err, ErrNotFound) {
		t.Errorf("BlockDailyNow inexistente = %v, esperaba ErrNotFound", err)
	}
	if err := s.ClearDailyAdjustment(ctx, missingID, "2026-12-24", SharedDeviceIP); !errors.Is(err, ErrNotFound) {
		t.Errorf("ClearDailyAdjustment inexistente = %v, esperaba ErrNotFound", err)
	}
}

func TestOpenRelativePath(t *testing.T) {
	t.Chdir(t.TempDir())
	s, err := Open("relativa.db")
	if err != nil {
		t.Fatalf("Open() con ruta relativa falló: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestApplyUsage(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	rule, err := s.CreateRule(ctx, NewRule("Saul"))
	if err != nil {
		t.Fatal(err)
	}
	cursorAt := time.Date(2026, 3, 10, 10, 0, 0, 0, time.UTC)

	if err := s.ApplyUsage(ctx, []UsageDelta{
		{RuleID: rule.ID, Date: "2026-03-10", Minutes: 2},
		{RuleID: rule.ID, Date: "2026-03-10", Minutes: 3},
	}, QuerylogCursor{LastTimestamp: cursorAt}); err != nil {
		t.Fatalf("ApplyUsage falló: %v", err)
	}
	if u, _ := s.GetDailyUsage(ctx, rule.ID, "2026-03-10", ""); u.UsedMinutes != 5 {
		t.Errorf("consumo = %d, se esperaba 5", u.UsedMinutes)
	}
	if c, _ := s.GetQuerylogCursor(ctx); !c.LastTimestamp.Equal(cursorAt) {
		t.Errorf("cursor = %v, se esperaba %v", c.LastTimestamp, cursorAt)
	}

	// Un delta inválido revierte todo, incluido el cursor.
	err = s.ApplyUsage(ctx, []UsageDelta{
		{RuleID: rule.ID, Date: "2026-03-10", Minutes: 10},
		{RuleID: rule.ID, Date: "2026-03-10", DeviceIP: "10.0.0.1", Minutes: 1}, // regla compartida: IP no permitida
	}, QuerylogCursor{LastTimestamp: cursorAt.Add(time.Hour)})
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("error = %v, se esperaba ErrInvalidInput", err)
	}
	if u, _ := s.GetDailyUsage(ctx, rule.ID, "2026-03-10", ""); u.UsedMinutes != 5 {
		t.Errorf("tras rollback consumo = %d, se esperaba 5", u.UsedMinutes)
	}
	if c, _ := s.GetQuerylogCursor(ctx); !c.LastTimestamp.Equal(cursorAt) {
		t.Errorf("tras rollback cursor = %v, se esperaba %v", c.LastTimestamp, cursorAt)
	}
}
