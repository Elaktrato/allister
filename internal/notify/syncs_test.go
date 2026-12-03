package notify

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/settings"
)

// fakeTitles answers titles from a map; a missing id is a gone item.
type fakeTitles map[int64]string

func (f fakeTitles) ItemTitle(_ context.Context, _, id int64) (string, bool) {
	t, ok := f[id]
	return t, ok
}

// fakeTimers records the digest's timers and fires them on demand.
type fakeTimers struct {
	mu    sync.Mutex
	waits []time.Duration
	fns   []func()
}

func (f *fakeTimers) after(d time.Duration, fn func()) func() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.waits = append(f.waits, d)
	f.fns = append(f.fns, fn)
	i := len(f.fns) - 1
	return func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		stopped := f.fns[i] != nil
		f.fns[i] = nil
		return stopped
	}
}

// fire runs timer i (as the runtime would, once).
func (f *fakeTimers) fire(t *testing.T, i int) {
	t.Helper()
	f.mu.Lock()
	if i >= len(f.fns) || f.fns[i] == nil {
		f.mu.Unlock()
		t.Fatalf("timer %d not pending (%d started)", i, len(f.fns))
	}
	fn := f.fns[i]
	f.fns[i] = nil
	f.mu.Unlock()
	fn()
}

func (f *fakeTimers) started() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.fns)
}

func newDigest(titles fakeTitles) (*SyncDigest, *fakeTimers, *sink) {
	timers, out := &fakeTimers{}, &sink{}
	return NewSyncDigest(SyncDigestDeps{Titles: titles, Out: out, AfterFunc: timers.after}), timers, out
}

func TestSyncDigestOncePerHour(t *testing.T) {
	d, timers, out := newDigest(fakeTitles{1: "Alpha", 2: "Beta", 3: "Gamma"})
	d.Failed(1, 1)
	d.Failed(1, 2)
	d.Failed(1, 1) // the same item twice is listed once
	if timers.started() != 1 || timers.waits[0] != time.Hour {
		t.Fatalf("timers %v, want one of 1h", timers.waits)
	}
	if got := out.take(); len(got) != 0 {
		t.Fatalf("sent before the hour: %+v", got)
	}
	timers.fire(t, 0)
	want := Event{UserID: 1, Type: Sync, Title: "Background sync failed", Message: "2 items could not be synced:\nAlpha\nBeta"}
	if got := out.take(); len(got) != 1 || got[0] != want {
		t.Fatalf("digest %+v, want %+v", got, want)
	}
	// the next give-up starts a new hour
	d.Failed(1, 3)
	if timers.started() != 2 || timers.waits[1] != time.Hour {
		t.Fatalf("timers %v", timers.waits)
	}
	timers.fire(t, 1)
	want = Event{UserID: 1, Type: Sync, Title: "Background sync failed", Message: "1 item could not be synced:\nGamma"}
	if got := out.take(); len(got) != 1 || got[0] != want {
		t.Fatalf("second digest %+v, want %+v", got, want)
	}
}

func TestSyncDigestCapsAndGoneItems(t *testing.T) {
	titles := fakeTitles{}
	for i := int64(1); i <= 25; i++ {
		if i != 2 {
			titles[i] = fmt.Sprintf("T%d", i)
		}
	}
	d, timers, out := newDigest(titles)
	for i := int64(1); i <= 25; i++ {
		d.Failed(1, i)
	}
	timers.fire(t, 0)
	got := out.take()
	if len(got) != 1 {
		t.Fatalf("events %+v", got)
	}
	lines := strings.Split(got[0].Message, "\n")
	if lines[0] != "25 items could not be synced:" || lines[1] != "T1" || lines[2] != "item 2" ||
		len(lines) != 22 || lines[20] != "T20" || lines[21] != "and 5 more" {
		t.Fatalf("message %q", got[0].Message)
	}
}

func TestSyncDigestNilAndStop(t *testing.T) {
	var none *SyncDigest
	none.Failed(1, 1) // nil-safe
	none.Stop()
	d, timers, out := newDigest(fakeTitles{1: "Alpha"})
	d.Failed(1, 1)
	d.Stop() // shutdown drops the pending digest
	d.Failed(1, 1)
	if timers.started() != 1 {
		t.Fatalf("a stopped digest started a timer: %d", timers.started())
	}
	if got := out.take(); len(got) != 0 {
		t.Fatalf("sent %+v", got)
	}
}

func TestLibraryTitles(t *testing.T) {
	e := newReleaseEnv(t)
	ctx := context.Background()
	id := e.show("s1", "Alpha")
	titles := LibraryTitles{Library: library.New(e.d, e.reg), Settings: settings.New(e.d), Plugins: e.reg}
	if got, ok := titles.ItemTitle(ctx, 1, id); !ok || got != "Alpha" {
		t.Fatalf("default language: %q %v", got, ok)
	}
	if err := e.st.SetTitleLang(ctx, "tv", "original"); err != nil {
		t.Fatal(err)
	}
	if got, ok := titles.ItemTitle(ctx, 1, id); !ok || got != "Alpha (original)" {
		t.Fatalf("chosen language: %q %v", got, ok)
	}
	if got, ok := titles.ItemTitle(ctx, 1, id+100); ok {
		t.Fatalf("gone item: %q", got)
	}
}
