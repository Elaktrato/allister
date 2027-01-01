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

// TestSyncGroups: shows saved without counts are queued once, get them from
// the source whatever their status, and nothing else of them changes.
func TestSyncGroups(t *testing.T) {
	e := newSeasonsEnv(t)
	ctx := context.Background()
	id := e.show(t, "g1", 1, library.Planned)
	e.tvr.Data = plugin.ItemData{ItemSummary: plugin.ItemSummary{Source: "tvdata", ID: "g1", Kind: "show",
		Titles: []plugin.Title{{Lang: "en", Text: "Renamed"}}}, Groups: []plugin.GroupCount{{Number: 1, Units: 10}, {Number: 2, Units: 8}}}
	clk := newClock()
	q := testQueue(t, e.d, clk)
	all := func(string, string) bool { return true }
	for i, want := range []int{1, 0} { // the second look finds the pending job
		if n, err := q.EnqueueMissingGroups(ctx, e.store, all, clk.Now(), time.Second); err != nil || n != want {
			t.Fatalf("look %d queued %d, %v; want %d", i, n, err, want)
		}
	}
	h := SyncGroups(SyncDeps{Library: e.store, Registry: e.reg})
	b, _ := json.Marshal(SyncGroupsPayload{UserID: 1, ItemID: id, PluginID: "tvr"})
	if err := h(ctx, b); err != nil {
		t.Fatal(err)
	}
	it := e.saved(t, id)
	if !slices.Equal(it.Groups, e.tvr.Data.Groups) || it.Titles[0].Text != "Show g1" {
		t.Fatalf("item = %+v", it)
	}

	// source trouble keeps the stored counts
	for _, tc := range []struct{ err, want error }{
		{plugin.ErrUnavailable, ErrRetryLater}, {plugin.ErrRateLimited, ErrRetryLater},
		{plugin.ErrNotFound, nil}, {plugin.ErrNotConfigured, nil}, {plugin.ErrBadResponse, nil},
	} {
		e.tvr.Errs = map[string]error{plugintest.OpDetails: tc.err}
		if err := h(ctx, b); !errors.Is(err, tc.want) {
			t.Errorf("%v: job = %v, want %v", tc.err, err, tc.want)
		}
		if got := e.saved(t, id).Groups; len(got) != 2 {
			t.Errorf("%v: groups = %v", tc.err, got)
		}
	}
}
