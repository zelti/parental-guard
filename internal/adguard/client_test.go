package adguard

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const (
	testUser = "admin"
	testPass = "s3cret-no-filtrar"
)

// newTestClient levanta un AdGuard falso con httptest y devuelve un cliente apuntando a él.
func newTestClient(t *testing.T, h http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	c, err := New(srv.URL, testUser, testPass)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c, srv
}

func writeJSON(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, body)
}

const querylogFixture = `{
  "oldest": "2026-12-24T12:29:00Z",
  "data": [
    {
      "answer": [],
      "cached": false,
      "client": "192.168.1.20",
      "elapsedMs": "1.25",
      "question": {"class": "IN", "name": "www.youtube.com", "type": "A"},
      "reason": "FilteredBlackList",
      "status": "NOERROR",
      "time": "2026-12-24T12:30:00.123456-03:00",
      "upstream": "https://dns.example/dns-query",
      "filterId": 1
    },
    {
      "cached": true,
      "client": "192.168.1.20",
      "client_info": {"name": "pc-dev", "ids": ["192.168.1.20"], "disallowed": false},
      "elapsedMs": "0.5",
      "question": {"class": "IN", "name": "example.com", "type": "AAAA"},
      "reason": "NotFilteredNotFound",
      "status": "NOERROR",
      "time": "2026-12-24T12:29:00Z",
      "upstream": ""
    }
  ]
}`

func TestNew(t *testing.T) {
	tests := []struct {
		name     string
		baseURL  string
		wantErr  bool
		wantBase string
	}{
		{name: "URL vacía", baseURL: "", wantErr: true},
		{name: "solo espacios", baseURL: "   ", wantErr: true},
		{name: "esquema no http", baseURL: "ftp://adguard.local", wantErr: true},
		{name: "sin host", baseURL: "http://", wantErr: true},
		{name: "credenciales en la URL", baseURL: "http://admin:clave@adguard.local", wantErr: true},
		{name: "barra final se quita", baseURL: "http://adguard.local:3000/", wantBase: "http://adguard.local:3000"},
		{name: "varias barras finales", baseURL: "https://adguard.local//", wantBase: "https://adguard.local"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, err := New(tc.baseURL, testUser, testPass)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("New(%q) sin error, se esperaba error", tc.baseURL)
				}
				if strings.Contains(err.Error(), testPass) {
					t.Fatalf("el error expone la contraseña: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("New(%q): %v", tc.baseURL, err)
			}
			if c.baseURL != tc.wantBase {
				t.Fatalf("baseURL = %q, se esperaba %q", c.baseURL, tc.wantBase)
			}
		})
	}
}

func TestNewWithHTTPClient(t *testing.T) {
	hc := &http.Client{Timeout: time.Second}
	c, err := New("http://adguard.local", "", "", WithHTTPClient(hc))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.http != hc {
		t.Fatal("WithHTTPClient no reemplazó el cliente HTTP")
	}
	// Un nil no debe tirar el cliente por defecto.
	c, err = New("http://adguard.local", "", "", WithHTTPClient(nil))
	if err != nil || c.http == nil {
		t.Fatalf("WithHTTPClient(nil) dejó el cliente en estado inválido: %v", err)
	}
}

func TestQueryLog(t *testing.T) {
	older := time.Date(2026, 12, 24, 15, 0, 0, 0, time.FixedZone("UTC-3", -3*3600))

	tests := []struct {
		name      string
		params    QueryLogParams
		wantQuery url.Values
	}{
		{
			name:      "sin parámetros no envía query",
			params:    QueryLogParams{},
			wantQuery: url.Values{},
		},
		{
			name:      "limit y older_than en UTC",
			params:    QueryLogParams{OlderThan: older, Limit: 50},
			wantQuery: url.Values{"older_than": {"2026-12-24T18:00:00Z"}, "limit": {"50"}},
		},
		{
			name:      "limit cero no se envía",
			params:    QueryLogParams{Limit: 0},
			wantQuery: url.Values{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("método = %s, se esperaba GET", r.Method)
				}
				if r.URL.Path != "/control/querylog" {
					t.Errorf("ruta = %s", r.URL.Path)
				}
				if got := r.URL.Query(); !equalQuery(got, tc.wantQuery) {
					t.Errorf("query = %v, se esperaba %v", got, tc.wantQuery)
				}
				user, pass, ok := r.BasicAuth()
				if !ok || user != testUser || pass != testPass {
					t.Errorf("autenticación básica incorrecta: ok=%v user=%q", ok, user)
				}
				writeJSON(w, querylogFixture)
			})

			page, err := c.QueryLog(context.Background(), tc.params)
			if err != nil {
				t.Fatalf("QueryLog: %v", err)
			}
			if page.Oldest != "2026-12-24T12:29:00Z" {
				t.Errorf("Oldest = %q", page.Oldest)
			}
			if len(page.Data) != 2 {
				t.Fatalf("len(Data) = %d, se esperaban 2", len(page.Data))
			}
		})
	}
}

