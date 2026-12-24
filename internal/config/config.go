// Package config carga y valida la configuración de la aplicación desde variables de entorno.
package config

import (
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // Incrusta la base de zonas horarias para entornos sin tzdata del sistema.
)

const (
	defaultPort     = ":8090"
	defaultTimeZone = "America/Santiago"
	defaultDBPath   = "parental-guard.db"
	defaultAdmin    = "admin"
)

// Config agrupa los parámetros de ejecución de Parental Guard.
type Config struct {
	// Port es la dirección de escucha normalizada para http.Server (ej. ":8090").
	Port string
	// TimeZone es el nombre IANA de la zona horaria configurada.
	TimeZone string
	// Location es la ubicación temporal cargada a partir de TimeZone.
	Location *time.Location
	// DBPath es la ruta del archivo SQLite.
	DBPath string
	// AdGuardURL es la URL base de la API de AdGuard Home (opcional en arranque).
	AdGuardURL string
	// AdGuardUser es el usuario para autenticar contra AdGuard Home.
	AdGuardUser string
	// AdGuardPassword es la contraseña para autenticar contra AdGuard Home.
	AdGuardPassword string
	// AdminUser es el usuario administrador del panel web.
	AdminUser string
	// AdminPassword es la contraseña del usuario administrador del panel web.
	AdminPassword string
}

// LogValue redacta las credenciales al registrar la configuración en logs estructurados.
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("port", c.Port),
		slog.String("timezone", c.TimeZone),
		slog.String("db_path", c.DBPath),
		slog.String("adguard_url", c.AdGuardURL),
		slog.String("adguard_user", c.AdGuardUser),
		slog.String("adguard_password", redactSecret(c.AdGuardPassword)),
		slog.String("admin_user", c.AdminUser),
		slog.String("admin_password", redactSecret(c.AdminPassword)),
	)
}

func redactSecret(secret string) string {
	if secret == "" {
		return ""
	}
	return "[redacted]"
}

// Load lee la configuración desde las variables de entorno del proceso.
func Load() (Config, error) {
	return LoadFrom(os.LookupEnv)
}

// LoadFrom lee y valida la configuración usando una función de consulta de entorno.
func LoadFrom(lookup func(string) (string, bool)) (Config, error) {
	if lookup == nil {
		return Config{}, fmt.Errorf("la función de lectura de entorno no puede ser nula")
	}

	port, err := parsePort(lookupEnvTrimmed(lookup, "PORT"))
	if err != nil {
		return Config{}, err
	}

	tz := lookupEnvTrimmed(lookup, "TZ")
	if tz == "" {
		tz = defaultTimeZone
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return Config{}, fmt.Errorf("zona horaria inválida %q: %w", tz, err)
	}

	dbPath := lookupEnvTrimmed(lookup, "DB_PATH")
	if dbPath == "" {
		dbPath = defaultDBPath
	}

	adGuardURL, err := parseAdGuardURL(lookupEnvTrimmed(lookup, "ADGUARD_URL"))
	if err != nil {
		return Config{}, err
	}

	adminUser := lookupEnvTrimmed(lookup, "ADMIN_USER")
	if adminUser == "" {
		adminUser = defaultAdmin
	}

	return Config{
		Port:            port,
		TimeZone:        tz,
		Location:        loc,
		DBPath:          dbPath,
		AdGuardURL:      adGuardURL,
		AdGuardUser:     lookupEnvTrimmed(lookup, "ADGUARD_USER"),
		AdGuardPassword: lookupEnvRaw(lookup, "ADGUARD_PASSWORD"),
		AdminUser:       adminUser,
		AdminPassword:   lookupEnvRaw(lookup, "ADMIN_PASSWORD"),
	}, nil
}

func lookupEnvTrimmed(lookup func(string) (string, bool), key string) string {
	val, ok := lookup(key)
	if !ok {
		return ""
	}
	return strings.TrimSpace(val)
}

func lookupEnvRaw(lookup func(string) (string, bool), key string) string {
	val, ok := lookup(key)
	if !ok {
		return ""
	}
	return val
}

// parsePort normaliza el puerto al formato ":puerto" y valida que esté entre 1 y 65535.
func parsePort(raw string) (string, error) {
	if raw == "" {
		return defaultPort, nil
	}

	clean := strings.TrimPrefix(raw, ":")
	if clean == "" {
		return "", fmt.Errorf("puerto inválido %q: debe ser un número entre 1 y 65535", raw)
	}

	num, err := strconv.Atoi(clean)
	if err != nil || num < 1 || num > 65535 {
		return "", fmt.Errorf("puerto inválido %q: debe ser un número entre 1 y 65535", raw)
	}

	return fmt.Sprintf(":%d", num), nil
}

// parseAdGuardURL valida la URL de AdGuard Home cuando está definida.
func parseAdGuardURL(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}

	parsed, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("URL de AdGuard inválida %q: %w", raw, err)
	}

	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("URL de AdGuard inválida %q: el esquema debe ser http o https", raw)
	}

	if parsed.Hostname() == "" {
		return "", fmt.Errorf("URL de AdGuard inválida %q: falta el host", raw)
	}

	return strings.TrimRight(raw, "/"), nil
}
