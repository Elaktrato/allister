package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
)

// gaveUp records the queue's give-up calls.
type gaveUp struct{ kinds, payloads []string }

func (g *gaveUp) hook(kind string, payload json.RawMessage) {
	g.kinds = append(g.kinds, kind)
	g.payloads = append(g.payloads, string(payload))
}

// TestGiveUpHook: the hook hears of a job that exhausted its attempts or
// its partial runs, once, after the row is failed; retries, successes,
// ErrPermanent, unknown kinds and pauses are not give-ups.
func TestGiveUpHook(t *testing.T) {
	d := openDB(t)
	clk := newClock()
	q := testQueue(t, d, clk)
	var g gaveUp
	q.OnGiveUp(func(kind string, payload json.RawMessage) {
		var state string
		if err := d.QueryRow(`SELECT state FROM jobs WHERE kind = ?`, kind).Scan(&state); err != nil || state != "failed" {
			t.Errorf("%s: hook ran with state %q (%v)", kind, state, err)
		}
		g.hook(kind, payload)
	})
	q.Register("attempts", func(context.Context, json.RawMessage) error { return errors.New("always") })
	q.Register("partials", func(context.Context, json.RawMessage) error { return fmt.Errorf("later: %w", ErrRetryLater) })
	q.Register("permanent", func(context.Context, json.RawMessage) error { return fmt.Errorf("bad: %w", ErrPermanent) })
	q.Register("ok", func(context.Context, json.RawMessage) error { return nil })
	enqueue(t, q, "permanent", nil)
	enqueue(t, q, "ok", nil)
	enqueue(t, q, "unknown", nil)
	enqueue(t, q, "attempts", map[string]int{"item_id": 7})
	enqueue(t, q, "partials", map[string]int{"item_id": 8})
	for i := 0; i < 3+maxAttempts+maxPartials; i++ {
		clk.Advance(time.Hour)
		step(t, q)
	}
	if fmt.Sprint(g.kinds) != "[attempts partials]" ||
		g.payloads[0] != `{"item_id":7}` || g.payloads[1] != `{"item_id":8}` {
		t.Fatalf("give-ups %v %v", g.kinds, g.payloads)
	}
}

func TestSyncGiveUpItem(t *testing.T) {
	for _, tc := range []struct {
		kind    string
		payload string
		id      int64
		ok      bool
	}{
		{KindSyncItem, `{"item_id":3,"plugin_id":"p"}`, 3, true},
		{KindSyncItem, `{"item_id":3,"plugin_id":"p","cover_only":true}`, 3, true},
		{KindSchedule, `{"item_id":4,"plugin_id":"p"}`, 4, true},
		{KindRefreshItem, `{"run_id":1,"item_id":5,"plugin_id":"p"}`, 5, true},
		{KindScheduledImport, `{"plugin_id":"p","importer_id":"i"}`, 0, false},
		{"import_run", `{"import_id":1,"plugin_id":"p"}`, 0, false},
		{KindSyncItem, `not json`, 0, false},
		{KindSyncItem, `{"item_id":0}`, 0, false},
	} {
		id, ok := SyncGiveUpItem(tc.kind, json.RawMessage(tc.payload))
		if id != tc.id || ok != tc.ok {
			t.Errorf("%s %s: %d %v, want %d %v", tc.kind, tc.payload, id, ok, tc.id, tc.ok)
		}
	}
}