func TestQueryLogParsesEntries(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, querylogFixture)
	})

	page, err := c.QueryLog(context.Background(), QueryLogParams{})
	if err != nil {
		t.Fatalf("QueryLog: %v", err)
	}

	first := page.Data[0]
	wantTime := time.Date(2026, 12, 24, 15, 30, 0, 123456000, time.UTC)
	if !first.Time.Equal(wantTime) {
		t.Errorf("Time = %v, se esperaba %v", first.Time, wantTime)
	}
	if first.Client != "192.168.1.20" {
		t.Errorf("Client = %q", first.Client)
	}
	if first.Question != (Question{Name: "www.youtube.com", Type: "A", Class: "IN"}) {
		t.Errorf("Question = %+v", first.Question)
	}
	if first.Reason != "FilteredBlackList" || first.Status != "NOERROR" {
		t.Errorf("Reason=%q Status=%q", first.Reason, first.Status)
	}
	if first.Elapsed != 1.25 {
		t.Errorf("Elapsed = %v, se esperaba 1.25", first.Elapsed)
	}
	if first.Upstream != "https://dns.example/dns-query" {
		t.Errorf("Upstream = %q", first.Upstream)
	}
	if first.ClientInfo != nil {
		t.Errorf("ClientInfo = %+v, se esperaba nil", first.ClientInfo)
	}
	if !first.Filtered() {
		t.Error("Filtered() = false para FilteredBlackList")
	}

	second := page.Data[1]
	if !second.Cached || second.Filtered() {
		t.Errorf("segunda entrada: Cached=%v Filtered=%v", second.Cached, second.Filtered())
	}
	if second.ClientInfo == nil || second.ClientInfo.Name != "pc-dev" {
		t.Errorf("ClientInfo = %+v", second.ClientInfo)
	}
	if second.Elapsed != 0.5 {
		t.Errorf("Elapsed = %v, se esperaba 0.5", second.Elapsed)
	}
}

func TestFiltered(t *testing.T) {
	tests := []struct {
		reason string
		want   bool
	}{
		{"FilteredBlackList", true},
		{"FilteredSafeBrowsing", true},
		{"FilteredBlockedService", true},
		{"NotFilteredNotFound", false},
		{"NotFilteredWhiteList", false},
		{"Rewrite", false},
		{"", false},
	}
	for _, tc := range tests {
		if got := (QueryLogEntry{Reason: tc.reason}).Filtered(); got != tc.want {
			t.Errorf("Filtered(%q) = %v, se esperaba %v", tc.reason, got, tc.want)
		}
	}
}

func TestElapsedAcceptsNumberAndInvalid(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want float64
	}{
		{"cadena numérica", `"2.5"`, 2.5},
		{"número JSON", `3.75`, 3.75},
		{"cadena vacía", `""`, 0},
		{"null", `null`, 0},
		{"cadena inválida no rompe la entrada", `"n/a"`, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var e QueryLogEntry
			data := `{"reason":"NotFilteredNotFound","elapsedMs":` + tc.raw + `}`
			if err := json.Unmarshal([]byte(data), &e); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			if e.Elapsed != tc.want {
				t.Errorf("Elapsed = %v, se esperaba %v", e.Elapsed, tc.want)
			}
		})
	}
}

