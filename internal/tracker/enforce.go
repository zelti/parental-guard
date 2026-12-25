package tracker

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zelti/parental-guard/internal/adguard"
	"github.com/zelti/parental-guard/internal/store"
)

// Blocker es la parte de AdGuard que usa Enforcer para leer el catálogo y aplicar bloqueos.
type Blocker interface {
	BlockedServicesAll(ctx context.Context) ([]adguard.Service, error)
	SyncBlock(ctx context.Context, block []string) (bool, error)
}

// EnforcerStore es la parte de la base de datos que necesita Enforcer.
type EnforcerStore interface {
	ListRulesByStatus(ctx context.Context, status store.RuleStatus) ([]store.Rule, error)
	ListDailyUsage(ctx context.Context, ruleID int64, usageDate string) ([]store.DailyUsage, error)
	ListDailyAdjustments(ctx context.Context, ruleID int64, usageDate string) ([]store.DailyAdjustment, error)
}

// Enforcer calcula el conjunto completo de reglas de bloqueo activas y lo sincroniza en AdGuard.
type Enforcer struct {
	mu      sync.Mutex
	blocker Blocker
	st      EnforcerStore
	loc     *time.Location
	logger  *slog.Logger

	services  map[string][]string
	catalogAt time.Time
}

// NewEnforcer crea un Enforcer. Si loc o logger son nil usa UTC y un logger silencioso.
func NewEnforcer(blocker Blocker, st EnforcerStore, loc *time.Location, logger *slog.Logger) *Enforcer {
	if loc == nil {
		loc = time.UTC
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Enforcer{
		blocker: blocker,
		st:      st,
		loc:     loc,
		logger:  logger,
	}
}

type ruleBlock struct {
	services []string
	all      bool
	ips      []string
}

type domainTarget struct {
	all bool
	ips map[string]bool
}

// Sync recalcula todas las reglas activas que deben bloquearse en now y reemplaza de forma
// idempotente el bloque de Parental Guard en AdGuard Home.
func (e *Enforcer) Sync(ctx context.Context, now time.Time) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}

	localNow := now.In(e.loc)
	today := localNow.Format("2006-01-02")

	rules, err := e.st.ListRulesByStatus(ctx, store.RuleStatusActive)
	if err != nil {
		return fmt.Errorf("listando reglas activas: %w", err)
	}

	var blocked []ruleBlock
	for _, r := range rules {
		if len(r.Services) == 0 {
			continue
		}
		blockAll, ips, err := e.evalRule(ctx, r, today, localNow)
		if err != nil {
			return err
		}
		if blockAll || len(ips) > 0 {
			blocked = append(blocked, ruleBlock{services: r.Services, all: blockAll, ips: ips})
		}
	}

	// Sin bloqueos activos se limpia el bloque aunque el catálogo no esté disponible.
	if len(blocked) == 0 {
		_, err := e.blocker.SyncBlock(ctx, nil)
		return err
	}

	if err := e.refreshCatalog(ctx, now); err != nil {
		return err
	}

	lines := e.buildLines(blocked)
	_, err = e.blocker.SyncBlock(ctx, lines)
	return err
}

