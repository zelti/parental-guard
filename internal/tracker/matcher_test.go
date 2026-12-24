package tracker

import (
	"reflect"
	"testing"
)

func TestMatcher(t *testing.T) {
	m := newMatcher(map[string][]string{
		"youtube": {"||youtube.com^", "||googlevideo.com^", "@@||ok.youtube.com^", "/regex/", "! comentario", "||a.com/path^"},
		"music":   {"||music.youtube.com^", "||googlevideo.com^"},
		"tiktok":  {"||tiktok.com^"},
	})
	tests := []struct {
		name string
		want []string
	}{
		{"youtube.com", []string{"youtube"}},
		{"www.YouTube.com.", []string{"youtube"}},
		{"notyoutube.com", nil},
		{"youtube.com.evil.org", nil},
		{"api.tiktok.com", []string{"tiktok"}},
		{"a.com", nil},
		{"", nil},
		// Subdominio de otro servicio: coincide con ambos.
		{"music.youtube.com", []string{"music", "youtube"}},
	}
	for _, tc := range tests {
		if got := m.Match(tc.name); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Match(%q) = %v, se esperaba %v", tc.name, got, tc.want)
		}
	}
	// Dominio compartido por dos servicios: ambos, sin importar el orden del mapa.
	got := m.Match("r1.googlevideo.com")
	if len(got) != 2 {
		t.Errorf("Match(googlevideo) = %v, se esperaban 2 servicios", got)
	}
}
