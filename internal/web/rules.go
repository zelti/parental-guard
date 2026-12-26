package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/zelti/parental-guard/internal/config"
	"github.com/zelti/parental-guard/internal/store"
)

// locationOf devuelve la zona horaria de la configuración; si no hay, la carga por nombre o usa UTC.
func locationOf(cfg config.Config) *time.Location {
	if cfg.Location != nil {
		return cfg.Location
	}
	if loc, err := time.LoadLocation(cfg.TimeZone); err == nil {
		return loc
	}
	return time.UTC
}

// today devuelve la fecha de hoy (YYYY-MM-DD) en la zona horaria configurada.
func (s *Server) today() string {
	return s.now().In(s.loc).Format("2006-01-02")
}

// bucketView es una bolsa de tiempo del día (compartida o de un equipo) lista para mostrar.
type bucketView struct {
	DeviceIP  string // vacío en modo compartido
	Label     string
	Used      int
	Base      int
	Extra     int
	Allowed   int
	Remaining int
	Blocked   bool
}

// bucketViews combina la regla con el consumo y los ajustes del día: una bolsa en modo
// compartido, o una por cada equipo de la regla (con o sin fila de consumo).
func bucketViews(rule store.Rule, usage []store.DailyUsage, adjs []store.DailyAdjustment) []bucketView {
	used := make(map[string]int, len(usage))
	for _, u := range usage {
		used[u.DeviceIP] = u.UsedMinutes
	}
	adj := make(map[string]store.DailyAdjustment, len(adjs))
	for _, a := range adjs {
		adj[a.DeviceIP] = a
	}
	build := func(ip, label string) bucketView {
		a := adj[ip]
		usedMin := used[ip]
		allowed := a.EffectiveLimit(rule.DailyLimitMinutes)
		return bucketView{
			DeviceIP:  ip,
			Label:     label,
			Used:      usedMin,
			Base:      rule.DailyLimitMinutes,
			Extra:     a.ExtraMinutes,
			Allowed:   allowed,
			Remaining: max(0, allowed-usedMin),
			Blocked:   a.BlockedNow,
		}
	}
	if rule.CountMode != store.CountModePerDevice {
		return []bucketView{build(store.SharedDeviceIP, "Todos los equipos")}
	}
	views := make([]bucketView, 0, len(rule.Devices))
	for _, d := range rule.Devices {
		label := d.DeviceIP
		if d.Label != "" {
			label = d.Label + " (" + d.DeviceIP + ")"
		}
		views = append(views, build(d.DeviceIP, label))
	}
	return views
}

func (s *Server) ruleBuckets(r *http.Request, rule store.Rule) ([]bucketView, error) {
	date := s.today()
	usage, err := s.store.ListDailyUsage(r.Context(), rule.ID, date)
	if err != nil {
		return nil, err
	}
	adjs, err := s.store.ListDailyAdjustments(r.Context(), rule.ID, date)
	if err != nil {
		return nil, err
	}
	return bucketViews(rule, usage, adjs), nil
}

// ruleRow es una fila de la tabla de reglas.
type ruleRow struct {
	ID          int64
	Name        string
	StatusText  string
	Active      bool
	Draft       bool
	NextStatus  store.RuleStatus
	ModeText    string
	Consumption string
}

// ruleDetail son los datos de la página de una regla.
type ruleDetail struct {
	ID         int64
	Name       string
	StatusText string
	ModeText   string
	Services   []string
	Buckets    []bucketView
}

func statusText(st store.RuleStatus) string {
	switch st {
	case store.RuleStatusActive:
		return "Activa"
	case store.RuleStatusDisabled:
		return "Desactivada"
	default:
		return "Borrador"
	}
}

func modeText(m store.CountMode) string {
	if m == store.CountModePerDevice {
		return "Por equipo"
	}
	return "Compartido"
}

// consumption resume el consumo del día: en modo por equipo, el de la bolsa más gastada.
func consumption(rule store.Rule, buckets []bucketView) string {
	if rule.Status == store.RuleStatusDraft && rule.DailyLimitMinutes == 0 {
		return "—"
	}
	if len(buckets) == 0 {
		return "Sin equipos"
	}
	top := buckets[0]
	for _, b := range buckets[1:] {
		if b.Used > top.Used {
			top = b
		}
	}
	text := fmt.Sprintf("%d / %d min", top.Used, top.Allowed)
	if rule.CountMode == store.CountModePerDevice {
		text += " (mayor consumo)"
	}
	return text
}

func (s *Server) page(r *http.Request, title string) pageData {
	return pageData{Title: title, LoggedIn: true, User: s.adminUser}
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, code int, title, msg string) {
	d := s.page(r, title)
	d.Error = msg
	s.render(w, "error", code, d)
}

func (s *Server) serverError(w http.ResponseWriter, r *http.Request, err error) {
	s.logger.Error("error en la petición", "ruta", r.URL.Path, "error", err)
	s.fail(w, r, http.StatusInternalServerError, "Error", "Error interno. Inténtalo de nuevo.")
}

