package tracker

import "strings"

// matcher asocia nombres de dominio con el ID del servicio de AdGuard al que pertenecen.
type matcher struct {
	domains map[string]string
}

// newMatcher construye el mapa dominio→servicio a partir de las reglas de AdGuard (`||dominio^`).
// Ignora excepciones (`@@`), expresiones regulares, comentarios y cualquier otra sintaxis.
func newMatcher(services map[string][]string) matcher {
	m := matcher{domains: map[string]string{}}
	for id, rules := range services {
		for _, r := range rules {
			r = strings.TrimSpace(r)
			if !strings.HasPrefix(r, "||") || !strings.HasSuffix(r, "^") {
				continue
			}
			d := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(r, "||"), "^"))
			if d == "" || strings.ContainsAny(d, "/*$|^@") {
				continue
			}
			m.domains[d] = id
		}
	}
	return m
}

// Match devuelve el servicio de name, o "" si no pertenece a ninguno. Sube por las etiquetas del
// dominio (a.b.youtube.com → b.youtube.com → youtube.com), sin distinguir mayúsculas ni punto final.
func (m matcher) Match(name string) string {
	name = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
	for name != "" {
		if id, ok := m.domains[name]; ok {
			return id
		}
		i := strings.IndexByte(name, '.')
		if i < 0 {
			return ""
		}
		name = name[i+1:]
	}
	return ""
}
