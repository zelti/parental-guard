package tracker

import "testing"

func TestMatcher(t *testing.T) {
	m := newMatcher(map[string][]string{
		"youtube": {"||youtube.com^", "||googlevideo.com^", "@@||ok.youtube.com^", "/regex/", "! comentario", "||a.com/path^"},
		"tiktok":  {"||tiktok.com^"},
	})
	tests := []struct{ name, want string }{
		{"youtube.com", "youtube"},
		{"www.YouTube.com.", "youtube"},
		{"r1---sn.googlevideo.com", "youtube"},
		{"notyoutube.com", ""},
		{"youtube.com.evil.org", ""},
		{"api.tiktok.com", "tiktok"},
		{"a.com", ""},
		{"", ""},
	}
	for _, tc := range tests {
		if got := m.Match(tc.name); got != tc.want {
			t.Errorf("Match(%q) = %q, se esperaba %q", tc.name, got, tc.want)
		}
	}
}
