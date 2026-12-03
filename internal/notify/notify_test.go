package notify

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeTarget records what it is sent; send decides the answer.
type fakeTarget struct {
	mu   sync.Mutex
	got  []Event
	at   []time.Time
	send func(Event) error
}

func (f *fakeTarget) Send(_ context.Context, e Event, at time.Time) error {
	f.mu.Lock()
	f.got = append(f.got, e)
	f.at = append(f.at, at)
	send := f.send
	f.mu.Unlock()
	if send != nil {
		return send(e)
	}
	return nil
}

func (f *fakeTarget) events() []Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Event(nil), f.got...)
}

// fakeConfig serves a target and the switches.
type fakeConfig struct {
	target    Target
	targetErr error
	off       map[string]bool
}

func (c *fakeConfig) Target(context.Context, int64) (Target, error) { return c.target, c.targetErr }
func (c *fakeConfig) Enabled(_ context.Context, _ int64, typ string) bool {
	return !c.off[typ]
}

// logs collects log lines.
type logs struct {
	mu    sync.Mutex
	lines []string
}

func (l *logs) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logs) count(sub string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, s := range l.lines {
		if strings.Contains(s, sub) {
			n++
		}
	}
	return n
}

var clock = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func fixedNow() time.Time { return clock }

// noSleep records the waits and returns at once.
type noSleep struct {
	mu    sync.Mutex
	waits []time.Duration
}

