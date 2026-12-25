package tracker

import (
	"fmt"
	"reflect"
	"testing"
	"time"
)

var santiago, _ = time.LoadLocation("America/Santiago")

func at(h, m int) time.Time { return time.Date(2026, 3, 10, h, m, 0, 0, santiago) }

// repeat genera n consultas a n dominios distintos del servicio dentro del minuto.
func repeat(bucket, svc string, minute time.Time, n int) []hit {
	var out []hit
	for i := 0; i < n; i++ {
		out = append(out, hit{bucket, svc, fmt.Sprintf("h%d.%s.com", i, svc), minute})
	}
	return out
}

// same genera n consultas al mismo dominio dentro del minuto (p. ej. A + AAAA + HTTPS).
func same(bucket, svc, name string, minute time.Time, n int) []hit {
	var out []hit
	for i := 0; i < n; i++ {
		out = append(out, hit{bucket, svc, name, minute})
	}
	return out
}

func TestActiveMinutes(t *testing.T) {
	tests := []struct {
		name string
		hits []hit
		min  int
		want map[string][]time.Time
	}{
		{"bajo el umbral", repeat("", "yt", at(10, 0), 1), 2, map[string][]time.Time{}},
		{"consultas repetidas al mismo dominio cuentan una vez", same("", "yt", "www.youtube.com", at(10, 0), 3), 2, map[string][]time.Time{}},
		{"umbral 1 con un solo dominio", same("", "yt", "www.youtube.com", at(10, 0), 3), 1, map[string][]time.Time{"": {at(10, 0)}}},
		{"justo en el umbral", repeat("", "yt", at(10, 0), 2), 2, map[string][]time.Time{"": {at(10, 0)}}},
		{"dos servicios con una consulta cada uno no suman", append(repeat("", "yt", at(10, 0), 1), repeat("", "tt", at(10, 0), 1)...), 2, map[string][]time.Time{}},
		{"dos servicios activos en el mismo minuto cuentan una vez", append(repeat("", "yt", at(10, 0), 2), repeat("", "tt", at(10, 0), 3)...), 2, map[string][]time.Time{"": {at(10, 0)}}},
		{"bolsas separadas y ordenadas", append(repeat("b", "yt", at(10, 5), 2), append(repeat("b", "yt", at(10, 1), 2), repeat("a", "yt", at(10, 2), 2)...)...), 2,
			map[string][]time.Time{"a": {at(10, 2)}, "b": {at(10, 1), at(10, 5)}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			want := map[string][]time.Time{}
			for b, ms := range tc.want {
				for _, m := range ms {
					want[b] = append(want[b], m.UTC())
				}
			}
			if got := activeMinutes(tc.hits, tc.min); !reflect.DeepEqual(got, want) {
				t.Errorf("activeMinutes = %v, se esperaba %v", got, want)
			}
		})
	}
}

func TestAccrue(t *testing.T) {
	prevDay := time.Date(2026, 3, 10, 23, 59, 0, 0, santiago)
	nextDay := time.Date(2026, 3, 11, 0, 1, 0, 0, santiago)
	tests := []struct {
		name     string
		prev     streak
		minutes  []time.Time
		wantDate map[string]int
		want     streak
	}{
		{"minutos consecutivos", streak{}, []time.Time{at(10, 0), at(10, 1)}, map[string]int{"2026-03-10": 2}, streak{at(10, 1), false}},
		{"hueco dentro del máximo se suma", streak{}, []time.Time{at(10, 0), at(10, 4)}, map[string]int{"2026-03-10": 5}, streak{at(10, 4), false}},
		{"minutos aislados por un hueco mayor no cuentan", streak{}, []time.Time{at(10, 0), at(10, 5)}, map[string]int{}, streak{at(10, 5), true}},
		{"un minuto suelto queda pendiente", streak{}, []time.Time{at(10, 0)}, map[string]int{}, streak{at(10, 0), true}},
		{"una racha sigue desde un tick anterior", streak{at(10, 0), false}, []time.Time{at(10, 3)}, map[string]int{"2026-03-10": 3}, streak{at(10, 3), false}},
		{"el pendiente de un tick anterior se cuenta al llegar el segundo", streak{at(10, 0), true}, []time.Time{at(10, 3)}, map[string]int{"2026-03-10": 4}, streak{at(10, 3), false}},
		{"hueco final no se cuenta", streak{}, []time.Time{at(10, 0), at(10, 1), at(10, 9)}, map[string]int{"2026-03-10": 2}, streak{at(10, 9), true}},
		{"no se une entre días", streak{prevDay, false}, []time.Time{nextDay}, map[string]int{}, streak{nextDay, true}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, s := accrue(tc.prev, tc.minutes, 3, santiago)
			if !reflect.DeepEqual(got, tc.wantDate) || !s.last.Equal(tc.want.last) || s.pending != tc.want.pending {
				t.Errorf("accrue = %v, %+v; se esperaba %v, %+v", got, s, tc.wantDate, tc.want)
			}
		})
	}
}

// Dos *Location distintos con el mismo offset (como al decodificar JSON de AdGuard) no deben partir un minuto.
func TestActiveMinutesDistinctLocationPointers(t *testing.T) {
	a := time.Date(2026, 3, 10, 10, 0, 5, 0, time.FixedZone("", -3*3600))
	b := time.Date(2026, 3, 10, 10, 0, 30, 0, time.FixedZone("", -3*3600))
	hits := []hit{
		{"", "yt", "a.youtube.com", a.Truncate(time.Minute)},
		{"", "yt", "b.youtube.com", b.Truncate(time.Minute)},
	}
	got := activeMinutes(hits, 2)
	if len(got[""]) != 1 {
		t.Errorf("activeMinutes = %v, se esperaba 1 minuto activo", got)
	}
}
