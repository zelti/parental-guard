package tracker

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sort"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zelti/parental-guard/internal/adguard"
	"github.com/zelti/parental-guard/internal/store"
)

type fakeSource struct {
	entries []adguard.QueryLogEntry
	err     error
	pageCap int // si > 0, máximo de entradas por página
	calls   atomic.Int32
	failFst bool // la primera llamada a QueryLog falla
}

func (f *fakeSource) QueryLog(_ context.Context, p adguard.QueryLogParams) (adguard.QueryLogPage, error) {
	n := f.calls.Add(1)
	if f.err != nil {
		return adguard.QueryLogPage{}, f.err
	}
	if f.failFst && n == 1 {
		return adguard.QueryLogPage{}, errors.New("fallo transitorio")
	}
	var data []adguard.QueryLogEntry
	for _, e := range f.entries {
		if p.OlderThan.IsZero() || e.Time.Before(p.OlderThan) {
			data = append(data, e)
		}
	}
	sort.Slice(data, func(i, j int) bool { return data[i].Time.After(data[j].Time) })
	limit := p.Limit
	if f.pageCap > 0 {
		limit = f.pageCap
	}
	if limit > 0 && len(data) > limit {
		data = data[:limit]
	}
	page := adguard.QueryLogPage{Data: data}
	if len(data) > 0 {
		page.Oldest = data[len(data)-1].Time.Format(time.RFC3339Nano)
	}
	return page, nil
}

func (f *fakeSource) BlockedServicesAll(context.Context) ([]adguard.Service, error) {
	return []adguard.Service{
		{ID: "youtube", Rules: []string{"||youtube.com^"}},
		{ID: "tiktok", Rules: []string{"||tiktok.com^"}},
	}, nil
}

func newTestTracker(t *testing.T, src *fakeSource) (*Tracker, *store.Store) {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return New(src, st, santiago, slog.New(slog.NewTextHandler(io.Discard, nil))), st
}

