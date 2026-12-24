package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/zelti/parental-guard/internal/adguard"
	"github.com/zelti/parental-guard/internal/store"
)

type fakeCatalog struct{ err error }

func (f fakeCatalog) BlockedServicesAll(context.Context) ([]adguard.Service, error) {
	if f.err != nil {
		return nil, f.err
	}
	return []adguard.Service{{ID: "youtube", Name: "YouTube"}, {ID: "tiktok", Name: "TikTok"}}, nil
}

func wizardEnv(t *testing.T, cat ServiceCatalog) (http.Handler, *store.Store, *http.Cookie) {
	t.Helper()
	h, st, _ := newTestEnv(t, WithCatalog(cat))
	return h, st, login(t, h)
}

func TestWizardFullFlow(t *testing.T) {
	h, st, c := wizardEnv(t, fakeCatalog{})

	if b := body(t, get(h, c, "/reglas/nueva")); !strings.Contains(b, `name="nombre"`) {
		t.Fatal("el paso 1 debe pedir el nombre")
	}
	resp := postForm(h, c, "/reglas/nueva", url.Values{"nombre": {"  Saul "}})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/reglas/1/paso/2" {
		t.Fatalf("paso 1: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if b := body(t, get(h, c, "/reglas/1/paso/2")); !strings.Contains(b, "TikTok") || strings.Index(b, "TikTok") > strings.Index(b, "YouTube") {
		t.Fatal("el paso 2 debe listar el catálogo ordenado por nombre")
	}

	steps := []url.Values{
		{"servicio": {"youtube", "tiktok"}},
		{"equipos": {"192.168.1.20 Tablet\n\n192.168.1.21"}, "modo": {"per_device"}},
		{"limite": {"90"}, "consultas": {"2"}, "hueco": {"3"}, "dia1": {"15:00-18:00, 19:00-20:30"}},
	}
	for i, form := range steps {
		resp := postForm(h, c, "/reglas/1/paso/"+strconv.Itoa(i+2), form)
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("paso %d: %d %s", i+2, resp.StatusCode, body(t, resp))
		}
	}
	if loc := postForm(h, c, "/reglas/1/paso/4", steps[2]).Header.Get("Location"); loc != "/reglas/1" {
		t.Fatalf("el paso 4 debe volver a la regla, fue %q", loc)
	}

	rule, err := st.GetRule(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if rule.Name != "Saul" || rule.Status != store.RuleStatusDisabled || rule.CountMode != store.CountModePerDevice ||
		rule.DailyLimitMinutes != 90 || len(rule.Services) != 2 || len(rule.Devices) != 2 || len(rule.Schedules) != 2 {
		t.Fatalf("regla guardada inesperada: %+v", rule)
	}
	if b := body(t, get(h, c, "/reglas/1/paso/4")); !strings.Contains(b, "15:00-18:00, 19:00-20:30") {
		t.Fatal("al editar se deben mostrar las franjas guardadas")
	}
}

func TestWizardNameErrors(t *testing.T) {
	h, st, c := wizardEnv(t, fakeCatalog{})
	mustRule(t, st, store.NewRule("Saul"))

	for _, tc := range []struct {
		name string
		code int
	}{{"   ", 422}, {strings.Repeat("a", 61), 422}, {"saul", 409}} {
		resp := postForm(h, c, "/reglas/nueva", url.Values{"nombre": {tc.name}})
		if resp.StatusCode != tc.code {
			t.Errorf("nombre %q: código %d, quería %d", tc.name, resp.StatusCode, tc.code)
		}
	}
	// Editar una regla con el nombre de otra también es duplicado.
	other := mustRule(t, st, store.NewRule("Otra"))
	resp := postForm(h, c, "/reglas/"+strconv.FormatInt(other.ID, 10)+"/paso/1", url.Values{"nombre": {"Saul"}})
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("renombrar a un nombre existente: %d", resp.StatusCode)
	}
}

func TestWizardServicesErrors(t *testing.T) {
	h, st, c := wizardEnv(t, fakeCatalog{})
	mustRule(t, st, store.NewRule("R"))
	for name, form := range map[string]url.Values{"fuera del catálogo": {"servicio": {"nope"}}, "ninguno": {}} {
		if resp := postForm(h, c, "/reglas/1/paso/2", form); resp.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", name, resp.StatusCode)
		}
	}

	h2, st2, c2 := wizardEnv(t, fakeCatalog{err: errors.New("caído")})
	mustRule(t, st2, store.NewRule("R"))
	if resp := get(h2, c2, "/reglas/1/paso/2"); resp.StatusCode != http.StatusBadGateway {
		t.Errorf("AdGuard caído: %d", resp.StatusCode)
	}

	h3, st3, _ := newTestEnv(t) // sin catálogo
	mustRule(t, st3, store.NewRule("R"))
	if resp := get(h3, login(t, h3), "/reglas/1/paso/2"); resp.StatusCode != http.StatusBadGateway {
		t.Errorf("sin catálogo: %d", resp.StatusCode)
	}
}

