package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zelti/parental-guard/internal/config"
)

func TestRoutes(t *testing.T) {
	mux := newMux()

	tests := []struct {
		name            string
		method          string
		target          string
		wantCode        int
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
			name:            "raiz responde activo",
			method:          http.MethodGet,
			target:          "/",
			wantCode:        http.StatusOK,
			wantContentType: "text/plain",
			wantBodySubstr:  "Parental Guard activo",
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
	cfg := config.Config{
		Port:     "127.0.0.1:0",
		TimeZone: "America/Santiago",
	}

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
