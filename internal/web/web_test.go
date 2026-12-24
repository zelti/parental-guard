package web

import (
	"crypto/tls"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/zelti/parental-guard/internal/config"
	"github.com/zelti/parental-guard/internal/store"
)

const (
	testUser     = "admin"
	testPassword = "clave-de-prueba"
)

// fakeClock es un reloj manual para probar caducidades.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newTestHandler(t *testing.T) (http.Handler, *fakeClock) {
	t.Helper()
	h, _, clock := newTestEnv(t)
	return h, clock
}

// newTestEnv crea el servidor con una base SQLite temporal y devuelve también el store.
func newTestEnv(t *testing.T, opts ...Option) (http.Handler, *store.Store, *fakeClock) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("store.Open() devolvió error: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	clock := &fakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	cfg := config.Config{AdminUser: testUser, AdminPassword: testPassword}
	srv, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), st,
		append([]Option{WithBcryptCost(bcrypt.MinCost), WithClock(clock.Now)}, opts...)...)
	if err != nil {
		t.Fatalf("New() devolvió error: %v", err)
	}
	return srv.Handler(), st, clock
}

func do(h http.Handler, req *http.Request) *http.Response {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Result()
}

func loginRequest(user, password string) *http.Request {
	form := url.Values{"usuario": {user}, "clave": {password}}
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req
}

func sessionCookieFrom(t *testing.T, res *http.Response) *http.Cookie {
	t.Helper()
	for _, c := range res.Cookies() {
		if c.Name == sessionCookie {
			return c
		}
	}
	t.Fatal("la respuesta no trae cookie de sesión")
	return nil
}

func login(t *testing.T, h http.Handler) *http.Cookie {
	t.Helper()
	res := do(h, loginRequest(testUser, testPassword))
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("login correcto: código = %d, esperaba 303", res.StatusCode)
	}
	return sessionCookieFrom(t, res)
}

func getHome(h http.Handler, c *http.Cookie) *http.Response {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if c != nil {
		req.AddCookie(c)
	}
	return do(h, req)
}

func assertRedirect(t *testing.T, res *http.Response, location string) {
	t.Helper()
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("código = %d, esperaba 303", res.StatusCode)
	}
	if got := res.Header.Get("Location"); got != location {
		t.Fatalf("Location = %q, esperaba %q", got, location)
	}
}

func body(t *testing.T, res *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("error leyendo cuerpo: %v", err)
	}
	return string(b)
}

func TestNoPasswordKeepsPanelClosed(t *testing.T) {
	srv, err := New(config.Config{AdminUser: testUser}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	if err != nil {
		t.Fatalf("New() sin clave no debe fallar: %v", err)
	}
	h := srv.Handler()

	// Ni con usuario y clave vacíos ni con cualquier otra clave se puede entrar.
	for _, password := range []string{"", "cualquiera"} {
		res := do(h, loginRequest(testUser, password))
		if res.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("login sin clave configurada: código = %d, esperaba 503", res.StatusCode)
		}
		if res.Header.Get("Set-Cookie") != "" {
			t.Fatal("sin clave configurada no se debe enviar cookie")
		}
		if !strings.Contains(body(t, res), "ADMIN_PASSWORD") {
			t.Fatal("falta el aviso de que el panel está cerrado")
		}
	}

	assertRedirect(t, getHome(h, nil), "/login")
	if res := do(h, httptest.NewRequest(http.MethodGet, "/healthz", nil)); res.StatusCode != http.StatusOK {
		t.Fatalf("/healthz sin clave: código = %d, esperaba 200", res.StatusCode)
	}
}

func TestHomeWithoutSessionRedirects(t *testing.T) {
	h, _ := newTestHandler(t)
	assertRedirect(t, getHome(h, nil), "/login")
}

func TestHomeWithForgedCookieRedirects(t *testing.T) {
	h, _ := newTestHandler(t)
	forged := &http.Cookie{Name: sessionCookie, Value: "token-inventado"}
	assertRedirect(t, getHome(h, forged), "/login")
}

func TestLoginInvalidCredentials(t *testing.T) {
	cases := []struct{ name, user, password string }{
		{"usuario incorrecto", "otro", testPassword},
		{"clave incorrecta", testUser, "mala"},
		{"campos vacíos", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newTestHandler(t)
			res := do(h, loginRequest(tc.user, tc.password))
			if res.StatusCode != http.StatusUnauthorized {
				t.Fatalf("código = %d, esperaba 401", res.StatusCode)
			}
			if res.Header.Get("Set-Cookie") != "" {
				t.Fatal("un login fallido no debe enviar cookie")
			}
			if !strings.Contains(body(t, res), loginErrorText) {
				t.Fatal("falta el mensaje de error genérico")
			}
		})
	}
}

