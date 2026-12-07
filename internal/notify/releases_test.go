package notify

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allister/allister/internal/db"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
	"github.com/allister/allister/internal/settings"
)

// sink records the events a check sends.
type sink struct {
	mu     sync.Mutex
	events []Event
}

func (s *sink) Notify(e Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, e)
}

func (s *sink) take() []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.events
	s.events = nil
	return out
}

// releaseEnv is a database with the tv fixture (an adult flag "rated" on
// its kind), the stores and a clock.
type releaseEnv struct {
	t   *testing.T
	d   *sql.DB
	lib *library.Library
	st  *settings.User
	reg *plugin.Registry
	out *sink
	now time.Time
}

var t0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func newReleaseEnv(t *testing.T) *releaseEnv {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	reg := plugin.NewRegistry(memStores())
	tv := plugintest.TVPlugin()
	k := &tv.M.Kinds[0]
	k.Fields = append(k.Fields, plugin.FieldDef{Key: "rated", Label: "Rated", Type: plugin.FieldEnum, EnumValues: []string{"yes", "no"}, Show: true, Editable: true, Filterable: true})
	k.AdultField = "rated"
	for _, p := range []plugin.Plugin{tv, plugintest.BookPlugin()} {
		if err := reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	return &releaseEnv{t: t, d: d, lib: library.New(d, reg).For(1), st: settings.New(d).For(1), reg: reg, out: &sink{}, now: t0}
}

// memStores keeps each user's plugin switches in a store of their own.
func memStores() func(userID int64) plugin.EnabledStore {
	var mu sync.Mutex
	m := map[int64]*plugintest.MemEnabled{}
	return func(id int64) plugin.EnabledStore {
		mu.Lock()
		defer mu.Unlock()
		if m[id] == nil {
			m[id] = plugintest.NewMemEnabled()
		}
		return m[id]
	}
}

func (e *releaseEnv) libFor(int64) ReleaseLibrary  { return e.lib }
func (e *releaseEnv) stFor(int64) ReleaseSettings  { return e.st }
func userOneOnly(context.Context) ([]int64, error) { return []int64{1}, nil }

// checker is a fresh checker over the env (a restart builds a new one).
func (e *releaseEnv) checker() *ReleaseChecker {
	return NewReleaseChecker(ReleaseDeps{Library: e.libFor, Settings: e.stFor, Users: userOneOnly, Plugins: e.reg, Out: e.out,
		Now: func() time.Time { return e.now }})
}

// configure stores a webhook target with the release switch and floor.
func (e *releaseEnv) configure(release bool, since time.Time) {
	e.t.Helper()
	c := settings.DefaultNotifyConfig()
	c.Target, c.WebhookURL, c.Release, c.ReleaseSince = settings.NotifyTargetWebhook, "https://hook.example.com/h", release, since
	if err := e.st.SetNotifyConfig(context.Background(), c); err != nil {
		e.t.Fatal(err)
	}
}

// show adds an active show with the airings.
func (e *releaseEnv) show(id, title string, airs ...library.Airing) int64 {
	e.t.Helper()
	return e.add(id, title, "", airs)
}

// add adds an active show (rated "yes" or "no" unless "") with the airings.
func (e *releaseEnv) add(id, title, rated string, airs []library.Airing) int64 {
	e.t.Helper()
	ctx := context.Background()
	d := plugin.ItemData{ItemSummary: plugin.ItemSummary{Source: "tvdata", ID: id, Kind: "show",
		Titles: []plugin.Title{{Lang: "original", Text: title + " (original)"}, {Lang: "en", Text: title}}, Fields: map[string]plugin.FieldValue{}}}
	if rated != "" {
		d.Fields["rated"] = plugin.FieldValue{Text: rated}
	}
	item, err := e.lib.AddToList(ctx, "tv", "show", d, library.Entry{Status: library.Active})
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.lib.SaveSchedule(ctx, item, airs, e.now); err != nil {
		e.t.Fatal(err)
	}
	return item
}

// check runs one check at the env's clock.
func (e *releaseEnv) check(c *ReleaseChecker) []Event {
	e.t.Helper()
	if err := c.Check(context.Background(), 1); err != nil {
		e.t.Fatal(err)
	}
	return e.out.take()
}

func at(d time.Duration, n int) library.Airing { return library.Airing{Number: n, AirsAt: t0.Add(d)} }

func TestReleaseCheckNoFloodOnEnable(t *testing.T) {
	ctx := context.Background()
	e := newReleaseEnv(t)
	e.show("a", "Alpha", at(-48*time.Hour, 1), at(-time.Minute, 2), at(10*time.Minute, 3))
	// the very first check only sets the watermark, even with releases just
	// before it
	e.configure(true, time.Time{})
	c := e.checker()
	if got := e.check(c); len(got) != 0 {
		t.Fatalf("first check sent %+v", got)
	}
	if w, ok, err := e.st.ReleaseWatermark(ctx); !ok || err != nil || !w.Equal(t0) {
		t.Fatalf("watermark %v %v %v", w, ok, err)
	}
	e.now = t0.Add(15 * time.Minute)
	if got := e.check(c); len(got) != 1 || got[0].Message != "Alpha: episode 3 is out" {
		t.Fatalf("%+v", got)
	}

	// an old watermark (checks while no target was set) does not reach
	// before the moment releases were switched on
	e = newReleaseEnv(t)
	e.show("b", "Beta", at(-2*time.Hour, 1), at(-time.Minute, 2), at(5*time.Minute, 3))
	if err := e.st.SetReleaseWatermark(ctx, t0.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	e.configure(true, t0)
	e.now = t0.Add(15 * time.Minute)
	got := e.check(e.checker())
	if len(got) != 1 || got[0].Type != Release || got[0].Title != "New release" || got[0].Message != "Beta: episode 3 is out" {
		t.Fatalf("%+v", got)
	}
}

func TestReleaseCheckOnce(t *testing.T) {
	ctx := context.Background()
	e := newReleaseEnv(t)
	e.configure(true, t0.Add(-time.Hour))
	if err := e.st.SetReleaseWatermark(ctx, t0); err != nil {
		t.Fatal(err)
	}
	id := e.show("a", "Alpha", at(5*time.Minute, 1), at(2*time.Hour, 2), at(5*time.Hour, 3))
	e.now = t0.Add(15 * time.Minute)
	if got := e.check(e.checker()); len(got) != 1 || got[0].Message != "Alpha: episode 1 is out" {
		t.Fatalf("%+v", got)
	}
	// a restart checks again: nothing new
	e.now = t0.Add(16 * time.Minute)
	if got := e.check(e.checker()); len(got) != 0 {
		t.Fatalf("after restart %+v", got)
	}
	// a re-synced schedule moves release 1 past the watermark: not again
	if err := e.lib.SaveSchedule(ctx, id, []library.Airing{at(20*time.Minute, 1), at(2*time.Hour, 2), at(5*time.Hour, 3)}, e.now); err != nil {
		t.Fatal(err)
	}
	e.now = t0.Add(30 * time.Minute)
	if got := e.check(e.checker()); len(got) != 0 {
		t.Fatalf("moved release sent again %+v", got)
	}
	// Allister was down from 0:30 to 3:00: the gap is covered once
	e.now = t0.Add(3 * time.Hour)
	c := e.checker()
	if got := e.check(c); len(got) != 1 || got[0].Message != "Alpha: episode 2 is out" {
		t.Fatalf("gap %+v", got)
	}
	e.now = t0.Add(3*time.Hour + 15*time.Minute)
	if got := e.check(c); len(got) != 0 {
		t.Fatalf("gap twice %+v", got)
	}
}

func TestReleaseCheckOffPeriodNotReplayed(t *testing.T) {
	ctx := context.Background()
	e := newReleaseEnv(t)
	e.configure(false, t0.Add(-time.Hour))
	if err := e.st.SetReleaseWatermark(ctx, t0); err != nil {
		t.Fatal(err)
	}
	e.show("a", "Alpha", at(5*time.Minute, 1), at(40*time.Minute, 2))
	c := e.checker()
	e.now = t0.Add(15 * time.Minute)
	if got := e.check(c); len(got) != 0 {
		t.Fatalf("sent while off %+v", got)
	}
	if w, _, _ := e.st.ReleaseWatermark(ctx); !w.Equal(e.now) {
		t.Fatalf("watermark not advanced while off: %v", w)
	}
	// switched back on (the floor kept from before): the off period stays
	// quiet, later releases arrive
	e.configure(true, t0.Add(-time.Hour))
	e.now = t0.Add(30 * time.Minute)
	if got := e.check(c); len(got) != 0 {
		t.Fatalf("off period replayed %+v", got)
	}
	e.now = t0.Add(45 * time.Minute)
	if got := e.check(c); len(got) != 1 || got[0].Message != "Alpha: episode 2 is out" {
		t.Fatalf("%+v", got)
	}
	// without a target nothing is sent either, and the watermark moves
	c2 := settings.DefaultNotifyConfig()
	if err := e.st.SetNotifyConfig(ctx, c2); err != nil {
		t.Fatal(err)
	}
	e.show("b", "Beta", at(50*time.Minute, 1))
	e.now = t0.Add(time.Hour)
	if got := e.check(c); len(got) != 0 {
		t.Fatalf("sent without a target %+v", got)
	}
	if w, _, _ := e.st.ReleaseWatermark(ctx); !w.Equal(e.now) {
		t.Fatalf("watermark not advanced without a target: %v", w)
	}
}

func TestReleaseCheckGroups(t *testing.T) {
	ctx := context.Background()
	e := newReleaseEnv(t)
	e.configure(true, t0.Add(-time.Hour))
	if err := e.st.SetReleaseWatermark(ctx, t0); err != nil {
		t.Fatal(err)
	}
	e.show("a", "Alpha", at(time.Minute, 7), library.Airing{Season: 2, Number: 3, AirsAt: t0.Add(2 * time.Minute)})
	e.show("b", "Beta", at(3*time.Minute, 1))
	e.now = t0.Add(15 * time.Minute)
	got := e.check(e.checker())
	want := "Alpha: episode 7 is out\nAlpha: season 2, episode 3 is out\nBeta: episode 1 is out"
	if len(got) != 1 || got[0].Title != "3 new releases" || got[0].Message != want {
		t.Fatalf("%+v", got)
	}

	// more than 20 in one check: 20 lines and a count of the rest
	var airs []library.Airing
	for n := 1; n <= 25; n++ {
		airs = append(airs, at(20*time.Minute+time.Duration(n)*time.Second, n))
	}
	e.show("c", "Gamma", airs...)
	e.now = t0.Add(30 * time.Minute)
	got = e.check(e.checker())
	if len(got) != 1 || got[0].Title != "25 new releases" {
		t.Fatalf("%+v", got)
	}
	lines := strings.Split(got[0].Message, "\n")
	if len(lines) != 21 || lines[19] != "Gamma: episode 20 is out" || lines[20] != "and 5 more" {
		t.Fatalf("%q", lines)
	}
}

// TestReleaseCheckTitlesAndSkips: the title follows the plugin's title
// language; hidden (adult) items and disabled plugins send nothing.
func TestReleaseCheckTitlesAndSkips(t *testing.T) {
	ctx := context.Background()
	e := newReleaseEnv(t)
	e.configure(true, t0.Add(-time.Hour))
	if err := e.st.SetReleaseWatermark(ctx, t0); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetTitleLang(ctx, "tv", "original"); err != nil {
		t.Fatal(err)
	}
	e.show("a", "Alpha", at(time.Minute, 1))
	e.add("r", "Rated", "yes", []library.Airing{at(2*time.Minute, 1)})
	if err := e.st.SetHideAdult(ctx, "tv", true); err != nil {
		t.Fatal(err)
	}
	e.now = t0.Add(15 * time.Minute)
	if got := e.check(e.checker()); len(got) != 1 || got[0].Message != "Alpha (original): episode 1 is out" {
		t.Fatalf("%+v", got)
	}
	e.show("b", "Beta", at(20*time.Minute, 1))
	if err := e.reg.For(1).SetEnabled(ctx, "tv", false); err != nil {
		t.Fatal(err)
	}
	e.now = t0.Add(30 * time.Minute)
	if got := e.check(e.checker()); len(got) != 0 {
		t.Fatalf("disabled plugin sent %+v", got)
	}
}

// TestReleaseRunSchedule: the first check one minute after start, then
// every 15 minutes; a failing check is logged and the loop goes on.
func TestReleaseRunSchedule(t *testing.T) {
	e := newReleaseEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	var waits []time.Duration
	var logs []string
	c := NewReleaseChecker(ReleaseDeps{Library: e.libFor, Settings: e.stFor, Users: userOneOnly, Plugins: e.reg, Out: e.out,
		Now:  func() time.Time { return e.now },
		Logf: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) },
		Wait: func(_ context.Context, d time.Duration) error {
			waits = append(waits, d)
			if len(waits) == 2 {
				// a broken stored config makes the next check fail
				if err := e.st.Set(context.Background(), "notify.config", "{"); err != nil {
					t.Error(err)
				}
			}
			if len(waits) == 3 {
				cancel()
				return context.Canceled
			}
			return nil
		}})
	c.Run(ctx)
	if want := []time.Duration{time.Minute, 15 * time.Minute, 15 * time.Minute}; fmt.Sprint(waits) != fmt.Sprint(want) {
		t.Fatalf("waits %v", waits)
	}
	if len(logs) != 1 || !strings.HasPrefix(logs[0], "release check: ") {
		t.Fatalf("logs %q", logs)
	}
}

// TestReleaseCheckFirstCheckFromSince: with no watermark yet, a target saved
// before the first check counts releases from the moment it was saved.
func TestReleaseCheckFirstCheckFromSince(t *testing.T) {
	ctx := context.Background()
	e := newReleaseEnv(t)
	e.show("a", "Alpha", at(-time.Minute, 1), at(-10*time.Second, 2))
	e.configure(true, t0.Add(-30*time.Second))
	if got := e.check(e.checker()); len(got) != 1 || got[0].Message != "Alpha: episode 2 is out" {
		t.Fatalf("%+v", got)
	}
	// an unreadable watermark still starts over from now
	e = newReleaseEnv(t)
	e.show("b", "Beta", at(-10*time.Second, 1))
	e.configure(true, t0.Add(-30*time.Second))
	if err := e.st.Set(ctx, "notify.release_watermark", "broken"); err != nil {
		t.Fatal(err)
	}
	if got := e.check(e.checker()); len(got) != 0 {
		t.Fatalf("broken watermark sent %+v", got)
	}
	if w, ok, err := e.st.ReleaseWatermark(ctx); !ok || err != nil || !w.Equal(t0) {
		t.Fatalf("watermark %v %v %v", w, ok, err)
	}
}
