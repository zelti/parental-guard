// Package adguard es un cliente mínimo de la API REST de AdGuard Home.
//
// Solo cubre lo que usa Parental Guard: leer el querylog, el catálogo de servicios bloqueables
// y las reglas personalizadas. SetRules reemplaza la lista completa de reglas; SyncBlock la usa
// para actualizar únicamente el bloque delimitado de Parental Guard.
package adguard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	defaultTimeout = 15 * time.Second
	// maxResponseBytes limita la lectura de cualquier respuesta correcta.
	maxResponseBytes = 32 << 20
	// maxErrorBodyBytes es el trozo del cuerpo de un error HTTP que se conserva en HTTPError.
	maxErrorBodyBytes = 512
)

// Client habla con una instancia de AdGuard Home. Usa autenticación HTTP básica si se le da usuario.
type Client struct {
	baseURL string
	user    string
	pass    string
	http    *http.Client
}

// Option configura un Client en New.
type Option func(*Client)

// WithHTTPClient reemplaza el *http.Client de las peticiones. Lo usan los tests; si hc es nil no hace nada.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc != nil {
			c.http = hc
		}
	}
}

// New crea un cliente para la API de AdGuard Home en baseURL (por ejemplo "http://192.168.1.10:3000").
// Si user está vacío no se envía ninguna cabecera de autenticación.
// La contraseña nunca aparece en los mensajes de error.
func New(baseURL, user, pass string, opts ...Option) (*Client, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return nil, errors.New("adguard: la URL base no puede estar vacía")
	}

	// No se repite la URL en el error: podría contener credenciales.
	u, err := url.Parse(base)
	if err != nil {
		return nil, errors.New("adguard: URL base inválida")
	}
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return nil, errors.New("adguard: la URL base debe ser http o https y tener host")
	}
	if u.User != nil {
		return nil, errors.New("adguard: no pongas credenciales en la URL base; usa ADGUARD_USER y ADGUARD_PASSWORD")
	}

	c := &Client{
		baseURL: base,
		user:    user,
		pass:    pass,
		http:    &http.Client{Timeout: defaultTimeout},
	}
	for _, opt := range opts {
		opt(c)
	}
	return c, nil
}

// HTTPError es una respuesta no 2xx de AdGuard Home. Body contiene el inicio del cuerpo, recortado.
// Con errors.As se distingue, por ejemplo, un 401 de un 500.
type HTTPError struct {
	Method     string
	Path       string
	StatusCode int
	Body       string
}

func (e *HTTPError) Error() string {
	msg := fmt.Sprintf("adguard: %s %s: respuesta HTTP %d", e.Method, e.Path, e.StatusCode)
	if e.Body != "" {
		msg += ": " + e.Body
	}
	return msg
}

// do envía una petición a path y decodifica la respuesta JSON en out.
// Si out es nil, la respuesta se descarta (cualquier 2xx es correcta).
func (c *Client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	endpoint := c.baseURL + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}

	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("adguard: codificar petición %s %s: %w", method, path, err)
		}
		payload = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, endpoint, payload)
	if err != nil {
		return fmt.Errorf("adguard: crear petición %s %s: %w", method, path, err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.user != "" {
		req.SetBasicAuth(c.user, c.pass)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("adguard: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
		return &HTTPError{
			Method:     method,
			Path:       path,
			StatusCode: resp.StatusCode,
			Body:       strings.TrimSpace(strings.ToValidUTF8(string(snippet), "")),
		}
	}

	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBytes))
		return nil
	}

	if !isJSON(resp.Header.Get("Content-Type")) {
		return fmt.Errorf("adguard: respuesta inesperada de %s %s: Content-Type %q (se esperaba application/json)",
			method, path, resp.Header.Get("Content-Type"))
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("adguard: leer respuesta de %s %s: %w", method, path, err)
	}
	if len(data) > maxResponseBytes {
		return fmt.Errorf("adguard: respuesta de %s %s demasiado grande (más de %d bytes)", method, path, maxResponseBytes)
	}

	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("adguard: decodificar respuesta de %s %s: %w", method, path, err)
	}
	return nil
}

