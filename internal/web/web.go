// Package web sirve la interfaz web de Parental Guard, protegida por usuario y clave.
package web

import (
	"bytes"
	"context"
	"crypto/subtle"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/zelti/parental-guard/internal/config"
	"github.com/zelti/parental-guard/internal/store"
)

const (
	sessionCookie  = "pg_session"
	sessionTTL     = 12 * time.Hour
	maxLoginFails  = 5
	loginBlockTime = time.Minute
	maxFormBytes   = 64 << 10
	loginErrorText = "Usuario o clave incorrectos"
	// panelClosedText se muestra cuando no hay clave de administrador configurada.
	panelClosedText = "El panel está cerrado: falta configurar la clave del administrador (ADMIN_PASSWORD)."
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// Server agrupa las rutas, las credenciales del administrador y el estado de sesiones.
type Server struct {
	logger       *slog.Logger
	adminUser    string
	passwordHash []byte
	bcryptCost   int
	now          func() time.Time
	sessions     *sessionStore
	limiter      *loginLimiter
	pages        map[string]*template.Template
	store        *store.Store
	loc          *time.Location
	catalog      ServiceCatalog
	devices      DeviceDirectory
	enforcer     RuleEnforcer
}

// RuleEnforcer sincroniza en AdGuard las reglas de bloqueo activas (lo implementa *tracker.Enforcer).
type RuleEnforcer interface {
	Sync(ctx context.Context, now time.Time) error
}

// Option ajusta un Server al construirlo (pensado sobre todo para tests).
type Option func(*Server)

// WithEnforcer conecta la sincronización inmediata de bloqueos tras cambios en el panel.
func WithEnforcer(e RuleEnforcer) Option {
	return func(s *Server) { s.enforcer = e }
}

// WithBcryptCost cambia el coste de bcrypt (los tests usan bcrypt.MinCost).
func WithBcryptCost(cost int) Option {
	return func(s *Server) { s.bcryptCost = cost }
}

// WithClock inyecta el reloj usado para caducar sesiones y bloqueos.
func WithClock(now func() time.Time) Option {
	return func(s *Server) { s.now = now }
}

// New construye el servidor con la base de datos st. Sin clave de administrador el servidor arranca igual (para que
// /healthz responda), pero el panel queda cerrado: nadie puede entrar hasta definir ADMIN_PASSWORD.
func New(cfg config.Config, logger *slog.Logger, st *store.Store, opts ...Option) (*Server, error) {
	s := &Server{
		store:      st,
		loc:        locationOf(cfg),
		logger:     logger,
		adminUser:  cfg.AdminUser,
		bcryptCost: bcrypt.DefaultCost,
		now:        time.Now,
	}
	for _, opt := range opts {
		opt(s)
	}

	if cfg.AdminPassword == "" {
		logger.Warn("falta la clave del administrador: define la variable ADMIN_PASSWORD; el panel queda cerrado hasta entonces")
	} else {
		hash, err := bcrypt.GenerateFromPassword([]byte(cfg.AdminPassword), s.bcryptCost)
		if err != nil {
			if errors.Is(err, bcrypt.ErrPasswordTooLong) {
				return nil, errors.New("la clave del administrador es demasiado larga: máximo 72 bytes")
			}
			return nil, fmt.Errorf("no se pudo calcular el hash de la clave: %w", err)
		}
		s.passwordHash = hash
	}
	s.sessions = newSessionStore(sessionTTL, s.now)
	s.limiter = newLoginLimiter(maxLoginFails, loginBlockTime, s.now)

	s.pages = make(map[string]*template.Template)
	for _, page := range []string{"login", "home", "rule", "wizard", "error"} {
		t, err := template.ParseFS(templateFS, "templates/layout.html", "templates/"+page+".html")
		if err != nil {
			return nil, fmt.Errorf("no se pudo cargar la plantilla %s: %w", page, err)
		}
		s.pages[page] = t
	}

	return s, nil
}

// Handler devuelve el manejador HTTP con todas las rutas, la protección CSRF y las cabeceras
// de seguridad.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /healthz", handleHealthz)
	mux.HandleFunc("GET /login", s.handleLoginForm)
	mux.HandleFunc("POST /login", s.handleLogin)
	mux.HandleFunc("POST /logout", s.handleLogout)
	mux.Handle("GET /{$}", s.requireAuth(http.HandlerFunc(s.handleHome)))
	mux.Handle("POST /reglas/{id}/estado", s.requireAuth(http.HandlerFunc(s.handleRuleStatus)))
	mux.Handle("GET /reglas/nueva", s.requireAuth(http.HandlerFunc(s.handleWizardNewForm)))
	mux.Handle("POST /reglas/nueva", s.requireAuth(http.HandlerFunc(s.handleWizardNew)))
	mux.Handle("GET /reglas/{id}/paso/{n}", s.requireAuth(http.HandlerFunc(s.handleWizardStepForm)))
	mux.Handle("POST /reglas/{id}/paso/{n}", s.requireAuth(http.HandlerFunc(s.handleWizardStep)))
	mux.Handle("GET /reglas/{id}", s.requireAuth(http.HandlerFunc(s.handleRuleDetail)))
	mux.Handle("POST /reglas/{id}/ajustes", s.requireAuth(http.HandlerFunc(s.handleRuleAdjust)))

	// Rechaza los POST que vienen de otro origen (CSRF).
	return securityHeaders(http.NewCrossOriginProtection().Handler(mux))
}

func handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write([]byte(`{"status":"ok"}` + "\n"))
}

// pageData son los datos que reciben las plantillas.
type pageData struct {
	Title    string
	LoggedIn bool
	User     string
	Error    string
	Rows     []ruleRow
	Rule     *ruleDetail
	Wizard   *wizardView
}

func (s *Server) render(w http.ResponseWriter, page string, code int, data pageData) {
	var buf bytes.Buffer
	if err := s.pages[page].ExecuteTemplate(&buf, "layout", data); err != nil {
		s.logger.Error("error al renderizar plantilla", "pagina", page, "error", err)
		http.Error(w, "Error interno", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_, _ = buf.WriteTo(w)
}

func (s *Server) loggedIn(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	return err == nil && s.sessions.valid(c.Value)
}

// requireAuth deja pasar solo a peticiones con sesión válida; el resto va a /login.
func (s *Server) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.loggedIn(r) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleLoginForm(w http.ResponseWriter, r *http.Request) {
	if s.loggedIn(r) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if s.passwordHash == nil {
		s.render(w, "login", http.StatusOK, pageData{Title: "Entrar", Error: panelClosedText})
		return
	}
	s.render(w, "login", http.StatusOK, pageData{Title: "Entrar"})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	// Sin clave configurada no se puede entrar de ninguna forma.
	if s.passwordHash == nil {
		s.render(w, "login", http.StatusServiceUnavailable, pageData{Title: "Entrar", Error: panelClosedText})
		return
	}

	ip := clientIP(r)
	if s.limiter.blocked(ip) {
		s.logger.Warn("login bloqueado por exceso de intentos", "ip", ip)
		s.render(w, "login", http.StatusTooManyRequests, pageData{
			Title: "Entrar",
			Error: "Demasiados intentos fallidos. Espera un minuto y vuelve a intentarlo.",
		})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Formulario inválido", http.StatusBadRequest)
		return
	}
	user := r.PostForm.Get("usuario")
	password := r.PostForm.Get("clave")

	// bcrypt se ejecuta siempre, acierte o no el usuario, para que el tiempo de respuesta no
	// revele si el usuario existe.
	userOK := subtle.ConstantTimeCompare([]byte(user), []byte(s.adminUser)) == 1
	passOK := bcrypt.CompareHashAndPassword(s.passwordHash, []byte(password)) == nil
	if !userOK || !passOK {
		s.limiter.fail(ip)
		s.logger.Warn("login fallido", "ip", ip)
		s.render(w, "login", http.StatusUnauthorized, pageData{Title: "Entrar", Error: loginErrorText})
		return
	}

	token, err := s.sessions.create()
	if err != nil {
		s.logger.Error("no se pudo crear la sesión", "error", err)
		http.Error(w, "Error interno", http.StatusInternalServerError)
		return
	}
	s.limiter.reset(ip)
	s.logger.Info("login correcto", "ip", ip)

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		MaxAge:   int(sessionTTL / time.Second),
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.sessions.delete(c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// securityHeaders añade las cabeceras de seguridad comunes a todas las respuestas.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// clientIP devuelve la IP de la conexión. No se fía de cabeceras como X-Forwarded-For.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
