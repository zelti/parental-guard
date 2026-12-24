package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/zelti/parental-guard/internal/config"
	"github.com/zelti/parental-guard/internal/store"
	"github.com/zelti/parental-guard/internal/web"
)

func testConfig() config.Config {
	return config.Config{
		Port:          "127.0.0.1:0",
		TimeZone:      "America/Santiago",
		AdminUser:     "admin",
		AdminPassword: "clave-de-prueba",
	}
}

func TestRoutes(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("store.Open() devolvió error: %v", err)
	}
	defer st.Close()
	site, err := web.New(testConfig(), slog.New(slog.NewTextHandler(io.Discard, nil)), st, web.WithBcryptCost(bcrypt.MinCost))
	if err != nil {
		t.Fatalf("web.New() devolvió error: %v", err)
	}
	mux := newServer(testConfig(), site.Handler()).Handler

	tests := []struct {
		name            string
		method          string
		target          string
		wantCode        int
		wantLocation    string
		wantContentType string
		wantBodySubstr  string
	}{
		{
			name:            "healthz responde ok",
			method:          http.MethodGet,
			target:          "/healthz",
			wantCode:        http.StatusOK,
			wantContentType: "application/json",
			wantBodySubstr:  `"status":"ok"`,
		},
		{
			name:         "raiz sin sesion redirige al login",
			method:       http.MethodGet,
			target:       "/",
			wantCode:     http.StatusSeeOther,
			wantLocation: "/login",
		},
		{
			name:     "metodo no permitido en healthz",
			method:   http.MethodPost,
			target:   "/healthz",
			wantCode: http.StatusMethodNotAllowed,
		},
		{
			name:     "ruta inexistente devuelve 404",
			method:   http.MethodGet,
			target:   "/no-existe",
			wantCode: http.StatusNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.target, nil)
			rec := httptest.NewRecorder()

			mux.ServeHTTP(rec, req)

			res := rec.Result()
			defer res.Body.Close()

			if res.StatusCode != tc.wantCode {
				t.Fatalf("código HTTP = %d, esperaba %d", res.StatusCode, tc.wantCode)
			}

			if tc.wantLocation != "" {
				if got := res.Header.Get("Location"); got != tc.wantLocation {
					t.Errorf("Location = %q, esperaba %q", got, tc.wantLocation)
				}
			}

			if tc.wantContentType != "" {
				ct := res.Header.Get("Content-Type")
				if !strings.Contains(ct, tc.wantContentType) {
					t.Errorf("Content-Type = %q, esperaba contener %q", ct, tc.wantContentType)
				}
			}

			if tc.wantBodySubstr != "" {
				body, err := io.ReadAll(res.Body)
				if err != nil {
					t.Fatalf("error leyendo cuerpo: %v", err)
				}
				if !strings.Contains(string(body), tc.wantBodySubstr) {
					t.Errorf("cuerpo = %q, esperaba contener %q", string(body), tc.wantBodySubstr)
				}
			}
		})
	}
}

func TestRunGracefulShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := testConfig()
	cfg.DBPath = filepath.Join(t.TempDir(), "test.db")

	done := make(chan error, 1)
	go func() {
		done <- run(ctx, cfg, logger)
	}()

	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run() devolvió error tras cancelación: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("run() tardó demasiado en detenerse tras cancelar el contexto")
	}
}
