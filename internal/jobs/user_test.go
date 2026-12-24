package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

// userGate refuses the (user, plugin) pairs in off.
type userGate struct {
	mu    sync.Mutex
	off   map[string]bool
	calls []string
}

func (g *userGate) allow(userID int64, pluginID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	k := fmt.Sprintf("%d/%s", userID, pluginID)
	g.calls = append(g.calls, k)
	return !g.off[k]
}

func addUser(t *testing.T, e *syncEnv, id int64) *library.Library {
	t.Helper()
	if _, err := e.d.Exec(`INSERT INTO users(id, created_at) VALUES (?, '2026-12-03T00:00:00Z')`, id); err != nil {
		t.Fatal(err)
	}
	return e.store.For(id)
}

// TestGateIsPerUserAndPlugin: a plugin one user disabled pauses only that
// user's jobs; a job without a user is never gated (its handler ends it).
func TestGateIsPerUserAndPlugin(t *testing.T) {
	d := openDB(t)
	clk := newClock()
	g := &userGate{off: map[string]bool{"2/book": true}}
	q := testQueue(t, d, clk, WithPluginGate(g.allow))
	var ran []string
	q.Register("k", func(_ context.Context, p json.RawMessage) error {
		var v struct {
			UserID   int64  `json:"user_id"`
			PluginID string `json:"plugin_id"`
		}
		json.Unmarshal(p, &v)
		ran = append(ran, fmt.Sprintf("%d/%s", v.UserID, v.PluginID))
		return nil
	})
	u2 := enqueue(t, q, "k", map[string]any{"user_id": 2, "plugin_id": "book"})
	u1 := enqueue(t, q, "k", map[string]any{"user_id": 1, "plugin_id": "book"})
	none := enqueue(t, q, "k", map[string]any{"plugin_id": "book"})
	for step(t, q) {
	}
	if fmt.Sprint(ran) != "[1/book 0/book]" {
		t.Fatalf("ran %v", ran)
	}
	if row(t, d, u2).State != "pending" || row(t, d, u2).Attempts != 0 || row(t, d, u1).State != "done" || row(t, d, none).State != "done" {
		t.Fatalf("states: u2 %+v u1 %+v none %+v", row(t, d, u2), row(t, d, u1), row(t, d, none))
	}
	for _, c := range g.calls {
		if c != "1/book" && c != "2/book" {
			t.Errorf("gate asked for %s", c)
		}
	}
	g.mu.Lock()
	g.off["2/book"] = false
	g.mu.Unlock()
	if !step(t, q) || row(t, d, u2).State != "done" {
		t.Fatalf("u2's job did not resume: %+v", row(t, d, u2))
	}
}

// TestJobWithoutUserIsPermanent: every per-user job kind whose payload has
// no user fails at once instead of falling back to user 1.
func TestJobWithoutUserIsPermanent(t *testing.T) {
	e := newSyncEnv(t)
	id := e.save(t, "tvdata", "")
	handlers := map[string]Handler{
		KindSyncItem:    SyncItem(e.deps),
		KindRefreshItem: RefreshItem(e.deps, nil),
		KindSequelCheck: SequelCheck(e.deps),
		KindSeriesCover: SeriesCover(e.deps),
		KindSchedule:    Schedule(ScheduleDeps{Library: e.store, Registry: e.reg}),
		KindScheduledImport: ScheduledImport(ScheduledImportDeps{
			Imports: &fakeImports{}, Queue: &fakeScheduleQueue{},
		}),
	}
	for kind, h := range handlers {
		for _, raw := range []string{
			fmt.Sprintf(`{"item_id":%d,"plugin_id":"tv","run_id":1,"importer_id":"xml"}`, id),
			fmt.Sprintf(`{"item_id":%d,"plugin_id":"tv","run_id":1,"importer_id":"xml","user_id":0}`, id),
			fmt.Sprintf(`{"item_id":%d,"plugin_id":"tv","run_id":1,"importer_id":"xml","user_id":-1}`, id),
		} {
			err := h(context.Background(), json.RawMessage(raw))
			if !errors.Is(err, ErrPermanent) {
				t.Errorf("%s %s: %v, want ErrPermanent", kind, raw, err)
			}
		}
	}
	if e.calls() != 0 {
		t.Errorf("the source was asked %d times", e.calls())
	}
	if got := e.saved(t, id).SyncState; got != "pending" {
		t.Errorf("sync state = %q", got)
	}

	// the queue fails such a job without a retry
	clk := newClock()
	q := testQueue(t, e.d, clk)
	q.Register(KindSyncItem, SyncItem(e.deps))
	jid := enqueue(t, q, KindSyncItem, map[string]any{"item_id": id, "plugin_id": "tv"})
	step(t, q)
	if r := row(t, e.d, jid); r.State != "failed" || r.Attempts != 0 {
		t.Fatalf("job %+v", r)
	}
}

