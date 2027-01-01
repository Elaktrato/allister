package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
)

// totalsEnv is a sync env with the fixture tv plugin also registered as
// "tvo", whose shows of type "series" are ongoing.
type totalsEnv struct {
	*syncEnv
	src *plugintest.FakeSource
}

func newTotalsEnv(t *testing.T) *totalsEnv {
	t.Helper()
	e := newSyncEnv(t)
	p := plugintest.TVPlugin(plugintest.WithID("tvo"))
	p.M.Kinds[0].Ongoing = &plugin.OngoingDef{Field: "type", Values: []string{"series"}}
	if err := e.reg.Register(p); err != nil {
		t.Fatal(err)
	}
	return &totalsEnv{syncEnv: e, src: p.Sources["tvdata"].(*plugintest.FakeSource)}
}

func totalsData(source, id, typ string, episodes float64) plugin.ItemData {
	d := plugin.ItemData{ItemSummary: plugin.ItemSummary{Source: source, ID: id, Kind: "show",
		Titles: []plugin.Title{{Lang: "en", Text: "Show " + id}},
		Fields: map[string]plugin.FieldValue{"type": {Text: typ}}}}
	if episodes > 0 {
		d.Fields["episodes"] = plugin.FieldValue{Num: &episodes}
	}
	return d
}

