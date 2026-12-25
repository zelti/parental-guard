package adguard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
)

func TestMergeBlock(t *testing.T) {
	tests := []struct {
		name        string
		userRules   []string
		block       []string
		want        []string
		wantChanged bool
		wantErr     error
	}{
		{
			name:        "userRules nil y bloque vacío",
			userRules:   nil,
			block:       nil,
			want:        nil,
			wantChanged: false,
		},
		{
			name:        "userRules vacía y bloque vacío",
			userRules:   []string{},
			block:       []string{},
			want:        []string{},
			wantChanged: false,
		},
		{
			name:        "userRules vacía y bloque no vacío",
			userRules:   []string{},
			block:       []string{"||youtube.com^$client=192.168.1.10"},
			want:        []string{BlockBegin, "||youtube.com^$client=192.168.1.10", BlockEnd},
			wantChanged: true,
		},
		{
			name:        "solo reglas y comentarios del usuario con bloque vacío",
			userRules:   []string{"! comentario del usuario", "||ads.example^", "", "@@||ok.example^"},
			block:       nil,
			want:        []string{"! comentario del usuario", "||ads.example^", "", "@@||ok.example^"},
			wantChanged: false,
		},
		{
			name:        "solo reglas del usuario con bloque no vacío se añade al final",
			userRules:   []string{"! primero", "||ads.example^", "@@||ok.example^"},
			block:       []string{"||tiktok.com^", "||youtube.com^"},
			want:        []string{"! primero", "||ads.example^", "@@||ok.example^", BlockBegin, "||tiktok.com^", "||youtube.com^", BlockEnd},
			wantChanged: true,
		},
		{
			name:        "bloque existente al inicio",
			userRules:   []string{BlockBegin, "||old.com^", BlockEnd, "! usuario", "||ads.example^"},
			block:       []string{"||youtube.com^"},
			want:        []string{BlockBegin, "||youtube.com^", BlockEnd, "! usuario", "||ads.example^"},
			wantChanged: true,
		},
		{
			name:        "bloque existente en medio",
			userRules:   []string{"! antes", BlockBegin, "||old.com^", BlockEnd, "! después", "@@||allow.example^"},
			block:       []string{"||tiktok.com^", "||youtube.com^"},
			want:        []string{"! antes", BlockBegin, "||tiktok.com^", "||youtube.com^", BlockEnd, "! después", "@@||allow.example^"},
			wantChanged: true,
		},
		{
			name:        "bloque existente al final",
			userRules:   []string{"! antes", "||ads.example^", BlockBegin, "||old.com^", BlockEnd},
			block:       []string{"||youtube.com^"},
			want:        []string{"! antes", "||ads.example^", BlockBegin, "||youtube.com^", BlockEnd},
			wantChanged: true,
		},
		{
			name:        "bloque igual al deseado no cambia",
			userRules:   []string{"! usuario", BlockBegin, "||tiktok.com^", "||youtube.com^", BlockEnd, "@@||ok.example^"},
			block:       []string{"||tiktok.com^", "||youtube.com^"},
			want:        []string{"! usuario", BlockBegin, "||tiktok.com^", "||youtube.com^", BlockEnd, "@@||ok.example^"},
			wantChanged: false,
		},
		{
			name:        "bloque vacío elimina bloque previo con líneas",
			userRules:   []string{"! antes", BlockBegin, "||youtube.com^", BlockEnd, "! después"},
			block:       nil,
			want:        []string{"! antes", "! después"},
			wantChanged: true,
		},
		{
			name:        "bloque vacío elimina bloque previo vacío",
			userRules:   []string{"! antes", BlockBegin, BlockEnd, "! después"},
			block:       []string{},
			want:        []string{"! antes", "! después"},
			wantChanged: true,
		},
		{
			name:      "begin sin end",
			userRules: []string{"||ads.example^", BlockBegin, "||youtube.com^"},
			block:     []string{"||tiktok.com^"},
			wantErr:   ErrBlockCorrupt,
		},
		{
			name:      "end sin begin",
			userRules: []string{"||ads.example^", BlockEnd},
			block:     []string{"||tiktok.com^"},
			wantErr:   ErrBlockCorrupt,
		},
		{
			name:      "end antes de begin",
			userRules: []string{BlockEnd, "||ads.example^", BlockBegin},
			block:     []string{"||tiktok.com^"},
			wantErr:   ErrBlockCorrupt,
		},
		{
			name:      "dos bloques completos",
			userRules: []string{BlockBegin, "||a.com^", BlockEnd, "||ads.example^", BlockBegin, "||b.com^", BlockEnd},
			block:     []string{"||tiktok.com^"},
			wantErr:   ErrBlockCorrupt,
		},
		{
			name:      "begin duplicado",
			userRules: []string{BlockBegin, BlockBegin, "||a.com^", BlockEnd},
			block:     []string{"||tiktok.com^"},
			wantErr:   ErrBlockCorrupt,
		},
		{
			name:      "bloque propuesto contiene marcador begin",
			userRules: []string{"||ads.example^"},
			block:     []string{BlockBegin},
			wantErr:   ErrBlockCorrupt,
		},
		{
			name:      "bloque propuesto contiene marcador end",
			userRules: []string{"||ads.example^"},
			block:     []string{"  " + BlockEnd + "  "},
			wantErr:   ErrBlockCorrupt,
		},
		{
			name:      "bloque propuesto contiene salto de línea",
			userRules: []string{"||ads.example^"},
			block:     []string{"||a.com^\n||b.com^"},
			wantErr:   ErrBlockCorrupt,
		},
		{
			name:      "bloque propuesto contiene retorno de carro",
			userRules: []string{"||ads.example^"},
			block:     []string{"||a.com^\r||b.com^"},
			wantErr:   ErrBlockCorrupt,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			orig := slices.Clone(tc.userRules)
			got, changed, err := MergeBlock(tc.userRules, tc.block)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, se esperaba %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("error inesperado: %v", err)
			}
			if changed != tc.wantChanged {
				t.Errorf("changed = %v, se esperaba %v", changed, tc.wantChanged)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("merged = %v, se esperaba %v", got, tc.want)
			}
			if !slices.Equal(tc.userRules, orig) {
				t.Errorf("userRules fue mutado: %v, original %v", tc.userRules, orig)
			}
		})
	}
}