// TestSyncUsesPayloadUser: the sync works on the payload's user's library;
// an item of another user is treated as missing and left untouched.
func TestSyncUsesPayloadUser(t *testing.T) {
	e := newSyncEnv(t)
	u2 := addUser(t, e, 2)
	d := plugin.ItemData{ItemSummary: plugin.ItemSummary{
		Source: "tvdata", ID: "42", Kind: "show", CoverURL: e.srv.URL + "/ok/c2", Titles: []plugin.Title{{Lang: "en", Text: "T"}},
	}}
	id, err := u2.SaveItem(context.Background(), "tv", "show", d, library.WithSyncState("pending"))
	if err != nil {
		t.Fatal(err)
	}
	as := func(userID int64) error {
		b, _ := json.Marshal(SyncPayload{UserID: userID, ItemID: id, PluginID: "tv"})
		return SyncItem(e.deps)(context.Background(), b)
	}
	if err := as(1); err != nil {
		t.Fatalf("as user 1: %v", err)
	}
	it, err := u2.Item(context.Background(), id)
	if err != nil || it == nil {
		t.Fatal(it, err)
	}
	if it.SyncState != "pending" || isLocal(it.CoverPath) || e.calls() != 0 {
		t.Fatalf("user 1's job touched user 2's item: %+v (source calls %d)", it, e.calls())
	}
	if err := as(2); err != nil {
		t.Fatalf("as user 2: %v", err)
	}
	it, _ = u2.Item(context.Background(), id)
	if it.SyncState != "done" || !isLocal(it.CoverPath) {
		t.Fatalf("user 2's sync did not apply: %+v", it)
	}
}

// TestSweepSyncCoversEveryUser: the startup sweep enqueues the unfinished
// syncs of every user, each payload naming its item's user.
func TestSweepSyncCoversEveryUser(t *testing.T) {
	e := newSyncEnv(t)
	u2 := addUser(t, e, 2)
	id1 := e.save(t, "tvdata", "")
	d := plugin.ItemData{ItemSummary: plugin.ItemSummary{Source: "tvdata", ID: "42", Kind: "show", Titles: []plugin.Title{{Lang: "en", Text: "T"}}}}
	id2, err := u2.SaveItem(context.Background(), "tv", "show", d, library.WithSyncState("pending"))
	if err != nil {
		t.Fatal(err)
	}
	q := testQueue(t, e.d, newClock())
	n, err := q.SweepSync(context.Background(), e.store)
	if err != nil || n != 2 {
		t.Fatalf("sweep = %d, %v", n, err)
	}
	raw, err := q.ActivePayloads(context.Background(), KindSyncItem)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int64]int64{}
	for _, r := range raw {
		var p SyncPayload
		if err := json.Unmarshal(r, &p); err != nil {
			t.Fatal(err)
		}
		got[p.ItemID] = p.UserID
	}
	if len(got) != 2 || got[id1] != 1 || got[id2] != 2 {
		t.Fatalf("payload users %v (items %d, %d)", got, id1, id2)
	}
	if n, err := q.SweepSync(context.Background(), e.store); err != nil || n != 0 {
		t.Fatalf("second sweep = %d, %v", n, err)
	}
}

