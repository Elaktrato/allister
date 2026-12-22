package library

import (
	"testing"
	"time"

	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
)

// seasonsPlugin is the fixture tv plugin as "tvr", whose episode track is
// grouped by a season track bounded by a "seasons" field: a kind a new
// season can show up on after the entry was completed.
func seasonsPlugin() *plugintest.Plugin {
	p := plugintest.TVPlugin(plugintest.WithID("tvr"))
	k := &p.M.Kinds[0]
	k.Fields = append(k.Fields, plugin.FieldDef{Key: "seasons", Label: "Seasons", Type: plugin.FieldNumber, Min: fp(0), Editable: true})
	k.Progress.GroupKey = "season"
	for i := range k.Progress.Eligible {
		if k.Progress.Eligible[i].Key == "season" {
			k.Progress.Eligible[i].TotalField = "seasons"
		}
	}
	return p
}

// addSeasonsShow stores a "tvr" show with seasons (nil: unknown) and the
// entry e.
func addSeasonsShow(t *testing.T, l *Library, id string, seasons *float64, e Entry) int64 {
	t.Helper()
	d := tvData(id, nil)
	if seasons != nil {
		d.Fields["seasons"] = plugin.FieldValue{Num: seasons}
	}
	itemID, err := l.AddToList(bg, "tvr", "show", d, e, WithProgressKeys([]string{"season", "episode"}))
	if err != nil {
		t.Fatal(err)
	}
	return itemID
}

func TestGroupBoundedAndNewGroup(t *testing.T) {
	k := seasonsPlugin().M.Kinds[0]
	if !GroupBounded(k) {
		t.Fatal("a season track with a total field is not group bounded")
	}
	if GroupBounded(plugintest.TVPlugin().M.Kinds[0]) {
		t.Error("a kind without a group track is group bounded")
	}
	ungrouped := k
	ungrouped.Progress.Eligible = append([]plugin.ProgressDef(nil), k.Progress.Eligible...)
	for i := range ungrouped.Progress.Eligible {
		ungrouped.Progress.Eligible[i].TotalField = ""
	}
	if GroupBounded(ungrouped) {
		t.Error("a group track without a total field is group bounded")
	}
	totals := map[string]float64{"season": 2}
	for _, c := range []struct {
		season int
		want   bool
	}{{0, false}, {1, false}, {2, false}, {3, true}, {5, true}, {6, false}, {2024, false}} {
		if got := NewGroup(k, totals, nil, c.season); got != c.want {
			t.Errorf("NewGroup(season %d of 2) = %v, want %v", c.season, got, c.want)
		}
	}
	if NewGroup(k, nil, nil, 3) {
		t.Error("a season is new while the item's season count is unknown")
	}
	// the season the entry finished on wins over the count: a season
	// announced before the entry was completed, or counted by a refresh
	progress := map[string]float64{"season": 2, "episode": 10}
	if !NewGroup(k, map[string]float64{"season": 3}, progress, 3) {
		t.Error("season 3 of a show finished on season 2 (count 3) is not new")
	}
	if NewGroup(k, nil, progress, 2) {
		t.Error("the season the entry finished on is new")
	}
	if !NewGroup(k, nil, progress, 3) {
		t.Error("season 3 after finishing season 2 (count unknown) is not new")
	}
}

