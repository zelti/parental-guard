package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zelti/parental-guard/internal/adguard"
	"github.com/zelti/parental-guard/internal/store"
)

const (
	wizardSteps   = 4
	maxNameRunes  = 60
	minutesPerDay = 1440
)

// ServiceCatalog entrega el catálogo de servicios bloqueables (lo implementa *adguard.Client).
type ServiceCatalog interface {
	BlockedServicesAll(ctx context.Context) ([]adguard.Service, error)
}

// WithCatalog inyecta el catálogo de servicios del paso 2 del asistente.
func WithCatalog(c ServiceCatalog) Option {
	return func(s *Server) { s.catalog = c }
}

var stepTitles = [wizardSteps + 1]string{"", "Nombre", "Servicios", "Equipos", "Límites y horarios"}

// weekdays en el orden en que se muestran (lunes primero).
var weekdays = []struct {
	Day  time.Weekday
	Name string
}{
	{time.Monday, "Lunes"}, {time.Tuesday, "Martes"}, {time.Wednesday, "Miércoles"}, {time.Thursday, "Jueves"},
	{time.Friday, "Viernes"}, {time.Saturday, "Sábado"}, {time.Sunday, "Domingo"},
}

type serviceOption struct {
	ID      string
	Name    string
	Checked bool
}

type dayField struct {
	Field string
	Name  string
	Text  string
}

// deviceView es un equipo ya elegido (IP y etiqueta) en el paso 3.
type deviceView struct {
	IP    string
	Label string
}

type stepLink struct {
	N       int
	Title   string
	Current bool
}

// wizardView son los datos del formulario de un paso (los textos son los valores a mostrar en los campos).
type wizardView struct {
	Action         string
	RuleID         int64 // 0 al crear
	Step           int
	Links          []stepLink
	Name           string
	Services       []serviceOption
	Devices        []deviceView
	Known          []knownDevice
	DevicesWarning string
	PerDev         bool
	Limit          string
	MinQ           string
	Gap            string
	Days           []dayField
	Last           bool
}

// formError es un error de validación que se muestra en el formulario.
type formError struct {
	code int
	msg  string
}

func (e formError) Error() string { return e.msg }

func invalid(format string, a ...any) error {
	return formError{http.StatusUnprocessableEntity, fmt.Sprintf(format, a...)}
}

func (s *Server) newWizardView(rule store.Rule, step int) *wizardView {
	v := &wizardView{Step: step, Last: step == wizardSteps, Name: rule.Name}
	if rule.ID == 0 {
		v.Action = "/reglas/nueva"
	} else {
		v.RuleID = rule.ID
		v.Action = fmt.Sprintf("/reglas/%d/paso/%d", rule.ID, step)
		for n := 1; n <= wizardSteps; n++ {
			v.Links = append(v.Links, stepLink{N: n, Title: stepTitles[n], Current: n == step})
		}
	}
	switch step {
	case 3:
		for _, d := range rule.Devices {
			v.Devices = append(v.Devices, deviceView{IP: d.DeviceIP, Label: d.Label})
		}
		v.PerDev = rule.CountMode == store.CountModePerDevice
	case 4:
		v.Limit = ""
		if rule.DailyLimitMinutes > 0 {
			v.Limit = strconv.Itoa(rule.DailyLimitMinutes)
		}
		v.MinQ = strconv.Itoa(rule.MinQueriesPerMin)
		v.Gap = strconv.Itoa(rule.MaxGapMinutes)
		for _, wd := range weekdays {
			var parts []string
			for _, sc := range rule.Schedules {
				if sc.Weekday == wd.Day {
					parts = append(parts, formatClock(sc.StartMinute)+"-"+formatClock(sc.EndMinute))
				}
			}
			v.Days = append(v.Days, dayField{Field: "dia" + strconv.Itoa(int(wd.Day)), Name: wd.Name, Text: strings.Join(parts, ", ")})
		}
	}
	return v
}

func formatClock(min int) string { return fmt.Sprintf("%02d:%02d", min/60, min%60) }

