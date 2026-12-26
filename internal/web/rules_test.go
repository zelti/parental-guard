package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zelti/parental-guard/internal/store"
)

const testDate = "2026-01-01" // fecha del reloj de prueba

func mustRule(t *testing.T, st *store.Store, rule store.Rule) store.Rule {
	t.Helper()
	got, err := st.CreateRule(context.Background(), rule)
	if err != nil {
		t.Fatalf("CreateRule() devolvió error: %v", err)
	}
	return got
}

func sharedRule(name string, status store.RuleStatus) store.Rule {
	r := store.NewRule(name)
	r.Status = status
	r.DailyLimitMinutes = 60
	r.Services = []string{"youtube"}
	return r
}

func perDeviceRule(name string) store.Rule {
	r := sharedRule(name, store.RuleStatusActive)
	r.CountMode = store.CountModePerDevice
	r.Devices = []store.RuleDevice{
		{DeviceIP: "192.168.1.10", Label: "Tablet"},
		{DeviceIP: "192.168.1.11", Label: "Móvil"},
	}
	return r
}

func postForm(h http.Handler, c *http.Cookie, path string, form url.Values) *http.Response {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if c != nil {
		req.AddCookie(c)
	}
	return do(h, req)
}

func get(h http.Handler, c *http.Cookie, path string) *http.Response {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.AddCookie(c)
	return do(h, req)
}

func TestRulesTable(t *testing.T) {
	h, st, _ := newTestEnv(t)
	c := login(t, h)

	if b := body(t, get(h, c, "/")); !strings.Contains(b, "Aún no hay reglas") {
		t.Fatal("sin reglas debe mostrar el mensaje vacío")
	}

	shared := mustRule(t, st, sharedRule("YouTube niños", store.RuleStatusActive))
	mustRule(t, st, perDeviceRule("TikTok"))
	mustRule(t, st, store.NewRule("Borrador"))
	if _, err := st.SetDailyUsage(context.Background(), shared.ID, testDate, "", 25); err != nil {
		t.Fatal(err)
	}

	b := body(t, get(h, c, "/"))
	for _, want := range []string{"YouTube niños", "Activa", "Compartido", "25 / 60 min", "TikTok", "Por equipo", "0 / 60 min (mayor consumo)", "Borrador", "Desactivada"} {
		if want == "Desactivada" {
			if strings.Contains(b, want) {
				t.Errorf("la tabla no debería mostrar %q", want)
			}
			continue
		}
		if !strings.Contains(b, want) {
			t.Errorf("la tabla no contiene %q", want)
		}
	}
	if !strings.Contains(b, "—") {
		t.Error("el borrador sin límite debe mostrar —")
	}
	if !strings.Contains(b, `aria-checked="true"`) || !strings.Contains(b, " disabled") {
		t.Error("falta el interruptor activo o el deshabilitado del borrador")
	}
}

func TestRuleStatusToggle(t *testing.T) {
	h, st, _ := newTestEnv(t)
	c := login(t, h)
	rule := mustRule(t, st, sharedRule("YouTube", store.RuleStatusActive))
	path := "/reglas/" + itoa(rule.ID) + "/estado"

	for _, want := range []store.RuleStatus{store.RuleStatusDisabled, store.RuleStatusActive} {
		assertRedirect(t, postForm(h, c, path, url.Values{"estado": {string(want)}}), "/")
		got, _ := st.GetRule(context.Background(), rule.ID)
		if got.Status != want {
			t.Fatalf("estado = %q, esperaba %q", got.Status, want)
		}
	}

	if res := postForm(h, c, path, url.Values{"estado": {"draft"}}); res.StatusCode != http.StatusBadRequest {
		t.Errorf("estado inválido: código = %d, esperaba 400", res.StatusCode)
	}

	draft := mustRule(t, st, store.NewRule("Borrador"))
	res := postForm(h, c, "/reglas/"+itoa(draft.ID)+"/estado", url.Values{"estado": {"active"}})
	if res.StatusCode != http.StatusConflict {
		t.Errorf("borrador: código = %d, esperaba 409", res.StatusCode)
	}
	if got, _ := st.GetRule(context.Background(), draft.ID); got.Status != store.RuleStatusDraft {
		t.Error("el borrador no debe cambiar de estado")
	}
}