func TestBlockedServicesAll(t *testing.T) {
	const fixture = `{
	  "blocked_services": [
	    {
	      "id": "youtube",
	      "name": "YouTube",
	      "icon_svg": "PHN2Zy8+",
	      "rules": ["||youtube.com^", "||googlevideo.com^", "||ytimg.com^"]
	    },
	    {"id": "tiktok", "name": "TikTok", "icon_svg": "", "rules": ["||tiktok.com^"]}
	  ]
	}`

	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/control/blocked_services/all" {
			t.Errorf("petición inesperada: %s %s", r.Method, r.URL.Path)
		}
		writeJSON(w, fixture)
	})

	services, err := c.BlockedServicesAll(context.Background())
	if err != nil {
		t.Fatalf("BlockedServicesAll: %v", err)
	}
	if len(services) != 2 {
		t.Fatalf("len = %d, se esperaban 2", len(services))
	}
	yt := services[0]
	if yt.ID != "youtube" || yt.Name != "YouTube" || len(yt.Rules) != 3 || yt.Rules[1] != "||googlevideo.com^" {
		t.Errorf("YouTube = %+v", yt)
	}
}

func TestFilteringStatus(t *testing.T) {
	const fixture = `{
	  "enabled": true,
	  "interval": 24,
	  "filters": [{"id": 1, "enabled": true, "name": "AdGuard DNS filter", "rules_count": 100000}],
	  "whitelist_filters": [],
	  "user_rules": ["! parental-guard:begin", "||youtube.com^$client=192.168.1.20", "! parental-guard:end"]
	}`

	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/control/filtering/status" {
			t.Errorf("petición inesperada: %s %s", r.Method, r.URL.Path)
		}
		writeJSON(w, fixture)
	})

	status, err := c.FilteringStatus(context.Background())
	if err != nil {
		t.Fatalf("FilteringStatus: %v", err)
	}
	if !status.Enabled || status.Interval != 24 {
		t.Errorf("Enabled=%v Interval=%d", status.Enabled, status.Interval)
	}
	if len(status.UserRules) != 3 || status.UserRules[1] != "||youtube.com^$client=192.168.1.20" {
		t.Errorf("UserRules = %v", status.UserRules)
	}
}

func TestSetRules(t *testing.T) {
	tests := []struct {
		name     string
		rules    []string
		wantBody string
	}{
		{name: "nil se envía como lista vacía", rules: nil, wantBody: `{"rules":[]}`},
		{name: "lista vacía", rules: []string{}, wantBody: `{"rules":[]}`},
		{name: "reglas", rules: []string{"||youtube.com^"}, wantBody: `{"rules":["||youtube.com^"]}`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/control/filtering/set_rules" {
					t.Errorf("petición inesperada: %s %s", r.Method, r.URL.Path)
				}
				if ct := r.Header.Get("Content-Type"); ct != "application/json" {
					t.Errorf("Content-Type = %q", ct)
				}
				body, _ := io.ReadAll(r.Body)
				if got := strings.TrimSpace(string(body)); got != tc.wantBody {
					t.Errorf("body = %s, se esperaba %s", got, tc.wantBody)
				}
				// AdGuard responde 200 sin cuerpo útil: cualquier 2xx vale.
				w.WriteHeader(http.StatusOK)
			})

			if err := c.SetRules(context.Background(), tc.rules); err != nil {
				t.Fatalf("SetRules: %v", err)
			}
		})
	}
}

func TestSetRulesHTTPError(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "rule syntax error", http.StatusBadRequest)
	})

	err := c.SetRules(context.Background(), []string{"regla rota"})
	assertHTTPStatus(t, err, http.StatusBadRequest)
}

func TestHTTPErrorStatuses(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{"401 credenciales incorrectas", http.StatusUnauthorized, "auth required"},
		{"403 prohibido", http.StatusForbidden, "forbidden"},
		{"500 error del servidor", http.StatusInternalServerError, "boom"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, tc.body, tc.status)
			})

			_, err := c.QueryLog(context.Background(), QueryLogParams{})
			assertHTTPStatus(t, err, tc.status)

			var httpErr *HTTPError
			if errors.As(err, &httpErr) && !strings.Contains(httpErr.Body, tc.body) {
				t.Errorf("Body = %q, debería contener %q", httpErr.Body, tc.body)
			}
			if err != nil && strings.Contains(err.Error(), testPass) {
				t.Errorf("el error expone la contraseña: %v", err)
			}
		})
	}
}

func TestHTTPErrorBodyIsTruncated(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, strings.Repeat("x", 4096))
	})

	_, err := c.QueryLog(context.Background(), QueryLogParams{})
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("err = %v, se esperaba *HTTPError", err)
	}
	if len(httpErr.Body) > maxErrorBodyBytes {
		t.Errorf("len(Body) = %d, máximo %d", len(httpErr.Body), maxErrorBodyBytes)
	}
}