// loadServices rellena las casillas del paso 2 con el catálogo, marcando las ids de checked.
func (s *Server) loadServices(ctx context.Context, v *wizardView, checked []string) error {
	if s.catalog == nil {
		return formError{http.StatusBadGateway, "AdGuard no está configurado (ADGUARD_URL): no se puede cargar el catálogo de servicios."}
	}
	all, err := s.catalog.BlockedServicesAll(ctx)
	if err != nil {
		s.logger.Error("no se pudo leer el catálogo de AdGuard", "error", err)
		return formError{http.StatusBadGateway, "No se pudo leer el catálogo de servicios de AdGuard. Inténtalo de nuevo."}
	}
	set := make(map[string]bool, len(checked))
	for _, id := range checked {
		set[id] = true
	}
	sort.Slice(all, func(i, j int) bool { return strings.ToLower(all[i].Name) < strings.ToLower(all[j].Name) })
	v.Services = v.Services[:0]
	for _, svc := range all {
		v.Services = append(v.Services, serviceOption{ID: svc.ID, Name: svc.Name, Checked: set[svc.ID]})
	}
	return nil
}

func (s *Server) renderWizard(w http.ResponseWriter, r *http.Request, v *wizardView, code int, msg string) {
	title := "Nueva regla"
	if v.RuleID != 0 {
		title = fmt.Sprintf("Paso %d: %s", v.Step, stepTitles[v.Step])
	}
	d := s.page(r, title)
	d.Wizard = v
	d.Error = msg
	s.render(w, "wizard", code, d)
}

// wizardFail responde a un error de un paso: de validación (se re-muestra el formulario) o interno.
func (s *Server) wizardFail(w http.ResponseWriter, r *http.Request, v *wizardView, err error) {
	var fe formError
	switch {
	case errors.As(err, &fe):
		s.renderWizard(w, r, v, fe.code, fe.msg)
	case errors.Is(err, store.ErrDuplicateName):
		s.renderWizard(w, r, v, http.StatusConflict, "Ya existe una regla con ese nombre.")
	case errors.Is(err, store.ErrInvalidInput):
		s.renderWizard(w, r, v, http.StatusUnprocessableEntity, err.Error())
	default:
		s.serverError(w, r, err)
	}
}

func (s *Server) handleWizardNewForm(w http.ResponseWriter, r *http.Request) {
	s.renderWizard(w, r, s.newWizardView(store.Rule{}, 1), http.StatusOK, "")
}

// handleWizardNew es el paso 1 al crear: guarda la regla como borrador y sigue al paso 2.
func (s *Server) handleWizardNew(w http.ResponseWriter, r *http.Request) {
	v := s.newWizardView(store.Rule{}, 1)
	if !s.parseWizardForm(w, r) {
		return
	}
	v.Name = r.PostForm.Get("nombre")
	name, err := validName(v.Name)
	if err != nil {
		s.wizardFail(w, r, v, err)
		return
	}
	rule, err := s.store.CreateRule(r.Context(), store.NewRule(name))
	if err != nil {
		s.wizardFail(w, r, v, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/reglas/%d/paso/2", rule.ID), http.StatusSeeOther)
}

func (s *Server) parseWizardForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Solicitud inválida", "Formulario inválido.")
		return false
	}
	return true
}

func validName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", invalid("El nombre no puede estar vacío.")
	}
	if utf8.RuneCountInString(name) > maxNameRunes {
		return "", invalid("El nombre no puede pasar de %d caracteres.", maxNameRunes)
	}
	return name, nil
}

func (s *Server) wizardStep(r *http.Request) (int, bool) {
	n, err := strconv.Atoi(r.PathValue("n"))
	return n, err == nil && n >= 1 && n <= wizardSteps
}