func (e *totalsEnv) show(t *testing.T, d plugin.ItemData, st library.Status) int64 {
	t.Helper()
	id, err := e.lib.AddToList(context.Background(), "tvo", "show", d, library.Entry{Status: st, Progress: map[string]float64{"episode": 1}})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (e *totalsEnv) run(ctx context.Context, t *testing.T, id int64) error {
	t.Helper()
	b, err := json.Marshal(TotalsPayload{UserID: 1, ItemID: id, PluginID: "tvo"})
	if err != nil {
		t.Fatal(err)
	}
	return RefreshTotals(SyncDeps{Library: e.store, Registry: e.reg})(ctx, b)
}

// state is the item's stored type and episode total (0: none).
func (e *totalsEnv) state(t *testing.T, id int64) (string, float64) {
	t.Helper()
	it, err := e.lib.Item(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if n := it.Fields["episodes"].Num; n != nil {
		return it.Fields["type"].Text, *n
	}
	return it.Fields["type"].Text, 0
}

func TestRefreshTotals(t *testing.T) {
	for _, c := range []struct {
		name         string
		stored       float64
		typ          string // the source's answer
		episodes     float64
		wantType     string
		wantEpisodes float64
	}{
		{"a new unit", 1, "series", 2, "series", 2},
		{"nothing new", 1, "series", 1, "series", 1},
		{"never lowered", 5, "series", 3, "series", 5},
		{"no longer ongoing", 1, "miniseries", 1, "miniseries", 1},
		{"the answer lacks both", 1, "", 0, "series", 1},
		{"an unknown total stays unknown", 0, "series", 1, "series", 0},
		{"an unusable value writes nothing", 1, "bogus", 2, "series", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newTotalsEnv(t)
			id := e.show(t, totalsData("tvdata", "1", "series", c.stored), library.Active)
			e.src.Data = totalsData("tvdata", "1", c.typ, c.episodes)
			e.src.Data.Titles[0].Text = "Renamed"
			if err := e.run(context.Background(), t, id); err != nil {
				t.Fatal(err)
			}
			if typ, n := e.state(t, id); typ != c.wantType || n != c.wantEpisodes {
				t.Fatalf("type %q, episodes %v; want %q, %v", typ, n, c.wantType, c.wantEpisodes)
			}
			if it, _ := e.lib.Item(context.Background(), id); it.Titles[0].Text != "Show 1" {
				t.Errorf("title changed to %q", it.Titles[0].Text)
			}
			if en, _ := e.lib.Entry(context.Background(), id); en.Status != library.Active || en.Progress["episode"] != 1 {
				t.Errorf("entry changed: %+v", en)
			}
		})
	}
}

func TestRefreshTotalsAsksOnlyActiveOngoing(t *testing.T) {
	e := newTotalsEnv(t)
	e.src.Data = totalsData("tvdata", "1", "series", 9)
	paused := e.show(t, totalsData("tvdata", "p", "series", 1), library.Paused)
	ended := e.show(t, totalsData("tvdata", "e", "miniseries", 1), library.Active)
	for _, id := range []int64{paused, ended, 999} {
		if err := e.run(context.Background(), t, id); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.src.Calls(plugintest.OpDetails); n != 0 {
		t.Fatalf("source asked %d times, want 0", n)
	}
}

func TestRefreshTotalsSourceErrors(t *testing.T) {
	e := newTotalsEnv(t)
	id := e.show(t, totalsData("tvdata", "1", "series", 1), library.Active)
	last := context.WithValue(context.Background(), lastRunKey{}, true)
	for _, c := range []struct {
		name  string
		ctx   context.Context
		err   error
		retry bool
	}{
		{"rate limited", context.Background(), plugin.ErrRateLimited, true},
		{"unavailable", context.Background(), plugin.ErrUnavailable, true},
		{"unavailable on the last run", last, plugin.ErrUnavailable, false},
		{"no credential", context.Background(), plugin.ErrNotConfigured, false},
		{"not found", context.Background(), plugin.ErrNotFound, false},
		{"bad response", context.Background(), plugin.ErrBadResponse, false},
	} {
		e.src.Err = c.err
		err := e.run(c.ctx, t, id)
		if c.retry != errors.Is(err, ErrRetryLater) || (!c.retry && err != nil) {
			t.Errorf("%s: %v, want retry %v", c.name, err, c.retry)
		}
	}
	if err := RefreshTotals(SyncDeps{Library: e.store, Registry: e.reg})(context.Background(), []byte(`{"item_id":1}`)); !errors.Is(err, ErrPermanent) {
		t.Errorf("a job without a user: %v, want ErrPermanent", err)
	}
}

// TestEnqueueOngoingTotals: each active ongoing item is asked once a day,
// through the queue.
func TestEnqueueOngoingTotals(t *testing.T) {
	e := newTotalsEnv(t)
	ctx := context.Background()
	clk := newClock()
	q := testQueue(t, e.d, clk)
	q.Register(KindRefreshTotals, RefreshTotals(SyncDeps{Library: e.store, Registry: e.reg}))
	a := e.show(t, totalsData("tvdata", "a", "series", 1), library.Active)
	b := e.show(t, totalsData("tvdata", "b", "series", 1), library.Active)
	e.show(t, totalsData("tvdata", "c", "series", 1), library.Completed)
	e.show(t, totalsData("tvdata", "d", "miniseries", 1), library.Active)
	e.show(t, totalsData("manual", "m", "series", 1), library.Active)
	look := func(want int) {
		t.Helper()
		if n, err := q.EnqueueOngoingTotals(ctx, e.store, clk.Now().Add(-24*time.Hour), clk.Now(), 10*time.Second); err != nil || n != want {
			t.Fatalf("EnqueueOngoingTotals = %d, %v; want %d", n, err, want)
		}
	}
	// a malformed job of the kind does not hide anything
	if _, err := e.d.Exec(`INSERT INTO jobs(kind, payload_json, run_after, state) VALUES (?, '{', ?, 'running')`, KindRefreshTotals, q.stamp(clk.Now())); err != nil {
		t.Fatal(err)
	}
	look(2)
	look(0) // both wait
	e.src.Data = totalsData("tvdata", "x", "series", 2)
	clk.Advance(10 * time.Second)
	for range 2 {
		if ran, err := q.runOnce(ctx); err != nil || !ran {
			t.Fatalf("runOnce = %v, %v", ran, err)
		}
	}
	for _, id := range []int64{a, b} {
		if _, n := e.state(t, id); n != 2 {
			t.Errorf("item %d has %v episodes, want 2", id, n)
		}
	}
	look(0) // asked today
	clk.Advance(25 * time.Hour)
	look(2)
}

// TestRefreshTotalsStoresGroups: the daily answer also brings the group
// counts up to date, and an answer without them keeps the stored ones.
func TestRefreshTotalsStoresGroups(t *testing.T) {
	e := newSyncEnv(t)
	p := plugintest.TVPlugin(plugintest.WithID("tvo"))
	k := &p.M.Kinds[0]
	k.Ongoing = &plugin.OngoingDef{Field: "type", Values: []string{"series"}}
	k.Progress.GroupKey = "season"
	if err := e.reg.Register(p); err != nil {
		t.Fatal(err)
	}
	te := &totalsEnv{syncEnv: e, src: p.Sources["tvdata"].(*plugintest.FakeSource)}
	stored := totalsData("tvdata", "1", "series", 1)
	stored.Groups = []plugin.GroupCount{{Number: 1, Units: 1}}
	id := te.show(t, stored, library.Active)
	te.src.Data = totalsData("tvdata", "1", "series", 2)
	want := []plugin.GroupCount{{Number: 1, Units: 2}}
	for _, answer := range [][]plugin.GroupCount{want, nil} {
		te.src.Data.Groups = answer
		if err := te.run(context.Background(), t, id); err != nil {
			t.Fatal(err)
		}
		if got := te.saved(t, id).Groups; !slices.Equal(got, want) {
			t.Fatalf("groups = %v, want %v", got, want)
		}
	}
}
