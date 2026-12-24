package tracker

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sort"
	"testing"
	"time"

	"github.com/zelti/parental-guard/internal/adguard"
	"github.com/zelti/parental-guard/internal/store"
)

type fakeSource struct {
	entries []adguard.QueryLogEntry
	err     error
}

func (f *fakeSource) QueryLog(_ context.Context, p adguard.QueryLogParams) (adguard.QueryLogPage, error) {
	if f.err != nil {
		return adguard.QueryLogPage{}, f.err
	}
	var data []adguard.QueryLogEntry
	for _, e := range f.entries {
		if p.OlderThan.IsZero() || e.Time.Before(p.OlderThan) {
			data = append(data, e)
		}
	}
	sort.Slice(data, func(i, j int) bool { return data[i].Time.After(data[j].Time) })
	if p.Limit > 0 && len(data) > p.Limit {
		data = data[:p.Limit]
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
