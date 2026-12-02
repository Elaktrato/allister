package notify

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/allister/allister/internal/jobs"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
	"github.com/allister/allister/internal/settings"
)

// seqLib is a fake library: fixed chain ends and missing sequels, and a
// record of what was marked.
type seqLib struct {
	ends     []library.ChainEnd
	missing  []library.MissingSequel
	marked   []library.SequelKey
	askedFor [][]string
}

func (f *seqLib) SequelChainEnds(_ context.Context, ids []string) ([]library.ChainEnd, error) {
	f.askedFor = append(f.askedFor, ids)
	return f.ends, nil
}

func (f *seqLib) MissingSequels(context.Context, []string) ([]library.MissingSequel, error) {
	var out []library.MissingSequel
	for _, m := range f.missing {
		done := false
		for _, k := range f.marked {
			done = done || k == m.Key()
		}
		if !done {
			out = append(out, m)
		}
	}
	return out, nil
}

func (f *seqLib) MarkSequelsNotified(_ context.Context, keys []library.SequelKey) error {
	f.marked = append(f.marked, keys...)
	return nil
}

// memSettings is an in-memory settings store (key/values and the config).
type memSettings struct {
	kv   map[string]string
	cfg  settings.NotifyConfig
	hide map[string]bool
}

func (m *memSettings) Get(_ context.Context, k string) (string, bool, error) {
	v, ok := m.kv[k]
	return v, ok, nil
}
func (m *memSettings) Set(_ context.Context, k, v string) error { m.kv[k] = v; return nil }
func (m *memSettings) NotifyConfig(context.Context) (settings.NotifyConfig, error) {
	return m.cfg, nil
}
func (m *memSettings) TitleLang(context.Context, string) string    { return "" }
func (m *memSettings) HideAdult(_ context.Context, id string) bool { return m.hide[id] }

type seqEnv struct {
	t    *testing.T
	lib  *seqLib
	st   *memSettings
	out  *sink
	now  time.Time
	jobs int // pending jobs
	enq  []any
	c    *SequelChecker
	reg  *plugin.Registry
}

