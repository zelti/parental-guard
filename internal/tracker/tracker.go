// Package tracker cuenta el tiempo de uso de cada regla leyendo el querylog de AdGuard Home
// y sincroniza de forma idempotente el bloque de reglas de bloqueo cuando se configura un Enforcer.
package tracker

import (
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"sort"
	"time"

	"github.com/zelti/parental-guard/internal/adguard"
	"github.com/zelti/parental-guard/internal/store"
)

const (
	defaultInterval = 30 * time.Second
	// grace es el margen para que AdGuard escriba las entradas del último segundo de un minuto.
	grace = 5 * time.Second
	// maxPages limita las páginas del querylog leídas en un tick.
	maxPages        = 50
	pageSize        = 500
	catalogInterval = 6 * time.Hour
)

// Source es la parte de AdGuard que usa el worker (solo lectura).
type Source interface {
	QueryLog(ctx context.Context, p adguard.QueryLogParams) (adguard.QueryLogPage, error)
	BlockedServicesAll(ctx context.Context) ([]adguard.Service, error)
}

// Store es la parte de la base de datos que usa el worker.
type Store interface {
	ListRulesByStatus(ctx context.Context, status store.RuleStatus) ([]store.Rule, error)
	GetQuerylogCursor(ctx context.Context) (store.QuerylogCursor, error)
	ApplyUsage(ctx context.Context, deltas []store.UsageDelta, cursor store.QuerylogCursor) error
	PurgeDailyBefore(ctx context.Context, usageDate string) error
}

// Syncer aplica en AdGuard el estado actual de bloqueo. Lo implementa *Enforcer.
type Syncer interface {
	Sync(ctx context.Context, now time.Time) error
}

// Tracker es el worker de conteo de tiempo.
type Tracker struct {
	src      Source
	st       Store
	loc      *time.Location
	logger   *slog.Logger
	interval time.Duration
	enforcer Syncer

	matcher   matcher
	catalogAt time.Time
	lastPurge string
	streaks   map[bucketKey]streak // racha en curso por regla y bolsa; solo en memoria
}

type bucketKey struct {
	rule   int64
	bucket string
}

// Option configura un Tracker.
type Option func(*Tracker)

// WithInterval cambia cada cuánto corre un tick (30 s por defecto).
func WithInterval(d time.Duration) Option {
	return func(t *Tracker) {
		if d > 0 {
			t.interval = d
		}
	}
}

// WithEnforcer conecta la sincronización de bloqueos tras cada tick de Run.
func WithEnforcer(e Syncer) Option {
	return func(t *Tracker) {
		t.enforcer = e
	}
}

// New crea el worker. loc es la zona horaria que define el día de consumo.
func New(src Source, st Store, loc *time.Location, logger *slog.Logger, opts ...Option) *Tracker {
	t := &Tracker{src: src, st: st, loc: loc, logger: logger, interval: defaultInterval,
		streaks: map[bucketKey]streak{}}
	for _, o := range opts {
		o(t)
	}
	return t
}