// TestReturningReleasesOnTheCalendar: a completed entry's releases are
// listed only past its season count, marked Returning; the release check's
// query and the bounded home query keep to active entries.
func TestReturningReleasesOnTheCalendar(t *testing.T) {
	l := newEnvWith(t, seasonsPlugin()).lib
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	done := addSeasonsShow(t, l, "r1", fp(2), Entry{Status: Completed})
	unknown := addSeasonsShow(t, l, "r2", nil, Entry{Status: Completed})
	watching := addSeasonsShow(t, l, "r3", fp(2), Entry{Status: Active})
	sched := []Airing{
		{Season: 2, Number: 8, AirsAt: now.Add(-24 * time.Hour)},
		{Season: 3, Number: 1, AirsAt: now.Add(24 * time.Hour)},
		{Season: 3, Number: 2, AirsAt: now.Add(8 * 24 * time.Hour)},
	}
	for _, id := range []int64{done, unknown, watching} {
		if err := l.SaveSchedule(bg, id, sched, now); err != nil {
			t.Fatal(err)
		}
	}
	got, err := l.ScheduleEntries(bg, now)
	if err != nil {
		t.Fatal(err)
	}
	var mine, theirs int
	for _, r := range got {
		switch r.ItemID {
		case done:
			if !r.Returning || r.Season != 3 || len(r.Titles) == 0 {
				t.Errorf("completed entry's row = %+v, want only season 3, returning", r)
			}
			mine++
		case watching:
			if r.Returning {
				t.Errorf("active entry's row is returning: %+v", r)
			}
			theirs++
		default:
			t.Errorf("row of item %d (season count unknown) listed: %+v", r.ItemID, r)
		}
	}
	if mine != 2 || theirs != 3 {
		t.Fatalf("rows: completed %d (want 2), active %d (want 3)", mine, theirs)
	}
	// a finished entry's new season that aired before the window is history
	later := now.Add(ReturningWindow + 9*24*time.Hour)
	got, err = l.ScheduleEntries(bg, later)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range got {
		if r.ItemID == done {
			t.Errorf("release %d/%d aired before the window but is listed: %+v", r.Season, r.Number, r)
		}
	}
	rel, err := l.ReleasedBetween(bg, now.Add(-48*time.Hour), now.Add(48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rel {
		if r.ItemID != watching {
			t.Errorf("ReleasedBetween lists a finished entry's release: %+v", r)
		}
	}
	home, err := l.ScheduleBetween(bg, now, now.Add(30*24*time.Hour), []ScheduleSource{{PluginID: "tvr", Source: "tvdata"}}, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range home {
		if r.ItemID != watching {
			t.Errorf("ScheduleBetween lists a finished entry's release: %+v", r)
		}
	}
}

func TestFinishedSchedules(t *testing.T) {
	l := newEnvWith(t, seasonsPlugin()).lib
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	stale := addSeasonsShow(t, l, "f1", fp(2), Entry{Status: Completed})
	fresh := addSeasonsShow(t, l, "f2", fp(2), Entry{Status: Completed})
	addSeasonsShow(t, l, "f3", nil, Entry{Status: Completed}) // season count unknown
	addSeasonsShow(t, l, "f4", fp(2), Entry{Status: Active})  // the calendar refreshes it
	addShow(t, l, "f5", fp(12), Entry{Status: Completed})     // no group track
	queued := addSeasonsShow(t, l, "f6", fp(2), Entry{Status: Completed})
	// the count is unknown, but the entry finished on season 1
	known := addSeasonsShow(t, l, "f7", nil, Entry{Status: Completed, Progress: map[string]float64{"season": 1, "episode": 8}})
	old := now.Add(-30 * 24 * time.Hour)
	if err := l.SaveSchedule(bg, stale, nil, old); err != nil {
		t.Fatal(err)
	}
	if err := l.SaveSchedule(bg, fresh, nil, now); err != nil {
		t.Fatal(err)
	}
	if _, err := l.db.Exec(`INSERT INTO jobs(kind, payload_json, run_after) VALUES ('sync_schedule', json_object('user_id', 1, 'item_id', ?), ?)`,
		queued, now.Format(scheduleLayout)); err != nil {
		t.Fatal(err)
	}
	got, err := l.FinishedSchedules(bg, now.Add(-7*24*time.Hour), "sync_schedule")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ItemID != stale || got[0].PluginID != "tvr" || got[0].Source != "tvdata" || got[1].ItemID != known {
		t.Fatalf("FinishedSchedules = %+v, want the stale completed show %d and %d", got, stale, known)
	}
	// a touched schedule is fresh again
	if err := l.TouchSchedule(bg, stale, now); err != nil {
		t.Fatal(err)
	}
	if got, err := l.FinishedSchedules(bg, now.Add(-7*24*time.Hour), "sync_schedule"); err != nil || len(got) != 1 || got[0].ItemID != known {
		t.Fatalf("after TouchSchedule: %+v, %v", got, err)
	}
}

func TestNewGroupsOncePerSeason(t *testing.T) {
	l := newEnvWith(t, seasonsPlugin()).lib
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	id := addSeasonsShow(t, l, "n1", fp(2), Entry{Status: Completed})
	if err := l.SaveSchedule(bg, id, []Airing{
		{Season: 2, Number: 8, AirsAt: now.Add(-time.Hour)},
		{Season: 3, Number: 2, AirsAt: now.Add(48 * time.Hour)},
		{Season: 3, Number: 1, AirsAt: now.Add(24 * time.Hour)},
		{Season: 4, Number: 1, AirsAt: now.Add(400 * 24 * time.Hour)},
	}, now); err != nil {
		t.Fatal(err)
	}
	since := now.Add(-ReturningWindow)
	got, err := l.NewGroups(bg, since)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Season != 3 || got[0].Number != 1 || got[1].Season != 4 ||
		!got[0].GroupStart.Equal(now.Add(24*time.Hour)) || !got[1].GroupStart.Equal(now.Add(400*24*time.Hour)) {
		t.Fatalf("NewGroups = %+v, want the first release of seasons 3 and 4", got)
	}
	// from a later since, season 3 is listed by its second release with the
	// group's real start
	if got, err := l.NewGroups(bg, now.Add(36*time.Hour)); err != nil || len(got) != 2 || got[0].Number != 2 || !got[0].GroupStart.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("NewGroups from inside season 3 = %+v, %v", got, err)
	}
	if got, err := l.NewGroups(bg, time.Time{}); err != nil || len(got) != 0 {
		t.Fatalf("NewGroups without since = %+v, %v", got, err)
	}
	if err := l.MarkGroupsNotified(bg, []GroupKey{{ItemID: id, Season: 3}}, now); err != nil {
		t.Fatal(err)
	}
	if got, err := l.NewGroups(bg, since); err != nil || len(got) != 1 || got[0].Season != 4 {
		t.Fatalf("after marking season 3: %+v, %v", got, err)
	}
	// marking again keeps the first time
	if err := l.MarkGroupsNotified(bg, []GroupKey{{ItemID: id, Season: 3}}, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := count(t, l.db, `SELECT COUNT(*) FROM notified_returns WHERE notified_at = ?`, now.Format(scheduleLayout)); n != 1 {
		t.Fatalf("records at the first time = %d, want 1", n)
	}
}

func TestNewGroupsPerUser(t *testing.T) {
	e := newEnvWith(t, seasonsPlugin())
	u1 := e.lib
	u2 := New(e.db, e.reg).For(2)
	if _, err := e.db.Exec(`INSERT INTO users(id, username, created_at) VALUES (2, 'second', 't')`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	id := addSeasonsShow(t, u1, "p1", fp(1), Entry{Status: Completed})
	if err := u1.SaveSchedule(bg, id, []Airing{{Season: 2, Number: 1, AirsAt: now}}, now); err != nil {
		t.Fatal(err)
	}
	if got, err := u2.NewGroups(bg, now.Add(-time.Hour)); err != nil || len(got) != 0 {
		t.Fatalf("user 2 sees user 1's new groups: %+v, %v", got, err)
	}
	if got, err := u2.FinishedSchedules(bg, now.Add(time.Hour), "sync_schedule"); err != nil || len(got) != 0 {
		t.Fatalf("user 2 sees user 1's finished schedules: %+v, %v", got, err)
	}
	if err := u2.MarkGroupsNotified(bg, []GroupKey{{ItemID: id, Season: 2}}, now); err != nil {
		t.Fatal(err)
	}
	if n := count(t, e.db, `SELECT COUNT(*) FROM notified_returns`); n != 0 {
		t.Fatalf("user 2 recorded user 1's group (%d rows)", n)
	}
	if got, err := u1.NewGroups(bg, now.Add(-time.Hour)); err != nil || len(got) != 1 {
		t.Fatalf("user 1's new group after user 2 marked it: %+v, %v", got, err)
	}
}