func TestNetworkErrors(t *testing.T) {
	t.Run("servidor cerrado", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		c, err := New(srv.URL, testUser, testPass)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		srv.Close()

		_, err = c.QueryLog(context.Background(), QueryLogParams{})
		if err == nil {
			t.Fatal("se esperaba error de red")
		}
		var httpErr *HTTPError
		if errors.As(err, &httpErr) {
			t.Errorf("un error de red no debe ser HTTPError: %v", err)
		}
		if strings.Contains(err.Error(), testPass) {
			t.Errorf("el error expone la contraseña: %v", err)
		}
	})

	t.Run("contexto cancelado", func(t *testing.T) {
		c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, querylogFixture)
		})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := c.QueryLog(ctx, QueryLogParams{})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, se esperaba context.Canceled", err)
		}
	})

	t.Run("timeout del contexto", func(t *testing.T) {
		c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		})
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		_, err := c.BlockedServicesAll(ctx)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, se esperaba context.DeadlineExceeded", err)
		}
	})
}

func TestBadResponses(t *testing.T) {
	tests := []struct {
		name        string
		contentType string
		body        string
		wantSubstr  string
	}{
		{name: "JSON truncado", contentType: "application/json", body: `{"oldest":"2026-12-24T12:29:00Z","data":[`, wantSubstr: "decodificar"},
		{name: "JSON inválido", contentType: "application/json", body: `no es json`, wantSubstr: "decodificar"},
		{name: "Content-Type HTML", contentType: "text/html", body: `{"oldest":"x","data":[]}`, wantSubstr: "Content-Type"},
		{name: "sin Content-Type", contentType: "", body: `{"oldest":"x","data":[]}`, wantSubstr: "Content-Type"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.contentType != "" {
					w.Header().Set("Content-Type", tc.contentType)
				} else {
					w.Header()["Content-Type"] = nil
				}
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, tc.body)
			})

			_, err := c.QueryLog(context.Background(), QueryLogParams{})
			if err == nil {
				t.Fatal("se esperaba error")
			}
			if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Errorf("error = %v, debería mencionar %q", err, tc.wantSubstr)
			}
			var httpErr *HTTPError
			if errors.As(err, &httpErr) {
				t.Errorf("una respuesta 200 mal formada no es HTTPError: %v", err)
			}
		})
	}
}

func TestNoAuthHeaderWithoutUser(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := r.BasicAuth(); ok {
			t.Error("se envió Authorization sin usuario configurado")
		}
		if h := r.Header.Get("Authorization"); h != "" {
			t.Errorf("Authorization = %q, se esperaba vacía", h)
		}
		writeJSON(w, `{"enabled":false,"interval":0,"user_rules":[]}`)
	}))
	t.Cleanup(srv.Close)

	c, err := New(srv.URL, "", "")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.FilteringStatus(context.Background()); err != nil {
		t.Fatalf("FilteringStatus: %v", err)
	}
}

// assertHTTPStatus comprueba que err sea un *HTTPError con el código esperado.
func assertHTTPStatus(t *testing.T, err error, want int) {
	t.Helper()
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("err = %v, se esperaba *HTTPError", err)
	}
	if httpErr.StatusCode != want {
		t.Fatalf("StatusCode = %d, se esperaba %d", httpErr.StatusCode, want)
	}
}

// equalQuery compara dos query strings ignorando el orden de las claves.
func equalQuery(a, b url.Values) bool {
	if len(a) != len(b) {
		return false
	}
	for k, av := range a {
		bv, ok := b[k]
		if !ok || len(av) != len(bv) {
			return false
		}
		for i := range av {
			if av[i] != bv[i] {
				return false
			}
		}
	}
	return true
}

func TestQuestionNameAndLegacyHost(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{"name (AdGuard actual)", `{"name":"example.com","type":"A"}`, "example.com"},
		{"host (versiones antiguas)", `{"host":"legacy.example","type":"A"}`, "legacy.example"},
		{"name tiene prioridad sobre host", `{"name":"nuevo.example","host":"viejo.example"}`, "nuevo.example"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var q Question
			if err := json.Unmarshal([]byte(tc.raw), &q); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			if q.Name != tc.want {
				t.Errorf("Name = %q, se esperaba %q", q.Name, tc.want)
			}
		})
	}
}

