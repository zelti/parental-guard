// Package store implementa la persistencia en SQLite de reglas, consumo diario y cursor de querylog.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite" // Registra el driver SQLite sin CGO.
)

var (
	// ErrNotFound indica que el registro solicitado no existe.
	ErrNotFound = errors.New("registro no encontrado")
	// ErrDuplicateName indica que ya existe otra regla con el mismo nombre (sin distinguir mayúsculas).
	ErrDuplicateName = errors.New("ya existe una regla con ese nombre")
	// ErrInvalidInput indica que los parámetros recibidos incumplen las reglas de validación.
	ErrInvalidInput = errors.New("datos de entrada inválidos")
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Store encapsula la conexión SQLite y las operaciones de persistencia.
type Store struct {
	db *sql.DB
}

// Open abre la base de datos SQLite indicada, aplica pragmas y ejecuta las migraciones pendientes.
// Soporta rutas de archivo y ":memory:" para pruebas.
func Open(path string) (*Store, error) {
	return OpenContext(context.Background(), path)
}

// OpenContext abre la base de datos SQLite usando el contexto dado para ejecutar las migraciones.
func OpenContext(ctx context.Context, path string) (*Store, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: la ruta de la base de datos no puede estar vacía", ErrInvalidInput)
	}

	if !isMemoryDSN(trimmed) && !strings.HasPrefix(trimmed, "file:") {
		dir := filepath.Dir(trimmed)
		if dir != "." && dir != "" {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("error creando directorio de base de datos %q: %w", dir, err)
			}
		}
	}

	dsn, err := buildDSN(trimmed)
	if err != nil {
		return nil, err
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("error abriendo SQLite: %w", err)
	}

	// Una sola conexión abierta serializa escrituras (evita SQLITE_BUSY) y mantiene viva la BD en memoria.
	db.SetMaxOpenConns(1)

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("error verificando conexión SQLite: %w", err)
	}

	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}

	return s, nil
}

// Close cierra la conexión subyacente con SQLite.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func isMemoryDSN(path string) bool {
	if path == ":memory:" {
		return true
	}
	if !strings.HasPrefix(path, "file:") {
		return false
	}
	return strings.Contains(path, ":memory:") || strings.Contains(path, "mode=memory")
}

func buildDSN(path string) (string, error) {
	inMemory := isMemoryDSN(path)

	pragmas := []string{
		"foreign_keys(1)",
		"busy_timeout(5000)",
	}
	if !inMemory {
		pragmas = append(pragmas, "journal_mode(WAL)")
	}

	if path == ":memory:" {
		return appendPragmas("file::memory:", pragmas)
	}

	if strings.HasPrefix(path, "file:") {
		return appendPragmas(path, pragmas)
	}

	// Una ruta relativa produciría una URI inválida ("file://nombre.db"): se pasa a absoluta.
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("%w: ruta de base de datos inválida %q: %v", ErrInvalidInput, path, err)
	}
	u := &url.URL{
		Scheme: "file",
		Path:   filepath.ToSlash(abs),
	}
	return appendPragmas(u.String(), pragmas)
}

func appendPragmas(baseDSN string, pragmas []string) (string, error) {
	parsed, err := url.Parse(baseDSN)
	if err != nil {
		return "", fmt.Errorf("%w: DSN inválido %q: %v", ErrInvalidInput, baseDSN, err)
	}

	q := parsed.Query()
	for _, p := range pragmas {
		q.Add("_pragma", p)
	}
	parsed.RawQuery = q.Encode()
	return parsed.String(), nil
}

func (s *Store) migrate(ctx context.Context) error {
	const createMigrationsTable = `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version TEXT PRIMARY KEY,
			applied_at TEXT NOT NULL
		);`
	if _, err := s.db.ExecContext(ctx, createMigrationsTable); err != nil {
		return fmt.Errorf("error creando tabla schema_migrations: %w", err)
	}

	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("error leyendo migraciones embebidas: %w", err)
	}

	var files []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") {
			files = append(files, entry.Name())
		}
	}
	sort.Strings(files)

	applied, err := s.appliedMigrations(ctx)
	if err != nil {
		return err
	}

	for _, name := range files {
		if applied[name] {
			continue
		}

		content, err := fs.ReadFile(migrationsFS, "migrations/"+name)
		if err != nil {
			return fmt.Errorf("error leyendo migración %s: %w", name, err)
		}

		if err := s.applyMigration(ctx, name, string(content)); err != nil {
			return err
		}
	}

	return nil
}

func (s *Store) appliedMigrations(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("error consultando migraciones aplicadas: %w", err)
	}
	defer rows.Close()

	applied := make(map[string]bool)
	for rows.Next() {
		var version string
		if err := rows.Scan(&version); err != nil {
			return nil, fmt.Errorf("error leyendo versión de migración: %w", err)
		}
		applied[version] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterando migraciones aplicadas: %w", err)
	}

	return applied, nil
}

func (s *Store) applyMigration(ctx context.Context, version, sqlText string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("error iniciando transacción para migración %s: %w", version, err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	if _, err := tx.ExecContext(ctx, sqlText); err != nil {
		return fmt.Errorf("error ejecutando migración %s: %w", version, err)
	}

	now := formatTimestamp(time.Now())
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, version, now); err != nil {
		return fmt.Errorf("error registrando migración %s: %w", version, err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("error confirmando migración %s: %w", version, err)
	}

	return nil
}

func formatTimestamp(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTimestamp(raw string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("marca temporal inválida %q: %w", raw, err)
	}
	return t, nil
}
