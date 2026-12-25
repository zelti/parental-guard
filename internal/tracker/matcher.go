package tracker

import (
	"slices"
	"strings"
)

// matcher asocia nombres de dominio con el ID del servicio de AdGuard al que pertenecen.
type matcher struct {
	domains map[string][]string
}

// newMatcher construye el mapa dominio→servicio a partir de las reglas de AdGuard (`||dominio^`).
// Ignora excepciones (`@@`), expresiones regulares, comentarios y cualquier otra sintaxis.
func newMatcher(services map[string][]string) matcher {
	m := matcher{domains: map[string][]string{}}
	for id, rules := range services {
		for _, r := range rules {
			d, ok := serviceDomain(r)
			if !ok {
				continue
			}
			m.domains[d] = append(m.domains[d], id)
		}
	}
	return m
}

// serviceDomain extrae el dominio de una regla simple de catálogo (`||dominio^`).
// Ignora excepciones (`@@`), modificadores, rutas, comodines, expresiones regulares y comentarios.
func serviceDomain(rule string) (string, bool) {
	r := strings.TrimSpace(rule)
	if !strings.HasPrefix(r, "||") || !strings.HasSuffix(r, "^") {
		return "", false
	}
	d := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(r, "||"), "^"))
	if d == "" || strings.ContainsAny(d, "/*$|^@") {
		return "", false
	}
	return d, true
}

// Match devuelve los servicios a los que pertenece name (puede ser más de uno si comparten dominio o
// si uno tiene un subdominio de otro). Sube por las etiquetas del dominio (a.b.youtube.com →
// b.youtube.com → youtube.com), sin distinguir mayúsculas ni punto final.
func (m matcher) Match(name string) []string {
	name = normalizeName(name)
	var out []string
	for name != "" {
		for _, id := range m.domains[name] {
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
		i := strings.IndexByte(name, '.')
		if i < 0 {
			break
		}
		name = name[i+1:]
	}
	return out
}

// normalizeName deja un nombre consultado en su forma canónica: sin espacios, en minúsculas y sin punto final.
func normalizeName(name string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
}
