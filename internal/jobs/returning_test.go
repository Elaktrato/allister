package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
)

// seasonsEnv is a sync env with the fixture tv plugin also registered as
// "tvr", whose episodes are grouped by a season track bounded by a
// "seasons" field (library.GroupBounded).
type seasonsEnv struct {
	*syncEnv
	tvr *plugintest.FakeSource
}

func newSeasonsEnv(t *testing.T) *seasonsEnv {
	t.Helper()
	e := newSyncEnv(t)
	p := plugintest.TVPlugin(plugintest.WithID("tvr"))
	k := &p.M.Kinds[0]
	zero := 0.0
	k.Fields = append(k.Fields, plugin.FieldDef{Key: "seasons", Label: "Seasons", Type: plugin.FieldNumber, Min: &zero, Editable: true})
	k.Progress.GroupKey = "season"
	k.Sections = append(k.Sections, plugin.SectionDef{Type: plugin.SectionGroups})
	for i := range k.Progress.Eligible {
		if k.Progress.Eligible[i].Key == "season" {
			k.Progress.Eligible[i].TotalField = "seasons"
		}
	}
	if err := e.reg.Register(p); err != nil {
		t.Fatal(err)
	}
	return &seasonsEnv{syncEnv: e, tvr: p.Sources["tvdata"].(*plugintest.FakeSource)}
}

// show stores a "tvr" show with the season count and an entry of status st.
func (e *seasonsEnv) show(t *testing.T, sourceID string, seasons float64, st library.Status) int64 {
	t.Helper()
	d := plugin.ItemData{ItemSummary: plugin.ItemSummary{Source: "tvdata", ID: sourceID, Kind: "show",
		Titles: []plugin.Title{{Lang: "en", Text: "Show " + sourceID}},
		Fields: map[string]plugin.FieldValue{"seasons": {Num: &seasons}}}}
	id, err := e.lib.AddToList(context.Background(), "tvr", "show", d, library.Entry{Status: st},
		library.WithProgressKeys([]string{"season", "episode"}))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// TestScheduleAsksCompletedGroupedEntries: the sync_schedule job also asks
// for a completed entry whose kind releases in groups, so a new season shows
// up; a completed entry of another kind is still not asked.
func TestScheduleAsksCompletedGroupedEntries(t *testing.T) {
	e := newSeasonsEnv(t)
	id := e.show(t, "c1", 2, library.Completed)
	at := time.Now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Second)
	e.tvr.Airings = []plugin.Airing{{Season: 3, Number: 1, AirsAt: at}}
	h := Schedule(ScheduleDeps{Library: e.store, Registry: e.reg})
	b, _ := json.Marshal(SchedulePayload{UserID: 1, ItemID: id, PluginID: "tvr"})
	if err := h(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	got, err := e.lib.ScheduleEntries(context.Background(), time.Now())
	if err != nil || len(got) != 1 || got[0].ItemID != id || got[0].Season != 3 || !got[0].Returning {
		t.Fatalf("ScheduleEntries = %+v, %v; want season 3 of the completed show", got, err)
	}
	plain := e.save(t, "tvdata", "")
	activeEntry(t, e.lib, plain, library.Completed)
	before := e.src.Calls(plugintest.OpSchedule)
	if err := h(context.Background(), schedulePayload(plain)); err != nil {
		t.Fatal(err)
	}
	if n := e.src.Calls(plugintest.OpSchedule); n != before {
		t.Fatalf("a completed entry without season groups was asked (%d calls, before %d)", n, before)
	}
}

func TestEnqueueFinishedSchedules(t *testing.T) {
	e := newSeasonsEnv(t)
	clk := newClock()
	q := testQueue(t, e.d, clk)
	a := e.show(t, "e1", 2, library.Completed)
	b := e.show(t, "e2", 1, library.Completed)
	e.show(t, "e3", 1, library.Active) // the calendar refreshes active entries
	ctx := context.Background()
	start := clk.Now()
	none := func(string, string) bool { return false }
	if n, err := q.EnqueueFinishedSchedules(ctx, e.store, none, start, start, 10*time.Second); err != nil || n != 0 {
		t.Fatalf("without the capability: %d, %v; want 0", n, err)
	}
	all := func(pluginID, source string) bool { return pluginID == "tvr" && source == "tvdata" }
	n, err := q.EnqueueFinishedSchedules(ctx, e.store, all, start, start, 10*time.Second)
	if err != nil || n != 2 {
		t.Fatalf("EnqueueFinishedSchedules = %d, %v; want 2", n, err)
	}
	rows, err := e.d.Query(`SELECT json_extract(payload_json, '$.item_id'), json_extract(payload_json, '$.plugin_id'), run_after FROM jobs WHERE kind = ? ORDER BY id`, KindSchedule)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var item int64
		var pid, after string
		if err := rows.Scan(&item, &pid, &after); err != nil {
			t.Fatal(err)
		}
		got = append(got, pid+":"+after)
		if item != a && item != b {
			t.Errorf("job for item %d", item)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{"tvr:" + q.stamp(start), "tvr:" + q.stamp(start.Add(10*time.Second))}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("jobs = %v, want %v (spaced 10s apart)", got, want)
	}
	// a second look queues nothing while those jobs wait
	if n, err := q.EnqueueFinishedSchedules(ctx, e.store, all, start, start, 10*time.Second); err != nil || n != 0 {
		t.Fatalf("second look: %d, %v; want 0", n, err)
	}
}

// TestScheduleTouchesFinishedWithoutCredential: a completed entry whose
// source has no usable credential is marked as asked (its stored airings
// kept), so the weekly refresh does not queue it again every round; an
// active one stays unmarked, as before.
func TestScheduleTouchesFinishedWithoutCredential(t *testing.T) {
	e := newSeasonsEnv(t)
	ctx := context.Background()
	done := e.show(t, "k1", 2, library.Completed)
	watching := e.show(t, "k2", 2, library.Active)
	e.tvr.Errs = map[string]error{plugintest.OpSchedule: plugin.ErrNotConfigured}
	h := Schedule(ScheduleDeps{Library: e.store, Registry: e.reg})
	for _, id := range []int64{done, watching} {
		b, _ := json.Marshal(SchedulePayload{UserID: 1, ItemID: id, PluginID: "tvr"})
		if err := h(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	cutoff := time.Now().Add(-time.Hour)
	if got, err := e.lib.FinishedSchedules(ctx, cutoff, KindSchedule); err != nil || len(got) != 0 {
		t.Fatalf("FinishedSchedules after a keyless ask = %+v, %v; want none", got, err)
	}
	// an unusable answer fails the job for good and also waits for the next round
	bad := e.show(t, "k3", 2, library.Completed)
	e.tvr.Errs = map[string]error{plugintest.OpSchedule: plugin.ErrBadResponse}
	b, _ := json.Marshal(SchedulePayload{UserID: 1, ItemID: bad, PluginID: "tvr"})
	if err := h(ctx, b); !errors.Is(err, ErrPermanent) {
		t.Fatalf("bad response: err = %v, want ErrPermanent", err)
	}
	if got, err := e.lib.FinishedSchedules(ctx, cutoff, KindSchedule); err != nil || len(got) != 0 {
		t.Fatalf("FinishedSchedules after an unusable answer = %+v, %v; want none", got, err)
	}
	st, err := e.lib.StaleSchedules(ctx, cutoff)
	if err != nil || len(st) != 1 || st[0].ItemID != watching {
		t.Fatalf("StaleSchedules = %+v, %v; want the active entry still unasked", st, err)
	}
}