// Run ejecuta un tick inmediato y luego uno por intervalo hasta que se cancele ctx.
// Los errores de un tick se registran y el worker sigue.
func (t *Tracker) Run(ctx context.Context) {
	tick := time.NewTicker(t.interval)
	defer tick.Stop()
	for {
		if err := t.Tick(ctx, time.Now()); err != nil && ctx.Err() == nil {
			t.logger.Error("error en el conteo de tiempo", "error", err)
		}
		if t.enforcer != nil && ctx.Err() == nil {
			if err := t.enforcer.Sync(ctx, time.Now()); err != nil && ctx.Err() == nil {
				t.logger.Error("error sincronizando bloqueos en AdGuard", "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Tick procesa los minutos completos del querylog desde el cursor y guarda consumo y cursor.
func (t *Tracker) Tick(ctx context.Context, now time.Time) error {
	if err := t.purgeIfNewDay(ctx, now); err != nil {
		return err
	}
	rules, err := t.st.ListRulesByStatus(ctx, store.RuleStatusActive)
	if err != nil {
		return fmt.Errorf("listando reglas activas: %w", err)
	}

	end := now.Add(-grace).Truncate(time.Minute) // solo minutos completos: [start, end)
	cur, err := t.st.GetQuerylogCursor(ctx)
	if err != nil {
		return fmt.Errorf("leyendo cursor: %w", err)
	}
	// Nunca se cuenta nada anterior a hoy: esos minutos ya se purgaron.
	y, mo, d := now.In(t.loc).Date()
	todayStart := time.Date(y, mo, d, 0, 0, 0, 0, t.loc)
	start := cur.LastTimestamp
	if start.Before(todayStart) {
		start = todayStart
	}
	if !start.Before(end) {
		return nil
	}
	// Sin reglas activas el cursor avanza igual: reactivar una regla no cuenta el tráfico de antes.
	if len(rules) == 0 {
		return t.st.ApplyUsage(ctx, nil, store.QuerylogCursor{LastTimestamp: end})
	}
	if err := t.refreshCatalog(ctx, now); err != nil {
		return err
	}

	entries, err := t.readRange(ctx, start, end)
	if err != nil {
		return err
	}
	// Cronológico, para que accrue vea los minutos en orden.
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Time.Before(entries[j].Time) })

	today := todayStart.Format("2006-01-02")
	var deltas []store.UsageDelta
	newStreaks := map[bucketKey]streak{}
	for _, r := range rules {
		hits := t.hitsFor(r, entries)
		for bucket, mins := range activeMinutes(hits, r.MinQueriesPerMin) {
			k := bucketKey{r.ID, bucket}
			byDate, next := accrue(t.streaks[k], mins, r.MaxGapMinutes, t.loc)
			newStreaks[k] = next
			for date, n := range byDate {
				if date < today {
					continue
				}
				deltas = append(deltas, store.UsageDelta{RuleID: r.ID, Date: date, DeviceIP: bucket, Minutes: n})
			}
		}
	}
	if err := t.st.ApplyUsage(ctx, deltas, store.QuerylogCursor{LastTimestamp: end}); err != nil {
		return fmt.Errorf("guardando consumo: %w", err)
	}
	for k, v := range newStreaks {
		t.streaks[k] = v
	}
	return nil
}

// purgeIfNewDay borra consumos y ajustes de días anteriores al primer tick y cuando cambia la fecha.
func (t *Tracker) purgeIfNewDay(ctx context.Context, now time.Time) error {
	today := now.In(t.loc).Format("2006-01-02")
	if today == t.lastPurge {
		return nil
	}
	if err := t.st.PurgeDailyBefore(ctx, today); err != nil {
		return fmt.Errorf("reiniciando el día: %w", err)
	}
	t.lastPurge = today
	clear(t.streaks)
	return nil
}

// refreshCatalog carga el catálogo de servicios al inicio y luego cada catalogInterval.
// Si falla y ya hay uno cargado, conserva el anterior.
func (t *Tracker) refreshCatalog(ctx context.Context, now time.Time) error {
	if !t.catalogAt.IsZero() && now.Sub(t.catalogAt) < catalogInterval {
		return nil
	}
	services, err := t.src.BlockedServicesAll(ctx)
	if err != nil {
		if !t.catalogAt.IsZero() {
			t.logger.Warn("no se pudo refrescar el catálogo de servicios; se usa el anterior", "error", err)
			return nil
		}
		return fmt.Errorf("leyendo catálogo de servicios: %w", err)
	}
	m := make(map[string][]string, len(services))
	for _, s := range services {
		m[s.ID] = s.Rules
	}
	t.matcher = newMatcher(m)
	t.catalogAt = now
	return nil
}

// readRange lee el querylog hacia atrás, página a página, hasta pasar start; devuelve las entradas en [start, end).
func (t *Tracker) readRange(ctx context.Context, start, end time.Time) ([]adguard.QueryLogEntry, error) {
	var out []adguard.QueryLogEntry
	var older time.Time
	for page := 0; ; page++ {
		if page == maxPages {
			t.logger.Warn("tope de páginas del querylog alcanzado; pueden faltar minutos por contar", "paginas", maxPages)
			break
		}
		p, err := t.src.QueryLog(ctx, adguard.QueryLogParams{OlderThan: older, Limit: pageSize})
		if err != nil {
			return nil, fmt.Errorf("leyendo querylog: %w", err)
		}
		reachedStart := false
		for _, e := range p.Data {
			switch {
			case e.Time.Before(start):
				reachedStart = true
			case e.Time.Before(end):
				out = append(out, e)
			}
		}
		if reachedStart || len(p.Data) == 0 || p.Oldest == "" {
			break
		}
		next, err := time.Parse(time.RFC3339Nano, p.Oldest)
		if err != nil {
			return nil, fmt.Errorf("marca \"oldest\" inválida %q: %w", p.Oldest, err)
		}
		if !older.IsZero() && !next.Before(older) {
			break // sin avance: evita un bucle infinito
		}
		older = next
	}
	return out, nil
}

// backgroundNames son dominios que una pestaña o app abierta sin uso sigue consultando cada pocos minutos
// (YouTube: log_event, generate_204, RotateCookies). No indican uso: viendo o navegando siempre aparecen
// otros dominios del servicio (miniaturas, video, s.youtube.com…). Coincidencia exacta, sin subdominios.
// Ver PLAN.md §3 y el análisis del querylog real del ticket #11.
var backgroundNames = map[string]bool{
	"youtube.com":          true,
	"www.youtube.com":      true,
	"m.youtube.com":        true,
	"accounts.youtube.com": true,
}

// hitsFor convierte las entradas en consultas relevantes para la regla: solo servicios de la regla,
// sin bloqueadas, sin dominios de fondo y solo de sus equipos si los tiene.
func (t *Tracker) hitsFor(r store.Rule, entries []adguard.QueryLogEntry) []hit {
	services := map[string]bool{}
	for _, s := range r.Services {
		services[s] = true
	}
	devices := map[netip.Addr]bool{}
	for _, d := range r.Devices {
		if a, err := netip.ParseAddr(d.DeviceIP); err == nil {
			devices[a] = true
		}
	}
	var hits []hit
	for _, e := range entries {
		if e.Filtered() {
			continue
		}
		name := normalizeName(e.Question.Name)
		if backgroundNames[name] {
			continue
		}
		svcs := t.matcher.Match(name)
		if len(svcs) == 0 {
			continue
		}
		addr, err := netip.ParseAddr(e.Client)
		if err != nil {
			continue
		}
		if len(r.Devices) > 0 && !devices[addr] {
			continue
		}
		bucket := store.SharedDeviceIP
		if r.CountMode == store.CountModePerDevice {
			bucket = addr.String()
		}
		minute := e.Time.UTC().Truncate(time.Minute)
		for _, svc := range svcs {
			if services[svc] {
				hits = append(hits, hit{bucket: bucket, service: svc, name: name, minute: minute})
			}
		}
	}
	return hits
}
