package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// limpiarVariables deja las variables sin definir durante el test; t.Setenv las restaura al terminar.
func limpiarVariables(t *testing.T, claves ...string) {
	t.Helper()
	for _, c := range claves {
		t.Setenv(c, "")
		os.Unsetenv(c)
	}
}

func escribirDotEnv(t *testing.T, contenido string) string {
	t.Helper()
	ruta := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(ruta, []byte(contenido), 0o600); err != nil {
		t.Fatalf("no se pudo escribir el .env de prueba: %v", err)
	}
	return ruta
}

func TestLoadDotEnvArchivoAusente(t *testing.T) {
	ruta := filepath.Join(t.TempDir(), ".env")
	if err := LoadDotEnv(ruta); err != nil {
		t.Fatalf("un .env ausente no debe dar error, se obtuvo: %v", err)
	}
}

func TestLoadDotEnv(t *testing.T) {
	tests := []struct {
		name     string
		archivo  string
		previas  map[string]string // variables ya definidas en el entorno antes de leer
		esperado map[string]string // variables que deben quedar con ese valor
		ausente  []string          // variables que no deben quedar definidas
		wantErr  string            // fragmento esperado del error; vacío si no debe haber error
	}{
		{
			name:     "comentarios y líneas vacías",
			archivo:  "# comentario\n\nDOTENV_A=uno\n   # otro comentario\n",
			esperado: map[string]string{"DOTENV_A": "uno"},
		},
		{
			name:     "prefijo export",
			archivo:  "export DOTENV_B=dos\n",
			esperado: map[string]string{"DOTENV_B": "dos"},
		},
		{
			name:     "comillas dobles y simples se quitan",
			archivo:  "DOTENV_C=\"doble con espacios\"\nDOTENV_D='simple'\n",
			esperado: map[string]string{"DOTENV_C": "doble con espacios", "DOTENV_D": "simple"},
		},
		{
			name:     "comillas vacías definen la variable vacía",
			archivo:  "DOTENV_E=\"\"\n",
			esperado: map[string]string{"DOTENV_E": ""},
		},
		{
			name:     "= y # dentro del valor se conservan",
			archivo:  "DOTENV_F=ab#c=d\n",
			esperado: map[string]string{"DOTENV_F": "ab#c=d"},
		},
		{
			name:     "espacios alrededor de la clave y del signo igual",
			archivo:  "  DOTENV_G  =  valor\n",
			esperado: map[string]string{"DOTENV_G": "valor"},
		},
		{
			name:     "fin de línea CRLF",
			archivo:  "DOTENV_H=valor\r\n",
			esperado: map[string]string{"DOTENV_H": "valor"},
		},
		{
			name:     "una variable ya definida no se pisa",
			archivo:  "ADMIN_PASSWORD=del-archivo\n",
			previas:  map[string]string{"ADMIN_PASSWORD": "del-entorno"},
			esperado: map[string]string{"ADMIN_PASSWORD": "del-entorno"},
		},
		{
			name:     "una variable definida y vacía tampoco se pisa",
			archivo:  "DOTENV_I=del-archivo\n",
			previas:  map[string]string{"DOTENV_I": ""},
			esperado: map[string]string{"DOTENV_I": ""},
		},
		{
			name:     "una variable no definida sí se carga",
			archivo:  "DOTENV_J=cargada\n",
			esperado: map[string]string{"DOTENV_J": "cargada"},
		},
		{
			name:    "línea sin signo igual indica el número de línea",
			archivo: "DOTENV_K=1\nsinigual\n",
			ausente: []string{"DOTENV_K"},
			wantErr: "línea 2",
		},
		{
			name:    "clave vacía",
			archivo: "=valor\n",
			wantErr: "línea 1",
		},
		{
			name:    "comilla sin cerrar",
			archivo: "DOTENV_L=\"abc\n",
			ausente: []string{"DOTENV_L"},
			wantErr: "línea 1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var claves []string
			for c := range tt.previas {
				claves = append(claves, c)
			}
			for c := range tt.esperado {
				claves = append(claves, c)
			}
			claves = append(claves, tt.ausente...)
			limpiarVariables(t, claves...)
			for c, v := range tt.previas {
				t.Setenv(c, v)
			}

			err := LoadDotEnv(escribirDotEnv(t, tt.archivo))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, se esperaba que contenga %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("error inesperado: %v", err)
			}

			for c, want := range tt.esperado {
				got, ok := os.LookupEnv(c)
				if !ok || got != want {
					t.Errorf("%s = %q (definida: %v), se esperaba %q", c, got, ok, want)
				}
			}
			for _, c := range tt.ausente {
				if _, ok := os.LookupEnv(c); ok {
					t.Errorf("%s no debía quedar definida", c)
				}
			}
		})
	}
}

func TestLoadDotEnvErrorNoRevelaContenido(t *testing.T) {
	limpiarVariables(t, "DOTENV_SECRETO")
	ruta := escribirDotEnv(t, "DOTENV_SECRETO=clave-muy-secreta\nlinea rota con clave-muy-secreta\n")

	err := LoadDotEnv(ruta)
	if err == nil {
		t.Fatal("se esperaba error por la línea 2")
	}
	if strings.Contains(err.Error(), "clave-muy-secreta") {
		t.Errorf("el error no debe revelar el contenido del archivo: %v", err)
	}
}

func TestLoadDotEnvDirectorioDaError(t *testing.T) {
	if err := LoadDotEnv(t.TempDir()); err == nil {
		t.Fatal("leer un directorio debe dar error")
	}
}
