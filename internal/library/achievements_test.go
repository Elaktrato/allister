package library

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/allister/allister/internal/plugin"
)

func utc(s string) *time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return &t
}

func ach(key string, when *time.Time) plugin.Achievement {
	return plugin.Achievement{Key: key, Name: "Name " + key, Description: "Do " + key, Unlocked: when != nil, UnlockedAt: when}
}

func TestSaveAchievementsReplacesAndCounts(t *testing.T) {
	e := newEnv(t)
	id := addBook(t, e.lib, "1", nil, Entry{Status: Active})
	other := addBook(t, e.lib, "2", nil, Entry{Status: Active})
	if err := e.lib.SaveAchievements(bg, id, []plugin.Achievement{ach("old", nil)}); err != nil {
		t.Fatal(err)
	}
	undated := ach("c", nil)
	undated.Unlocked = true
	list := []plugin.Achievement{ach("b", utc("2026-03-01T10:00:00Z")), ach("a", nil), undated}
	if err := e.lib.SaveAchievements(bg, id, list); err != nil {
		t.Fatal(err)
	}
	got, err := e.lib.Achievements(bg, id)
	if err != nil || !reflect.DeepEqual(got, list) {
		t.Fatalf("achievements = %+v, %v", got, err)
	}
	pg, err := e.lib.List(bg, Query{PluginID: "book", Kind: "book"}, "en")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range pg.Rows {
		want := AchievementCount{}
		if r.Item.ID != other {
			want = AchievementCount{Unlocked: 2, Total: 3}
		}
		if r.Achievements != want {
			t.Errorf("item %d counts = %+v, want %+v", r.Item.ID, r.Achievements, want)
		}
	}
}

func TestSaveAchievementsRefuses(t *testing.T) {
	e := newEnv(t)
	id := addBook(t, e.lib, "1", nil, Entry{Status: Active})
	lockedWithTime := ach("a", utc("2026-03-01T10:00:00Z"))
	lockedWithTime.Unlocked = false
	for name, list := range map[string][]plugin.Achievement{
		"no key":           {{Name: "x"}},
		"no name":          {{Key: "x"}},
		"twice":            {ach("a", nil), ach("a", nil)},
		"long":             {{Key: "x", Name: strings.Repeat("n", 1001)}},
		"locked with time": {lockedWithTime},
	} {
		if err := e.lib.SaveAchievements(bg, id, list); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if got, err := e.lib.Achievements(bg, id); err != nil || len(got) != 0 {
		t.Fatalf("achievements = %v, %v", got, err)
	}
}

// TestAchievementUnlocks: the bounds are instants (from inclusive, to
// exclusive); an item is completed in the span of its latest unlock.
func TestAchievementUnlocks(t *testing.T) {
	e := newEnv(t)
	done := addBook(t, e.lib, "1", nil, Entry{Status: Active})
	open := addBook(t, e.lib, "2", nil, Entry{Status: Active})
	later := addBook(t, e.lib, "3", nil, Entry{Status: Active})
	for id, list := range map[int64][]plugin.Achievement{
		done:  {ach("a", utc("2025-12-31T23:59:59Z")), ach("b", utc("2026-01-01T00:00:00Z"))},
		open:  {ach("a", utc("2026-06-01T00:00:00Z")), ach("b", nil)},
		later: {ach("a", utc("2026-07-01T00:00:00Z")), ach("b", utc("2027-01-01T00:00:00Z"))},
	} {
		if err := e.lib.SaveAchievements(bg, id, list); err != nil {
			t.Fatal(err)
		}
	}
	us, completed, err := e.lib.AchievementUnlocks(bg, KindRef{"book", "book"}, *utc("2026-01-01T00:00:00Z"), *utc("2027-01-01T00:00:00Z"))
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, u := range us {
		ids = append(ids, u.ItemID)
	}
	if !reflect.DeepEqual(ids, []int64{done, open, later}) || !reflect.DeepEqual(completed, []int64{done}) {
		t.Fatalf("unlocks of %v, completed %v", ids, completed)
	}
	years, err := e.lib.FinishedYears(bg, []KindRef{{"book", "book"}})
	if err != nil || !reflect.DeepEqual(years, []int{2027, 2026, 2025}) {
		t.Fatalf("years = %v, %v", years, err)
	}
}

func TestMergeAchievements(t *testing.T) {
	for _, keepHas := range []bool{false, true} {
		e := newEnv(t)
		keep := mergeBook(t, e, "books", "k", "Dune", nil, true, "")
		other := mergeBook(t, e, "books", "o", "Dune", nil, true, "")
		want, mark := "Name o", 1
		if keepHas {
			want, mark = "Name k", 0
			if err := e.lib.SaveAchievements(bg, keep, []plugin.Achievement{ach("k", nil)}); err != nil {
				t.Fatal(err)
			}
		}
		if err := e.lib.SaveAchievements(bg, other, []plugin.Achievement{ach("o", utc("2026-03-01T10:00:00Z"))}); err != nil {
			t.Fatal(err)
		}
		if err := e.lib.SetAchievementsCompleted(bg, other, 1); err != nil {
			t.Fatal(err)
		}
		if err := e.lib.MergeItems(bg, keep, other, nil); err != nil {
			t.Fatal(err)
		}
		got, err := e.lib.Achievements(bg, keep)
		if err != nil || len(got) != 1 || got[0].Name != want {
			t.Errorf("keepHas %v: %+v, %v", keepHas, got, err)
		}
		if n, err := e.lib.AchievementsCompleted(bg, keep); err != nil || n != mark {
			t.Errorf("keepHas %v: mark %d, %v; want %d", keepHas, n, err, mark)
		}
		if n := count(t, e.db, `SELECT COUNT(*) FROM achievements`); n != 1 {
			t.Errorf("keepHas %v: %d achievements left", keepHas, n)
		}
	}
}
