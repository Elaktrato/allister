package notify

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"
)

// perUserConfig serves a target per user.
type perUserConfig struct {
	targets map[int64]Target
}

func (c *perUserConfig) Target(_ context.Context, id int64) (Target, error) {
	if t, ok := c.targets[id]; ok {
		return t, nil
	}
	return nil, nil
}
func (c *perUserConfig) Enabled(context.Context, int64, string) bool { return true }

func titles(es []Event) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.Title)
	}
	return out
}

func TestFairSlowTargetDelaysOnlyItsUser(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	slow := &fakeTarget{send: func(Event) error {
		started <- struct{}{}
		<-release
		return nil
	}}
	fast := &fakeTarget{}
	n := New(&perUserConfig{targets: map[int64]Target{1: slow, 2: fast}}, (&logs{}).logf, fixedNow)
	start(t, n)
	n.Notify(Event{UserID: 1, Type: Sync, Title: "slow"})
	<-started
	n.Notify(Event{UserID: 2, Type: Sync, Title: "fast"})
	eventually(t, "user 2's delivery while user 1's send hangs", func() bool { return len(fast.events()) == 1 })
	close(release)
}

func TestFairFailingTargetRetriesDelayOnlyItsUser(t *testing.T) {
	bad := &fakeTarget{send: func(Event) error { return fmt.Errorf("HTTP 503") }}
	good := &fakeTarget{}
	n := New(&perUserConfig{targets: map[int64]Target{1: bad, 2: good}}, (&logs{}).logf, fixedNow)
	inSleep := make(chan struct{}, 4)
	block := make(chan struct{})
	n.sleep = func(ctx context.Context, _ time.Duration) error {
		inSleep <- struct{}{}
		select {
		case <-block:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	start(t, n)
	n.Notify(Event{UserID: 1, Type: Sync, Title: "bad"})
	<-inSleep // user 1 is waiting for its retry
	n.Notify(Event{UserID: 2, Type: Sync, Title: "good"})
	eventually(t, "user 2's delivery during user 1's retry wait", func() bool { return len(good.events()) == 1 })
	close(block)
}

func TestFairQueueFullDropsOnlyThatUsersOldest(t *testing.T) {
	one, two := &fakeTarget{}, &fakeTarget{}
	n := New(&perUserConfig{targets: map[int64]Target{1: one, 2: two}}, (&logs{}).logf, fixedNow)
	for i := 0; i <= queueSize; i++ {
		n.Notify(Event{UserID: 1, Type: Sync, Title: fmt.Sprint(i)})
	}
	n.Notify(Event{UserID: 2, Type: Sync, Title: "other"})
	start(t, n)
	eventually(t, "drain", func() bool { return len(one.events()) == queueSize && len(two.events()) == 1 })
	got := titles(one.events())
	if got[0] != "1" || got[queueSize-1] != fmt.Sprint(queueSize) {
		t.Errorf("user 1 got %s ... %s, want 1 ... %d", got[0], got[queueSize-1], queueSize)
	}
	for i, s := range got {
		if s != fmt.Sprint(i+1) {
			t.Fatalf("out of order at %d: %s", i, s)
		}
	}
}

func TestFairEventsOfOneUserStayInOrder(t *testing.T) {
	ft := &fakeTarget{}
	n := New(&perUserConfig{targets: map[int64]Target{1: ft}}, (&logs{}).logf, fixedNow)
	start(t, n)
	for i := 1; i <= 5; i++ {
		n.Notify(Event{UserID: 1, Type: Sync, Title: fmt.Sprint(i)})
	}
	eventually(t, "five events", func() bool { return len(ft.events()) == 5 })
	if got := fmt.Sprint(titles(ft.events())); got != "[1 2 3 4 5]" {
		t.Errorf("order = %s", got)
	}
}

func TestFairDeletedUsersEventsAreNotSent(t *testing.T) {
	gone, kept := &fakeTarget{}, &fakeTarget{}
	n := New(&perUserConfig{targets: map[int64]Target{2: gone, 3: kept}}, (&logs{}).logf, fixedNow)
	for i := 0; i < 3; i++ {
		n.Notify(Event{UserID: 2, Type: Sync, Title: fmt.Sprint(i)})
	}
	n.Notify(Event{UserID: 3, Type: Sync, Title: "kept"})
	n.Forget(2)
	start(t, n)
	eventually(t, "user 3's event", func() bool { return len(kept.events()) == 1 })
	time.Sleep(20 * time.Millisecond)
	if got := gone.events(); len(got) != 0 {
		t.Errorf("deleted user got %v", titles(got))
	}
}

func TestFairForgetStopsARunningWorker(t *testing.T) {
	started := make(chan struct{}, 1)
	ft := &fakeTarget{send: func(Event) error { started <- struct{}{}; return fmt.Errorf("HTTP 503") }}
	n := New(&perUserConfig{targets: map[int64]Target{2: ft}}, (&logs{}).logf, fixedNow)
	waiting := make(chan struct{}, 1)
	n.sleep = func(ctx context.Context, _ time.Duration) error {
		waiting <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	start(t, n)
	n.Notify(Event{UserID: 2, Type: Sync, Title: "a"})
	n.Notify(Event{UserID: 2, Type: Sync, Title: "b"})
	<-started
	<-waiting
	n.Forget(2)
	eventually(t, "the worker to exit", func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		return len(n.workers) == 0
	})
	time.Sleep(20 * time.Millisecond)
	if c := len(ft.events()); c != 1 {
		t.Errorf("sends = %d, want only the first attempt", c)
	}
	if at, _ := n.LastDelivery(2); !at.IsZero() {
		t.Errorf("a forgotten user has a last delivery")
	}
}

func TestFairParallelEventsAreNeverLostOrDoubled(t *testing.T) {
	const users, per = 4, queueSize - 10 // below the cap, so nothing is dropped
	targets := map[int64]Target{}
	fts := map[int64]*fakeTarget{}
	for u := int64(1); u <= users; u++ {
		fts[u] = &fakeTarget{}
		targets[u] = fts[u]
	}
	n := New(&perUserConfig{targets: targets}, (&logs{}).logf, fixedNow)
	start(t, n)
	var wg sync.WaitGroup
	for u := int64(1); u <= users; u++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < per; i++ {
				// a gap now and then lets the worker run dry and exit
				if i%7 == 0 {
					runtime.Gosched()
				}
				n.Notify(Event{UserID: u, Type: Sync, Title: fmt.Sprint(i)})
			}
		}()
	}
	wg.Wait()
	for u, ft := range fts {
		eventually(t, fmt.Sprintf("user %d", u), func() bool { return len(ft.events()) >= per })
		time.Sleep(5 * time.Millisecond)
		got := titles(ft.events())
		if len(got) != per {
			t.Fatalf("user %d got %d events, want %d", u, len(got), per)
		}
		for i, s := range got {
			if s != fmt.Sprint(i) {
				t.Fatalf("user %d event %d = %s", u, i, s)
			}
		}
	}
}

func TestFairRunWaitsForWorkersAndLeaksNone(t *testing.T) {
	before := runtime.NumGoroutine()
	release := make(chan struct{})
	started := make(chan struct{}, 3)
	ft := &fakeTarget{send: func(Event) error {
		started <- struct{}{}
		<-release
		return nil
	}}
	n := New(&perUserConfig{targets: map[int64]Target{1: ft, 2: ft, 3: ft}}, (&logs{}).logf, fixedNow)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { n.Run(ctx); close(done) }()
	for u := int64(1); u <= 3; u++ {
		n.Notify(Event{UserID: u, Type: Sync, Title: "x"})
	}
	for i := 0; i < 3; i++ {
		<-started
	}
	cancel()
	select {
	case <-done:
		t.Fatal("Run returned while workers were still sending")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-done
	eventually(t, "goroutines to end", func() bool { return runtime.NumGoroutine() <= before })
	// after Run, Notify queues without starting a worker
	n.Notify(Event{UserID: 1, Type: Sync, Title: "late"})
	if n.pending() != 1 {
		t.Errorf("pending = %d, want 1", n.pending())
	}
}