func TestWizardDevicesErrors(t *testing.T) {
	h, st, c := wizardEnv(t, fakeCatalog{})
	mustRule(t, st, store.NewRule("R"))
	for name, eq := range map[string]string{"vacío": " \n", "IP inválida": "no-es-ip", "repetida": "10.0.0.1\n10.0.0.1 otra"} {
		resp := postForm(h, c, "/reglas/1/paso/3", url.Values{"equipos": {eq}})
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", name, resp.StatusCode)
		}
	}
}

func TestWizardLimitsErrors(t *testing.T) {
	h, st, c := wizardEnv(t, fakeCatalog{})
	mustRule(t, st, store.NewRule("R"))
	ok := func() url.Values { return url.Values{"limite": {"60"}, "consultas": {"2"}, "hueco": {"3"}} }
	cases := map[string]func(url.Values){
		"límite 0":         func(f url.Values) { f.Set("limite", "0") },
		"consultas 0":      func(f url.Values) { f.Set("consultas", "0") },
		"hueco negativo":   func(f url.Values) { f.Set("hueco", "-1") },
		"franja invertida": func(f url.Values) { f.Set("dia1", "18:00-15:00") },
		"franja solapada":  func(f url.Values) { f.Set("dia2", "10:00-12:00, 11:00-13:00") },
		"formato":          func(f url.Values) { f.Set("dia3", "mañana") },
		"hora 25":          func(f url.Values) { f.Set("dia3", "10:00-25:00") },
	}
	for name, mod := range cases {
		f := ok()
		mod(f)
		resp := postForm(h, c, "/reglas/1/paso/4", f)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", name, resp.StatusCode)
		}
	}
	if resp := postForm(h, c, "/reglas/1/paso/4", ok()); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("valores válidos: %d", resp.StatusCode)
	}
}

func TestWizardIncompleteDraftRedirects(t *testing.T) {
	h, st, c := wizardEnv(t, fakeCatalog{})
	mustRule(t, st, store.NewRule("R"))
	form := url.Values{"limite": {"60"}, "consultas": {"2"}, "hueco": {"3"}}
	if loc := postForm(h, c, "/reglas/1/paso/4", form).Header.Get("Location"); loc != "/reglas/1/paso/2" {
		t.Fatalf("sin servicios debe volver al paso 2, fue %q", loc)
	}
	if r, _ := st.GetRule(context.Background(), 1); r.Status != store.RuleStatusDraft {
		t.Fatal("la regla debe seguir en borrador")
	}
}

func TestWizardEditKeepsActive(t *testing.T) {
	h, st, c := wizardEnv(t, fakeCatalog{})
	mustRule(t, st, perDeviceRule("Activa"))
	form := url.Values{"limite": {"30"}, "consultas": {"2"}, "hueco": {"3"}}
	if resp := postForm(h, c, "/reglas/1/paso/4", form); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("editar: %d", resp.StatusCode)
	}
	r, _ := st.GetRule(context.Background(), 1)
	if r.Status != store.RuleStatusActive || r.DailyLimitMinutes != 30 {
		t.Fatalf("regla: %+v", r)
	}
}

func TestWizardNotFoundAndAuth(t *testing.T) {
	h, _, c := wizardEnv(t, fakeCatalog{})
	for _, path := range []string{"/reglas/99/paso/1", "/reglas/abc/paso/1"} {
		if resp := get(h, c, path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d", path, resp.StatusCode)
		}
	}
}
func TestWizardRequiresLogin(t *testing.T) {
	h, st, _ := wizardEnv(t, fakeCatalog{})
	mustRule(t, st, store.NewRule("R"))
	for _, path := range []string{"/reglas/nueva", "/reglas/1/paso/1"} {
		resp := get(h, &http.Cookie{Name: sessionCookie, Value: "x"}, path)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
			t.Errorf("%s sin sesión: %d %s", path, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	if resp := postForm(h, nil, "/reglas/nueva", url.Values{"nombre": {"x"}}); resp.Header.Get("Location") != "/login" {
		t.Error("POST sin sesión debe ir a /login")
	}
}