func TestSyncBlock(t *testing.T) {
	t.Run("crea, es idempotente y elimina conservando reglas del usuario", func(t *testing.T) {
		var mu sync.Mutex
		rules := []string{"! regla manual", "||ads.example^"}
		postCount := 0

		c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/control/filtering/status":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(FilteringStatus{Enabled: true, UserRules: slices.Clone(rules)})
			case r.Method == http.MethodPost && r.URL.Path == "/control/filtering/set_rules":
				postCount++
				var body struct {
					Rules []string `json:"rules"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decodificando body: %v", err)
					http.Error(w, "bad json", http.StatusBadRequest)
					return
				}
				rules = body.Rules
				w.WriteHeader(http.StatusOK)
			default:
				t.Errorf("petición inesperada: %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
			}
		})

		ctx := context.Background()
		block := []string{"||tiktok.com^$client=192.168.1.10"}

		// Primera ejecución: escribe bloque nuevo al final.
		changed, err := c.SyncBlock(ctx, block)
		if err != nil || !changed {
			t.Fatalf("primera SyncBlock = (%v, %v), se esperaba (true, nil)", changed, err)
		}
		want := []string{"! regla manual", "||ads.example^", BlockBegin, "||tiktok.com^$client=192.168.1.10", BlockEnd}
		if !slices.Equal(rules, want) || postCount != 1 {
			t.Fatalf("tras crear: rules=%v postCount=%d, se esperaba %v y 1", rules, postCount, want)
		}

		// Segunda ejecución con el mismo bloque: no llama a set_rules.
		changed, err = c.SyncBlock(ctx, block)
		if err != nil || changed {
			t.Fatalf("segunda SyncBlock = (%v, %v), se esperaba (false, nil)", changed, err)
		}
		if postCount != 1 {
			t.Fatalf("segunda SyncBlock llamó a set_rules: postCount=%d", postCount)
		}

		// Bloque vacío: elimina el bloque y preserva las reglas del usuario.
		changed, err = c.SyncBlock(ctx, nil)
		if err != nil || !changed {
			t.Fatalf("tercera SyncBlock = (%v, %v), se esperaba (true, nil)", changed, err)
		}
		wantAfterClear := []string{"! regla manual", "||ads.example^"}
		if !slices.Equal(rules, wantAfterClear) || postCount != 2 {
			t.Fatalf("tras limpiar: rules=%v postCount=%d, se esperaba %v y 2", rules, postCount, wantAfterClear)
		}
	})

	t.Run("marcadores corruptos abortan sin llamar a set_rules", func(t *testing.T) {
		postCount := 0
		c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/control/filtering/status" {
				writeJSON(w, `{"enabled":true,"user_rules":["! parental-guard:begin","||youtube.com^"]}`)
				return
			}
			postCount++
			w.WriteHeader(http.StatusOK)
		})

		changed, err := c.SyncBlock(context.Background(), []string{"||tiktok.com^"})
		if !errors.Is(err, ErrBlockCorrupt) || changed {
			t.Fatalf("SyncBlock = (%v, %v), se esperaba (false, ErrBlockCorrupt)", changed, err)
		}
		if postCount != 0 {
			t.Errorf("se llamó a set_rules %d veces con marcadores corruptos", postCount)
		}
	})

	t.Run("error 500 en filtering/status no llama a set_rules", func(t *testing.T) {
		postCount := 0
		c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/control/filtering/status" {
				http.Error(w, "status down", http.StatusInternalServerError)
				return
			}
			postCount++
			w.WriteHeader(http.StatusOK)
		})

		changed, err := c.SyncBlock(context.Background(), []string{"||youtube.com^"})
		if changed {
			t.Error("changed debe ser false ante error")
		}
		assertHTTPStatus(t, err, http.StatusInternalServerError)
		if postCount != 0 {
			t.Errorf("se llamó a set_rules %d veces tras fallo en status", postCount)
		}
	})

	t.Run("error 500 en set_rules devuelve error y changed false", func(t *testing.T) {
		c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/control/filtering/status" {
				writeJSON(w, `{"enabled":true,"user_rules":["||ads.example^"]}`)
				return
			}
			http.Error(w, "write failed", http.StatusInternalServerError)
		})

		changed, err := c.SyncBlock(context.Background(), []string{"||youtube.com^"})
		if changed {
			t.Error("changed debe ser false ante error")
		}
		assertHTTPStatus(t, err, http.StatusInternalServerError)
	})
}