// loadRule lee la regla de la ruta; si no existe responde 404 y devuelve false.
func (s *Server) loadRule(w http.ResponseWriter, r *http.Request) (store.Rule, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil && id > 0 {
		var rule store.Rule
		rule, err = s.store.GetRule(r.Context(), id)
		if err == nil {
			return rule, true
		}
		if !errors.Is(err, store.ErrNotFound) {
			s.serverError(w, r, err)
			return store.Rule{}, false
		}
	}
	s.fail(w, r, http.StatusNotFound, "No encontrada", "La regla no existe.")
	return store.Rule{}, false
}

func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	rules, err := s.store.ListRules(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	data := s.page(r, "Inicio")
	for _, rule := range rules {
		buckets, err := s.ruleBuckets(r, rule)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		next := store.RuleStatusDisabled
		if rule.Status == store.RuleStatusDisabled {
			next = store.RuleStatusActive
		}
		data.Rows = append(data.Rows, ruleRow{
			ID:          rule.ID,
			Name:        rule.Name,
			StatusText:  statusText(rule.Status),
			Active:      rule.Status == store.RuleStatusActive,
			Draft:       rule.Status == store.RuleStatusDraft,
			NextStatus:  next,
			ModeText:    modeText(rule.CountMode),
			Consumption: consumption(rule, buckets),
		})
	}
	s.render(w, "home", http.StatusOK, data)
}

// syncBlocks aplica los cambios en AdGuard de forma best-effort: si falla se registra
// y el siguiente tick del worker volverá a intentarlo.
func (s *Server) syncBlocks(ctx context.Context) {
	if s.enforcer == nil {
		return
	}
	if err := s.enforcer.Sync(ctx, s.now()); err != nil {
		s.logger.Warn("no se pudieron sincronizar los bloqueos en AdGuard; se reintentará en el siguiente tick", "error", err)
	}
}

// handleRuleStatus activa o desactiva una regla y sincroniza los bloqueos en AdGuard.
func (s *Server) handleRuleStatus(w http.ResponseWriter, r *http.Request) {
	rule, ok := s.loadRule(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Solicitud inválida", "Formulario inválido.")
		return
	}
	status := store.RuleStatus(r.PostForm.Get("estado"))
	if status != store.RuleStatusActive && status != store.RuleStatusDisabled {
		s.fail(w, r, http.StatusBadRequest, "Solicitud inválida", "Estado desconocido.")
		return
	}
	if rule.Status == store.RuleStatusDraft {
		s.fail(w, r, http.StatusConflict, "Regla en borrador", "Una regla en borrador no se puede activar hasta completarla.")
		return
	}
	if err := s.store.SetRuleStatus(r.Context(), rule.ID, status); err != nil {
		s.serverError(w, r, err)
		return
	}
	s.syncBlocks(r.Context())
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleRuleDetail(w http.ResponseWriter, r *http.Request) {
	rule, ok := s.loadRule(w, r)
	if !ok {
		return
	}
	buckets, err := s.ruleBuckets(r, rule)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	data := s.page(r, rule.Name)
	data.Rule = &ruleDetail{
		ID:         rule.ID,
		Name:       rule.Name,
		StatusText: statusText(rule.Status),
		ModeText:   modeText(rule.CountMode),
		Services:   rule.Services,
		Buckets:    buckets,
	}
	s.render(w, "rule", http.StatusOK, data)
}

// handleRuleAdjust aplica un botón del día (+15/+30/+60, Bloquear ya, Quitar ajustes) a una bolsa.
func (s *Server) handleRuleAdjust(w http.ResponseWriter, r *http.Request) {
	rule, ok := s.loadRule(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Solicitud inválida", "Formulario inválido.")
		return
	}
	ip := r.PostForm.Get("equipo")
	if !bucketBelongs(rule, ip) {
		s.fail(w, r, http.StatusBadRequest, "Solicitud inválida", "El equipo no pertenece a la regla.")
		return
	}

	date := s.today()
	ctx := r.Context()
	var err error
	switch accion := r.PostForm.Get("accion"); accion {
	case "mas15":
		_, err = s.store.AddDailyExtraMinutes(ctx, rule.ID, date, ip, 15)
	case "mas30":
		_, err = s.store.AddDailyExtraMinutes(ctx, rule.ID, date, ip, 30)
	case "mas60":
		_, err = s.store.AddDailyExtraMinutes(ctx, rule.ID, date, ip, 60)
	case "bloquear":
		_, err = s.store.BlockDailyNow(ctx, rule.ID, date, ip)
	case "quitar":
		err = s.store.ClearDailyAdjustment(ctx, rule.ID, date, ip)
	default:
		s.fail(w, r, http.StatusBadRequest, "Solicitud inválida", "Acción desconocida.")
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.syncBlocks(ctx)
	http.Redirect(w, r, "/reglas/"+strconv.FormatInt(rule.ID, 10), http.StatusSeeOther)
}

// bucketBelongs comprueba que la IP es la bolsa compartida o un equipo de la regla.
func bucketBelongs(rule store.Rule, ip string) bool {
	if rule.CountMode != store.CountModePerDevice {
		return ip == store.SharedDeviceIP
	}
	for _, d := range rule.Devices {
		if d.DeviceIP == ip {
			return true
		}
	}
	return false
}