func TestLoginSuccess(t *testing.T) {
	h, _ := newTestHandler(t)
	res := do(h, loginRequest(testUser, testPassword))
	assertRedirect(t, res, "/")

	c := sessionCookieFrom(t, res)
	if !c.HttpOnly {
		t.Error("la cookie debe ser HttpOnly")
	}
	if c.SameSite != http.SameSiteLaxMode {
		t.Errorf("SameSite = %v, esperaba Lax", c.SameSite)
	}
	if c.Path != "/" {
		t.Errorf("Path = %q, esperaba /", c.Path)
	}
	if c.Secure {
		t.Error("sin TLS la cookie no debe ser Secure")
	}

	home := getHome(h, c)
	if home.StatusCode != http.StatusOK {
		t.Fatalf("inicio con sesión: código = %d, esperaba 200", home.StatusCode)
	}
	if got := home.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, esperaba no-store", got)
	}
	if b := body(t, home); !strings.Contains(b, "Reglas") || !strings.Contains(b, "Salir") {
		t.Error("el inicio debe mostrar el panel y el botón Salir")
	}

	// Con sesión, /login lleva al inicio.
	req := httptest.NewRequest(http.MethodGet, "/login", nil)
	req.AddCookie(c)
	assertRedirect(t, do(h, req), "/")
}

func TestLoginCookieSecureWithTLS(t *testing.T) {
	h, _ := newTestHandler(t)
	req := loginRequest(testUser, testPassword)
	req.TLS = &tls.ConnectionState{}
	res := do(h, req)
	if !sessionCookieFrom(t, res).Secure {
		t.Error("con TLS la cookie debe ser Secure")
	}
}

func TestLogout(t *testing.T) {
	h, _ := newTestHandler(t)
	c := login(t, h)

	req := httptest.NewRequest(http.MethodPost, "/logout", nil)
	req.AddCookie(c)
	res := do(h, req)
	assertRedirect(t, res, "/login")
	if expired := sessionCookieFrom(t, res); expired.MaxAge >= 0 || expired.Value != "" {
		t.Errorf("la cookie debe expirar: MaxAge=%d Value=%q", expired.MaxAge, expired.Value)
	}

	// Reusar el token antiguo ya no sirve: la sesión murió en el servidor.
	assertRedirect(t, getHome(h, c), "/login")
}

func TestSessionExpires(t *testing.T) {
	h, clock := newTestHandler(t)
	c := login(t, h)

	clock.Advance(sessionTTL - time.Minute)
	if res := getHome(h, c); res.StatusCode != http.StatusOK {
		t.Fatalf("antes de caducar: código = %d, esperaba 200", res.StatusCode)
	}
	clock.Advance(time.Minute)
	assertRedirect(t, getHome(h, c), "/login")
}

func TestCrossOriginPostRejected(t *testing.T) {
	h, _ := newTestHandler(t)
	for _, target := range []string{"/login", "/logout"} {
		req := loginRequest(testUser, testPassword)
		req.URL.Path = target
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		res := do(h, req)
		if res.StatusCode != http.StatusForbidden {
			t.Errorf("POST %s de otro origen: código = %d, esperaba 403", target, res.StatusCode)
		}
		if res.Header.Get("Set-Cookie") != "" {
			t.Errorf("POST %s de otro origen no debe enviar cookie", target)
		}
	}

	req := loginRequest(testUser, testPassword)
	req.Header.Set("Origin", "https://atacante.example")
	if res := do(h, req); res.StatusCode != http.StatusForbidden {
		t.Errorf("POST con Origin ajeno: código = %d, esperaba 403", res.StatusCode)
	}
}

func TestLoginRateLimit(t *testing.T) {
	h, clock := newTestHandler(t)
	for i := range maxLoginFails {
		if res := do(h, loginRequest(testUser, "mala")); res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("intento %d: código = %d, esperaba 401", i+1, res.StatusCode)
		}
	}

	// El sexto intento se rechaza aunque la clave sea correcta.
	res := do(h, loginRequest(testUser, testPassword))
	if res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("sexto intento: código = %d, esperaba 429", res.StatusCode)
	}
	if res.Header.Get("Set-Cookie") != "" {
		t.Fatal("un intento bloqueado no debe enviar cookie")
	}

	// Pasado el bloqueo se puede volver a entrar.
	clock.Advance(loginBlockTime)
	login(t, h)
}

func TestPublicRoutes(t *testing.T) {
	h, _ := newTestHandler(t)
	cases := []struct {
		target, contentType string
	}{
		{"/healthz", "application/json"},
		{"/static/style.css", "text/css"},
		{"/static/app.js", "javascript"},
		{"/login", "text/html"},
	}
	for _, tc := range cases {
		res := do(h, httptest.NewRequest(http.MethodGet, tc.target, nil))
		if res.StatusCode != http.StatusOK {
			t.Errorf("GET %s: código = %d, esperaba 200", tc.target, res.StatusCode)
		}
		if ct := res.Header.Get("Content-Type"); !strings.Contains(ct, tc.contentType) {
			t.Errorf("GET %s: Content-Type = %q, esperaba %q", tc.target, ct, tc.contentType)
		}
	}
}

func TestSecurityHeaders(t *testing.T) {
	h, _ := newTestHandler(t)
	res := do(h, httptest.NewRequest(http.MethodGet, "/login", nil))
	want := map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Cache-Control":          "no-store",
	}
	for k, v := range want {
		if got := res.Header.Get(k); got != v {
			t.Errorf("%s = %q, esperaba %q", k, got, v)
		}
	}
	if csp := res.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Errorf("Content-Security-Policy = %q, falta default-src 'self'", csp)
	}
}