func (s *noSleep) sleep(ctx context.Context, d time.Duration) error {
	s.mu.Lock()
	s.waits = append(s.waits, d)
	s.mu.Unlock()
	return ctx.Err()
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func start(t *testing.T, n *Notifier) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { n.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
}

func TestEventTypes(t *testing.T) {
	got := []string{Release, Import, Sync, Backup, Test}
	want := []string{"release", "import", "sync", "backup", "test"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("types = %v, want %v", got, want)
	}
}

func TestNotifierDelivers(t *testing.T) {
	ft := &fakeTarget{}
	n := New(&fakeConfig{target: ft}, (&logs{}).logf, fixedNow)
	start(t, n)
	n.Notify(Event{UserID: 1, Type: Import, Title: "Import finished", Message: "Imported 3"})
	eventually(t, "delivery", func() bool { return len(ft.events()) == 1 })
	ft.mu.Lock()
	at := ft.at[0]
	ft.mu.Unlock()
	if !at.Equal(clock) {
		t.Errorf("time = %v, want the time of Notify %v", at, clock)
	}
	eventually(t, "the last delivery", func() bool { at, _ := n.LastDelivery(1); return !at.IsZero() })
	if at, msg := n.LastDelivery(1); !at.Equal(clock) || msg != "" {
		t.Errorf("LastDelivery = %v %q, want %v and no error", at, msg, clock)
	}
}

func TestNotifierNeverBlocks(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	ft := &fakeTarget{send: func(e Event) error {
		if e.Title == "0" {
			started <- struct{}{}
			<-release
		}
		return nil
	}}
	lg := &logs{}
	n := New(&fakeConfig{target: ft}, lg.logf, fixedNow)
	start(t, n)
	n.Notify(Event{UserID: 1, Type: Sync, Title: "0"})
	<-started // the first event is being sent and hangs

	begin := time.Now()
	for i := 1; i < 1000; i++ {
		n.Notify(Event{UserID: 1, Type: Sync, Title: fmt.Sprint(i)})
	}
	if d := time.Since(begin); d > time.Second {
		t.Fatalf("1000 Notify calls took %v with a hanging target", d)
	}
	if p := n.pending(); p != queueSize {
		t.Errorf("queued = %d, want %d", p, queueSize)
	}
	if c := lg.count("dropped"); c != 999-queueSize {
		t.Errorf("drop log lines = %d, want %d", c, 999-queueSize)
	}
	close(release)
	eventually(t, "the queue to drain", func() bool { return len(ft.events()) == 1+queueSize })
	got := ft.events()
	if got[0].Title != "0" || got[1].Title != fmt.Sprint(1000-queueSize) || got[len(got)-1].Title != "999" {
		t.Errorf("delivered %s, %s ... %s; want 0, %d ... 999 (the oldest dropped)", got[0].Title, got[1].Title, got[len(got)-1].Title, 1000-queueSize)
	}
}

func TestNotifierRetriesThenDrops(t *testing.T) {
	ft := &fakeTarget{send: func(Event) error { return errors.New("gotify: HTTP 503") }}
	lg := &logs{}
	n := New(&fakeConfig{target: ft}, lg.logf, fixedNow)
	sl := &noSleep{}
	n.sleep = sl.sleep
	start(t, n)
	n.Notify(Event{UserID: 1, Type: Backup, Title: "Backup failed"})
	eventually(t, "the failure note", func() bool { _, msg := n.LastDelivery(1); return msg != "" })
	if c := len(ft.events()); c != 3 {
		t.Errorf("attempts = %d, want 3", c)
	}
	sl.mu.Lock()
	waits := append([]time.Duration(nil), sl.waits...)
	sl.mu.Unlock()
	var total time.Duration
	for _, w := range waits {
		total += w
	}
	if len(waits) != 2 || total < 9*time.Minute || total > 11*time.Minute {
		t.Errorf("waits = %v, want 2 waits of about 10 minutes together", waits)
	}
	at, msg := n.LastDelivery(1)
	if !at.Equal(clock) || !strings.Contains(msg, "HTTP 503") {
		t.Errorf("LastDelivery = %v %q", at, msg)
	}
	if lg.count("HTTP 503") != 1 || lg.count("Backup failed") != 1 {
		t.Errorf("log = %v, want one drop line naming the notification and the error", lg.lines)
	}
}

func TestNotifierRetrySucceeds(t *testing.T) {
	calls := 0
	ft := &fakeTarget{send: func(Event) error {
		calls++
		if calls < 3 {
			return errors.New("timeout")
		}
		return nil
	}}
	n := New(&fakeConfig{target: ft}, (&logs{}).logf, fixedNow)
	n.sleep = (&noSleep{}).sleep
	n.deliver(context.Background(), queued{e: Event{UserID: 1, Type: Sync, Title: "x"}, at: clock})
	if c := len(ft.events()); c != 3 {
		t.Errorf("attempts = %d, want 3", c)
	}
	if at, msg := n.LastDelivery(1); !at.Equal(clock) || msg != "" {
		t.Errorf("LastDelivery = %v %q, want a success", at, msg)
	}
}

func TestNotifierStopsRetryingOnShutdown(t *testing.T) {
	ft := &fakeTarget{send: func(Event) error { return errors.New("down") }}
	n := New(&fakeConfig{target: ft}, (&logs{}).logf, fixedNow)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n.sleep = (&noSleep{}).sleep
	n.deliver(ctx, queued{e: Event{UserID: 1, Type: Sync}, at: clock})
	if c := len(ft.events()); c > 1 {
		t.Errorf("attempts after shutdown = %d, want at most 1", c)
	}
}

func TestNotifierSkipsDisabledAndUnset(t *testing.T) {
	ft := &fakeTarget{}
	cfg := &fakeConfig{target: ft, off: map[string]bool{Release: true}}
	n := New(cfg, (&logs{}).logf, fixedNow)
	n.deliver(context.Background(), queued{e: Event{UserID: 1, Type: Release, Title: "off"}, at: clock})
	if len(ft.events()) != 0 {
		t.Error("a disabled type was sent")
	}
	cfg.target = nil
	n.deliver(context.Background(), queued{e: Event{UserID: 1, Type: Import, Title: "no target"}, at: clock})
	if len(ft.events()) != 0 {
		t.Error("sent without a target")
	}
	if at, msg := n.LastDelivery(1); !at.IsZero() || msg != "" {
		t.Errorf("LastDelivery = %v %q, want untouched", at, msg)
	}

	// The same through Run: only the enabled event arrives.
	cfg.target = ft
	start(t, n)
	n.Notify(Event{UserID: 1, Type: Release, Title: "off"})
	n.Notify(Event{UserID: 1, Type: Import, Title: "on"})
	eventually(t, "the enabled event", func() bool { return len(ft.events()) == 1 })
	if got := ft.events(); got[0].Title != "on" {
		t.Errorf("sent %v", got)
	}
}

func TestNotifierTargetError(t *testing.T) {
	lg := &logs{}
	n := New(&fakeConfig{targetErr: errors.New("notification target: invalid URL")}, lg.logf, fixedNow)
	n.deliver(context.Background(), queued{e: Event{UserID: 1, Type: Import, Title: "x"}, at: clock})
	if _, msg := n.LastDelivery(1); !strings.Contains(msg, "invalid URL") {
		t.Errorf("LastDelivery note = %q", msg)
	}
	if lg.count("invalid URL") != 1 {
		t.Errorf("log = %v", lg.lines)
	}
}

func TestSendTest(t *testing.T) {
	ft := &fakeTarget{}
	cfg := &fakeConfig{target: ft, off: map[string]bool{Test: true, Release: true, Import: true, Sync: true, Backup: true}}
	n := New(cfg, (&logs{}).logf, fixedNow)
	if err := n.SendTest(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	got := ft.events()
	if len(got) != 1 || got[0].Type != Test || got[0].Title == "" || got[0].Message == "" {
		t.Errorf("sent %+v, want one test event despite the switches", got)
	}
	if at, msg := n.LastDelivery(1); !at.IsZero() || msg != "" {
		t.Errorf("the test changed LastDelivery: %v %q", at, msg)
	}

	ft.send = func(Event) error { return errors.New("HTTP 401: access denied") }
	if err := n.SendTest(context.Background(), 1); err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Errorf("err = %v", err)
	}
	if at, _ := n.LastDelivery(1); !at.IsZero() {
		t.Error("a failed test changed LastDelivery")
	}

	cfg.target = nil
	if err := n.SendTest(context.Background(), 1); !errors.Is(err, ErrNoTarget) {
		t.Errorf("err = %v, want ErrNoTarget", err)
	}
	cfg.targetErr = errors.New("bad config")
	if err := n.SendTest(context.Background(), 1); err == nil || !strings.Contains(err.Error(), "bad config") {
		t.Errorf("err = %v", err)
	}
}

func TestNilNotifierIsSafe(t *testing.T) {
	var n *Notifier
	n.Notify(Event{UserID: 1, Type: Import}) // callers may run without notifications
	if at, msg := n.LastDelivery(1); !at.IsZero() || msg != "" {
		t.Error("nil notifier reports a delivery")
	}
}

func TestNotifierPermanentStatusIsNotRetried(t *testing.T) {
	ft := &fakeTarget{send: func(Event) error { return &StatusError{Op: "gotify", Code: 401} }}
	n := New(&fakeConfig{target: ft}, (&logs{}).logf, fixedNow)
	sl := &noSleep{}
	n.sleep = sl.sleep
	n.deliver(context.Background(), queued{e: Event{UserID: 1, Type: Backup, Title: "x"}, at: clock})
	if c := len(ft.events()); c != 1 {
		t.Errorf("attempts = %d, want 1 for a 401", c)
	}
	if len(sl.waits) != 0 {
		t.Errorf("waits = %v, want none", sl.waits)
	}
	if at, msg := n.LastDelivery(1); !at.Equal(clock) || !strings.Contains(msg, "401") {
		t.Errorf("LastDelivery = %v %q, want the note at once", at, msg)
	}
}

func TestNotifierRetriesTimeoutAndRateLimit(t *testing.T) {
	for _, code := range []int{408, 429, 500} {
		ft := &fakeTarget{send: func(Event) error { return &StatusError{Op: "ntfy", Code: code} }}
		n := New(&fakeConfig{target: ft}, (&logs{}).logf, fixedNow)
		n.sleep = (&noSleep{}).sleep
		n.deliver(context.Background(), queued{e: Event{UserID: 1, Type: Sync}, at: clock})
		if c := len(ft.events()); c != 3 {
			t.Errorf("code %d: attempts = %d, want 3", code, c)
		}
	}
}

func TestNotifierShutdownDuringRetryWaitRecordsNothing(t *testing.T) {
	ft := &fakeTarget{send: func(Event) error { return errors.New("down") }}
	n := New(&fakeConfig{target: ft}, (&logs{}).logf, fixedNow)
	n.sleep = func(context.Context, time.Duration) error { return context.Canceled }
	n.deliver(context.Background(), queued{e: Event{UserID: 1, Type: Sync}, at: clock})
	if c := len(ft.events()); c != 1 {
		t.Errorf("attempts = %d, want 1", c)
	}
	if at, msg := n.LastDelivery(1); !at.IsZero() || msg != "" {
		t.Errorf("LastDelivery = %v %q, want nothing recorded", at, msg)
	}
}

func TestSendTestNilNotifier(t *testing.T) {
	var n *Notifier
	if err := n.SendTest(context.Background(), 1); err == nil {
		t.Error("nil notifier: want an error")
	}
}
