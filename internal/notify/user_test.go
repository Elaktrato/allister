package notify

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allister/allister/internal/jobs"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/settings"
)

// addNotifyUser adds user id to d (user 1 exists after the migrations).
func addNotifyUser(t *testing.T, d *sql.DB, id int64) {
	t.Helper()
	if _, err := d.Exec(`INSERT INTO users(id, created_at) VALUES (?, '2026-12-03T00:00:00Z')`, id); err != nil {
		t.Fatal(err)
	}
}

// hookServer is a TLS webhook target that records the titles it receives.
type hookServer struct {
	srv    *httptest.Server
	mu     sync.Mutex
	titles []string
}

func newHookServer(t *testing.T) *hookServer {
	t.Helper()
	h := &hookServer{}
	h.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.titles = append(h.titles, string(b))
		h.mu.Unlock()
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *hookServer) got() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.titles...)
}

// webhookTo stores a webhook target at url for st with every switch on.
func webhookTo(t *testing.T, st *settings.User, url string) {
	t.Helper()
	c := settings.DefaultNotifyConfig()
	c.Target, c.WebhookURL = settings.NotifyTargetWebhook, url
	c.Release, c.Import, c.Sync, c.Backup, c.Sequel = true, true, true, true, true
	if err := st.SetNotifyConfig(context.Background(), c); err != nil {
		t.Fatal(err)
	}
}

func TestEventWithoutUserIsDropped(t *testing.T) {
	tg := &fakeTarget{}
	l := &logs{}
	n := New(&fakeConfig{target: tg}, l.logf, fixedNow)
	n.Notify(Event{Type: Import, Title: "nobody's"})
	n.Notify(Event{UserID: -1, Type: Import, Title: "negative"})
	if n.pending() != 0 {
		t.Fatalf("queued %d events without a user", n.pending())
	}
	if l.count("without a user") != 2 {
		t.Fatalf("logs %q", l.lines)
	}
	n.Notify(Event{UserID: 1, Type: Import, Title: "mine"})
	start(t, n)
	eventually(t, "delivery", func() bool { return len(tg.events()) == 1 })
	if got := tg.events(); got[0].Title != "mine" || got[0].UserID != 1 {
		t.Fatalf("delivered %+v", got)
	}
}

