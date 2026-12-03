package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
)

// failures records the queue's failure calls ("kind" for a give-up,
// "kind!" for a job that failed at once).
type failures struct{ kinds, payloads []string }

func (g *failures) hook(kind string, payload json.RawMessage, retried bool) {
	if !retried {
		kind += "!"
	}
	g.kinds = append(g.kinds, kind)
	g.payloads = append(g.payloads, string(payload))
}

// TestGiveUpHook: the hook hears once of every job that failed for good,
// after the row is failed: retried is true for one that exhausted its
// attempts or partial runs, false for ErrPermanent and unknown kinds;
// retries, successes and pauses are not failures.
func TestGiveUpHook(t *testing.T) {
	d := openDB(t)
	clk := newClock()
	q := testQueue(t, d, clk)
	var g failures
	q.OnFailed(func(kind string, payload json.RawMessage, retried bool) {
		var state string
		if err := d.QueryRow(`SELECT state FROM jobs WHERE kind = ?`, kind).Scan(&state); err != nil || state != "failed" {
			t.Errorf("%s: hook ran with state %q (%v)", kind, state, err)
		}
		g.hook(kind, payload, retried)
	})
	q.Register("attempts", func(context.Context, json.RawMessage) error { return errors.New("always") })
	q.Register("partials", func(context.Context, json.RawMessage) error { return fmt.Errorf("later: %w", ErrRetryLater) })
	q.Register("permanent", func(context.Context, json.RawMessage) error { return fmt.Errorf("bad: %w", ErrPermanent) })
	q.Register("ok", func(context.Context, json.RawMessage) error { return nil })
	enqueue(t, q, "permanent", map[string]int{"import_id": 1})
	enqueue(t, q, "ok", nil)
	enqueue(t, q, "unknown", nil)
	enqueue(t, q, "attempts", map[string]int{"item_id": 7})
	enqueue(t, q, "partials", map[string]int{"item_id": 8})
	for i := 0; i < 3+maxAttempts+maxPartials; i++ {
		clk.Advance(time.Hour)
		step(t, q)
	}
	if fmt.Sprint(g.kinds) != "[permanent! unknown! attempts partials]" || g.payloads[0] != `{"import_id":1}` ||
		g.payloads[2] != `{"item_id":7}` || g.payloads[3] != `{"item_id":8}` {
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
		{KindSyncItem, `{"user_id":1,"item_id":3,"plugin_id":"p"}`, 3, true},
		{KindSyncItem, `{"user_id":1,"item_id":3,"plugin_id":"p","cover_only":true}`, 3, true},
		{KindSchedule, `{"user_id":1,"item_id":4,"plugin_id":"p"}`, 4, true},
		{KindRefreshItem, `{"user_id":1,"run_id":1,"item_id":5,"plugin_id":"p"}`, 5, true},
		{KindScheduledImport, `{"plugin_id":"p","importer_id":"i"}`, 0, false},
		{"import_run", `{"import_id":1,"plugin_id":"p"}`, 0, false},
		{KindSequelCheck, `{"user_id":1,"item_id":6,"plugin_id":"p"}`, 0, false},
		{KindSyncItem, `not json`, 0, false},
		{KindSyncItem, `{"user_id":1,"item_id":0}`, 0, false},
	} {
		u, id, ok := SyncGiveUpItem(tc.kind, json.RawMessage(tc.payload))
		if id != tc.id || ok != tc.ok || (ok && u != 1) {
			t.Errorf("%s %s: %d %v, want %d %v", tc.kind, tc.payload, id, ok, tc.id, tc.ok)
		}
	}
}