func isJSON(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	return err == nil && mediaType == "application/json"
}

// QueryLogParams filtra la consulta a /control/querylog.
type QueryLogParams struct {
	// OlderThan pide solo entradas anteriores a este instante; se envía en UTC. El valor cero no filtra.
	OlderThan time.Time
	// Limit es el número máximo de entradas; cero deja el valor por defecto de AdGuard.
	Limit int
}

// QueryLogPage es una página del querylog.
type QueryLogPage struct {
	// Oldest es el campo "oldest" de AdGuard: la marca temporal más antigua de la respuesta.
	// Sirve como cursor: para la página siguiente se pasa como OlderThan.
	Oldest string          `json:"oldest"`
	Data   []QueryLogEntry `json:"data"`
}

// QueryLogEntry es una consulta DNS registrada por AdGuard Home.
type QueryLogEntry struct {
	Time       time.Time   `json:"time"`
	Client     string      `json:"client"`
	ClientInfo *ClientInfo `json:"client_info,omitempty"`
	Question   Question    `json:"question"`
	// Reason indica cómo se resolvió la consulta, p. ej. "NotFilteredNotFound" o "FilteredBlackList".
	Reason   string `json:"reason"`
	Status   string `json:"status"`
	Cached   bool   `json:"cached"`
	Upstream string `json:"upstream"`
	// Elapsed es el tiempo de resolución en milisegundos. AdGuard lo envía como "elapsedMs" en texto.
	Elapsed float64 `json:"elapsed_ms"`
}

// UnmarshalJSON lee "elapsedMs", que AdGuard envía como cadena numérica.
func (e *QueryLogEntry) UnmarshalJSON(data []byte) error {
	type plain QueryLogEntry // sin métodos, para no recursar
	aux := struct {
		*plain
		ElapsedMs *flexFloat `json:"elapsedMs"`
	}{plain: (*plain)(e)}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	// Solo se pisa Elapsed si vino "elapsedMs": así un JSON de -json ("elapsed_ms") no se pierde.
	if aux.ElapsedMs != nil {
		e.Elapsed = float64(*aux.ElapsedMs)
	}
	return nil
}

// Filtered indica si AdGuard bloqueó la consulta: su motivo empieza por "Filtered".
// Es la regla de PLAN.md §3: las consultas bloqueadas no cuentan como uso.
func (e QueryLogEntry) Filtered() bool {
	return strings.HasPrefix(e.Reason, "Filtered")
}

// Question es la pregunta DNS de una entrada del querylog.
type Question struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Class string `json:"class"`
}

// ClientInfo describe el cliente que hizo la consulta, según AdGuard (solo los campos que usamos).
// UnmarshalJSON lee "name" (AdGuard Home actual). Versiones antiguas usan "host": se usa como respaldo.
func (q *Question) UnmarshalJSON(data []byte) error {
	type plain Question // sin métodos, para no recursar
	aux := struct {
		*plain
		Host string `json:"host"`
	}{plain: (*plain)(q)}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if q.Name == "" {
		q.Name = aux.Host
	}
	return nil
}

type ClientInfo struct {
	Name string   `json:"name"`
	IDs  []string `json:"ids"`
}

// QueryLog lee una página del querylog (GET /control/querylog).
func (c *Client) QueryLog(ctx context.Context, p QueryLogParams) (QueryLogPage, error) {
	q := url.Values{}
	if !p.OlderThan.IsZero() {
		q.Set("older_than", p.OlderThan.UTC().Format(time.RFC3339Nano))
	}
	if p.Limit > 0 {
		q.Set("limit", strconv.Itoa(p.Limit))
	}

	var page QueryLogPage
	if err := c.do(ctx, http.MethodGet, "/control/querylog", q, nil, &page); err != nil {
		return QueryLogPage{}, err
	}
	return page, nil
}

// Service es un servicio del catálogo de AdGuard (p. ej. YouTube) con las reglas que lo bloquean.
// El icono se descarta.
type Service struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	Rules []string `json:"rules"`
}

