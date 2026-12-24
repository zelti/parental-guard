package config

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func mapLookup(env map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		val, ok := env[key]
		return val, ok
	}
}

func TestLoadFrom(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		want    Config
		wantErr bool
	}{
		{
			name: "valores por defecto sin variables",
			env:  map[string]string{},
			want: Config{
				Port:      ":8090",
				TimeZone:  "America/Santiago",
				DBPath:    "parental-guard.db",
				AdminUser: "admin",
			},
		},
		{
			name: "sobrescritura completa por entorno",
			env: map[string]string{
				"PORT":             "8091",
				"TZ":               "UTC",
				"DB_PATH":          "/data/guard.db",
				"ADGUARD_URL":      "http://127.0.0.1:3000/",
				"ADGUARD_USER":     "adguard",
				"ADGUARD_PASSWORD": "ag-password",
				"ADMIN_USER":       "supervisor",
				"ADMIN_PASSWORD":   "admin-password",
			},
			want: Config{
				Port:            ":8091",
				TimeZone:        "UTC",
				DBPath:          "/data/guard.db",
				AdGuardURL:      "http://127.0.0.1:3000",
				AdGuardUser:     "adguard",
				AdGuardPassword: "ag-password",
				AdminUser:       "supervisor",
				AdminPassword:   "admin-password",
			},
		},
		{
			name: "puerto con prefijo dos puntos y espacios",
			env: map[string]string{
				"PORT": " :9090 ",
			},
			want: Config{
				Port:      ":9090",
				TimeZone:  "America/Santiago",
				DBPath:    "parental-guard.db",
				AdminUser: "admin",
			},
		},
		{
			name: "puerto mínimo válido",
			env: map[string]string{
				"PORT": "1",
			},
			want: Config{
				Port:      ":1",
				TimeZone:  "America/Santiago",
				DBPath:    "parental-guard.db",
				AdminUser: "admin",
			},
		},
		{
			name: "puerto máximo válido",
			env: map[string]string{
				"PORT": "65535",
			},
			want: Config{
				Port:      ":65535",
				TimeZone:  "America/Santiago",
				DBPath:    "parental-guard.db",
				AdminUser: "admin",
			},
		},
		{
			name: "URL de AdGuard con https",
			env: map[string]string{
				"ADGUARD_URL": "https://adguard.local:8443",
			},
			want: Config{
				Port:       ":8090",
				TimeZone:   "America/Santiago",
				DBPath:     "parental-guard.db",
				AdGuardURL: "https://adguard.local:8443",
				AdminUser:  "admin",
			},
		},
		{
			name:    "puerto no numérico",
			env:     map[string]string{"PORT": "abc"},
			wantErr: true,
		},
		{
			name:    "puerto solo dos puntos",
			env:     map[string]string{"PORT": ":"},
			wantErr: true,
		},
		{
			name:    "puerto cero",
			env:     map[string]string{"PORT": "0"},
			wantErr: true,
		},
		{
			name:    "puerto negativo",
			env:     map[string]string{"PORT": "-80"},
			wantErr: true,
		},
		{
			name:    "puerto fuera de rango",
			env:     map[string]string{"PORT": "65536"},
			wantErr: true,
		},
		{
			name:    "puerto con host incluido",
			env:     map[string]string{"PORT": "127.0.0.1:8080"},
			wantErr: true,
		},
		{
			name:    "zona horaria inexistente",
			env:     map[string]string{"TZ": "Invalid/Zone"},
			wantErr: true,
		},
		{
			name:    "URL de AdGuard mal formada",
			env:     map[string]string{"ADGUARD_URL": "://sin-esquema"},
			wantErr: true,
		},
		{
			name:    "URL de AdGuard con esquema no soportado",
			env:     map[string]string{"ADGUARD_URL": "ftp://adguard.local"},
			wantErr: true,
		},
		{
			name:    "URL de AdGuard sin esquema",
			env:     map[string]string{"ADGUARD_URL": "adguard.local:3000"},
			wantErr: true,
		},
		{
			name:    "URL de AdGuard sin host",
			env:     map[string]string{"ADGUARD_URL": "http://:3000"},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := LoadFrom(mapLookup(tc.env))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("se esperaba error y no se obtuvo ninguno (config=%+v)", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("error inesperado: %v", err)
			}

			if got.Location == nil {
				t.Fatal("Location no debe ser nil")
			}
			if got.Location.String() != tc.want.TimeZone {
				t.Errorf("Location = %q, esperaba %q", got.Location.String(), tc.want.TimeZone)
			}

			// Se compara Location por nombre arriba; aquí igualamos puntero para comparar el resto de campos.
			gotComparable := got
			gotComparable.Location = nil
			if gotComparable != tc.want {
				t.Errorf("Config = %+v, esperaba %+v", gotComparable, tc.want)
			}
		})
	}
}

func TestLoadFromNilLookup(t *testing.T) {
	if _, err := LoadFrom(nil); err == nil {
		t.Fatal("se esperaba error cuando lookup es nil")
	}
}

func TestLoadFromProcessEnv(t *testing.T) {
	t.Setenv("PORT", "8095")
	t.Setenv("TZ", "America/Santiago")
	t.Setenv("DB_PATH", "custom.db")
	t.Setenv("ADGUARD_URL", "")
	t.Setenv("ADGUARD_USER", "")
	t.Setenv("ADGUARD_PASSWORD", "")
	t.Setenv("ADMIN_USER", "")
	t.Setenv("ADMIN_PASSWORD", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() devolvió error: %v", err)
	}
	if cfg.Port != ":8095" {
		t.Errorf("Port = %q, esperaba %q", cfg.Port, ":8095")
	}
	if cfg.DBPath != "custom.db" {
		t.Errorf("DBPath = %q, esperaba %q", cfg.DBPath, "custom.db")
	}
}

func TestConfigLogValueRedactsSecrets(t *testing.T) {
	cfg := Config{
		Port:            ":8090",
		TimeZone:        "America/Santiago",
		DBPath:          "parental-guard.db",
		AdGuardPassword: "super-secreto-adguard",
		AdminPassword:   "super-secreto-admin",
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	logger.Info("configuracion", "cfg", cfg)

	out := buf.String()
	if strings.Contains(out, "super-secreto-adguard") || strings.Contains(out, "super-secreto-admin") {
		t.Fatalf("el log expuso contraseñas en texto plano: %s", out)
	}
	if !strings.Contains(out, "[redacted]") {
		t.Fatalf("se esperaba marcador [redacted] en el log: %s", out)
	}
}
