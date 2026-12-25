package tracker

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/zelti/parental-guard/internal/adguard"
	"github.com/zelti/parental-guard/internal/store"
)

type fakeAdGuardServer struct {
	mu          sync.Mutex
	userRules   []string
	services    []adguard.Service
	catalogErr  bool
	setCalls    int
	catalogHits int
	srv         *httptest.Server
}

func newFakeAdGuardServer(t *testing.T) (*fakeAdGuardServer, *adguard.Client) {
	t.Helper()
	f := &fakeAdGuardServer{
		userRules: []string{"! regla del usuario", "||ads.example^"},
		services: []adguard.Service{
			{ID: "youtube", Name: "YouTube", Rules: []string{"||youtube.com^", "||googlevideo.com^", "@@||ok.youtube.com^", "! comentario"}},
			{ID: "tiktok", Name: "TikTok", Rules: []string{"||tiktok.com^"}},
		},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/control/blocked_services/all":
			f.catalogHits++
			if f.catalogErr {
				http.Error(w, "catalog down", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"blocked_services": f.services})
		case r.Method == http.MethodGet && r.URL.Path == "/control/filtering/status":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(adguard.FilteringStatus{Enabled: true, UserRules: slices.Clone(f.userRules)})
		case r.Method == http.MethodPost && r.URL.Path == "/control/filtering/set_rules":
			f.setCalls++
			var body struct {
				Rules []string `json:"rules"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			f.userRules = body.Rules
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)

	client, err := adguard.New(f.srv.URL, "", "")
	if err != nil {
		t.Fatalf("adguard.New: %v", err)
	}
	return f, client
}

func (f *fakeAdGuardServer) snapshot() (rules []string, setCalls int, catalogHits int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.userRules), f.setCalls, f.catalogHits
}

func (f *fakeAdGuardServer) setCatalogErr(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.catalogErr = v
}

func newTestEnforcer(t *testing.T) (*Enforcer, *store.Store, *fakeAdGuardServer) {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	fg, client := newFakeAdGuardServer(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return NewEnforcer(client, st, santiago, logger), st, fg
}

func withBlock(lines ...string) []string {
	out := []string{"! regla del usuario", "||ads.example^"}
	if len(lines) == 0 {
		return out
	}
	out = append(out, adguard.BlockBegin)
	out = append(out, lines...)
	out = append(out, adguard.BlockEnd)
	return out
}

func TestEnforcerSharedAndIdempotency(t *testing.T) {
	ctx := context.Background()
	e, st, fg := newTestEnforcer(t)
	now := at(10, 0) // 2026-03-10

	r := addRule(t, st, func(r *store.Rule) {
		r.Services = []string{"youtube", "tiktok"}
		r.DailyLimitMinutes = 30
		r.Devices = []store.RuleDevice{
			{DeviceIP: "192.168.1.20", Label: "PC"},
			{DeviceIP: "192.168.1.10", Label: "Tablet"},
		}
	})

	// Bajo el límite no bloquea.
	if _, err := st.SetDailyUsage(ctx, r.ID, "2026-03-10", "", 29); err != nil {
		t.Fatal(err)
	}
	if err := e.Sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	if rules, calls, _ := fg.snapshot(); !slices.Equal(rules, withBlock()) || calls != 0 {
		t.Fatalf("bajo el límite: rules=%v calls=%d", rules, calls)
	}

	// Al alcanzar el límite bloquea todos los servicios y todos los equipos ordenados.
	if _, err := st.SetDailyUsage(ctx, r.ID, "2026-03-10", "", 30); err != nil {
		t.Fatal(err)
	}
	if err := e.Sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	want := withBlock(
		"||googlevideo.com^$client=192.168.1.10|192.168.1.20",
		"||tiktok.com^$client=192.168.1.10|192.168.1.20",
		"||youtube.com^$client=192.168.1.10|192.168.1.20",
	)
	if rules, calls, _ := fg.snapshot(); !slices.Equal(rules, want) || calls != 1 {
		t.Fatalf("al agotar: rules=%v calls=%d, se esperaba %v y 1", rules, calls, want)
	}

	// Segunda sincronización idéntica: no vuelve a llamar set_rules.
	if err := e.Sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	if _, calls, _ := fg.snapshot(); calls != 1 {
		t.Fatalf("segunda Sync llamó a set_rules: calls=%d", calls)
	}
}

func TestEnforcerSharedWithoutDevicesBlocksAll(t *testing.T) {
	ctx := context.Background()
	e, st, fg := newTestEnforcer(t)
	now := at(10, 0)

	r := addRule(t, st, func(r *store.Rule) {
		r.Services = []string{"tiktok"}
		r.DailyLimitMinutes = 15
	})
	if _, err := st.SetDailyUsage(ctx, r.ID, "2026-03-10", "", 15); err != nil {
		t.Fatal(err)
	}
	if err := e.Sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	want := withBlock("||tiktok.com^")
	if rules, _, _ := fg.snapshot(); !slices.Equal(rules, want) {
		t.Fatalf("rules=%v, se esperaba %v", rules, want)
	}
}

func TestEnforcerPerDevice(t *testing.T) {
	ctx := context.Background()
	e, st, fg := newTestEnforcer(t)
	now := at(10, 0)

	r := addRule(t, st, func(r *store.Rule) {
		r.CountMode = store.CountModePerDevice
		r.Services = []string{"tiktok"}
		r.DailyLimitMinutes = 20
		r.Devices = []store.RuleDevice{
			{DeviceIP: "192.168.1.10"},
			{DeviceIP: "192.168.1.11"},
		}
	})

	// Solo se agota .10: .11 sigue libre.
	if _, err := st.SetDailyUsage(ctx, r.ID, "2026-03-10", "192.168.1.10", 20); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetDailyUsage(ctx, r.ID, "2026-03-10", "192.168.1.11", 5); err != nil {
		t.Fatal(err)
	}
	if err := e.Sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	want := withBlock("||tiktok.com^$client=192.168.1.10")
	if rules, _, _ := fg.snapshot(); !slices.Equal(rules, want) {
		t.Fatalf("solo .10 agotada: rules=%v, se esperaba %v", rules, want)
	}

	// Si .11 también se agota, se combinan ordenadas.
	if _, err := st.SetDailyUsage(ctx, r.ID, "2026-03-10", "192.168.1.11", 25); err != nil {
		t.Fatal(err)
	}
	if err := e.Sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	wantBoth := withBlock("||tiktok.com^$client=192.168.1.10|192.168.1.11")
	if rules, _, _ := fg.snapshot(); !slices.Equal(rules, wantBoth) {
		t.Fatalf("ambas agotadas: rules=%v, se esperaba %v", rules, wantBoth)
	}
}

func TestEnforcerBlockedNowAndAdjustments(t *testing.T) {
	ctx := context.Background()
	e, st, fg := newTestEnforcer(t)
	now := at(10, 0)

	r := addRule(t, st, func(r *store.Rule) {
		r.Services = []string{"tiktok"}
		r.DailyLimitMinutes = 30
		r.Devices = []store.RuleDevice{{DeviceIP: "192.168.1.10"}}
	})

	// BlockedNow con consumo 0 bloquea inmediatamente.
	if _, err := st.BlockDailyNow(ctx, r.ID, "2026-03-10", ""); err != nil {
		t.Fatal(err)
	}
	if err := e.Sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	if rules, _, _ := fg.snapshot(); !slices.Equal(rules, withBlock("||tiktok.com^$client=192.168.1.10")) {
		t.Fatalf("BlockedNow: rules=%v", rules)
	}

	// Quitar ajustes con consumo bajo el límite desbloquea.
	if err := st.ClearDailyAdjustment(ctx, r.ID, "2026-03-10", ""); err != nil {
		t.Fatal(err)
	}
	if err := e.Sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	if rules, _, _ := fg.snapshot(); !slices.Equal(rules, withBlock()) {
		t.Fatalf("tras quitar ajustes (bajo límite): rules=%v", rules)
	}

	// Consumo agotado + BlockedNow; +15 levanta BlockedNow y da 45 min (> 30), así que desbloquea.
	if _, err := st.SetDailyUsage(ctx, r.ID, "2026-03-10", "", 30); err != nil {
		t.Fatal(err)
	}
	if _, err := st.BlockDailyNow(ctx, r.ID, "2026-03-10", ""); err != nil {
		t.Fatal(err)
	}
	if err := e.Sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddDailyExtraMinutes(ctx, r.ID, "2026-03-10", "", 15); err != nil {
		t.Fatal(err)
	}
	if err := e.Sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	if rules, _, _ := fg.snapshot(); !slices.Equal(rules, withBlock()) {
		t.Fatalf("tras +15: rules=%v", rules)
	}

	// Quitar ajustes con consumo ya agotado vuelve a bloquear.
	if err := st.ClearDailyAdjustment(ctx, r.ID, "2026-03-10", ""); err != nil {
		t.Fatal(err)
	}
	if err := e.Sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	if rules, _, _ := fg.snapshot(); !slices.Equal(rules, withBlock("||tiktok.com^$client=192.168.1.10")) {
		t.Fatalf("tras quitar ajustes (agotado): rules=%v", rules)
	}
}

func TestEnforcerSchedules(t *testing.T) {
	ctx := context.Background()
	e, st, fg := newTestEnforcer(t)

	// 2026-03-10 es martes (time.Tuesday).
	addRule(t, st, func(r *store.Rule) {
		r.Services = []string{"tiktok"}
		r.DailyLimitMinutes = 60
		r.Devices = []store.RuleDevice{{DeviceIP: "192.168.1.10"}}
		r.Schedules = []store.RuleSchedule{
			{Weekday: time.Tuesday, StartMinute: 15 * 60, EndMinute: 18 * 60},
			{Weekday: time.Tuesday, StartMinute: 19 * 60, EndMinute: 20*60 + 30},
		}
	})

	cases := []struct {
		name    string
		when    time.Time
		blocked bool
	}{
		{"antes de la franja (14:59)", time.Date(2026, 3, 10, 14, 59, 0, 0, santiago), true},
		{"inicio inclusivo (15:00)", time.Date(2026, 3, 10, 15, 0, 0, 0, santiago), false},
		{"fin exclusivo (18:00)", time.Date(2026, 3, 10, 18, 0, 0, 0, santiago), true},
		{"segunda franja (19:30)", time.Date(2026, 3, 10, 19, 30, 0, 0, santiago), false},
		{"día sin franjas (miércoles)", time.Date(2026, 3, 11, 8, 0, 0, 0, santiago), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := e.Sync(ctx, tc.when); err != nil {
				t.Fatal(err)
			}
			want := withBlock()
			if tc.blocked {
				want = withBlock("||tiktok.com^$client=192.168.1.10")
			}
			if rules, _, _ := fg.snapshot(); !slices.Equal(rules, want) {
				t.Errorf("rules=%v, se esperaba %v", rules, want)
			}
		})
	}
}

func TestEnforcerDisableDeleteDraftAndNewDay(t *testing.T) {
	ctx := context.Background()
	e, st, fg := newTestEnforcer(t)
	now := at(10, 0)

	// Un borrador nunca bloquea aunque esté "agotado".
	addRule(t, st, func(r *store.Rule) {
		r.Name = "borrador"
		r.Status = store.RuleStatusDraft
		r.Services = []string{"tiktok"}
		r.DailyLimitMinutes = 0
	})

	r := addRule(t, st, func(r *store.Rule) {
		r.Name = "activa"
		r.Services = []string{"tiktok"}
		r.DailyLimitMinutes = 10
		r.Devices = []store.RuleDevice{{DeviceIP: "192.168.1.10"}}
	})
	if _, err := st.SetDailyUsage(ctx, r.ID, "2026-03-10", "", 10); err != nil {
		t.Fatal(err)
	}
	if err := e.Sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	if rules, _, _ := fg.snapshot(); !slices.Equal(rules, withBlock("||tiktok.com^$client=192.168.1.10")) {
		t.Fatalf("activa agotada: rules=%v", rules)
	}

	// Cambio de día: el consumo de ayer deja de bloquear.
	tomorrow := time.Date(2026, 3, 11, 0, 1, 0, 0, santiago)
	if err := e.Sync(ctx, tomorrow); err != nil {
		t.Fatal(err)
	}
	if rules, _, _ := fg.snapshot(); !slices.Equal(rules, withBlock()) {
		t.Fatalf("cambio de día: rules=%v", rules)
	}

	// Volver al día con consumo y desactivar la regla limpia el bloque.
	if err := e.Sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRuleStatus(ctx, r.ID, store.RuleStatusDisabled); err != nil {
		t.Fatal(err)
	}
	if err := e.Sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	if rules, _, _ := fg.snapshot(); !slices.Equal(rules, withBlock()) {
		t.Fatalf("desactivada: rules=%v", rules)
	}

	// Reactivar y luego borrar la regla también limpia el bloque.
	if err := st.SetRuleStatus(ctx, r.ID, store.RuleStatusActive); err != nil {
		t.Fatal(err)
	}
	if err := e.Sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteRule(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.Sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	if rules, _, _ := fg.snapshot(); !slices.Equal(rules, withBlock()) {
		t.Fatalf("borrada: rules=%v", rules)
	}
}

func TestEnforcerDeduplicatesAcrossRules(t *testing.T) {
	ctx := context.Background()
	e, st, fg := newTestEnforcer(t)
	now := at(10, 0)

	r1 := addRule(t, st, func(r *store.Rule) {
		r.Name = "r1"
		r.Services = []string{"tiktok"}
		r.DailyLimitMinutes = 5
		r.Devices = []store.RuleDevice{{DeviceIP: "192.168.1.20"}, {DeviceIP: "192.168.1.10"}}
	})
	r2 := addRule(t, st, func(r *store.Rule) {
		r.Name = "r2"
		r.Services = []string{"tiktok"}
		r.DailyLimitMinutes = 5
		r.Devices = []store.RuleDevice{{DeviceIP: "192.168.1.10"}, {DeviceIP: "192.168.1.30"}}
	})
	if _, err := st.BlockDailyNow(ctx, r1.ID, "2026-03-10", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.BlockDailyNow(ctx, r2.ID, "2026-03-10", ""); err != nil {
		t.Fatal(err)
	}
	if err := e.Sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	want := withBlock("||tiktok.com^$client=192.168.1.10|192.168.1.20|192.168.1.30")
	if rules, _, _ := fg.snapshot(); !slices.Equal(rules, want) {
		t.Fatalf("deduplicación por IP: rules=%v, se esperaba %v", rules, want)
	}

	// Si una regla global (sin equipos) bloquea el mismo servicio, absorbe las IPs específicas.
	r3 := addRule(t, st, func(r *store.Rule) {
		r.Name = "global"
		r.Services = []string{"tiktok"}
		r.DailyLimitMinutes = 5
	})
	if _, err := st.BlockDailyNow(ctx, r3.ID, "2026-03-10", ""); err != nil {
		t.Fatal(err)
	}
	if err := e.Sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	if rules, _, _ := fg.snapshot(); !slices.Equal(rules, withBlock("||tiktok.com^")) {
		t.Fatalf("regla global debe absorber IPs: rules=%v", rules)
	}
}

func TestEnforcerCatalogFailure(t *testing.T) {
	ctx := context.Background()
	e, st, fg := newTestEnforcer(t)
	now := at(10, 0)

	r := addRule(t, st, func(r *store.Rule) {
		r.Services = []string{"tiktok"}
		r.DailyLimitMinutes = 5
		r.Devices = []store.RuleDevice{{DeviceIP: "192.168.1.10"}}
	})
	if _, err := st.BlockDailyNow(ctx, r.ID, "2026-03-10", ""); err != nil {
		t.Fatal(err)
	}

	// Primer arranque con catálogo caído: devuelve error y no llama a set_rules.
	fg.setCatalogErr(true)
	if err := e.Sync(ctx, now); err == nil {
		t.Fatal("se esperaba error sin catálogo inicial")
	}
	if _, calls, _ := fg.snapshot(); calls != 0 {
		t.Fatalf("no debe llamar a set_rules sin catálogo: calls=%d", calls)
	}

	// Carga correcta del catálogo.
	fg.setCatalogErr(false)
	if err := e.Sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	if rules, calls, _ := fg.snapshot(); !slices.Equal(rules, withBlock("||tiktok.com^$client=192.168.1.10")) || calls != 1 {
		t.Fatalf("tras recuperar catálogo: rules=%v calls=%d", rules, calls)
	}

	// Pasadas 6 h con catálogo caído: usa el catálogo en caché y sigue bloqueando.
	fg.setCatalogErr(true)
	later := now.Add(catalogInterval + time.Minute)
	if err := e.Sync(ctx, later); err != nil {
		t.Fatalf("con caché previo no debe fallar: %v", err)
	}
	if rules, _, hits := fg.snapshot(); !slices.Equal(rules, withBlock("||tiktok.com^$client=192.168.1.10")) || hits < 3 {
		t.Fatalf("con caché previo: rules=%v catalogHits=%d", rules, hits)
	}
}
