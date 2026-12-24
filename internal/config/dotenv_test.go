package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// clearVariables deja las variables sin definir durante el test; t.Setenv las restaura al terminar.
func clearVariables(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
}

func writeDotEnv(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("no se pudo escribir el .env de prueba: %v", err)
	}
	return path
}

func TestLoadDotEnvMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := LoadDotEnv(path); err != nil {
		t.Fatalf("un .env ausente no debe dar error, se obtuvo: %v", err)
	}
}

func TestLoadDotEnv(t *testing.T) {
	tests := []struct {
		name     string
		file     string
		preset   map[string]string // variables ya definidas en el entorno antes de leer
		expected map[string]string // variables que deben quedar con ese valor
		absent   []string          // variables que no deben quedar definidas
		wantErr  string            // fragmento esperado del error; vacío si no debe haber error
	}{
		{
			name:     "comentarios y líneas vacías",
			file:     "# comentario\n\nDOTENV_A=uno\n   # otro comentario\n",
			expected: map[string]string{"DOTENV_A": "uno"},
		},
		{
			name:     "prefijo export",
			file:     "export DOTENV_B=dos\n",
			expected: map[string]string{"DOTENV_B": "dos"},
		},
		{
			name:     "comillas dobles y simples se quitan",
			file:     "DOTENV_C=\"doble con espacios\"\nDOTENV_D='simple'\n",
			expected: map[string]string{"DOTENV_C": "doble con espacios", "DOTENV_D": "simple"},
		},
		{
			name:     "comillas vacías definen la variable vacía",
			file:     "DOTENV_E=\"\"\n",
			expected: map[string]string{"DOTENV_E": ""},
		},
		{
			name:     "= y # dentro del valor se conservan",
			file:     "DOTENV_F=ab#c=d\n",
			expected: map[string]string{"DOTENV_F": "ab#c=d"},
		},
		{
			name:     "espacios alrededor de la clave y del signo igual",
			file:     "  DOTENV_G  =  valor\n",
			expected: map[string]string{"DOTENV_G": "valor"},
		},
		{
			name:     "fin de línea CRLF",
			file:     "DOTENV_H=valor\r\n",
			expected: map[string]string{"DOTENV_H": "valor"},
		},
		{
			name:     "una variable ya definida no se pisa",
			file:     "ADMIN_PASSWORD=del-archivo\n",
			preset:   map[string]string{"ADMIN_PASSWORD": "del-entorno"},
			expected: map[string]string{"ADMIN_PASSWORD": "del-entorno"},
		},
		{
			name:     "una variable definida y vacía tampoco se pisa",
			file:     "DOTENV_I=del-archivo\n",
			preset:   map[string]string{"DOTENV_I": ""},
			expected: map[string]string{"DOTENV_I": ""},
		},
		{
			name:     "una variable no definida sí se carga",
			file:     "DOTENV_J=cargada\n",
			expected: map[string]string{"DOTENV_J": "cargada"},
		},
		{
			name:     "clave repetida: gana la última aparición",
			file:     "DOTENV_K=primera\nDOTENV_K=segunda\n",
			expected: map[string]string{"DOTENV_K": "segunda"},
		},
		{
			name:     "clave repetida con valor vacío al principio, como .env.example",
			file:     "ADMIN_PASSWORD=\nADMIN_PASSWORD=mi-clave\n",
			expected: map[string]string{"ADMIN_PASSWORD": "mi-clave"},
		},
		{
			name:    "línea sin signo igual indica el número de línea",
			file:    "DOTENV_L=1\nsinigual\n",
			absent:  []string{"DOTENV_L"},
			wantErr: "línea 2",
		},
		{
			name:    "clave vacía",
			file:    "=valor\n",
			wantErr: "línea 1",
		},
		{
			name:    "comilla sin cerrar",
			file:    "DOTENV_M=\"abc\n",
			absent:  []string{"DOTENV_M"},
			wantErr: "línea 1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var names []string
			for name := range tt.preset {
				names = append(names, name)
			}
			for name := range tt.expected {
				names = append(names, name)
			}
			names = append(names, tt.absent...)
			clearVariables(t, names...)
			for name, value := range tt.preset {
				t.Setenv(name, value)
			}

			err := LoadDotEnv(writeDotEnv(t, tt.file))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, se esperaba que contenga %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("error inesperado: %v", err)
			}

			for name, want := range tt.expected {
				got, ok := os.LookupEnv(name)
				if !ok || got != want {
					t.Errorf("%s = %q (definida: %v), se esperaba %q", name, got, ok, want)
				}
			}
			for _, name := range tt.absent {
				if _, ok := os.LookupEnv(name); ok {
					t.Errorf("%s no debía quedar definida", name)
				}
			}
		})
	}
}

func TestLoadDotEnvErrorDoesNotRevealContent(t *testing.T) {
	clearVariables(t, "DOTENV_SECRET")
	path := writeDotEnv(t, "DOTENV_SECRET=clave-muy-secreta\nlinea rota con clave-muy-secreta\n")

	err := LoadDotEnv(path)
	if err == nil {
		t.Fatal("se esperaba error por la línea 2")
	}
	if strings.Contains(err.Error(), "clave-muy-secreta") {
		t.Errorf("el error no debe revelar el contenido del archivo: %v", err)
	}
	if _, ok := os.LookupEnv("DOTENV_SECRET"); ok {
		t.Error("un .env inválido no debe definir ninguna variable")
	}
}

func TestLoadDotEnvDirectoryFails(t *testing.T) {
	if err := LoadDotEnv(t.TempDir()); err == nil {
		t.Fatal("leer un directorio debe dar error")
	}
}