func TestTargetIsTheUsers(t *testing.T) {
	e := newReleaseEnv(t)
	ctx := context.Background()
	addNotifyUser(t, e.d, 2)
	addNotifyUser(t, e.d, 3)
	root := settings.New(e.d)
	h1, h2 := newHookServer(t), newHookServer(t)
	webhookTo(t, root.For(1), h1.srv.URL)
	webhookTo(t, root.For(2), h2.srv.URL)
	// user 3 has no target
	n := New(FromSettings(func(userID int64) SettingsStore { return root.For(userID) }, h1.srv.Client()), t.Logf, fixedNow)
	start(t, n)
	for _, typ := range []string{Release, Import, Sync, Backup, Sequel} {
		n.Notify(Event{UserID: 3, Type: typ, Title: "three-" + typ})
		n.Notify(Event{UserID: 2, Type: typ, Title: "two-" + typ})
		n.Notify(Event{UserID: 1, Type: typ, Title: "one-" + typ})
	}
	eventually(t, "deliveries", func() bool { return len(h1.got()) == 5 && len(h2.got()) == 5 })
	for _, b := range h1.got() {
		if !strings.Contains(b, `"one-`) {
			t.Errorf("user 1's target got %s", b)
		}
	}
	for _, b := range h2.got() {
		if !strings.Contains(b, `"two-`) {
			t.Errorf("user 2's target got %s", b)
		}
	}
	// the last delivery is each user's own
	if at, _ := n.LastDelivery(3); !at.IsZero() {
		t.Fatalf("user 3 has a last delivery at %v", at)
	}
	if at, _ := n.LastDelivery(2); at.IsZero() {
		t.Fatal("user 2 has no last delivery")
	}
	// the test message goes to the asking user's target only
	if err := n.SendTest(ctx, 3); !errors.Is(err, ErrNoTarget) {
		t.Fatalf("user 3 test: %v", err)
	}
	if err := n.SendTest(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if len(h1.got()) != 5 || len(h2.got()) != 6 {
		t.Fatalf("test went to %d/%d", len(h1.got()), len(h2.got()))
	}
	if err := n.SendTest(ctx, 0); !errors.Is(err, ErrNoTarget) {
		t.Fatalf("test without a user: %v", err)
	}
	cfg := FromSettings(func(userID int64) SettingsStore { return root.For(userID) }, nil)
	if cfg.Enabled(ctx, 3, Import) || !cfg.Enabled(ctx, 2, Import) || cfg.Enabled(ctx, 0, Test) {
		t.Fatal("Enabled is not the user's")
	}
}

func TestReleaseCheckPerUser(t *testing.T) {
	e := newReleaseEnv(t)
	ctx := context.Background()
	addNotifyUser(t, e.d, 2)
	store := library.New(e.d, e.reg)
	root := settings.New(e.d)
	e.configure(true, t0.Add(-time.Hour))
	e.show("s1", "Alpha", at(30*time.Minute, 1))
	two := &releaseEnv{t: t, d: e.d, lib: store.For(2), st: root.For(2), reg: e.reg, out: e.out, now: t0}
	two.configure(true, t0.Add(-time.Hour))
	two.show("s2", "Beta", at(30*time.Minute, 4))
	waits := 0
	c := NewReleaseChecker(ReleaseDeps{
		Library:  func(userID int64) ReleaseLibrary { return store.For(userID) },
		Settings: func(userID int64) ReleaseSettings { return root.For(userID) },
		Users:    store.UserIDs,
		Plugins:  e.reg, Out: e.out, Logf: t.Logf,
		Now: func() time.Time { return t0.Add(time.Hour) },
		Wait: func(context.Context, time.Duration) error {
			if waits++; waits > 1 {
				return context.Canceled
			}
			return nil
		},
	})
	c.Run(ctx)
	got := e.out.take()
	slices.SortFunc(got, func(a, b Event) int { return int(a.UserID - b.UserID) })
	if len(got) != 2 || got[0].UserID != 1 || got[1].UserID != 2 {
		t.Fatalf("events %+v, want one per user", got)
	}
	if !strings.Contains(got[0].Message, "Alpha") || strings.Contains(got[0].Message, "Beta") {
		t.Fatalf("user 1's message %q", got[0].Message)
	}
	if !strings.Contains(got[1].Message, "Beta") || strings.Contains(got[1].Message, "Alpha") {
		t.Fatalf("user 2's message %q", got[1].Message)
	}
	for _, uid := range []int64{1, 2} {
		wm, ok, err := root.For(uid).ReleaseWatermark(ctx)
		if err != nil || !ok || !wm.Equal(t0.Add(time.Hour)) {
			t.Fatalf("user %d watermark %v %v %v", uid, wm, ok, err)
		}
	}
	// one user's check touches only that user
	two.show("s3", "Gamma", at(90*time.Minute, 1))
	c.d.Now = func() time.Time { return t0.Add(2 * time.Hour) }
	if err := c.Check(ctx, 2); err != nil {
		t.Fatal(err)
	}
	got = e.out.take()
	if len(got) != 1 || got[0].UserID != 2 || !strings.Contains(got[0].Message, "Gamma") {
		t.Fatalf("user 2's check sent %+v", got)
	}
	if wm, _, _ := root.For(1).ReleaseWatermark(ctx); !wm.Equal(t0.Add(time.Hour)) {
		t.Fatalf("user 2's check moved user 1's watermark to %v", wm)
	}
	if err := c.Check(ctx, 0); err == nil {
		t.Fatal("a check without a user ran")
	}
}

// seqUsers is a sequel env with a library and settings per user.
type seqUsers struct {
	*seqEnv
	libs map[int64]*seqLib
	sts  map[int64]*memSettings
	ids  []int64
}

func newSeqUsers(t *testing.T) *seqUsers {
	t.Helper()
	e := &seqUsers{seqEnv: newSeqEnv(t), libs: map[int64]*seqLib{}, sts: map[int64]*memSettings{}, ids: []int64{1, 2}}
	e.libs[1], e.sts[1] = e.lib, e.st
	two := &memSettings{kv: map[string]string{}, hide: map[string]bool{}, cfg: e.st.cfg}
	e.libs[2], e.sts[2] = &seqLib{ends: []library.ChainEnd{{ItemID: 7, PluginID: "tv"}}}, two
	e.c = NewSequelChecker(SequelDeps{
		Library:  func(userID int64) SequelLibrary { return e.libs[userID] },
		Settings: func(userID int64) SequelSettings { return e.sts[userID] },
		Users:    func(context.Context) ([]int64, error) { return e.ids, nil },
		Plugins:  e.reg, Out: e.out,
		EnqueueAt: func(_ context.Context, _ string, payload any, at time.Time) error {
			e.enq = append(e.enq, payload)
			e.queue = append(e.queue, payload.(jobs.SequelCheckPayload))
			return nil
		},
		Queued: func(context.Context) ([]jobs.SequelCheckPayload, error) { return e.queue, nil },
		Now:    func() time.Time { return e.now },
	})
	return e
}

func TestSequelJobsCarryUser(t *testing.T) {
	e := newSeqUsers(t)
	ctx := context.Background()
	e.advance(sequelFirst)
	e.tick()
	want := []any{
		jobs.SequelCheckPayload{UserID: 1, ItemID: 1, PluginID: "tv"},
		jobs.SequelCheckPayload{UserID: 1, ItemID: 2, PluginID: "tv"},
		jobs.SequelCheckPayload{UserID: 2, ItemID: 7, PluginID: "tv"},
	}
	if !slices.Equal(e.enq, want) {
		t.Fatalf("enqueued %+v, want %+v", e.enq, want)
	}
	// user 1's jobs are done, user 2's is not: only user 1's run ends
	e.queue = e.queue[2:]
	e.libs[1].missing = []library.MissingSequel{sequelRow("Alpha", "Alpha 2", "show", "a2", nil)}
	e.libs[2].missing = []library.MissingSequel{sequelRow("Beta", "Beta 2", "show", "b2", nil)}
	got := e.tick()
	if len(got) != 1 || got[0].UserID != 1 || !strings.Contains(got[0].Message, "Alpha 2") {
		t.Fatalf("events %+v, want user 1's only", got)
	}
	if st := e.c.Status(ctx, 2); !st.Running {
		t.Fatalf("user 2's run ended with its job pending: %+v", st)
	}
	if st := e.c.Status(ctx, 1); st.Running || st.Found != 1 {
		t.Fatalf("user 1 status %+v", st)
	}
	e.queue = nil
	got = e.tick()
	if len(got) != 1 || got[0].UserID != 2 || !strings.Contains(got[0].Message, "Beta 2") || strings.Contains(got[0].Message, "Alpha") {
		t.Fatalf("events %+v, want user 2's only", got)
	}
	// Check now is the asking user's; another user's run does not block it
	e.enq = nil
	if err := e.c.CheckNow(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if err := e.c.CheckNow(ctx, 2); !errors.Is(err, ErrSequelRunning) {
		t.Fatalf("second check now: %v", err)
	}
	if len(e.enq) != 1 || e.enq[0].(jobs.SequelCheckPayload).UserID != 2 {
		t.Fatalf("check now enqueued %+v", e.enq)
	}
	if st := e.c.Status(ctx, 1); st.Running {
		t.Fatal("user 2's check now started user 1's run")
	}
	if err := e.c.CheckNow(ctx, 0); err == nil {
		t.Fatal("check now without a user ran")
	}
}

func TestSyncDigestPerUser(t *testing.T) {
	timers, out := &fakeTimers{}, &sink{}
	titles := userTitles{1: {10: "Alpha"}, 2: {20: "Beta"}}
	d := NewSyncDigest(SyncDigestDeps{Titles: titles, Out: out, AfterFunc: timers.after})
	d.Failed(1, 10)
	d.Failed(2, 20)
	d.Failed(2, 10) // user 1's item named by user 2: not user 2's title
	d.Failed(0, 30) // no user: ignored
	if timers.started() != 2 {
		t.Fatalf("timers %d, want one per user", timers.started())
	}
	timers.fire(t, 0)
	timers.fire(t, 1)
	got := out.take()
	want := []Event{
		{UserID: 1, Type: Sync, Title: "Background sync failed", Message: "1 item could not be synced:\nAlpha"},
		{UserID: 2, Type: Sync, Title: "Background sync failed", Message: "2 items could not be synced:\nBeta\nitem 10"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("digests %+v, want %+v", got, want)
	}
}

// userTitles answers titles per user; a missing id is a gone item.
type userTitles map[int64]map[int64]string

func (f userTitles) ItemTitle(_ context.Context, userID, id int64) (string, bool) {
	t, ok := f[userID][id]
	return t, ok
}

func TestLibraryTitlesAreTheUsers(t *testing.T) {
	e := newReleaseEnv(t)
	ctx := context.Background()
	addNotifyUser(t, e.d, 2)
	id := e.show("s1", "Alpha")
	titles := LibraryTitles{Library: library.New(e.d, e.reg), Settings: settings.New(e.d), Plugins: e.reg}
	if got, ok := titles.ItemTitle(ctx, 1, id); !ok || got != "Alpha" {
		t.Fatalf("owner: %q %v", got, ok)
	}
	if got, ok := titles.ItemTitle(ctx, 2, id); ok {
		t.Fatalf("user 2 named user 1's item: %q", got)
	}
}

// TestReleaseCheckFollowsEachUsersSwitches: a plugin one user switched off
// silences that user's release alerts only.
func TestReleaseCheckFollowsEachUsersSwitches(t *testing.T) {
	e := newReleaseEnv(t)
	ctx := context.Background()
	addNotifyUser(t, e.d, 2)
	store := library.New(e.d, e.reg)
	root := settings.New(e.d)
	e.configure(true, t0.Add(-time.Hour))
	e.show("s1", "Alpha", at(30*time.Minute, 1))
	two := &releaseEnv{t: t, d: e.d, lib: store.For(2), st: root.For(2), reg: e.reg, out: e.out, now: t0}
	two.configure(true, t0.Add(-time.Hour))
	two.show("s2", "Beta", at(30*time.Minute, 4))
	if err := e.reg.For(1).SetEnabled(ctx, "tv", false); err != nil {
		t.Fatal(err)
	}
	c := NewReleaseChecker(ReleaseDeps{
		Library:  func(userID int64) ReleaseLibrary { return store.For(userID) },
		Settings: func(userID int64) ReleaseSettings { return root.For(userID) },
		Users:    store.UserIDs,
		Plugins:  e.reg, Out: e.out, Logf: t.Logf,
		Now: func() time.Time { return t0.Add(time.Hour) },
	})
	for _, uid := range []int64{1, 2} {
		if err := c.Check(ctx, uid); err != nil {
			t.Fatal(err)
		}
	}
	got := e.out.take()
	if len(got) != 1 || got[0].UserID != 2 || !strings.Contains(got[0].Message, "Beta") {
		t.Fatalf("events %+v, want user 2's only", got)
	}
}

// TestSequelPendingCountsTheUsersSwitches: a user's run waits only for the
// jobs of the plugins that user has on.
func TestSequelPendingCountsTheUsersSwitches(t *testing.T) {
	e := newSeqUsers(t)
	ctx := context.Background()
	e.queue = []jobs.SequelCheckPayload{{UserID: 1, ItemID: 1, PluginID: "tv"}, {UserID: 2, ItemID: 7, PluginID: "tv"}}
	if err := e.reg.For(1).SetEnabled(ctx, "tv", false); err != nil {
		t.Fatal(err)
	}
	for uid, want := range map[int64]int{1: 0, 2: 1} {
		r, err := e.c.forUser(uid)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := r.pending(ctx); err != nil || n != want {
			t.Fatalf("user %d pending %d (%v), want %d", uid, n, err, want)
		}
	}
	if got := e.c.enabledPlugins(2); !slices.Equal(got, []string{"tv"}) {
		t.Fatalf("user 2's enabled plugins %v", got)
	}
	if got := e.c.enabledPlugins(1); len(got) != 0 {
		t.Fatalf("user 1's enabled plugins %v", got)
	}
}
