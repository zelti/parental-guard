package web

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"sync"
	"time"
)

// sessionStore guarda las sesiones activas en memoria. Solo conserva el hash SHA-256 del token,
// de modo que un volcado de memoria no entrega tokens reutilizables.
type sessionStore struct {
	mu       sync.Mutex
	ttl      time.Duration
	now      func() time.Time
	sessions map[[sha256.Size]byte]time.Time // hash del token → vencimiento
}

func newSessionStore(ttl time.Duration, now func() time.Time) *sessionStore {
	return &sessionStore{ttl: ttl, now: now, sessions: make(map[[sha256.Size]byte]time.Time)}
}

// create genera un token aleatorio de 32 bytes, registra su hash y devuelve el token en base64url.
func (s *sessionStore) create() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, exp := range s.sessions {
		if !now.Before(exp) {
			delete(s.sessions, k)
		}
	}
	s.sessions[sha256.Sum256([]byte(token))] = now.Add(s.ttl)
	return token, nil
}

// valid indica si el token corresponde a una sesión vigente. Las sesiones vencidas se borran.
func (s *sessionStore) valid(token string) bool {
	if token == "" {
		return false
	}
	key := sha256.Sum256([]byte(token))

	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.sessions[key]
	if !ok {
		return false
	}
	if !s.now().Before(exp) {
		delete(s.sessions, key)
		return false
	}
	return true
}

// delete invalida la sesión del token en el servidor.
func (s *sessionStore) delete(token string) {
	key := sha256.Sum256([]byte(token))
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, key)
}

// loginLimiter cuenta los intentos de login fallidos por IP y bloquea la IP durante un tiempo
// al llegar al máximo.
type loginLimiter struct {
	mu       sync.Mutex
	max      int
	block    time.Duration
	now      func() time.Time
	failures map[string]failureRecord
}

type failureRecord struct {
	count int
	last  time.Time
}

func newLoginLimiter(max int, block time.Duration, now func() time.Time) *loginLimiter {
	return &loginLimiter{max: max, block: block, now: now, failures: make(map[string]failureRecord)}
}

// blocked indica si la IP agotó sus intentos y sigue dentro del tiempo de bloqueo.
func (l *loginLimiter) blocked(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	rec, ok := l.failures[ip]
	return ok && rec.count >= l.max && l.now().Sub(rec.last) < l.block
}

// fail registra un intento fallido. Si el último fallo es más antiguo que el tiempo de bloqueo,
// la cuenta empieza de nuevo. De paso borra los registros caducados para que el mapa no crezca.
func (l *loginLimiter) fail(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for k, rec := range l.failures {
		if now.Sub(rec.last) >= l.block {
			delete(l.failures, k)
		}
	}
	rec := l.failures[ip]
	l.failures[ip] = failureRecord{count: rec.count + 1, last: now}
}

// reset borra los fallos de la IP tras un login correcto.
func (l *loginLimiter) reset(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failures, ip)
}
