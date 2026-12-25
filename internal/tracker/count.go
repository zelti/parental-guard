package tracker

import (
	"sort"
	"time"
)

// hit es una consulta relevante ya filtrada: bolsa, servicio, nombre consultado (normalizado) y
// minuto (truncado) en que ocurrió.
type hit struct {
	bucket  string
	service string
	name    string
	minute  time.Time
}

// activeMinutes devuelve, por bolsa, los minutos activos ordenados: aquellos en que algún servicio
// recibió consultas a al menos minNames dominios distintos. Las consultas repetidas a un mismo dominio
// (A, AAAA, HTTPS… de una sola resolución; cada equipo manda una cantidad distinta) cuentan una vez.
// Varios servicios activos en un mismo minuto cuentan una vez.
func activeMinutes(hits []hit, minNames int) map[string][]time.Time {
	type key struct {
		bucket, service string
		minute          time.Time
	}
	names := map[key]map[string]bool{}
	for _, h := range hits {
		// UTC sin reloj monotónico: time.Time como clave compara también el *Location.
		k := key{h.bucket, h.service, h.minute.UTC().Truncate(time.Minute)}
		if names[k] == nil {
			names[k] = map[string]bool{}
		}
		names[k][h.name] = true
	}
	seen := map[string]map[time.Time]bool{}
	for k, set := range names {
		if len(set) < minNames {
			continue
		}
		if seen[k.bucket] == nil {
			seen[k.bucket] = map[time.Time]bool{}
		}
		seen[k.bucket][k.minute] = true
	}
	out := map[string][]time.Time{}
	for b, set := range seen {
		for m := range set {
			out[b] = append(out[b], m)
		}
		sort.Slice(out[b], func(i, j int) bool { return out[b][i].Before(out[b][j]) })
	}
	return out
}

// streak es el estado de conteo de una bolsa entre ticks: el último minuto activo y si ese minuto abrió
// una racha que aún no se ha contado (un minuto activo aislado no cuenta).
type streak struct {
	last    time.Time
	pending bool
}

// accrue suma el consumo por fecha de los minutos activos (ordenados). Dos minutos activos del mismo día
// separados por un hueco de 0 a maxGap minutos forman una racha y se cuentan con el hueco incluido. El
// primer minuto de una racha queda pendiente y solo se cuenta cuando llega el segundo: así un minuto
// suelto (ruido de una app o de una pestaña) no suma. El hueco final no cuenta y no se une entre días.
// s es el estado anterior de la bolsa (cero si no hay); se devuelve el nuevo.
func accrue(s streak, minutes []time.Time, maxGap int, loc *time.Location) (map[string]int, streak) {
	delta := map[string]int{}
	for _, m := range minutes {
		date := m.In(loc).Format("2006-01-02")
		joined := false
		if !s.last.IsZero() && s.last.In(loc).Format("2006-01-02") == date {
			if gap := int(m.Sub(s.last)/time.Minute) - 1; gap >= 0 && gap <= maxGap {
				joined = true
				delta[date] += gap + 1
				if s.pending {
					delta[date]++ // el minuto que abrió la racha
				}
			}
		}
		s = streak{last: m, pending: !joined}
	}
	return delta, s
}