// BlockedServicesAll devuelve el catálogo de servicios bloqueables (GET /control/blocked_services/all).
func (c *Client) BlockedServicesAll(ctx context.Context) ([]Service, error) {
	var resp struct {
		Services []Service `json:"blocked_services"`
	}
	if err := c.do(ctx, http.MethodGet, "/control/blocked_services/all", nil, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Services, nil
}

// PersistentClient es un cliente configurado a mano en AdGuard. Sus ids pueden ser IP, MAC, CIDR o ClientID.
type PersistentClient struct {
	Name string   `json:"name"`
	IDs  []string `json:"ids"`
}

// AutoClient es un cliente que AdGuard detectó solo (por DHCP, ARP, rDNS...).
type AutoClient struct {
	IP     string `json:"ip"`
	Name   string `json:"name"`
	Source string `json:"source"`
}

// ClientsList es la respuesta de GET /control/clients.
type ClientsList struct {
	Clients []PersistentClient `json:"clients"`
	Auto    []AutoClient       `json:"auto_clients"`
}

// Clients lee los clientes conocidos de AdGuard (GET /control/clients). Solo lectura.
func (c *Client) Clients(ctx context.Context) (ClientsList, error) {
	var list ClientsList
	if err := c.do(ctx, http.MethodGet, "/control/clients", nil, nil, &list); err != nil {
		return ClientsList{}, err
	}
	return list, nil
}

// DHCPLease es una concesión del servidor DHCP de AdGuard.
type DHCPLease struct {
	MAC      string `json:"mac"`
	IP       string `json:"ip"`
	Hostname string `json:"hostname"`
}

// DHCPStatus es la respuesta de GET /control/dhcp/status (solo los campos que usamos).
type DHCPStatus struct {
	Enabled      bool        `json:"enabled"`
	Leases       []DHCPLease `json:"leases"`
	StaticLeases []DHCPLease `json:"static_leases"`
}

// DHCPStatus lee el estado del servidor DHCP de AdGuard y sus concesiones. Solo lectura.
func (c *Client) DHCPStatus(ctx context.Context) (DHCPStatus, error) {
	var st DHCPStatus
	if err := c.do(ctx, http.MethodGet, "/control/dhcp/status", nil, nil, &st); err != nil {
		return DHCPStatus{}, err
	}
	return st, nil
}

// FilteringStatus es el estado del filtrado de AdGuard (GET /control/filtering/status).
type FilteringStatus struct {
	Enabled   bool     `json:"enabled"`
	Interval  int      `json:"interval"`
	UserRules []string `json:"user_rules"`
}

// FilteringStatus lee el estado del filtrado y las reglas personalizadas.
func (c *Client) FilteringStatus(ctx context.Context) (FilteringStatus, error) {
	var status FilteringStatus
	if err := c.do(ctx, http.MethodGet, "/control/filtering/status", nil, nil, &status); err != nil {
		return FilteringStatus{}, err
	}
	return status, nil
}

// SetRules REEMPLAZA la lista completa de reglas personalizadas (POST /control/filtering/set_rules).
//
// Es destructiva: cualquier regla que no esté en rules se pierde, también las del usuario.
// Quien la use debe leer las reglas actuales con FilteringStatus, cambiar solo su bloque y
// luego llamar a SetRules con la lista entera. Un rules nil se envía como lista vacía,
// que borra todas las reglas.
func (c *Client) SetRules(ctx context.Context, rules []string) error {
	if rules == nil {
		rules = []string{}
	}
	body := struct {
		Rules []string `json:"rules"`
	}{Rules: rules}
	return c.do(ctx, http.MethodPost, "/control/filtering/set_rules", nil, body, nil)
}

// flexFloat acepta un número JSON o una cadena numérica. Una cadena vacía o inválida vale 0,
// porque el tiempo de resolución es informativo y no debe romper la página entera.
type flexFloat float64

func (f *flexFloat) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if err := json.Unmarshal(data, &str); err != nil {
			return err
		}
		s = strings.TrimSpace(str)
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		*f = 0
		return nil
	}
	*f = flexFloat(v)
	return nil
}
