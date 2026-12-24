package tracker

import (
	"reflect"
	"testing"
	"time"
)

var santiago, _ = time.LoadLocation("America/Santiago")

func at(h, m int) time.Time { return time.Date(2026, 3, 10, h, m, 0, 0, santiago) }

func repeat(bucket, svc string, minute time.Time, n int) []hit {
	var out []hit
	for i := 0; i < n; i++ {
		out = append(out, hit{bucket, svc, minute})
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
	tests := []struct {
		name     string
		last     time.Time
		minutes  []time.Time
		wantDate map[string]int
		wantLast time.Time
	}{
		{"minutos consecutivos", time.Time{}, []time.Time{at(10, 0), at(10, 1)}, map[string]int{"2026-03-10": 2}, at(10, 1)},
		{"hueco dentro del máximo se suma", time.Time{}, []time.Time{at(10, 0), at(10, 4)}, map[string]int{"2026-03-10": 5}, at(10, 4)},
		{"hueco mayor al máximo no se suma", time.Time{}, []time.Time{at(10, 0), at(10, 5)}, map[string]int{"2026-03-10": 2}, at(10, 5)},
		{"hueco final no se cuenta", time.Time{}, []time.Time{at(10, 0)}, map[string]int{"2026-03-10": 1}, at(10, 0)},
		{"el hueco usa el último minuto de un tick anterior", at(10, 0), []time.Time{at(10, 3)}, map[string]int{"2026-03-10": 3}, at(10, 3)},
		{"no se rellena entre días", time.Date(2026, 3, 10, 23, 59, 0, 0, santiago), []time.Time{time.Date(2026, 3, 11, 0, 1, 0, 0, santiago)},
			map[string]int{"2026-03-11": 1}, time.Date(2026, 3, 11, 0, 1, 0, 0, santiago)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, last := accrue(tc.last, tc.minutes, 3, santiago)
			if !reflect.DeepEqual(got, tc.wantDate) || !last.Equal(tc.wantLast) {
				t.Errorf("accrue = %v, %v; se esperaba %v, %v", got, last, tc.wantDate, tc.wantLast)
			}
		})
	}
}

// Dos *Location distintos con el mismo offset (como al decodificar JSON de AdGuard) no deben partir un minuto.
func TestActiveMinutesDistinctLocationPointers(t *testing.T) {
	a := time.Date(2026, 3, 10, 10, 0, 5, 0, time.FixedZone("", -3*3600))
	b := time.Date(2026, 3, 10, 10, 0, 30, 0, time.FixedZone("", -3*3600))
	hits := []hit{
		{"", "yt", a.Truncate(time.Minute)},
		{"", "yt", b.Truncate(time.Minute)},
	}
	got := activeMinutes(hits, 2)
	if len(got[""]) != 1 {
		t.Errorf("activeMinutes = %v, se esperaba 1 minuto activo", got)
	}
}