func (s *Server) handleWizardStepForm(w http.ResponseWriter, r *http.Request) {
	step, ok := s.wizardStep(r)
	if !ok {
		s.fail(w, r, http.StatusNotFound, "No encontrada", "El paso no existe.")
		return
	}
	rule, ok := s.loadRule(w, r)
	if !ok {
		return
	}
	v := s.newWizardView(rule, step)
	if step == 2 {
		if err := s.loadServices(r.Context(), v, rule.Services); err != nil {
			s.wizardFail(w, r, v, err)
			return
		}
	}
	if step == 3 {
		v.Known, v.DevicesWarning = s.loadKnownDevices(r.Context())
	}
	s.renderWizard(w, r, v, http.StatusOK, "")
}

// handleWizardStep guarda un paso (al crear o al editar) y redirige al siguiente.
func (s *Server) handleWizardStep(w http.ResponseWriter, r *http.Request) {
	step, ok := s.wizardStep(r)
	if !ok {
		s.fail(w, r, http.StatusNotFound, "No encontrada", "El paso no existe.")
		return
	}
	rule, ok := s.loadRule(w, r)
	if !ok {
		return
	}
	if !s.parseWizardForm(w, r) {
		return
	}
	v := s.newWizardView(rule, step)
	var err error
	switch step {
	case 1:
		err = s.saveName(r, rule, v)
	case 2:
		err = s.saveServices(r, rule, v)
	case 3:
		err = s.saveDevices(r, rule, v)
	case 4:
		err = s.saveLimits(r, rule, v)
	}
	if err != nil {
		if step == 3 {
			v.Known, v.DevicesWarning = s.loadKnownDevices(r.Context())
		}
		s.wizardFail(w, r, v, err)
		return
	}
	if step < wizardSteps {
		http.Redirect(w, r, fmt.Sprintf("/reglas/%d/paso/%d", rule.ID, step+1), http.StatusSeeOther)
		return
	}
	// Fin del asistente: un borrador completo pasa a desactivado para poder activarlo con el interruptor.
	if rule.Status == store.RuleStatusDraft {
		missing := 0
		if len(rule.Services) == 0 {
			missing = 2
		} else if len(rule.Devices) == 0 {
			missing = 3
		}
		if missing != 0 {
			http.Redirect(w, r, fmt.Sprintf("/reglas/%d/paso/%d", rule.ID, missing), http.StatusSeeOther)
			return
		}
		if err := s.store.SetRuleStatus(r.Context(), rule.ID, store.RuleStatusDisabled); err != nil {
			s.serverError(w, r, err)
			return
		}
	}
	http.Redirect(w, r, fmt.Sprintf("/reglas/%d", rule.ID), http.StatusSeeOther)
}

func (s *Server) saveName(r *http.Request, rule store.Rule, v *wizardView) error {
	v.Name = r.PostForm.Get("nombre")
	name, err := validName(v.Name)
	if err != nil {
		return err
	}
	rule.Name = name
	_, err = s.store.UpdateRule(r.Context(), rule)
	return err
}

func (s *Server) saveServices(r *http.Request, rule store.Rule, v *wizardView) error {
	picked := r.PostForm["servicio"]
	if err := s.loadServices(r.Context(), v, picked); err != nil {
		return err
	}
	known := make(map[string]bool, len(v.Services))
	for _, o := range v.Services {
		known[o.ID] = true
	}
	for _, id := range picked {
		if !known[id] {
			return invalid("El servicio %q no existe en el catálogo de AdGuard.", id)
		}
	}
	if len(picked) == 0 {
		return invalid("Elige al menos un servicio.")
	}
	return s.store.ReplaceRuleServices(r.Context(), rule.ID, picked)
}

