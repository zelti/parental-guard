package tracker

import (
	"sort"
	"time"
)

// hit es una consulta relevante ya filtrada: bolsa, servicio y minuto (truncado) en que ocurrió.
type hit struct {
	bucket  string
	service string
	minute  time.Time
}

// activeMinutes devuelve, por bolsa, los minutos activos ordenados: aquellos en que algún servicio
// recibió al menos minQueries consultas. Varios servicios activos en un mismo minuto cuentan una vez.
func activeMinutes(hits []hit, minQueries int) map[string][]time.Time {
	type key struct {
		bucket, service string
		minute          time.Time
	}
	counts := map[key]int{}
	for _, h := range hits {
		// UTC sin reloj monotónico: time.Time como clave compara también el *Location.
		counts[key{h.bucket, h.service, h.minute.UTC().Truncate(time.Minute)}]++
	}
	seen := map[string]map[time.Time]bool{}
	for k, n := range counts {
		if n < minQueries {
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

// accrue suma el consumo por fecha de los minutos activos (ordenados). Cada minuto activo vale 1 y
// un hueco de 1 a maxGap minutos respecto al minuto activo anterior del mismo día se suma al cerrarse.
// last es el último minuto activo conocido de la bolsa (cero si no hay); se devuelve el nuevo.
func accrue(last time.Time, minutes []time.Time, maxGap int, loc *time.Location) (map[string]int, time.Time) {
	delta := map[string]int{}
	for _, m := range minutes {
		date := m.In(loc).Format("2006-01-02")
		if !last.IsZero() && last.In(loc).Format("2006-01-02") == date {
			if gap := int(m.Sub(last)/time.Minute) - 1; gap >= 1 && gap <= maxGap {
				delta[date] += gap
			}
		}
		delta[date]++
		last = m
	}
	return delta, last
}