func TestRulePostsNeedSessionAndSameOrigin(t *testing.T) {
	h, st, _ := newTestEnv(t)
	c := login(t, h)
	rule := mustRule(t, st, sharedRule("YouTube", store.RuleStatusActive))

	for _, path := range []string{"/reglas/" + itoa(rule.ID) + "/estado", "/reglas/" + itoa(rule.ID) + "/ajustes"} {
		assertRedirect(t, postForm(h, nil, path, url.Values{"estado": {"disabled"}, "accion": {"mas15"}}), "/login")

		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("estado=disabled&accion=mas15"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://otro.example")
		req.AddCookie(c)
		if res := do(h, req); res.StatusCode != http.StatusForbidden {
			t.Errorf("%s desde otro origen: código = %d, esperaba 403", path, res.StatusCode)
		}
	}
	if got, _ := st.GetRule(context.Background(), rule.ID); got.Status != store.RuleStatusActive {
		t.Error("ninguna petición rechazada debe cambiar el estado")
	}
}

func TestAdjustmentsShared(t *testing.T) {
	h, st, _ := newTestEnv(t)
	c := login(t, h)
	rule := mustRule(t, st, sharedRule("YouTube", store.RuleStatusActive))
	path := "/reglas/" + itoa(rule.ID) + "/ajustes"
	detail := "/reglas/" + itoa(rule.ID)

	allowed := func() int {
		a, err := st.GetDailyAdjustment(context.Background(), rule.ID, testDate, "")
		if err != nil {
			t.Fatal(err)
		}
		return a.EffectiveLimit(rule.DailyLimitMinutes)
	}

	steps := []struct {
		accion string
		want   int
	}{{"mas15", 75}, {"mas30", 105}, {"mas60", 165}, {"bloquear", 0}, {"mas15", 75}, {"quitar", 60}}
	for _, s := range steps {
		assertRedirect(t, postForm(h, c, path, url.Values{"accion": {s.accion}}), detail)
		if got := allowed(); got != s.want {
			t.Fatalf("tras %s: permitido = %d, esperaba %d", s.accion, got, s.want)
		}
	}

	postForm(h, c, path, url.Values{"accion": {"bloquear"}})
	if b := body(t, get(h, c, detail)); !strings.Contains(b, "Bloqueada hoy") {
		t.Error("el detalle debe indicar que la bolsa está bloqueada")
	}
}

func TestAdjustmentsPerDevice(t *testing.T) {
	h, st, _ := newTestEnv(t)
	c := login(t, h)
	rule := mustRule(t, st, perDeviceRule("TikTok"))
	path := "/reglas/" + itoa(rule.ID) + "/ajustes"

	assertRedirect(t, postForm(h, c, path, url.Values{"accion": {"mas30"}, "equipo": {"192.168.1.10"}}), "/reglas/"+itoa(rule.ID))
	a, _ := st.GetDailyAdjustment(context.Background(), rule.ID, testDate, "192.168.1.10")
	b, _ := st.GetDailyAdjustment(context.Background(), rule.ID, testDate, "192.168.1.11")
	if a.ExtraMinutes != 30 || b.ExtraMinutes != 0 {
		t.Fatalf("extra = %d/%d, esperaba 30/0", a.ExtraMinutes, b.ExtraMinutes)
	}

	for name, ip := range map[string]string{"ajena": "10.0.0.5", "vacía": "", "inválida": "x"} {
		if res := postForm(h, c, path, url.Values{"accion": {"mas15"}, "equipo": {ip}}); res.StatusCode != http.StatusBadRequest {
			t.Errorf("IP %s: código = %d, esperaba 400", name, res.StatusCode)
		}
	}

	page := body(t, get(h, c, "/reglas/"+itoa(rule.ID)))
	if n := strings.Count(page, "Bloquear ya"); n != 2 {
		t.Errorf("bolsas en el detalle = %d, esperaba 2", n)
	}
	for _, want := range []string{"Tablet (192.168.1.10)", "Móvil (192.168.1.11)", "90 min"} {
		if !strings.Contains(page, want) {
			t.Errorf("el detalle no contiene %q", want)
		}
	}
}

func TestSharedRuleRejectsDeviceIP(t *testing.T) {
	h, st, _ := newTestEnv(t)
	c := login(t, h)
	rule := mustRule(t, st, sharedRule("YouTube", store.RuleStatusActive))
	res := postForm(h, c, "/reglas/"+itoa(rule.ID)+"/ajustes", url.Values{"accion": {"mas15"}, "equipo": {"192.168.1.10"}})
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("código = %d, esperaba 400", res.StatusCode)
	}
	res = postForm(h, c, "/reglas/"+itoa(rule.ID)+"/ajustes", url.Values{"accion": {"saltar"}})
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("acción desconocida: código = %d, esperaba 400", res.StatusCode)
	}
}