func (s *Server) saveDevices(r *http.Request, rule store.Rule, v *wizardView) error {
	v.PerDev = r.PostForm.Get("modo") == string(store.CountModePerDevice)
	labels := r.PostForm["etiqueta"]
	v.Devices = nil
	for i, ip := range r.PostForm["ip"] {
		ip = strings.TrimSpace(ip)
		if ip == "" {
			continue
		}
		label := ""
		if i < len(labels) {
			label = strings.TrimSpace(labels[i])
		}
		v.Devices = append(v.Devices, deviceView{IP: ip, Label: label})
	}
	var devices []store.RuleDevice
	seen := map[netip.Addr]bool{}
	for _, d := range v.Devices {
		addr, err := netip.ParseAddr(d.IP)
		if err != nil {
			return invalid("La IP %q no es válida.", d.IP)
		}
		if seen[addr] {
			return invalid("La IP %q está repetida.", d.IP)
		}
		seen[addr] = true
		devices = append(devices, store.RuleDevice{DeviceIP: d.IP, Label: d.Label})
	}
	if len(devices) == 0 {
		return invalid("Elige al menos un equipo.")
	}
	if err := s.store.ReplaceRuleDevices(r.Context(), rule.ID, devices); err != nil {
		return err
	}
	rule.CountMode = store.CountModeShared
	if v.PerDev {
		rule.CountMode = store.CountModePerDevice
	}
	_, err := s.store.UpdateRule(r.Context(), rule)
	return err
}

func (s *Server) saveLimits(r *http.Request, rule store.Rule, v *wizardView) error {
	v.Limit = strings.TrimSpace(r.PostForm.Get("limite"))
	v.MinQ = strings.TrimSpace(r.PostForm.Get("consultas"))
	v.Gap = strings.TrimSpace(r.PostForm.Get("hueco"))
	for i := range v.Days {
		v.Days[i].Text = r.PostForm.Get(v.Days[i].Field)
	}

	limit, err := strconv.Atoi(v.Limit)
	if err != nil || limit < 1 {
		return invalid("El límite diario debe ser un número de minutos mayor que 0.")
	}
	minQ, err := strconv.Atoi(v.MinQ)
	if err != nil || minQ < 1 {
		return invalid("El mínimo de dominios distintos por minuto debe ser al menos 1.")
	}
	gap, err := strconv.Atoi(v.Gap)
	if err != nil || gap < 0 {
		return invalid("El hueco permitido debe ser 0 o más minutos.")
	}
	var schedules []store.RuleSchedule
	for i, wd := range weekdays {
		day, err := parseDaySchedule(wd.Day, v.Days[i].Text)
		if err != nil {
			return invalid("%s: %s", wd.Name, err.Error())
		}
		schedules = append(schedules, day...)
	}

	if err := s.store.ReplaceRuleSchedules(r.Context(), rule.ID, schedules); err != nil {
		return err
	}
	rule.DailyLimitMinutes, rule.MinQueriesPerMin, rule.MaxGapMinutes = limit, minQ, gap
	_, err = s.store.UpdateRule(r.Context(), rule)
	return err
}

// parseDaySchedule lee franjas "HH:MM-HH:MM" separadas por comas y comprueba que no se solapen.
func parseDaySchedule(day time.Weekday, text string) ([]store.RuleSchedule, error) {
	var out []store.RuleSchedule
	for _, part := range strings.Split(text, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		from, to, ok := strings.Cut(part, "-")
		start, err1 := parseClock(from)
		end, err2 := parseClock(to)
		if !ok || err1 != nil || err2 != nil {
			return nil, fmt.Errorf("la franja %q no tiene el formato HH:MM-HH:MM", part)
		}
		if end <= start {
			return nil, fmt.Errorf("en la franja %q el fin debe ser posterior al inicio", part)
		}
		out = append(out, store.RuleSchedule{Weekday: day, StartMinute: start, EndMinute: end})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartMinute < out[j].StartMinute })
	for i := 1; i < len(out); i++ {
		if out[i].StartMinute < out[i-1].EndMinute {
			return nil, errors.New("las franjas se solapan")
		}
	}
	return out, nil
}

// parseClock convierte "HH:MM" en minutos desde medianoche (se admite 24:00 como fin del día).
func parseClock(s string) (int, error) {
	h, m, ok := strings.Cut(strings.TrimSpace(s), ":")
	hh, err1 := strconv.Atoi(h)
	mm, err2 := strconv.Atoi(m)
	if !ok || err1 != nil || err2 != nil || hh < 0 || mm < 0 || mm > 59 {
		return 0, errors.New("hora inválida")
	}
	if total := hh*60 + mm; total <= minutesPerDay {
		return total, nil
	}
	return 0, errors.New("hora inválida")
}
