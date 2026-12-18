package notify

import (
	"context"
	"testing"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
)

// withSeasons registers the fixture tv plugin as "tvr", its episodes grouped
// by a season track bounded by a "seasons" field.
func (e *releaseEnv) withSeasons() {
	e.t.Helper()
	p := plugintest.TVPlugin(plugintest.WithID("tvr"))
	k := &p.M.Kinds[0]
	zero := 0.0
	k.Fields = append(k.Fields, plugin.FieldDef{Key: "seasons", Label: "Seasons", Type: plugin.FieldNumber, Min: &zero, Editable: true})
	k.Progress.GroupKey = "season"
	for i := range k.Progress.Eligible {
		if k.Progress.Eligible[i].Key == "season" {
			k.Progress.Eligible[i].TotalField = "seasons"
		}
	}
	if err := e.reg.Register(p); err != nil {
		e.t.Fatal(err)
	}
}

// finished adds a completed "tvr" show with the season count and airings.
func (e *releaseEnv) finished(id, title string, seasons float64, airs ...library.Airing) int64 {
	e.t.Helper()
	ctx := context.Background()
	d := plugin.ItemData{ItemSummary: plugin.ItemSummary{Source: "tvdata", ID: id, Kind: "show",
		Titles: []plugin.Title{{Lang: "en", Text: title}},
		Fields: map[string]plugin.FieldValue{"seasons": {Num: &seasons}}}}
	item, err := e.lib.AddToList(ctx, "tvr", "show", d, library.Entry{Status: library.Completed})
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.lib.SaveSchedule(ctx, item, airs, e.now); err != nil {
		e.t.Fatal(err)
	}
	return item
}

func seasonAt(d time.Duration, season, n int) library.Airing {
	return library.Airing{Season: season, Number: n, AirsAt: t0.Add(d)}
}

// TestNewSeasonAlert: a completed show whose schedule gains a season past
// its season count is alerted once per season, with the start date when the
// season is still ahead; nothing is sent or recorded while release alerts
// are off.
func TestNewSeasonAlert(t *testing.T) {
	e := newReleaseEnv(t)
	e.withSeasons()
	e.finished("d", "Dark", 2,
		seasonAt(-400*24*time.Hour, 2, 8),
		seasonAt(30*24*time.Hour, 3, 1), seasonAt(37*24*time.Hour, 3, 2))
	e.finished("s", "Severance", 1, seasonAt(-48*time.Hour, 2, 1))
	e.finished("o", "Old", 3, seasonAt(-48*time.Hour, 3, 9))
	c := e.checker()
	e.configure(false, time.Time{})
	if got := e.check(c); len(got) != 0 {
		t.Fatalf("alerts off: sent %+v", got)
	}
	e.configure(true, t0)
	e.now = t0.Add(15 * time.Minute)
	got := e.check(c)
	if len(got) != 1 {
		t.Fatalf("events = %+v, want one", got)
	}
	want := "Severance: season 2 is out\nDark: season 3 starts 31 Dec 2026"
	if got[0].Type != Release || got[0].Title != "2 new seasons" || got[0].Message != want || got[0].UserID != 1 {
		t.Fatalf("event = %+v, want %q", got[0], want)
	}
	e.now = e.now.Add(15 * time.Minute)
	if got := e.check(c); len(got) != 0 {
		t.Fatalf("second check sent %+v again", got)
	}
	// one more season later is a single alert
	e.finished("x", "Extra", 1, seasonAt(24*time.Hour, 2, 1))
	e.now = e.now.Add(15 * time.Minute)
	if got := e.check(c); len(got) != 1 || got[0].Title != "New season" || got[0].Message != "Extra: season 2 starts 2 Dec 2026" {
		t.Fatalf("%+v", got)
	}
}