func TestSyncGiveUpItemReturnsUser(t *testing.T) {
	for _, tc := range []struct {
		kind, payload string
		user, item    int64
		ok            bool
	}{
		{KindSyncItem, `{"user_id":2,"item_id":3,"plugin_id":"p"}`, 2, 3, true},
		{KindSchedule, `{"user_id":1,"item_id":4,"plugin_id":"p"}`, 1, 4, true},
		{KindRefreshItem, `{"user_id":3,"run_id":1,"item_id":5,"plugin_id":"p"}`, 3, 5, true},
		// no user: nobody to tell
		{KindSyncItem, `{"item_id":3,"plugin_id":"p"}`, 0, 0, false},
		{KindSyncItem, `{"user_id":0,"item_id":3,"plugin_id":"p"}`, 0, 0, false},
	} {
		u, id, ok := SyncGiveUpItem(tc.kind, json.RawMessage(tc.payload))
		if u != tc.user || id != tc.item || ok != tc.ok {
			t.Errorf("%s %s: %d %d %v, want %d %d %v", tc.kind, tc.payload, u, id, ok, tc.user, tc.item, tc.ok)
		}
	}
}

// TestJobForCarriesUser: the job builders put the user in the payload.
func TestJobForCarriesUser(t *testing.T) {
	for name, mk := range map[string]func(int64, int64) (string, any){
		"sync": SyncJobFor("p"), "cover": CoverJobFor("p"), "schedule": ScheduleJobFor("p"),
		"refresh": func(u, i int64) (string, any) { return RefreshJobFor(u, "p", 9)(i) },
	} {
		_, p := mk(2, 7)
		b, _ := json.Marshal(p)
		var v struct {
			UserID int64 `json:"user_id"`
			ItemID int64 `json:"item_id"`
		}
		if json.Unmarshal(b, &v) != nil || v.UserID != 2 || v.ItemID != 7 {
			t.Errorf("%s: %s", name, b)
		}
	}
}

type ctxUserKey struct{}

// TestHandlerContextCarriesPayloadUser: WithUserContext puts the payload's
// positive user_id into the handler's context (source credentials are read
// from it); a payload without a user, with user 0 or malformed JSON gets the
// context unchanged, so a source call there can only use the environment key.
func TestHandlerContextCarriesPayloadUser(t *testing.T) {
	d := openDB(t)
	clk := newClock()
	var calls []int64
	q := testQueue(t, d, clk, WithUserContext(func(ctx context.Context, id int64) context.Context {
		calls = append(calls, id)
		return context.WithValue(ctx, ctxUserKey{}, id)
	}))
	var seen []any
	q.Register("k", func(ctx context.Context, p json.RawMessage) error {
		seen = append(seen, ctx.Value(ctxUserKey{}))
		if !json.Valid(p) {
			return ErrPermanent
		}
		return nil
	})
	u2 := enqueue(t, q, "k", map[string]any{"user_id": 2, "plugin_id": "book"})
	if !step(t, q) || row(t, d, u2).State != "done" {
		t.Fatalf("user 2's job: %+v", row(t, d, u2))
	}
	enqueue(t, q, "k", map[string]any{"plugin_id": "book"})
	enqueue(t, q, "k", map[string]any{"user_id": 0})
	enqueue(t, q, "k", map[string]any{"user_id": -3})
	enqueue(t, q, "k", map[string]any{"user_id": "2"})
	res, err := d.Exec(`INSERT INTO jobs(kind, payload_json, run_after) VALUES ('k', 'not json {', ?)`, q.stamp(clk.Now()))
	if err != nil {
		t.Fatal(err)
	}
	bad, _ := res.LastInsertId()
	for step(t, q) {
	}
	if fmt.Sprint(seen) != "[2 <nil> <nil> <nil> <nil> <nil>]" {
		t.Fatalf("handler contexts carried %v", seen)
	}
	if fmt.Sprint(calls) != "[2]" {
		t.Fatalf("f called with %v, want only user 2", calls)
	}
	if row(t, d, bad).State != "failed" {
		t.Fatalf("malformed job: %+v", row(t, d, bad))
	}
}

// TestNoUserContextOptionLeavesContext: without the option the handler's
// context carries nothing new (the queue never invents a user).
func TestNoUserContextOptionLeavesContext(t *testing.T) {
	d := openDB(t)
	q := testQueue(t, d, newClock())
	var got any = "unset"
	q.Register("k", func(ctx context.Context, _ json.RawMessage) error {
		got = ctx.Value(ctxUserKey{})
		return nil
	})
	enqueue(t, q, "k", map[string]any{"user_id": 2})
	step(t, q)
	if got != nil {
		t.Fatalf("context value %v", got)
	}
}