func TestRuleNotFound(t *testing.T) {
	h, _, _ := newTestEnv(t)
	c := login(t, h)
	for _, id := range []string{"9999", "abc", "0", "-1"} {
		if res := get(h, c, "/reglas/"+id); res.StatusCode != http.StatusNotFound {
			t.Errorf("GET /reglas/%s: código = %d, esperaba 404", id, res.StatusCode)
		}
		for _, suffix := range []string{"/estado", "/ajustes"} {
			res := postForm(h, c, "/reglas/"+id+suffix, url.Values{"estado": {"active"}, "accion": {"mas15"}})
			if res.StatusCode != http.StatusNotFound {
				t.Errorf("POST /reglas/%s%s: código = %d, esperaba 404", id, suffix, res.StatusCode)
			}
		}
	}
	if b := body(t, get(h, c, "/reglas/9999")); !strings.Contains(b, "La regla no existe") {
		t.Error("la página 404 debe estar en español")
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

type fakeEnforcer struct {
	calls   int
	lastNow time.Time
	err     error
}

func (f *fakeEnforcer) Sync(_ context.Context, now time.Time) error {
	f.calls++
	f.lastNow = now
	return f.err
}

func TestRuleHandlersTriggerEnforcer(t *testing.T) {
	enf := &fakeEnforcer{}
	h, st, clock := newTestEnv(t, WithEnforcer(enf))
	c := login(t, h)
	rule := mustRule(t, st, sharedRule("YouTube", store.RuleStatusActive))
	statusPath := "/reglas/" + itoa(rule.ID) + "/estado"
	adjustPath := "/reglas/" + itoa(rule.ID) + "/ajustes"
	detailPath := "/reglas/" + itoa(rule.ID)

	// Cambio de estado válido llama una vez con el reloj del servidor.
	assertRedirect(t, postForm(h, c, statusPath, url.Values{"estado": {"disabled"}}), "/")
	if enf.calls != 1 || !enf.lastNow.Equal(clock.Now()) {
		t.Fatalf("tras cambiar estado: calls=%d lastNow=%v", enf.calls, enf.lastNow)
	}

	// Peticiones inválidas o sobre borrador no llaman al enforcer.
	if res := postForm(h, c, statusPath, url.Values{"estado": {"draft"}}); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("estado inválido: código = %d, esperaba 400", res.StatusCode)
	}
	draft := mustRule(t, st, store.NewRule("Borrador"))
	if res := postForm(h, c, "/reglas/"+itoa(draft.ID)+"/estado", url.Values{"estado": {"active"}}); res.StatusCode != http.StatusConflict {
		t.Fatalf("borrador: código = %d, esperaba 409", res.StatusCode)
	}
	if enf.calls != 1 {
		t.Fatalf("peticiones rechazadas no deben llamar al enforcer: calls=%d", enf.calls)
	}

	// Ajustes válidos llaman una vez cada uno.
	for i, accion := range []string{"bloquear", "mas15", "quitar"} {
		clock.Advance(time.Minute)
		assertRedirect(t, postForm(h, c, adjustPath, url.Values{"accion": {accion}}), detailPath)
		if want := 2 + i; enf.calls != want || !enf.lastNow.Equal(clock.Now()) {
			t.Fatalf("tras %s: calls=%d (esperaba %d) lastNow=%v", accion, enf.calls, want, enf.lastNow)
		}
	}

	// Un fallo del enforcer no rompe la respuesta ni revierte el cambio en SQLite.
	enf.err = errors.New("adguard caído")
	assertRedirect(t, postForm(h, c, adjustPath, url.Values{"accion": {"bloquear"}}), detailPath)
	adj, err := st.GetDailyAdjustment(context.Background(), rule.ID, testDate, "")
	if err != nil || !adj.BlockedNow {
		t.Fatalf("el ajuste debe quedar guardado aunque falle AdGuard: adj=%+v err=%v", adj, err)
	}
}

func TestBucketViewsRemaining(t *testing.T) {
	rule := sharedRule("YouTube", store.RuleStatusActive) // DailyLimitMinutes = 60

	cases := []struct {
		name string
		used int
		adj  store.DailyAdjustment
		want int
	}{
		{
			name: "permitido 90 y usado 60",
			used: 60,
			adj:  store.DailyAdjustment{ExtraMinutes: 30},
			want: 30,
		},
		{
			name: "usado igual a permitido",
			used: 60,
			want: 0,
		},
		{
			name: "usado mayor que permitido sin negativos",
			used: 75,
			want: 0,
		},
		{
			name: "bloqueo manual da 0",
			used: 10,
			adj:  store.DailyAdjustment{ExtraMinutes: 30, BlockedNow: true},
			want: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			usage := []store.DailyUsage{{DeviceIP: store.SharedDeviceIP, UsedMinutes: tc.used}}
			adjs := []store.DailyAdjustment{tc.adj}
			got := bucketViews(rule, usage, adjs)
			if len(got) != 1 {
				t.Fatalf("len(bucketViews) = %d, esperaba 1", len(got))
			}
			if got[0].Remaining != tc.want {
				t.Errorf("Remaining = %d, esperaba %d (Allowed=%d, Used=%d)", got[0].Remaining, tc.want, got[0].Allowed, got[0].Used)
			}
		})
	}
}