func newSeqEnv(t *testing.T) *seqEnv {
	t.Helper()
	tv := plugintest.TVPlugin()
	k := &tv.M.Kinds[0]
	k.Fields = append(k.Fields,
		plugin.FieldDef{Key: "release_status", Label: "Status", Type: plugin.FieldEnum, EnumValues: []string{"announced", "airing"}, Show: true},
		plugin.FieldDef{Key: "rated", Label: "Rated", Type: plugin.FieldEnum, EnumValues: []string{"yes", "no"}})
	k.AdultField = "rated"
	book := plugintest.BookPlugin(plugintest.WithDefaultEnabled(false))
	reg := plugin.NewRegistry(plugintest.NewMemEnabled())
	for _, p := range []plugin.Plugin{tv, book} {
		if err := reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	e := &seqEnv{t: t, lib: &seqLib{}, out: &sink{}, now: t0, reg: reg,
		st: &memSettings{kv: map[string]string{}, hide: map[string]bool{}, cfg: settings.DefaultNotifyConfig()}}
	e.st.cfg.Target, e.st.cfg.WebhookURL = settings.NotifyTargetWebhook, "https://hook.example.com/h"
	e.lib.ends = []library.ChainEnd{{ItemID: 1, PluginID: "tv"}, {ItemID: 2, PluginID: "tv"}}
	e.c = e.checker()
	return e
}

// checker is a fresh checker (a restart builds a new one; its start is now).
func (e *seqEnv) checker() *SequelChecker {
	return NewSequelChecker(SequelDeps{
		Library: e.lib, Settings: e.st, Plugins: e.reg, Out: e.out,
		Enqueue: func(_ context.Context, kind string, payload any) error {
			if kind != jobs.KindSequelCheck {
				e.t.Errorf("job kind %q", kind)
			}
			e.enq = append(e.enq, payload)
			e.jobs++
			return nil
		},
		Pending: func(context.Context) (int, error) { return e.jobs, nil },
		Now:     func() time.Time { return e.now },
	})
}

func (e *seqEnv) tick() []Event {
	e.t.Helper()
	if err := e.c.Tick(context.Background()); err != nil {
		e.t.Fatal(err)
	}
	return e.out.take()
}

func (e *seqEnv) advance(d time.Duration) { e.now = e.now.Add(d) }

func sequelRow(from, title, kind string, id string, fields map[string]plugin.FieldValue) library.MissingSequel {
	return library.MissingSequel{FromItemID: 1, FromTitle: from, PluginID: "tv", Kind: "show", Source: "tvdata", SourceID: id,
		Titles: []plugin.Title{{Lang: "en", Text: title}}, Fields: fields}
}

func num(f float64) *float64 { return &f }

func TestSequelCheckerFirstRunDigest(t *testing.T) {
	e := newSeqEnv(t)
	e.lib.missing = []library.MissingSequel{
		sequelRow("Alpha", "Alpha 2", "show", "a2", map[string]plugin.FieldValue{
			"type": {Text: "series"}, "release_status": {Text: "announced"}, "year": {Num: num(2027)}, "rated": {Text: "no"}}),
		sequelRow("Beta", "Beta 2", "show", "b2", nil),
	}
	if got := e.tick(); len(got) != 0 || len(e.enq) != 0 {
		t.Fatalf("before the 10 minutes: %v %v", got, e.enq)
	}
	e.advance(9 * time.Minute)
	e.tick()
	if len(e.enq) != 0 {
		t.Fatal("started before 10 minutes")
	}
	e.advance(time.Minute)
	if got := e.tick(); len(got) != 0 {
		t.Fatalf("sent while jobs pending: %v", got)
	}
	if len(e.enq) != 2 || e.enq[0] != (jobs.SequelCheckPayload{ItemID: 1, PluginID: "tv"}) {
		t.Fatalf("enqueued %+v", e.enq)
	}
	if st := e.c.Status(context.Background()); !st.Running || !st.LastRun.IsZero() {
		t.Fatalf("status while running %+v", st)
	}
	e.tick()
	if len(e.out.events) != 0 {
		t.Fatal("sent before the jobs finished")
	}
	e.jobs = 0
	got := e.tick()
	want := Event{Type: Sequel, Title: "2 sequels you don't have yet",
		Message: "Alpha: sequel Alpha 2 — Year: 2027, Status: announced\nBeta: sequel Beta 2"}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if len(e.lib.marked) != 2 {
		t.Fatalf("marked %v", e.lib.marked)
	}
	st := e.c.Status(context.Background())
	if st.Running || !st.LastRun.Equal(e.now) || st.Asked != 2 || st.Found != 2 {
		t.Fatalf("status %+v", st)
	}
	if got := e.tick(); len(got) != 0 || len(e.enq) != 2 {
		t.Fatal("ran again at once")
	}
}

func TestSequelCheckerWeekly(t *testing.T) {
	e := newSeqEnv(t)
	e.advance(time.Hour)
	e.tick() // starts the first run
	e.jobs = 0
	e.tick() // completes it
	last := e.now
	e.lib.missing = []library.MissingSequel{sequelRow("Alpha", "Alpha 2", "show", "a2", nil)}
	e.advance(7*24*time.Hour - time.Second)
	e.tick()
	if len(e.enq) != 2 {
		t.Fatalf("ran before 7 days: %d jobs", len(e.enq))
	}
	e.advance(time.Second)
	e.tick()
	if len(e.enq) != 4 {
		t.Fatalf("no run after 7 days: %d jobs", len(e.enq))
	}
	e.jobs = 0
	got := e.tick()
	if len(got) != 1 || got[0].Title != "New sequel" || got[0].Message != "Alpha: sequel Alpha 2" {
		t.Fatalf("later run %+v", got)
	}
	if st := e.c.Status(context.Background()); !st.LastRun.After(last) {
		t.Fatalf("last run not moved: %+v", st)
	}
}

func TestSequelCheckerOffMeansNoRequests(t *testing.T) {
	e := newSeqEnv(t)
	e.st.cfg.Sequel = false
	e.advance(24 * time.Hour)
	e.tick()
	if len(e.enq) != 0 || len(e.lib.askedFor) != 0 {
		t.Fatal("asked while switched off")
	}
	if err := e.c.CheckNow(context.Background()); !errors.Is(err, ErrSequelOff) {
		t.Fatalf("CheckNow off = %v", err)
	}
	e.st.cfg.Sequel, e.st.cfg.Target = true, ""
	e.tick()
	if len(e.enq) != 0 {
		t.Fatal("asked without a target")
	}
}

func TestSequelCheckerSwitchedOffMidRun(t *testing.T) {
	e := newSeqEnv(t)
	e.lib.missing = []library.MissingSequel{sequelRow("Alpha", "Alpha 2", "show", "a2", nil)}
	e.advance(time.Hour)
	e.tick()
	if len(e.enq) != 2 {
		t.Fatal("run not started")
	}
	e.st.cfg.Sequel = false
	e.jobs = 0
	if got := e.tick(); len(got) != 0 {
		t.Fatalf("sent while off: %v", got)
	}
	if len(e.lib.marked) != 0 {
		t.Fatalf("recorded while off: %v", e.lib.marked)
	}
	if st := e.c.Status(context.Background()); st.Running {
		t.Fatal("run still marked running")
	}
	// back on: the sequel is still alerted, as the first run
	e.st.cfg.Sequel = true
	e.advance(time.Hour)
	e.tick()
	e.jobs = 0
	got := e.tick()
	if len(got) != 1 || got[0].Title != "1 sequel you don't have yet" {
		t.Fatalf("after switching on: %+v", got)
	}
}

func TestSequelCheckerResumesAfterRestart(t *testing.T) {
	e := newSeqEnv(t)
	e.lib.missing = []library.MissingSequel{sequelRow("Alpha", "Alpha 2", "show", "a2", nil)}
	e.advance(time.Hour)
	e.tick()
	if len(e.enq) != 2 {
		t.Fatal("run not started")
	}
	// restart: a new checker, the queued jobs survive, the settings stay
	e.c = e.checker()
	if st := e.c.Status(context.Background()); !st.Running {
		t.Fatal("run lost over the restart")
	}
	e.tick()
	if len(e.enq) != 2 || len(e.out.events) != 0 {
		t.Fatalf("restarted or sent early: %d jobs, %v", len(e.enq), e.out.events)
	}
	e.jobs = 0
	got := e.tick()
	if len(got) != 1 || got[0].Title != "1 sequel you don't have yet" {
		t.Fatalf("after restart %+v (nothing was recorded as completed: still the first run)", got)
	}
	if e.tick(); len(e.out.take()) != 0 {
		t.Fatal("sent twice")
	}
}

func TestSequelCheckerHidesAdultAndDisabled(t *testing.T) {
	e := newSeqEnv(t)
	adult := sequelRow("Alpha", "Adult 2", "show", "ad2", nil)
	adult.Adult = true
	noPlugin := sequelRow("Alpha", "Nowhere 2", "show", "n2", nil)
	noPlugin.PluginID = ""
	disabled := sequelRow("Alpha", "Book 2", "book", "bk2", nil)
	disabled.PluginID, disabled.Kind, disabled.Source = "book", "book", "books"
	shown := sequelRow("Alpha", "Shown 2", "show", "s2", nil)
	e.lib.missing = []library.MissingSequel{adult, noPlugin, disabled, shown}
	e.st.hide["tv"] = true
	e.advance(time.Hour)
	e.tick()
	e.jobs = 0
	got := e.tick()
	if len(got) != 1 || got[0].Title != "1 sequel you don't have yet" || got[0].Message != "Alpha: sequel Shown 2" {
		t.Fatalf("got %+v", got)
	}
	if len(e.lib.marked) != 1 || e.lib.marked[0].SourceID != "s2" {
		t.Fatalf("marked %v, want only the shown sequel", e.lib.marked)
	}
	// adult is alerted once the plugin shows adult titles again
	e.st.hide["tv"] = false
	e.advance(7 * 24 * time.Hour)
	e.tick()
	e.jobs = 0
	got = e.tick()
	if len(got) != 1 || !strings.Contains(got[0].Message, "Adult 2") {
		t.Fatalf("adult not alerted when shown: %+v", got)
	}
}

func TestSequelCheckerNothingFoundSendsNothing(t *testing.T) {
	e := newSeqEnv(t)
	e.advance(time.Hour)
	e.tick()
	e.jobs = 0
	if got := e.tick(); len(got) != 0 {
		t.Fatalf("sent %v", got)
	}
	if st := e.c.Status(context.Background()); st.Running || st.LastRun.IsZero() || st.Asked != 2 || st.Found != 0 {
		t.Fatalf("status %+v", st)
	}
}

func TestSequelCheckerNoChainEnds(t *testing.T) {
	e := newSeqEnv(t)
	e.lib.ends = nil
	e.advance(time.Hour)
	e.tick()
	if st := e.c.Status(context.Background()); st.Running || st.LastRun.IsZero() || st.Asked != 0 {
		t.Fatalf("status %+v", st)
	}
}

func TestSequelMessageCap(t *testing.T) {
	e := newSeqEnv(t)
	for i := range 25 {
		e.lib.missing = append(e.lib.missing, sequelRow("From", fmt.Sprintf("Title %02d", i), "show", fmt.Sprintf("id%02d", i), nil))
	}
	e.advance(time.Hour)
	e.tick()
	e.jobs = 0
	got := e.tick()
	if len(got) != 1 || got[0].Title != "25 sequels you don't have yet" {
		t.Fatalf("got %+v", got)
	}
	lines := strings.Split(got[0].Message, "\n")
	if len(lines) != 21 || lines[20] != "and 5 more" {
		t.Fatalf("%d lines, last %q", len(lines), lines[len(lines)-1])
	}
	if len(e.lib.marked) != 25 {
		t.Fatalf("all 25 are recorded, got %d", len(e.lib.marked))
	}
}

func TestSequelCheckNowStartsUnlessRunning(t *testing.T) {
	e := newSeqEnv(t)
	if err := e.c.CheckNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.enq) != 2 {
		t.Fatalf("enqueued %d", len(e.enq))
	}
	if err := e.c.CheckNow(context.Background()); !errors.Is(err, ErrSequelRunning) {
		t.Fatalf("second CheckNow = %v", err)
	}
}

