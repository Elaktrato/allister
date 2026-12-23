package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/allister/allister/internal/auth"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
	"github.com/allister/allister/internal/settings"
)

// blockingSource is the fake source whose People call waits for release
// after telling entered that it was called.
type blockingSource struct {
	*plugintest.FakeSource
	entered chan struct{}
	release chan struct{}
}

func (b *blockingSource) People(ctx context.Context, kind, id string) ([]plugin.Credit, error) {
	close(b.entered)
	<-b.release
	return b.FakeSource.People(ctx, kind, id)
}

// TestJobOfDeletedUserCannotWrite: a sync job already running when its
// user is deleted ends with ErrPermanent, writes nothing back, and its job
// row (deleted with the user) is not re-created.
func TestJobOfDeletedUserCannotWrite(t *testing.T) {
	e := newSyncEnv(t)
	lib2 := addUser(t, e, 2)
	id, err := lib2.SaveItem(context.Background(), "tv", "show", plugin.ItemData{ItemSummary: plugin.ItemSummary{
		Source: "tvdata", ID: "42", Kind: "show", Titles: []plugin.Title{{Lang: "en", Text: "T"}},
	}}, library.WithSyncState("pending"))
	if err != nil {
		t.Fatal(err)
	}
	actor := person("a1", "")
	e.src.Credits = []plugin.Credit{{Role: "actor", Person: person("c1", ""), With: &actor, WithRole: "Voice"}}
	src := &blockingSource{FakeSource: e.src, entered: make(chan struct{}), release: make(chan struct{})}
	e.tv.Sources["tvdata"] = src

	q := testQueue(t, e.d, newClock())
	var herr error
	q.Register(KindSyncItem, func(ctx context.Context, p json.RawMessage) error {
		herr = SyncItem(e.deps)(ctx, p)
		return herr
	})
	jid := enqueue(t, q, KindSyncItem, SyncPayload{UserID: 2, ItemID: id, PluginID: "tv"})
	ran := make(chan error, 1)
	go func() {
		_, err := q.runOnce(context.Background())
		ran <- err
	}()
	select {
	case <-src.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the job never asked the source")
	}

	st := settings.New(e.d)
	store := auth.NewStore(e.d, st, func(id int64) auth.SettingsStore { return st.For(id) }, time.Now)
	if err := store.DeleteUser(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	close(src.release)
	if err := <-ran; err != nil {
		t.Fatal(err)
	}

	if !errors.Is(herr, ErrPermanent) {
		t.Errorf("handler error = %v, want ErrPermanent", herr)
	}
	for _, c := range []struct {
		q    string
		args []any
	}{
		{`SELECT count(*) FROM jobs WHERE id >= ?`, []any{jid}},
		{`SELECT count(*) FROM items WHERE user_id = 2`, nil},
		{`SELECT count(*) FROM people WHERE user_id = 2`, nil},
		{`SELECT count(*) FROM users WHERE id = 2`, nil},
	} {
		var n int
		if err := e.d.QueryRow(c.q, c.args...).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s = %d, %v, want 0", c.q, n, err)
		}
	}
	rows, err := e.d.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Error("foreign key violations after the job")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

// TestEndIfUserGone: a failing job of a user who no longer exists fails for
// good; the same failure of an existing user, a success and a payload
// without a user are left as they are.
func TestEndIfUserGone(t *testing.T) {
	e := newSyncEnv(t)
	boom := errors.New("boom")
	for _, c := range []struct {
		raw       string
		herr      error
		permanent bool
	}{
		{`{"user_id":1}`, boom, false},
		{`{"user_id":1}`, ErrRetryLater, false},
		{`{"user_id":7}`, boom, true},
		{`{"user_id":7}`, ErrRetryLater, true},
		{`{"user_id":7}`, nil, false},
		{`{"user_id":0}`, boom, false},
		{`not json`, boom, false},
	} {
		h := endIfUserGone(e.store, func(context.Context, json.RawMessage) error { return c.herr })
		err := h(context.Background(), json.RawMessage(c.raw))
		if !errors.Is(err, c.herr) || errors.Is(err, ErrPermanent) != c.permanent {
			t.Errorf("%s %v: %v, want permanent %v", c.raw, c.herr, err, c.permanent)
		}
	}
	// every per-user handler with a library is wrapped: cancelled before it
	// reads anything, it fails for good for a deleted user and stays
	// retryable (an interrupted shutdown) for an existing one
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for kind, h := range map[string]Handler{
		KindSyncItem:    SyncItem(e.deps),
		KindRefreshItem: RefreshItem(e.deps, nil),
		KindSequelCheck: SequelCheck(e.deps),
		KindSchedule:    Schedule(ScheduleDeps{Library: e.store, Registry: e.reg}),
	} {
		for user, permanent := range map[int64]bool{1: false, 7: true} {
			raw := fmt.Sprintf(`{"user_id":%d,"item_id":1,"run_id":1,"plugin_id":"tv"}`, user)
			err := h(cancelled, json.RawMessage(raw))
			if err == nil || errors.Is(err, ErrPermanent) != permanent {
				t.Errorf("%s user %d: %v, want permanent %v", kind, user, err, permanent)
			}
		}
	}
}