func TestRuleDetailShowsRemaining(t *testing.T) {
	h, st, _ := newTestEnv(t)
	c := login(t, h)
	ctx := context.Background()

	// Regla compartida: límite 60 + mas30 = 90 permitido, 60 usado -> 30 min restante.
	shared := mustRule(t, st, sharedRule("YouTube", store.RuleStatusActive))
	if _, err := st.SetDailyUsage(ctx, shared.ID, testDate, store.SharedDeviceIP, 60); err != nil {
		t.Fatal(err)
	}
	adjustPath := "/reglas/" + itoa(shared.ID) + "/ajustes"
	detailPath := "/reglas/" + itoa(shared.ID)
	assertRedirect(t, postForm(h, c, adjustPath, url.Values{"accion": {"mas30"}}), detailPath)

	page := body(t, get(h, c, detailPath))
	if !strings.Contains(page, "<dt>Restante</dt><dd>30 min</dd>") {
		t.Errorf("el detalle debe mostrar Restante 30 min; HTML:\n%s", page)
	}

	// Tras bloquear, Restante pasa a 0 min.
	assertRedirect(t, postForm(h, c, adjustPath, url.Values{"accion": {"bloquear"}}), detailPath)
	page = body(t, get(h, c, detailPath))
	if !strings.Contains(page, "<dt>Restante</dt><dd>0 min</dd>") {
		t.Errorf("tras bloquear debe mostrar Restante 0 min; HTML:\n%s", page)
	}

	// Regla por equipo con dos bolsas: debe mostrar "Restante" dos veces.
	perDev := mustRule(t, st, perDeviceRule("TikTok"))
	if _, err := st.SetDailyUsage(ctx, perDev.ID, testDate, "192.168.1.10", 20); err != nil {
		t.Fatal(err)
	}
	perDevPage := body(t, get(h, c, "/reglas/"+itoa(perDev.ID)))
	if n := strings.Count(perDevPage, "<dt>Restante</dt>"); n != 2 {
		t.Errorf("Restante en regla por equipo = %d, esperaba 2", n)
	}
	if !strings.Contains(perDevPage, "<dt>Restante</dt><dd>40 min</dd>") {
		t.Error("falta el restante de 40 min para el equipo con 20 min usados")
	}
}