// Un JSON producido por -json ("elapsed_ms", "name") debe volver a decodificarse sin perder datos.
func TestQueryLogEntryJSONRoundTrip(t *testing.T) {
	orig := QueryLogEntry{
		Time:     time.Date(2026, 12, 24, 15, 30, 0, 0, time.UTC),
		Client:   "192.168.1.20",
		Question: Question{Name: "www.youtube.com", Type: "A", Class: "IN"},
		Reason:   "FilteredBlackList",
		Elapsed:  2.5,
	}
	raw, err := json.Marshal(orig)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var back QueryLogEntry
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if back.Elapsed != 2.5 {
		t.Errorf("Elapsed = %v tras ida y vuelta, se esperaba 2.5 (JSON: %s)", back.Elapsed, raw)
	}
	if back.Question.Name != "www.youtube.com" || !back.Filtered() {
		t.Errorf("entrada perdió datos: %+v", back)
	}
}

func TestClients(t *testing.T) {
	const fixture = `{
	  "clients": [
	    {"name": "Tablet de Saul", "ids": ["192.168.1.20", "aa:bb:cc:dd:ee:ff", "10.0.0.0/24", "mi-client-id"], "tags": ["x"]}
	  ],
	  "auto_clients": [{"ip": "192.168.1.30", "name": "tv-sala", "source": "ARP", "whois_info": {}}],
	  "supported_tags": ["a"]
	}`
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/control/clients" {
			t.Errorf("petición inesperada: %s %s", r.Method, r.URL.Path)
		}
		writeJSON(w, fixture)
	})
	got, err := c.Clients(context.Background())
	if err != nil {
		t.Fatalf("Clients: %v", err)
	}
	if len(got.Clients) != 1 || got.Clients[0].Name != "Tablet de Saul" || len(got.Clients[0].IDs) != 4 {
		t.Errorf("clientes = %+v", got.Clients)
	}
	if len(got.Auto) != 1 || got.Auto[0].IP != "192.168.1.30" || got.Auto[0].Name != "tv-sala" || got.Auto[0].Source != "ARP" {
		t.Errorf("auto = %+v", got.Auto)
	}
}

func TestDHCPStatus(t *testing.T) {
	const fixture = `{
	  "enabled": true,
	  "interface_name": "eth0",
	  "leases": [{"mac": "aa:bb:cc:dd:ee:01", "ip": "192.168.1.40", "hostname": "movil", "expires": "x"}],
	  "static_leases": [{"mac": "aa:bb:cc:dd:ee:02", "ip": "192.168.1.41", "hostname": "tv"}]
	}`
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/control/dhcp/status" {
			t.Errorf("petición inesperada: %s %s", r.Method, r.URL.Path)
		}
		writeJSON(w, fixture)
	})
	got, err := c.DHCPStatus(context.Background())
	if err != nil {
		t.Fatalf("DHCPStatus: %v", err)
	}
	if !got.Enabled || len(got.Leases) != 1 || got.Leases[0].Hostname != "movil" || got.Leases[0].MAC != "aa:bb:cc:dd:ee:01" ||
		len(got.StaticLeases) != 1 || got.StaticLeases[0].IP != "192.168.1.41" {
		t.Errorf("estado = %+v", got)
	}

	c2, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) { writeJSON(w, `{"enabled": false, "leases": null}`) })
	off, err := c2.DHCPStatus(context.Background())
	if err != nil || off.Enabled || len(off.Leases) != 0 {
		t.Errorf("desactivado: %+v, %v", off, err)
	}
}

func TestClientsAndDHCPErrors(t *testing.T) {
	calls := map[string]func(*Client) error{
		"Clients":    func(c *Client) error { _, err := c.Clients(context.Background()); return err },
		"DHCPStatus": func(c *Client) error { _, err := c.DHCPStatus(context.Background()); return err },
	}
	for name, call := range calls {
		c500, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "boom", 500) })
		assertHTTPStatus(t, call(c500), 500)
		cBad, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) { writeJSON(w, "{no es json") })
		if err := call(cBad); err == nil {
			t.Errorf("%s con JSON inválido debe fallar", name)
		}
	}
}