func (e *Enforcer) evalRule(ctx context.Context, r store.Rule, today string, localNow time.Time) (bool, []string, error) {
	if !allowedAt(r.Schedules, localNow) {
		if len(r.Devices) == 0 {
			return true, nil, nil
		}
		ips := make([]string, 0, len(r.Devices))
		for _, d := range r.Devices {
			ips = append(ips, d.DeviceIP)
		}
		return false, ips, nil
	}

	usage, err := e.st.ListDailyUsage(ctx, r.ID, today)
	if err != nil {
		return false, nil, fmt.Errorf("listando consumo diario de regla %d: %w", r.ID, err)
	}
	adjs, err := e.st.ListDailyAdjustments(ctx, r.ID, today)
	if err != nil {
		return false, nil, fmt.Errorf("listando ajustes diarios de regla %d: %w", r.ID, err)
	}

	used := make(map[string]int, len(usage))
	for _, u := range usage {
		used[u.DeviceIP] = u.UsedMinutes
	}
	adj := make(map[string]store.DailyAdjustment, len(adjs))
	for _, a := range adjs {
		adj[a.DeviceIP] = a
	}

	isBlocked := func(ip string) bool {
		a := adj[ip]
		return a.BlockedNow || used[ip] >= a.EffectiveLimit(r.DailyLimitMinutes)
	}

	if r.CountMode != store.CountModePerDevice {
		if !isBlocked(store.SharedDeviceIP) {
			return false, nil, nil
		}
		if len(r.Devices) == 0 {
			return true, nil, nil
		}
		ips := make([]string, 0, len(r.Devices))
		for _, d := range r.Devices {
			ips = append(ips, d.DeviceIP)
		}
		return false, ips, nil
	}

	var ips []string
	if len(r.Devices) > 0 {
		for _, d := range r.Devices {
			if isBlocked(d.DeviceIP) {
				ips = append(ips, d.DeviceIP)
			}
		}
		return false, ips, nil
	}

	seen := map[string]bool{}
	for ip := range used {
		seen[ip] = true
	}
	for ip := range adj {
		seen[ip] = true
	}
	for ip := range seen {
		if isBlocked(ip) {
			ips = append(ips, ip)
		}
	}
	return false, ips, nil
}

// allowedAt indica si localNow cae dentro del horario permitido.
// Si el día de la semana no tiene franjas definidas, no hay restricción horaria ese día.
func allowedAt(schedules []store.RuleSchedule, localNow time.Time) bool {
	wd := localNow.Weekday()
	min := localNow.Hour()*60 + localNow.Minute()
	hasToday := false
	for _, sc := range schedules {
		if sc.Weekday != wd {
			continue
		}
		hasToday = true
		if sc.StartMinute <= min && min < sc.EndMinute {
			return true
		}
	}
	return !hasToday
}

// refreshCatalog cachea los dominios simples del catálogo de AdGuard por catalogInterval.
// Si el refresco falla y ya hay catálogo previo, conserva el anterior.
func (e *Enforcer) refreshCatalog(ctx context.Context, now time.Time) error {
	if !e.catalogAt.IsZero() && now.Sub(e.catalogAt) < catalogInterval {
		return nil
	}
	all, err := e.blocker.BlockedServicesAll(ctx)
	if err != nil {
		if !e.catalogAt.IsZero() {
			e.logger.Warn("no se pudo refrescar el catálogo de servicios; se usa el anterior", "error", err)
			return nil
		}
		return fmt.Errorf("leyendo catálogo de servicios: %w", err)
	}
	services := make(map[string][]string, len(all))
	for _, s := range all {
		var domains []string
		for _, rule := range s.Rules {
			if d, ok := serviceDomain(rule); ok {
				domains = append(domains, d)
			}
		}
		services[s.ID] = domains
	}
	e.services = services
	e.catalogAt = now
	return nil
}

// buildLines consolida, deduplica y ordena las líneas ||dominio^ o ||dominio^$client=IP1|IP2.
func (e *Enforcer) buildLines(blocked []ruleBlock) []string {
	targets := map[string]*domainTarget{}
	for _, rb := range blocked {
		for _, svcID := range rb.services {
			for _, dom := range e.services[svcID] {
				tgt := targets[dom]
				if tgt == nil {
					tgt = &domainTarget{}
					targets[dom] = tgt
				}
				if rb.all {
					tgt.all = true
					tgt.ips = nil
					continue
				}
				if tgt.all {
					continue
				}
				if tgt.ips == nil {
					tgt.ips = map[string]bool{}
				}
				for _, ip := range rb.ips {
					tgt.ips[ip] = true
				}
			}
		}
	}

	lines := make([]string, 0, len(targets))
	for dom, tgt := range targets {
		if tgt.all {
			lines = append(lines, "||"+dom+"^")
			continue
		}
		if len(tgt.ips) == 0 {
			continue
		}
		ips := make([]string, 0, len(tgt.ips))
		for ip := range tgt.ips {
			ips = append(ips, ip)
		}
		slices.Sort(ips)
		lines = append(lines, "||"+dom+"^$client="+strings.Join(ips, "|"))
	}
	slices.Sort(lines)
	return lines
}
