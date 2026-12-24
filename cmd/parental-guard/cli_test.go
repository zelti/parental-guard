package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zelti/parental-guard/internal/adguard"
	"github.com/zelti/parental-guard/internal/config"
)

const cliPassword = "clave-no-filtrar-123"

// fakeReader es un querylogReader sin red.
type fakeReader struct {
	page    adguard.QueryLogPage
	err     error
	gotOpts adguard.QueryLogParams
}

func (f *fakeReader) QueryLog(_ context.Context, p adguard.QueryLogParams) (adguard.QueryLogPage, error) {
	f.gotOpts = p
	return f.page, f.err
}

// santiago simula America/Santiago en verano (UTC-3) sin depender de tzdata del sistema.
var santiago = time.FixedZone("UTC-3", -3*3600)

func samplePage() adguard.QueryLogPage {
	return adguard.QueryLogPage{
		Oldest: "2026-12-24T15:29:00Z",
		Data: []adguard.QueryLogEntry{
			{
				Time:     time.Date(2026, 12, 24, 15, 30, 5, 0, time.UTC),
				Client:   "192.168.1.20",
				Question: adguard.Question{Name: "www.youtube.com", Type: "A", Class: "IN"},
				Reason:   "FilteredBlackList",
				Status:   "NOERROR",
				Elapsed:  1.25,
			},
			{
				Time:     time.Date(2026, 12, 24, 15, 29, 0, 0, time.UTC),
				Client:   "192.168.1.21",
				Question: adguard.Question{Name: "example.com", Type: "AAAA", Class: "IN"},
				Reason:   "NotFilteredNotFound",
				Status:   "NOERROR",
				Cached:   true,
			},
		},
	}
}

func TestPrintQuerylogTable(t *testing.T) {
	reader := &fakeReader{page: samplePage()}
	var out bytes.Buffer

	opts := querylogOptions{limit: 5}
	if err := printQuerylog(context.Background(), reader, santiago, opts, &out); err != nil {
		t.Fatalf("printQuerylog: %v", err)
	}

	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("líneas = %d, se esperaban 3 (cabecera + 2 filas):\n%s", len(lines), out.String())
	}

	header := strings.Fields(lines[0])
	if strings.Join(header, " ") != "HORA CLIENTE DOMINIO TIPO MOTIVO" {
		t.Errorf("cabecera = %q", lines[0])
	}

	// 15:30:05 UTC son las 12:30:05 en UTC-3: la hora se muestra en la zona configurada.
	wantFirst := []string{"2026-12-24", "12:30:05", "192.168.1.20", "www.youtube.com", "A", "FilteredBlackList"}
	if got := strings.Fields(lines[1]); strings.Join(got, "|") != strings.Join(wantFirst, "|") {
		t.Errorf("fila 1 = %v, se esperaba %v", got, wantFirst)
	}
	if !strings.Contains(lines[2], "12:29:00") {
		t.Errorf("fila 2 = %q, la hora debería ser 12:29:00 en UTC-3", lines[2])
	}
	if reader.gotOpts.Limit != 5 || !reader.gotOpts.OlderThan.IsZero() {
		t.Errorf("opciones enviadas = %+v", reader.gotOpts)
	}
}

func TestPrintQuerylogOlderThanIsPassed(t *testing.T) {
	reader := &fakeReader{}
	older := time.Date(2026, 12, 24, 12, 0, 0, 0, santiago)

	var out bytes.Buffer
	if err := printQuerylog(context.Background(), reader, santiago, querylogOptions{limit: 20, olderThan: older}, &out); err != nil {
		t.Fatalf("printQuerylog: %v", err)
	}
	if !reader.gotOpts.OlderThan.Equal(older) || reader.gotOpts.Limit != 20 {
		t.Errorf("opciones enviadas = %+v", reader.gotOpts)
	}
}

func TestPrintQuerylogSanitizesCells(t *testing.T) {
	page := adguard.QueryLogPage{Data: []adguard.QueryLogEntry{{
		Time:     time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC),
		Client:   "192.168.1.20",
		Question: adguard.Question{Name: "raro\tdominio\nmalo", Type: "A"},
		Reason:   "NotFilteredNotFound",
	}}}
	var out bytes.Buffer
	if err := printQuerylog(context.Background(), &fakeReader{page: page}, santiago, querylogOptions{limit: 1}, &out); err != nil {
		t.Fatalf("printQuerylog: %v", err)
	}
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("un valor con saltos rompió la tabla:\n%s", out.String())
	}
	if !strings.Contains(lines[1], "raro dominio malo") {
		t.Errorf("fila = %q, el dominio debería estar saneado", lines[1])
	}
}

func TestPrintQuerylogJSON(t *testing.T) {
	reader := &fakeReader{page: samplePage()}
	var out bytes.Buffer

	if err := printQuerylog(context.Background(), reader, santiago, querylogOptions{limit: 20, asJSON: true}, &out); err != nil {
		t.Fatalf("printQuerylog: %v", err)
	}

	var entries []map[string]any
	if err := json.Unmarshal(out.Bytes(), &entries); err != nil {
		t.Fatalf("la salida no es JSON válido: %v\n%s", err, out.String())
	}
	if len(entries) != 2 {
		t.Fatalf("entradas = %d, se esperaban 2", len(entries))
	}
	if entries[0]["reason"] != "FilteredBlackList" || entries[0]["elapsed_ms"] != 1.25 {
		t.Errorf("entrada 0 = %v", entries[0])
	}
	if strings.Contains(out.String(), "HORA") {
		t.Error("la salida JSON no debe incluir la cabecera de la tabla")
	}
}

