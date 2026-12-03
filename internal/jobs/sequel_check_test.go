package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
)

func sequelPayload(id int64, pluginID string) json.RawMessage {
	b, _ := json.Marshal(SequelCheckPayload{UserID: 1, ItemID: id, PluginID: pluginID})
	return b
}

func finishedShow(t *testing.T, e *syncEnv, sourceID string) int64 {
	t.Helper()
	d := plugin.ItemData{ItemSummary: plugin.ItemSummary{Source: "tvdata", ID: sourceID, Kind: "show",
		Titles: []plugin.Title{{Lang: "en", Text: "Season 1"}}}}
	id, err := e.lib.AddToList(context.Background(), "tv", "show", d, library.Entry{Status: library.Completed})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestSequelCheckJobAppendsRelationsOnly(t *testing.T) {
	e := newSyncEnv(t)
	id := finishedShow(t, e, "s1")
	before := e.saved(t, id)
	e.src.Data = plugin.ItemData{
		ItemSummary: plugin.ItemSummary{Source: "tvdata", Kind: "show",
			Titles: []plugin.Title{{Lang: "en", Text: "Other title"}},
			Fields: map[string]plugin.FieldValue{"year": {Num: ptr(1999)}}, CoverURL: "https://img.example/x.jpg"},
		Genres: []string{"Drama"},
		Relations: []plugin.Relation{{Kind: "sequel", Item: plugin.ItemSummary{Source: "tvdata", ID: "s2", Kind: "show",
			Titles: []plugin.Title{{Lang: "en", Text: "Season 2"}}}}},
	}
	if err := SequelCheck(e.deps)(context.Background(), sequelPayload(id, "tv")); err != nil {
		t.Fatal(err)
	}
	if got := e.src.Calls(plugintest.OpDetails); got != 1 {
		t.Fatalf("details calls = %d, want 1", got)
	}
	if got := e.src.Calls(plugintest.OpPeople); got != 0 {
		t.Fatalf("people calls = %d", got)
	}
	after := e.saved(t, id)
	if len(after.Relations) != 1 || after.Relations[0].Item.ID != "s2" {
		t.Fatalf("relations = %+v", after.Relations)
	}
	// nothing but the relations changed
	after.Relations = nil
	before.Relations = nil
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("item changed beyond relations:\nbefore %+v\nafter  %+v", before, after)
	}
}

func TestSequelCheckJobErrors(t *testing.T) {
	e := newSyncEnv(t)
	id := finishedShow(t, e, "s1")
	for _, tc := range []struct {
		err       error
		permanent bool
		later     bool
	}{
		{plugin.ErrNotFound, true, false},
		{plugin.ErrNotConfigured, true, false},
		{plugin.ErrBadResponse, true, false},
		{plugin.ErrRateLimited, false, true},
		{plugin.ErrUnavailable, false, true},
	} {
		e.src.Errs = map[string]error{plugintest.OpDetails: tc.err}
		err := SequelCheck(e.deps)(context.Background(), sequelPayload(id, "tv"))
		if err == nil || errors.Is(err, ErrPermanent) != tc.permanent || errors.Is(err, ErrRetryLater) != tc.later {
			t.Errorf("%v -> %v", tc.err, err)
		}
	}
	e.src.Errs = nil
	// a gone item, another plugin's item and a bad payload
	if err := SequelCheck(e.deps)(context.Background(), sequelPayload(9999, "tv")); err != nil {
		t.Errorf("gone item: %v", err)
	}
	if err := SequelCheck(e.deps)(context.Background(), sequelPayload(id, "book")); err != nil {
		t.Errorf("other plugin: %v", err)
	}
	if err := SequelCheck(e.deps)(context.Background(), json.RawMessage(`nope`)); !errors.Is(err, ErrPermanent) {
		t.Errorf("bad payload: %v", err)
	}
}

func TestSequelCheckNotSyncGiveUp(t *testing.T) {
	if _, id, ok := SyncGiveUpItem(KindSequelCheck, json.RawMessage(`{"user_id":1,"item_id":3,"plugin_id":"tv"}`)); ok || id != 0 {
		t.Fatalf("sequel_check counted in the sync digest: %d %v", id, ok)
	}
}

func TestQueueActiveCount(t *testing.T) {
	d := openDB(t)
	clk := newClock()
	q := testQueue(t, d, clk)
	q.Register("a", func(context.Context, json.RawMessage) error { return nil })
	q.Register("b", func(context.Context, json.RawMessage) error { return errors.New("x") })
	for range 2 {
		enqueue(t, q, "a", nil)
	}
	enqueue(t, q, "b", nil)
	if n, err := q.Active(context.Background(), "a"); err != nil || n != 2 {
		t.Fatalf("active a = %d %v", n, err)
	}
	step(t, q) // one "a" done
	if n, _ := q.Active(context.Background(), "a"); n != 1 {
		t.Fatalf("active a after one = %d", n)
	}
	if _, err := d.Exec(`UPDATE jobs SET state='running' WHERE kind='a' AND state='pending'`); err != nil {
		t.Fatal(err)
	}
	if n, _ := q.Active(context.Background(), "a"); n != 1 {
		t.Fatalf("running counts: %d", n)
	}
	if _, err := d.Exec(`UPDATE jobs SET state='failed' WHERE kind='a' AND state='running'`); err != nil {
		t.Fatal(err)
	}
	if n, _ := q.Active(context.Background(), "a"); n != 0 {
		t.Fatalf("failed counts: %d", n)
	}
}

func ptr(f float64) *float64 { return &f }

// TestQueuedSequelChecksCountsFutureJobs: jobs dated into the future (the
// staggered run) and jobs of another kind are told apart; Active counts the
// future ones.
func TestQueuedSequelChecksCountsFutureJobs(t *testing.T) {
	d := openDB(t)
	clk := newClock()
	q := testQueue(t, d, clk)
	ctx := context.Background()
	p1, p2 := SequelCheckPayload{UserID: 1, ItemID: 1, PluginID: "tv"}, SequelCheckPayload{UserID: 1, ItemID: 2, PluginID: "book"}
	if err := q.Enqueue(ctx, KindSequelCheck, p1); err != nil {
		t.Fatal(err)
	}
	if err := q.EnqueueAt(ctx, KindSequelCheck, p2, clk.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	enqueue(t, q, "other", nil)
	if n, err := q.Active(ctx, KindSequelCheck); err != nil || n != 2 {
		t.Fatalf("Active = %d, %v; want the future job counted", n, err)
	}
	got, err := QueuedSequelChecks(ctx, q)
	if err != nil || len(got) != 2 || got[0] != p1 || got[1] != p2 {
		t.Fatalf("QueuedSequelChecks = %+v, %v", got, err)
	}
}
