package config

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// LoadDotEnv lee un archivo .env con líneas CLAVE=valor y copia al entorno del proceso las
// variables que aún no estén definidas. Una variable ya definida (aunque esté vacía) no se pisa.
// Si una clave aparece varias veces en el archivo, gana la última aparición.
// Si el archivo no existe no es un error: el .env es opcional.
//
// Admite comentarios (#), líneas vacías, el prefijo "export " y valores entre comillas simples o
// dobles. Los valores sin comillas se copian tal cual (un # o un = dentro forman parte del valor).
// Los errores citan el número de línea, nunca su contenido, para no filtrar secretos.
func LoadDotEnv(path string) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("no se pudo leer el archivo %s: %w", path, err)
	}

	// Primero se analiza todo el archivo: si una línea es inválida, no se define ninguna variable.
	values := make(map[string]string)
	for i, line := range strings.Split(string(data), "\n") {
		key, value, ok, err := parseDotEnvLine(line)
		if err != nil {
			return fmt.Errorf("%s, línea %d: %w", path, i+1, err)
		}
		if ok {
			values[key] = value
		}
	}

	// Se filtra contra el entorno antes de definir nada, así que una clave repetida no se descarta
	// por la primera aparición que la defina.
	for key, value := range values {
		if _, defined := os.LookupEnv(key); defined {
			continue
		}
		if err := os.Setenv(key, value); err != nil {
			return fmt.Errorf("no se pudo definir la variable de %s: %w", path, err)
		}
	}
	return nil
}

// parseDotEnvLine interpreta una línea del .env. ok es false cuando la línea no define variable
// (vacía o comentario).
func parseDotEnvLine(line string) (key, value string, ok bool, err error) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false, nil
	}
	line = strings.TrimSpace(strings.TrimPrefix(line, "export "))

	eq := strings.IndexByte(line, '=')
	if eq < 0 {
		return "", "", false, fmt.Errorf("falta el signo = en la asignación")
	}
	key = strings.TrimSpace(line[:eq])
	if key == "" {
		return "", "", false, fmt.Errorf("falta el nombre de la variable")
	}

	value = strings.TrimLeft(line[eq+1:], " \t")
	if value != "" && (value[0] == '"' || value[0] == '\'') {
		quote := value[0]
		end := strings.IndexByte(value[1:], quote)
		if end < 0 {
			return "", "", false, fmt.Errorf("comilla sin cerrar en el valor")
		}
		// Lo que hay después de la comilla de cierre (p. ej. un comentario) se ignora.
		return key, value[1 : end+1], true, nil
	}
	return key, value, true, nil
}