func TestSequelCheckerRunTimesOut(t *testing.T) {
	e := newSeqEnv(t)
	e.lib.missing = []library.MissingSequel{sequelRow("Alpha", "Alpha 2", "show", "a2", nil)}
	e.advance(time.Hour)
	e.tick()
	e.jobs = 1 // a gated job that never finishes
	e.advance(24*time.Hour - time.Second)
	if got := e.tick(); len(got) != 0 || !e.c.Status(context.Background()).Running {
		t.Fatalf("finished early: %v", got)
	}
	e.advance(time.Second + time.Nanosecond)
	got := e.tick()
	if len(got) != 1 || got[0].Message != "Alpha: sequel Alpha 2" {
		t.Fatalf("after the timeout %+v", got)
	}
	st := e.c.Status(context.Background())
	if st.Running || st.LastRun.IsZero() {
		t.Fatalf("status %+v", st)
	}
	if err := e.c.CheckNow(context.Background()); err != nil {
		t.Fatalf("CheckNow after timeout = %v", err)
	}
}

func TestSequelCheckerEnqueueFailureRetries(t *testing.T) {
	e := newSeqEnv(t)
	fail := true
	deps := e.c.d
	deps.Enqueue = func(context.Context, string, any) error {
		if fail {
			return errors.New("db locked")
		}
		e.jobs++
		return nil
	}
	e.c = NewSequelChecker(deps)
	e.advance(time.Hour)
	if err := e.c.Tick(context.Background()); err == nil {
		t.Fatal("no error when nothing could be enqueued")
	}
	if st := e.c.Status(context.Background()); st.Running || !st.LastRun.IsZero() {
		t.Fatalf("status %+v", st)
	}
	fail = false
	e.tick()
	if e.jobs != 2 || !e.c.Status(context.Background()).Running {
		t.Fatalf("not retried: %d jobs", e.jobs)
	}
}