func TestPrintQuerylogJSONEmptyIsArray(t *testing.T) {
	var out bytes.Buffer
	if err := printQuerylog(context.Background(), &fakeReader{}, santiago, querylogOptions{limit: 20, asJSON: true}, &out); err != nil {
		t.Fatalf("printQuerylog: %v", err)
	}
	if got := strings.TrimSpace(out.String()); got != "[]" {
		t.Errorf("salida = %q, se esperaba []", got)
	}
}

func TestPrintQuerylogReaderError(t *testing.T) {
	wantErr := errors.New("adguard caído")
	var out bytes.Buffer
	err := printQuerylog(context.Background(), &fakeReader{err: wantErr}, santiago, querylogOptions{limit: 20}, &out)
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, se esperaba %v", err, wantErr)
	}
	if out.Len() != 0 {
		t.Errorf("con error no debe escribir nada, escribió %q", out.String())
	}
}

func TestParseQuerylogArgs(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr error // nil = no se comprueba el error concreto
		wantAny bool  // true = debe haber error (cualquiera)
		check   func(t *testing.T, o querylogOptions)
	}{
		{
			name: "valores por defecto",
			args: nil,
			check: func(t *testing.T, o querylogOptions) {
				if o.limit != 20 || o.asJSON || !o.olderThan.IsZero() {
					t.Errorf("opciones por defecto = %+v", o)
				}
			},
		},
		{
			name: "limit, older-than y json",
			args: []string{"-limit", "7", "-older-than", "2026-12-24T12:00:00-03:00", "-json"},
			check: func(t *testing.T, o querylogOptions) {
				if o.limit != 7 || !o.asJSON {
					t.Errorf("opciones = %+v", o)
				}
				if !o.olderThan.Equal(time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)) {
					t.Errorf("olderThan = %v", o.olderThan)
				}
			},
		},
		{name: "flag desconocida", args: []string{"-foo"}, wantAny: true},
		{name: "limit no numérico", args: []string{"-limit", "abc"}, wantAny: true},
		{name: "limit cero", args: []string{"-limit", "0"}, wantAny: true},
		{name: "limit negativo", args: []string{"-limit", "-3"}, wantAny: true},
		{name: "older-than no RFC3339", args: []string{"-older-than", "ayer"}, wantAny: true},
		{name: "argumento posicional", args: []string{"algo"}, wantAny: true},
		{name: "ayuda", args: []string{"-h"}, wantErr: flag.ErrHelp},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			opts, err := parseQuerylogArgs(tc.args, &stderr)
			switch {
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, se esperaba %v", err, tc.wantErr)
				}
			case tc.wantAny:
				if err == nil {
					t.Fatal("se esperaba error")
				}
			default:
				if err != nil {
					t.Fatalf("parseQuerylogArgs: %v", err)
				}
				tc.check(t, opts)
			}
		})
	}
}

func TestRunQuerylogCommandWithoutURL(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runQuerylogCommand(context.Background(), config.Config{Location: santiago}, nil, &stdout, &stderr)

	if code != 1 {
		t.Fatalf("código = %d, se esperaba 1", code)
	}
	if !strings.Contains(stderr.String(), "ADGUARD_URL") {
		t.Errorf("stderr = %q, debería nombrar ADGUARD_URL", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, debería estar vacío", stdout.String())
	}
}

func TestRunQuerylogCommandHelpWithoutURL(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runQuerylogCommand(context.Background(), config.Config{Location: santiago}, []string{"-h"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("código = %d, se esperaba 0 con -h", code)
	}
}

func TestRunQuerylogCommandInvalidFlagCode(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runQuerylogCommand(context.Background(), config.Config{Location: santiago}, []string{"-limit", "x"}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("código = %d, se esperaba 2", code)
	}
}

func TestRunQuerylogCommandEndToEnd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/control/querylog" {
			t.Errorf("ruta = %s", r.URL.Path)
		}
		if got := r.URL.Query().Get("limit"); got != "3" {
			t.Errorf("limit = %q, se esperaba 3", got)
		}
		if u, p, ok := r.BasicAuth(); !ok || u != "admin" || p != cliPassword {
			t.Errorf("credenciales incorrectas: ok=%v user=%q", ok, u)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"oldest":"2026-12-24T15:29:00Z","data":[{"client":"192.168.1.20","elapsedMs":"1","question":{"host":"www.youtube.com","type":"A","class":"IN"},"reason":"FilteredBlackList","time":"2026-12-24T15:30:00Z"}]}`)
	}))
	t.Cleanup(srv.Close)

	cfg := config.Config{
		AdGuardURL:      srv.URL,
		AdGuardUser:     "admin",
		AdGuardPassword: cliPassword,
		Location:        santiago,
	}

	var stdout, stderr bytes.Buffer
	code := runQuerylogCommand(context.Background(), cfg, []string{"-limit", "3"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("código = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "www.youtube.com") || !strings.Contains(stdout.String(), "12:30:00") {
		t.Errorf("stdout = %q", stdout.String())
	}
}

func TestRunQuerylogCommandAuthErrorDoesNotLeakPassword(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)

	cfg := config.Config{AdGuardURL: srv.URL, AdGuardUser: "admin", AdGuardPassword: cliPassword, Location: santiago}

	var stdout, stderr bytes.Buffer
	code := runQuerylogCommand(context.Background(), cfg, nil, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("código = %d, se esperaba 1", code)
	}
	if !strings.Contains(stderr.String(), "401") {
		t.Errorf("stderr = %q, debería mencionar el 401", stderr.String())
	}
	if strings.Contains(stderr.String(), cliPassword) || strings.Contains(stdout.String(), cliPassword) {
		t.Error("la contraseña apareció en la salida")
	}
}