func addRule(t *testing.T, st *store.Store, mut func(*store.Rule)) store.Rule {
	t.Helper()
	r := store.NewRule("regla")
	r.Status = store.RuleStatusActive
	r.Services = []string{"youtube"}
	if mut != nil {
		mut(&r)
	}
	created, err := st.CreateRule(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return created
}

// q genera n consultas del cliente a name dentro del minuto h:m.
func q(client, name string, h, m, n int) []adguard.QueryLogEntry {
	var out []adguard.QueryLogEntry
	for i := 0; i < n; i++ {
		out = append(out, adguard.QueryLogEntry{
			Time: at(h, m).Add(time.Duration(i) * time.Second), Client: client,
			Question: adguard.Question{Name: name}, Reason: "NotFilteredNotFound",
		})
	}
	return out
}

func used(t *testing.T, st *store.Store, ruleID int64, ip string) int {
	t.Helper()
	u, err := st.GetDailyUsage(context.Background(), ruleID, "2026-03-10", ip)
	if err != nil {
		t.Fatal(err)
	}
	return u.UsedMinutes
}

func TestTickSharedAndPerDevice(t *testing.T) {
	ctx := context.Background()
	src := &fakeSource{}
	src.entries = append(src.entries, q("192.168.1.10", "www.youtube.com", 10, 0, 2)...)
	src.entries = append(src.entries, q("192.168.1.11", "www.youtube.com", 10, 1, 3)...)
	src.entries = append(src.entries, q("192.168.1.11", "www.youtube.com", 10, 3, 1)...) // ruido: bajo el umbral
	tr, st := newTestTracker(t, src)
	shared := addRule(t, st, nil)
	per := addRule(t, st, func(r *store.Rule) { r.Name = "por equipo"; r.CountMode = store.CountModePerDevice })

	if err := tr.Tick(ctx, at(10, 10)); err != nil {
		t.Fatal(err)
	}
	if got := used(t, st, shared.ID, ""); got != 2 {
		t.Errorf("compartida = %d, se esperaba 2", got)
	}
	if got := used(t, st, per.ID, "192.168.1.10"); got != 1 {
		t.Errorf(".10 = %d, se esperaba 1", got)
	}
	if got := used(t, st, per.ID, "192.168.1.11"); got != 1 {
		t.Errorf(".11 = %d, se esperaba 1", got)
	}
}

func TestTickDevicesFilter(t *testing.T) {
	src := &fakeSource{}
	src.entries = append(src.entries, q("192.168.1.10", "youtube.com", 10, 0, 2)...)
	src.entries = append(src.entries, q("192.168.1.99", "youtube.com", 10, 1, 2)...)
	tr, st := newTestTracker(t, src)
	r := addRule(t, st, func(r *store.Rule) { r.Devices = []store.RuleDevice{{DeviceIP: "192.168.1.10"}} })
	if err := tr.Tick(context.Background(), at(10, 10)); err != nil {
		t.Fatal(err)
	}
	if got := used(t, st, r.ID, ""); got != 1 {
		t.Errorf("uso = %d, se esperaba 1", got)
	}
}

func TestTickIgnoresFilteredOtherServicesAndInactiveRules(t *testing.T) {
	src := &fakeSource{}
	blocked := q("192.168.1.10", "youtube.com", 10, 0, 3)
	for i := range blocked {
		blocked[i].Reason = "FilteredBlackList"
	}
	src.entries = append(src.entries, blocked...)
	src.entries = append(src.entries, q("192.168.1.10", "tiktok.com", 10, 1, 3)...)
	src.entries = append(src.entries, q("192.168.1.10", "youtube.com", 10, 2, 3)...)
	tr, st := newTestTracker(t, src)
	active := addRule(t, st, nil)
	draft := addRule(t, st, func(r *store.Rule) { r.Name = "borrador"; r.Status = store.RuleStatusDraft })
	if err := tr.Tick(context.Background(), at(10, 10)); err != nil {
		t.Fatal(err)
	}
	if got := used(t, st, active.ID, ""); got != 1 {
		t.Errorf("activa = %d, se esperaba 1", got)
	}
	if got := used(t, st, draft.ID, ""); got != 0 {
		t.Errorf("borrador = %d, se esperaba 0", got)
	}
}

func TestTickCursorNoDuplicatesAndCurrentMinute(t *testing.T) {
	ctx := context.Background()
	src := &fakeSource{}
	src.entries = append(src.entries, q("192.168.1.10", "youtube.com", 10, 0, 2)...)
	src.entries = append(src.entries, q("192.168.1.10", "youtube.com", 10, 4, 2)...)
	tr, st := newTestTracker(t, src)
	r := addRule(t, st, nil)

	// A las 10:04:20 el minuto 10:04 sigue en curso (y 10:01 a 10:03 son un hueco abierto: se cierra luego).
	if err := tr.Tick(ctx, at(10, 4).Add(20*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := used(t, st, r.ID, ""); got != 1 {
		t.Fatalf("tras el primer tick = %d, se esperaba 1", got)
	}
	cur, _ := st.GetQuerylogCursor(ctx)
	if !cur.LastTimestamp.Equal(at(10, 4)) {
		t.Errorf("cursor = %v, se esperaba %v", cur.LastTimestamp, at(10, 4))
	}
	// Repetir el tick no duplica.
	if err := tr.Tick(ctx, at(10, 4).Add(40*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := used(t, st, r.ID, ""); got != 1 {
		t.Errorf("tras repetir = %d, se esperaba 1", got)
	}
	// Al completarse 10:04 se cuenta, más el hueco de 3 minutos (10:01 a 10:03).
	if err := tr.Tick(ctx, at(10, 7)); err != nil {
		t.Fatal(err)
	}
	if got := used(t, st, r.ID, ""); got != 5 {
		t.Errorf("tras completar = %d, se esperaba 5", got)
	}
}

func TestTickSourceErrorKeepsCursor(t *testing.T) {
	ctx := context.Background()
	src := &fakeSource{err: errors.New("sin red")}
	tr, st := newTestTracker(t, src)
	addRule(t, st, nil)
	if err := tr.Tick(ctx, at(10, 10)); err == nil {
		t.Fatal("se esperaba un error")
	}
	if cur, _ := st.GetQuerylogCursor(ctx); !cur.LastTimestamp.IsZero() {
		t.Errorf("el cursor no debía avanzar: %v", cur.LastTimestamp)
	}
}

func TestTickNewDayPurgesPreviousDay(t *testing.T) {
	ctx := context.Background()
	tr, st := newTestTracker(t, &fakeSource{})
	r := addRule(t, st, nil)
	if _, err := st.AddDailyUsage(ctx, r.ID, "2026-03-09", "", 30); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddDailyExtraMinutes(ctx, r.ID, "2026-03-09", "", 15); err != nil {
		t.Fatal(err)
	}
	if err := tr.Tick(ctx, at(10, 0)); err != nil {
		t.Fatal(err)
	}
	u, _ := st.GetDailyUsage(ctx, r.ID, "2026-03-09", "")
	a, _ := st.GetDailyAdjustment(ctx, r.ID, "2026-03-09", "")
	if u.UsedMinutes != 0 || a.ExtraMinutes != 0 {
		t.Errorf("el día anterior no se purgó: uso=%d extra=%d", u.UsedMinutes, a.ExtraMinutes)
	}
}

func TestTickPaginates(t *testing.T) {
	src := &fakeSource{pageCap: 2}
	for m := 0; m < 4; m++ {
		src.entries = append(src.entries, q("192.168.1.10", "youtube.com", 10, m, 3)...)
	}
	tr, st := newTestTracker(t, src)
	r := addRule(t, st, nil)
	if err := tr.Tick(context.Background(), at(10, 10)); err != nil {
		t.Fatal(err)
	}
	if got := used(t, st, r.ID, ""); got != 4 {
		t.Errorf("uso = %d, se esperaba 4", got)
	}
	if src.calls.Load() < 6 {
		t.Errorf("llamadas = %d, se esperaban varias páginas", src.calls.Load())
	}
}

// Entradas con *Location distintos (como las que decodifica el cliente de AdGuard) cuentan igual.
func TestTickDistinctLocationPointers(t *testing.T) {
	src := &fakeSource{}
	for i := 0; i < 2; i++ {
		src.entries = append(src.entries, adguard.QueryLogEntry{
			Time:     time.Date(2026, 3, 10, 10, 0, 5*i, 0, time.FixedZone("", -3*3600)),
			Client:   "192.168.1.10",
			Question: adguard.Question{Name: "youtube.com"},
		})
	}
	tr, st := newTestTracker(t, src)
	r := addRule(t, st, nil)
	if err := tr.Tick(context.Background(), at(10, 10)); err != nil {
		t.Fatal(err)
	}
	if got := used(t, st, r.ID, ""); got != 1 {
		t.Errorf("uso = %d, se esperaba 1", got)
	}
}

func TestTickMidnightCrossing(t *testing.T) {
	ctx := context.Background()
	day2 := func(h, m int) time.Time { return time.Date(2026, 3, 11, h, m, 0, 0, santiago) }
	src := &fakeSource{}
	src.entries = append(src.entries, q("192.168.1.10", "youtube.com", 23, 58, 2)...)
	src.entries = append(src.entries, q("192.168.1.10", "youtube.com", 23, 59, 2)...)
	for i := 0; i < 2; i++ {
		src.entries = append(src.entries, adguard.QueryLogEntry{Time: day2(0, 0).Add(time.Duration(i) * time.Second),
			Client: "192.168.1.10", Question: adguard.Question{Name: "youtube.com"}})
	}
	tr, st := newTestTracker(t, src)
	r := addRule(t, st, nil)

	// A las 22:30 de Santiago ya es el día siguiente en UTC: el día no debe purgarse todavía.
	if _, err := st.AddDailyUsage(ctx, r.ID, "2026-03-10", "", 7); err != nil {
		t.Fatal(err)
	}
	if err := tr.Tick(ctx, at(22, 30)); err != nil {
		t.Fatal(err)
	}
	if got := used(t, st, r.ID, ""); got != 7 {
		t.Fatalf("a las 22:30 el uso = %d, se esperaba 7 (sin purgar)", got)
	}
	if err := tr.Tick(ctx, at(23, 59).Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := used(t, st, r.ID, ""); got != 8 {
		t.Fatalf("a las 23:59:30 el uso = %d, se esperaba 8", got)
	}
	// Ya es el día siguiente: se purga ayer y el minuto de ayer no se vuelve a insertar.
	if err := tr.Tick(ctx, day2(0, 0).Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := used(t, st, r.ID, ""); got != 0 {
		t.Errorf("uso del día anterior = %d, se esperaba 0", got)
	}
	if err := tr.Tick(ctx, day2(0, 2)); err != nil {
		t.Fatal(err)
	}
	u, _ := st.GetDailyUsage(ctx, r.ID, "2026-03-11", "")
	if u.UsedMinutes != 1 {
		t.Errorf("uso del día nuevo = %d, se esperaba 1", u.UsedMinutes)
	}
}

func TestTickWithoutActiveRulesAdvancesCursor(t *testing.T) {
	ctx := context.Background()
	src := &fakeSource{}
	src.entries = append(src.entries, q("192.168.1.10", "youtube.com", 10, 0, 3)...)
	tr, st := newTestTracker(t, src)
	r := addRule(t, st, func(r *store.Rule) { r.Status = store.RuleStatusDisabled })
	if err := tr.Tick(ctx, at(18, 0)); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRuleStatus(ctx, r.ID, store.RuleStatusActive); err != nil {
		t.Fatal(err)
	}
	if err := tr.Tick(ctx, at(18, 1)); err != nil {
		t.Fatal(err)
	}
	if got := used(t, st, r.ID, ""); got != 0 {
		t.Errorf("uso = %d, no debe contar tráfico de cuando estaba desactivada", got)
	}
}

func TestRunRecoversAndStops(t *testing.T) {
	src := &fakeSource{failFst: true}
	tr, st := newTestTracker(t, src)
	tr.interval = 5 * time.Millisecond
	addRule(t, st, nil)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { tr.Run(ctx); close(done) }()
	deadline := time.After(3 * time.Second)
	// Tras el fallo, el siguiente tick lee y guarda el cursor; después no hay más minutos que leer.
	for {
		if cur, _ := st.GetQuerylogCursor(context.Background()); !cur.LastTimestamp.IsZero() {
			break
		}
		select {
		case <-deadline:
			t.Fatal("Run no siguió tras el error")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Run no terminó al cancelar el contexto")
	}
}

func TestWithIntervalIgnoresNonPositive(t *testing.T) {
	tr := New(&fakeSource{}, nil, santiago, slog.New(slog.NewTextHandler(io.Discard, nil)), WithInterval(0))
	if tr.interval != defaultInterval {
		t.Errorf("interval = %v, se esperaba el valor por defecto", tr.interval)
	}
}

type spySyncer struct {
	calls atomic.Int32
}

func (s *spySyncer) Sync(context.Context, time.Time) error {
	s.calls.Add(1)
	return nil
}

func TestRunCallsEnforcerEvenWhenTickFails(t *testing.T) {
	src := &fakeSource{err: errors.New("fallo querylog")}
	tr, st := newTestTracker(t, src)
	spy := &spySyncer{}
	tr.interval = 5 * time.Millisecond
	tr.enforcer = spy
	addRule(t, st, nil)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { tr.Run(ctx); close(done) }()

	deadline := time.After(3 * time.Second)
	for spy.calls.Load() == 0 {
		select {
		case <-deadline:
			cancel()
			t.Fatal("Run no llamó al enforcer tras fallar Tick")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Run no terminó al cancelar el contexto")
	}
}
