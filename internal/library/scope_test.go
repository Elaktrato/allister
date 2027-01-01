package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/allister/allister/internal/plugin"
)

func TestForKeepsTheUser(t *testing.T) {
	e := newEnv(t)
	root := New(e.db, e.reg)
	if got := root.For(7).UserID(); got != 7 {
		t.Fatalf("For(7).UserID() = %d", got)
	}
	err := root.For(7).InTransaction(context.Background(), func(tx *Library) error {
		if tx.UserID() != 7 {
			t.Fatalf("transaction view user = %d, want 7", tx.UserID())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestForZeroSeesNothing: a view without a real user (<= 0) and a view of a
// user without data read nothing of user 1 and cannot write into it.
func TestForZeroSeesNothing(t *testing.T) {
	e := newEnv(t)
	f := newScopeFixture(t, e)
	if _, err := e.db.Exec(`INSERT INTO users(id, created_at) VALUES (3, 't')`); err != nil {
		t.Fatal(err)
	}
	root := New(e.db, e.reg)
	before := dumpTables(t, e.db)
	for _, id := range []int64{0, -1, 3} {
		v := root.For(id)
		if v == nil {
			t.Fatalf("For(%d) is nil", id)
		}
		if it, err := v.Item(bg, f.book); err != nil || it != nil {
			t.Errorf("For(%d).Item = %v, %v; want nil, nil", id, it, err)
		}
		if _, err := v.ItemPluginID(bg, f.book); !errors.Is(err, ErrNoEntry) {
			t.Errorf("For(%d).ItemPluginID = %v, want ErrNoEntry", id, err)
		}
		if en, err := v.Entry(bg, f.book); err != nil || en != nil {
			t.Errorf("For(%d).Entry = %v, %v; want nil, nil", id, en, err)
		}
		if err := v.SetSyncState(bg, f.book, "done"); !errors.Is(err, ErrNoEntry) {
			t.Errorf("For(%d).SetSyncState = %v, want ErrNoEntry", id, err)
		}
		if err := v.UpsertEntry(bg, Entry{ItemID: f.book, Status: Dropped}); !errors.Is(err, ErrNoEntry) {
			t.Errorf("For(%d).UpsertEntry = %v, want ErrNoEntry", id, err)
		}
		if it, err := v.ItemBySource(bg, "book", "book", "books", "s1"); err != nil || it != nil {
			t.Errorf("For(%d).ItemBySource = %v, %v; want nil, nil", id, it, err)
		}
	}
	if got := dumpTables(t, e.db); got != before {
		t.Fatalf("views without user 1 changed the database:\n%s", diffDump(before, got))
	}
	for _, id := range []int64{0, -1} {
		if _, err := root.For(id).SaveItem(bg, "book", "book", bookData("zero")); err == nil || !strings.Contains(err.Error(), "FOREIGN KEY") {
			t.Errorf("For(%d).SaveItem = %v, want a FOREIGN KEY failure", id, err)
		}
	}
	if n := count(t, e.db, `SELECT COUNT(*) FROM items WHERE user_id <= 0`); n != 0 {
		t.Fatalf("%d items without a real user", n)
	}
}

// twoUsers returns an env with a second user and the views of users 1 and 2.
func twoUsers(t *testing.T) (e *env, u1, u2 *Library) {
	t.Helper()
	e = newEnv(t)
	if _, err := e.db.Exec(`INSERT INTO users(id, created_at) VALUES (2, 't')`); err != nil {
		t.Fatal(err)
	}
	root := New(e.db, e.reg)
	return e, root.For(1), root.For(2)
}

// scopeFixture is user 1's data the scope tests point user 2 at.
type scopeFixture struct {
	book, other, show, manual int64 // items: book (entry, 2 runs, credits, ...), other (entry), show (aired releases), manual
	pastRun, run              int64 // the book's runs 1 and 2
	person                    int64 // a credited person
	dupA, dupB                int64 // a dismissed duplicate pair
	refresh                   int64 // an open refresh run of the book plugin
	series, spin              int64 // a series of the book (linked to other) and its spin-off series
	seriesVal                 *Series
	kind                      plugin.KindDef // the book kind with series fields and a link
	list, tag, goal           int64          // a custom list and an own tag holding the book, a goal
	now                       time.Time
}

// newScopeFixture fills user 1's library (e.lib) with an item that has an
// entry, two runs, progress, a unit note, credits of two people, terms, an
// alias (from a merge), a dismissed problem, a dismissed duplicate pair, a
// manual item, an entry with a problem and a show with aired and upcoming
// releases and a dismissed problem.
func newScopeFixture(t *testing.T, e *env) *scopeFixture {
	t.Helper()
	l := e.lib
	f := &scopeFixture{}
	f.book = addBook(t, l, "s1", fp(300), Entry{Status: Completed, Rating: ip(8), Progress: map[string]float64{"pages": 300}})
	merged := mustSave(t, l, "book", "book", bookWith("s1-dup", fp(300)))
	if err := l.MergeItems(bg, f.book, merged, nil); err != nil {
		t.Fatal(err)
	}
	r, err := l.StartRun(bg, f.book, day(2026, 11, 1))
	if err != nil {
		t.Fatal(err)
	}
	f.run = r.ID
	runs, err := l.Runs(bg, f.book)
	if err != nil || len(runs) != 2 {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	f.pastRun = runs[1].ID
	if err := l.Increment(bg, f.book); err != nil { // a progress event in the new run
		t.Fatal(err)
	}
	if err := l.SetUnitNote(bg, f.run, "pages", 5, "a good page"); err != nil {
		t.Fatal(err)
	}
	if err := l.SaveCredits(bg, f.book, []plugin.Credit{
		{Role: "author", Person: plugin.PersonRef{ID: "p1", Name: "Frank", ImageURL: "https://img.example/p1.jpg"}},
		{Role: "editor", Person: plugin.PersonRef{ID: "p2", Name: "Brian"}},
	}); err != nil {
		t.Fatal(err)
	}
	people, err := l.ItemPeople(bg, f.book)
	if err != nil || len(people) != 2 {
		t.Fatalf("people = %v, %v", people, err)
	}
	f.person = people[0].ID
	if err := l.SetTerms(bg, f.book, []string{"Science Fiction"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := l.DismissAttention(bg, f.book, ProblemCover); err != nil {
		t.Fatal(err)
	}
	f.other = addBook(t, l, "s2", fp(100), Entry{Status: Active, Progress: map[string]float64{"pages": 10}})
	addBook(t, l, "s4", fp(10), Entry{Status: Completed, Progress: map[string]float64{"pages": 10}}) // completed without a rating
	f.dupA = mustSave(t, l, "book", "book", bookData("d1"))
	f.dupB = mustSave(t, l, "book", "book", bookData("d2"))
	if err := l.DismissDuplicate(bg, f.dupA, f.dupB); err != nil {
		t.Fatal(err)
	}
	md := bookData("m1")
	md.Source, md.ID = manualSource, "m1"
	f.manual = mustSave(t, l, "book", "book", md, WithSyncState("done"))
	f.show, f.now = releaseShow(t, l, "s3", Entry{Status: Active, Progress: map[string]float64{"episode": 1}})
	if _, err := e.db.Exec(`INSERT INTO airings(item_id, season, number, airs_at) VALUES (?, 0, 9, '2100-01-01T00:00:00Z')`, f.show); err != nil {
		t.Fatal(err)
	}
	if err := l.DismissAttention(bg, f.show, ProblemCover); err != nil { // the show has no cover
		t.Fatal(err)
	}
	run, _, err := l.StartRefreshRun(bg, "book")
	if err != nil {
		t.Fatal(err)
	}
	f.refresh = run.ID
	f.kind = seriesKind(t, e)
	s, err := l.CreateSeries(bg, f.book, "Saga")
	if err != nil {
		t.Fatal(err)
	}
	f.series = s.ID
	if err := l.UpdateSeriesDetails(bg, f.series, f.kind, SeriesDetails{Title: "Saga", CoverPath: "https://img.example/saga.jpg", Description: "own data", LinkedItemID: f.other,
		Fields: map[string]plugin.FieldValue{"publisher": {Text: "Acme"}}}); err != nil {
		t.Fatal(err)
	}
	side, err := l.CreateSeries(bg, addBook(t, l, "s5", fp(10), Entry{Status: Planned}), "Side")
	if err != nil {
		t.Fatal(err)
	}
	f.spin = side.ID
	if err := l.UpdateSeriesDetails(bg, f.spin, f.kind, SeriesDetails{Title: "Side", ParentID: f.series}); err != nil {
		t.Fatal(err)
	}
	if f.seriesVal, err = l.SeriesByID(bg, f.series); err != nil {
		t.Fatal(err)
	}
	list, err := l.CreateList(bg, "Favourites")
	if err != nil {
		t.Fatal(err)
	}
	f.list = list.ID
	if err := l.AddToCustomList(bg, f.list, f.book); err != nil {
		t.Fatal(err)
	}
	if err := l.SetEntryTags(bg, f.book, []string{"re-read"}); err != nil {
		t.Fatal(err)
	}
	tags, err := l.UserTags(bg)
	if err != nil || len(tags) != 1 {
		t.Fatalf("tags = %v, %v", tags, err)
	}
	f.tag = tags[0].ID
	g, err := l.SaveGoal(bg, Goal{Year: 2026, Metric: GoalFinished, Target: 5})
	if err != nil {
		t.Fatal(err)
	}
	f.goal = g.ID
	if err := l.SaveAchievements(bg, f.book, []plugin.Achievement{{Key: "a", Name: "First", Unlocked: true, UnlockedAt: utc("2026-05-01T00:00:00Z")}}); err != nil {
		t.Fatal(err)
	}
	if err := l.SetAchievementsCompleted(bg, f.book, 1); err != nil {
		t.Fatal(err)
	}
	return f
}

// errLeak: a reader handed user 2 something of user 1.
var errLeak = errors.New("user 1's data leaked")

// leakIf is errLeak when cond holds, else err.
func leakIf(cond bool, err error) error {
	if cond {
		return errLeak
	}
	return err
}

// scopeCases calls each id-taking method of the item-keyed files on view u
// with user 1's ids from f. A reader reports errLeak when it returns
// anything; a writer returns its error.
var scopeCases = map[string]func(f *scopeFixture, u *Library) error{
	"Item":  func(f *scopeFixture, u *Library) error { it, err := u.Item(bg, f.book); return leakIf(it != nil, err) },
	"Entry": func(f *scopeFixture, u *Library) error { en, err := u.Entry(bg, f.book); return leakIf(en != nil, err) },
	"UpsertEntry": func(f *scopeFixture, u *Library) error {
		return u.UpsertEntry(bg, Entry{ItemID: f.book, Status: Dropped})
	},
	"CreateEntry": func(f *scopeFixture, u *Library) error {
		return u.CreateEntry(bg, Entry{ItemID: f.manual, Status: Planned})
	},
	"RemoveEntry": func(f *scopeFixture, u *Library) error { return u.RemoveEntry(bg, f.book) },
	"DeleteItem":  func(f *scopeFixture, u *Library) error { return u.DeleteItem(bg, f.book) },
	"SetCoverPath": func(f *scopeFixture, u *Library) error {
		return u.SetCoverPath(bg, f.book, "https://img.example/x.jpg")
	},
	"SetSyncState": func(f *scopeFixture, u *Library) error { return u.SetSyncState(bg, f.book, "done") },
	"SetPersonImagePath": func(f *scopeFixture, u *Library) error {
		return u.SetPersonImagePath(bg, f.person, "https://img.example/y.jpg")
	},
	"UpdateDetails": func(f *scopeFixture, u *Library) error {
		return u.UpdateDetails(bg, f.book, DetailsUpdate{Titles: []plugin.Title{{Lang: "en", Text: "Taken"}}, Fields: map[string]plugin.FieldValue{"author": {Text: "X"}}})
	},
	"ValidateDetails": func(f *scopeFixture, u *Library) error {
		return u.ValidateDetails(bg, f.book, DetailsUpdate{Titles: []plugin.Title{{Lang: "en", Text: "Taken"}}, Fields: map[string]plugin.FieldValue{"author": {Text: "X"}}})
	},
	"SetCoverPathIf": func(f *scopeFixture, u *Library) error {
		ok, err := u.SetCoverPathIf(bg, f.book, "https://img.example/s1.jpg", "local.jpg")
		return leakIf(ok, err)
	},
	"SetBannerPath": func(f *scopeFixture, u *Library) error {
		ok, err := u.SetBannerPath(bg, f.book, "", "https://img.example/b.jpg")
		return leakIf(ok, err)
	},
	"SetTrailerThumb": func(f *scopeFixture, u *Library) error {
		ok, err := u.SetTrailerThumb(bg, f.book, "", "https://img.example/t.jpg")
		return leakIf(ok, err)
	},
	"SetPersonImagePathIf": func(f *scopeFixture, u *Library) error {
		ok, err := u.SetPersonImagePathIf(bg, f.person, "https://img.example/p1.jpg", "p1.jpg")
		return leakIf(ok, err)
	},
	"SaveCredits": func(f *scopeFixture, u *Library) error {
		return u.SaveCredits(bg, f.book, []plugin.Credit{{Role: "author", Person: plugin.PersonRef{ID: "p9", Name: "Mallory"}}})
	},
	"Credits": func(f *scopeFixture, u *Library) error {
		cs, err := u.Credits(bg, f.book)
		return leakIf(len(cs) > 0, err)
	},
	"Person": func(f *scopeFixture, u *Library) error {
		p, err := u.Person(bg, f.person)
		return leakIf(p != nil, err)
	},
	"ItemPeople": func(f *scopeFixture, u *Library) error {
		ps, err := u.ItemPeople(bg, f.book)
		return leakIf(len(ps) > 0, err)
	},
	"SetTerms":  func(f *scopeFixture, u *Library) error { return u.SetTerms(bg, f.book, []string{"Horror"}, nil) },
	"Increment": func(f *scopeFixture, u *Library) error { return u.Increment(bg, f.other) },
	"SetActiveProgress": func(f *scopeFixture, u *Library) error {
		return u.SetActiveProgress(bg, f.book, []string{"percent"})
	},
	"ClearProgress": func(f *scopeFixture, u *Library) error { return u.ClearProgress(bg, f.other, "pages") },
	"UpdateEntryTags": func(f *scopeFixture, u *Library) error {
		return u.UpdateEntryTags(bg, Entry{ItemID: f.other, Status: Dropped}, nil, []string{"mine"})
	},
	"UpdateEntry": func(f *scopeFixture, u *Library) error {
		return u.UpdateEntry(bg, Entry{ItemID: f.other, Status: Dropped}, []string{"percent"})
	},
	"ItemPluginID": func(f *scopeFixture, u *Library) error {
		p, err := u.ItemPluginID(bg, f.book)
		return leakIf(p != "", err)
	},
	"StoredProgress": func(f *scopeFixture, u *Library) error {
		m, err := u.StoredProgress(bg, f.other)
		return leakIf(len(m) > 0, err)
	},
	"MarkReleaseWatched": func(f *scopeFixture, u *Library) error {
		ok, err := u.MarkReleaseWatched(bg, f.show, 0, 3, f.now)
		return leakIf(ok, err)
	},
	"StillAiring": func(f *scopeFixture, u *Library) error { ok, err := u.StillAiring(bg, f.show); return leakIf(ok, err) },
	"Runs": func(f *scopeFixture, u *Library) error {
		rs, err := u.Runs(bg, f.book)
		return leakIf(len(rs) > 0, err)
	},
	"StartRun": func(f *scopeFixture, u *Library) error {
		_, err := u.StartRun(bg, f.book, day(2026, 11, 2))
		return err
	},
	"UpdateRun": func(f *scopeFixture, u *Library) error {
		return u.UpdateRun(bg, f.pastRun, RunUpdate{Status: Dropped})
	},
	"DeleteRun":   func(f *scopeFixture, u *Library) error { return u.DeleteRun(bg, f.pastRun) },
	"SetUnitNote": func(f *scopeFixture, u *Library) error { return u.SetUnitNote(bg, f.run, "pages", 5, "") },
	"UnitNotes": func(f *scopeFixture, u *Library) error {
		ns, err := u.UnitNotes(bg, f.run)
		return leakIf(len(ns) > 0, err)
	},
	"ItemChanges": func(f *scopeFixture, u *Library) error {
		cs, err := u.ItemChanges(bg, f.book, bookData("other"), nil, false)
		return leakIf(len(cs) > 0, err)
	},
	"ApplyChanges": func(f *scopeFixture, u *Library) error {
		_, err := u.ApplyChanges(bg, f.book, bookData("other"), nil, false, []string{"titles", "cover"})
		return err
	},
	"ConvertToSource": func(f *scopeFixture, u *Library) error { return u.ConvertToSource(bg, f.manual, bookData("conv")) },
	"FillFromSource": func(f *scopeFixture, u *Library) error {
		d := bookData("other")
		d.Genres = []string{"Horror"}
		_, err := u.FillFromSource(bg, f.book, d, nil, false)
		return err
	},
	"RaiseTotals": func(f *scopeFixture, u *Library) error {
		_, err := u.RaiseTotals(bg, f.book, bookData("other"))
		return err
	},
	"MergeItems": func(f *scopeFixture, u *Library) error { return u.MergeItems(bg, f.book, f.other, nil) },
	"MergeChanges": func(f *scopeFixture, u *Library) error {
		cs, err := u.MergeChanges(bg, f.book, f.other)
		return leakIf(len(cs) > 0, err)
	},
	"DismissDuplicate":   func(f *scopeFixture, u *Library) error { return u.DismissDuplicate(bg, f.book, f.other) },
	"DismissAttention":   func(f *scopeFixture, u *Library) error { return u.DismissAttention(bg, f.other, ProblemCover) },
	"UndismissAttention": func(f *scopeFixture, u *Library) error { return u.UndismissAttention(bg, f.book, ProblemCover) },
	"AttentionOf": func(f *scopeFixture, u *Library) error {
		ps, row, err := u.AttentionOf(bg, f.book, "")
		return leakIf(len(ps) > 0 || row != nil, err)
	},
	"SetItemFields": func(f *scopeFixture, u *Library) error {
		return u.SetItemFields(bg, f.book, map[string]plugin.FieldValue{"isbn": {Text: "123"}})
	},
	"ApplyImport": func(f *scopeFixture, u *Library) error {
		ok, err := u.ApplyImport(bg, f.other, Entry{Status: Completed}, nil)
		return leakIf(ok, err)
	},
	"Row": func(f *scopeFixture, u *Library) error { r, err := u.Row(bg, f.book, ""); return leakIf(r != nil, err) },
	"Timeline": func(f *scopeFixture, u *Library) error {
		es, err := u.Timeline(bg, f.run)
		return leakIf(len(es) > 0, err)
	},
	"Appearances": func(f *scopeFixture, u *Library) error {
		as, err := u.Appearances(bg, f.person)
		return leakIf(len(as) > 0, err)
	},
	"SaveSchedule": func(f *scopeFixture, u *Library) error {
		return u.SaveSchedule(bg, f.show, []Airing{{Number: 1, AirsAt: f.now}}, f.now)
	},
	"TouchSchedule": func(f *scopeFixture, u *Library) error {
		return u.TouchSchedule(bg, f.show, f.now)
	},
	"SaveGroups": func(f *scopeFixture, u *Library) error {
		return u.SaveGroups(bg, f.book, []plugin.GroupCount{{Number: 1, Units: 5}}, time.Now())
	},
	"SaveAchievements": func(f *scopeFixture, u *Library) error {
		return u.SaveAchievements(bg, f.book, []plugin.Achievement{{Key: "x", Name: "Mallory"}})
	},
	"Achievements": func(f *scopeFixture, u *Library) error {
		as, err := u.Achievements(bg, f.book)
		return leakIf(len(as) > 0, err)
	},
	"AchievementsCompleted": func(f *scopeFixture, u *Library) error {
		n, err := u.AchievementsCompleted(bg, f.book)
		return leakIf(n > 0, err)
	},
	"SetAchievementsCompleted": func(f *scopeFixture, u *Library) error {
		return u.SetAchievementsCompleted(bg, f.book, 9)
	},
	"RecordRefresh": func(f *scopeFixture, u *Library) error {
		return u.RecordRefresh(bg, f.refresh, RefreshFailed, "taken")
	},
	"StopRefreshRun": func(f *scopeFixture, u *Library) error {
		return u.StopRefreshRun(bg, f.refresh, RefreshStoppedCredential)
	},
	"RefreshRunByID": func(f *scopeFixture, u *Library) error {
		r, err := u.RefreshRunByID(bg, f.refresh)
		return leakIf(r != nil, err)
	},
	"AddToList": func(f *scopeFixture, u *Library) error {
		// user 1's identity is free for user 2: a new item of its own
		id, err := u.AddToList(bg, "book", "book", bookData("s1"), Entry{Status: Planned})
		if err != nil {
			return err
		}
		if id == f.book {
			return errLeak
		}
		return u.DeleteItem(bg, id)
	},
}

// silentCases may answer a foreign id with nil (a documented no-op or an
// empty read); every other case must answer not-found.
var silentCases = map[string]bool{
	"Achievements": true, "AchievementsCompleted": true,
	"Item": true, "Entry": true, "RemoveEntry": true, "SetCoverPathIf": true, "SetSeriesCoverIf": true, "SetBannerPath": true, "SetTrailerThumb": true,
	"SetPersonImagePathIf": true, "Credits": true, "Person": true, "ItemPeople": true, "StoredProgress": true, "StillAiring": true,
	"Runs": true, "UnitNotes": true, "UndismissAttention": true, "AttentionOf": true, "ApplyImport": true, "AddToList": true,
	"Row": true, "Timeline": true, "Appearances": true, "StopRefreshRun": true, "RefreshRunByID": true,
}

func TestUserTwoCannotTouchUserOnesRows(t *testing.T) {
	cases := allScopeCases()
	names := make([]string, 0, len(cases))
	for name := range cases {
		names = append(names, name)
	}
	sort.Strings(names)
	var (
		e  *env
		u2 *Library
		f  *scopeFixture
	)
	fresh := func() {
		var u1 *Library
		e, u1, u2 = twoUsers(t)
		f = newScopeFixture(t, e)
		if u1.UserID() != 1 {
			t.Fatal("fixture is not user 1's")
		}
	}
	fresh()
	for _, name := range names {
		before := dumpTables(t, e.db)
		err := cases[name](f, u2)
		notFound := isNotFound(err)
		silent := silentCases[name] || silentCollectionCases[name]
		switch {
		case errors.Is(err, errLeak):
			t.Errorf("%s: user 2 read user 1's data", name)
		case silent && err != nil && !notFound:
			t.Errorf("%s: err = %v, want nil or not-found", name, err)
		case !silent && !notFound:
			t.Errorf("%s: err = %v, want ErrNoEntry (or ErrNoRun)", name, err)
		}
		if got := dumpTables(t, e.db); got != before {
			t.Errorf("%s: user 2 changed user 1's rows:\n%s", name, diffDump(before, got))
			fresh() // the next case starts from intact data
		}
	}
}

func TestUserTwoSeesNoneOfUserOnesItems(t *testing.T) {
	e, u1, u2 := twoUsers(t)
	newScopeFixture(t, e)
	// user 2's own copy of a title user 1 has twice: no pair across users
	if _, err := u2.AddToList(bg, "book", "book", bookData("u2"), Entry{Status: Planned}); err != nil {
		t.Fatal(err)
	}
	if it, err := u2.ItemBySource(bg, "book", "book", "books", "s1"); err != nil || it != nil {
		t.Errorf("ItemBySource = %v, %v", it, err)
	}
	if it, err := u2.ItemBySource(bg, "book", "book", "books", "s1-dup"); err != nil || it != nil {
		t.Errorf("ItemBySource of user 1's alias = %v, %v", it, err)
	}
	if its, err := u2.ItemByPluginSource(bg, "book", "books", "s1"); err != nil || len(its) != 0 {
		t.Errorf("ItemByPluginSource = %v, %v", its, err)
	}
	if its, err := u2.ItemByPluginSource(bg, "book", "books", "s1-dup"); err != nil || len(its) != 0 {
		t.Errorf("ItemByPluginSource of user 1's alias = %v, %v", its, err)
	}
	if _, err := e.db.Exec(`INSERT INTO external_ids(item_id, type, value) SELECT id, 'isbn', '42' FROM items WHERE user_id = 1`); err != nil {
		t.Fatal(err)
	}
	if it, err := u2.ItemByExternalID(bg, "book", "book", "isbn", "42"); err != nil || it != nil {
		t.Errorf("ItemByExternalID = %v, %v", it, err)
	}
	ids, err := u2.ItemsToSync(bg, "book")
	if err != nil {
		t.Fatal(err)
	}
	own := count(t, e.db, `SELECT COUNT(*) FROM items WHERE user_id = 2 AND plugin_id = 'book' AND sync_state IN ('pending','partial')`)
	if len(ids) != own {
		t.Errorf("ItemsToSync = %v, want user 2's %d", ids, own)
	}
	need, err := u2.NeedsSync(bg, "sync")
	if err != nil {
		t.Fatal(err)
	}
	if len(need) != own {
		t.Errorf("NeedsSync = %v, want user 2's %d", need, own)
	}
	for _, check := range []struct {
		name string
		run  func(u *Library) (int, error)
	}{
		{"Duplicates", func(u *Library) (int, error) { ps, err := u.Duplicates(bg, "book"); return len(ps), err }},
		{"Attention", func(u *Library) (int, error) { ps, err := u.Attention(bg, "book"); return len(ps), err }},
		{"AttentionRows", func(u *Library) (int, error) { rs, err := u.AttentionRows(bg, "book", ""); return len(rs), err }},
		{"AttentionHidden", func(u *Library) (int, error) { rs, err := u.AttentionHidden(bg, "tv", ""); return len(rs), err }},
	} {
		if n, err := check.run(u1); err != nil || n == 0 {
			t.Fatalf("%s for user 1 = %d rows, %v; the fixture should give some", check.name, n, err)
		}
		if n, err := check.run(u2); err != nil || n != 0 {
			t.Errorf("%s = %d rows, %v; want none", check.name, n, err)
		}
	}
}

// noIDMethodFiles are the package's non-test files without an exported
// *Library method that takes a row id: TestScopeTableCoversEveryIDMethod
// walks every other file and checks that each such method has a scope case.
// A file listed here that gains one fails the test, and so does a new file
// that is neither listed nor has one.
// The Backup*/Restore* methods (backup*.go, restore.go) address rows by source identity, uid
// or name, never by id: TestBackupHoldsOnlyOwnRows and TestRestoreIsPerUser
// cover them (TestScopeWalkCoversBackupAndRestore checks that they call each
// one).
var noIDMethodFiles = map[string]bool{
	"admin.go": true, "backup.go": true, "backup_lists.go": true, "backup_refs.go": true, "backup_series.go": true, "restore.go": true, "export.go": true, "events.go": true, "fields.go": true, "ordered_members.go": true, "releases.go": true, "returns.go": true, "sequels.go": true, "statstime.go": true,
	"textcheck.go": true, "upgrades.go": true, "wipe.go": true, "years.go": true,
}

// idParam reports whether a parameter names a row of a user (an item, run,
// person, series, list, tag or goal): an int64 or []int64 named id, ids, a,
// b or ending in ID/Id/IDs/Ids, or a value carrying one (Entry, Goal,
// Series). Plugin and source ids are strings and name no row.
func idParam(name string, typ ast.Expr) bool {
	switch t := typ.(type) {
	case *ast.StarExpr:
		return idParam(name, t.X)
	case *ast.Ident:
		switch t.Name {
		case "Entry", "Goal", "Series":
			return true
		case "int64":
		default:
			return false
		}
	case *ast.ArrayType:
		if id, ok := t.Elt.(*ast.Ident); !ok || id.Name != "int64" {
			return false
		}
	default:
		return false
	}
	switch name {
	case "id", "ids", "a", "b":
		return true
	}
	for _, suf := range []string{"ID", "Id", "IDs", "Ids"} {
		if strings.HasSuffix(name, suf) {
			return true
		}
	}
	return false
}

func TestScopeTableCoversEveryIDMethod(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	cases := allScopeCases()
	fset := token.NewFileSet()
	seen := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		seen++
		f, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		methods := 0
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || !fn.Name.IsExported() || len(fn.Recv.List) != 1 {
				continue
			}
			if star, ok := fn.Recv.List[0].Type.(*ast.StarExpr); !ok || fmt.Sprint(star.X) != "Library" {
				continue
			}
			for _, p := range fn.Type.Params.List {
				for _, n := range p.Names {
					if !idParam(n.Name, p.Type) {
						continue
					}
					methods++
					if _, ok := cases[fn.Name.Name]; !ok {
						t.Errorf("%s: (*Library).%s takes %s but has no scope case", file, fn.Name.Name, n.Name)
					}
				}
			}
		}
		switch {
		case noIDMethodFiles[file] && methods > 0:
			t.Errorf("%s is in noIDMethodFiles but has %d id parameters: remove it from the list", file, methods)
		case !noIDMethodFiles[file] && methods == 0:
			t.Errorf("%s has no id-taking method: add it to noIDMethodFiles", file)
		}
	}
	if seen < 30 {
		t.Fatalf("walked only %d files", seen)
	}
	for file := range noIDMethodFiles {
		if _, err := os.Stat(file); err != nil {
			t.Errorf("noIDMethodFiles lists %s: %v", file, err)
		}
	}
}

// dumpTables renders every table's rows (sorted), for before/after checks.
func dumpTables(t *testing.T, d *sql.DB) string {
	t.Helper()
	rows, err := d.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name <> 'goose_db_version' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, n)
	}
	if err := closeRows(rows); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, tbl := range tables {
		rs, err := d.Query(`SELECT * FROM "` + tbl + `"`)
		if err != nil {
			t.Fatal(err)
		}
		cols, err := rs.Columns()
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for rs.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rs.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			parts := make([]string, len(vals))
			for i, v := range vals {
				if bs, ok := v.([]byte); ok {
					v = string(bs)
				}
				parts[i] = fmt.Sprintf("%s=%v", cols[i], v)
			}
			lines = append(lines, tbl+": "+strings.Join(parts, " "))
		}
		if err := closeRows(rs); err != nil {
			t.Fatal(err)
		}
		sort.Strings(lines)
		for _, ln := range lines {
			b.WriteString(ln + "\n")
		}
	}
	return b.String()
}

// diffDump lists the lines only one of two dumps has.
func diffDump(before, after string) string {
	in := func(s string) map[string]bool {
		m := map[string]bool{}
		for _, ln := range strings.Split(s, "\n") {
			m[ln] = true
		}
		return m
	}
	b, a := in(before), in(after)
	var out []string
	for ln := range b {
		if !a[ln] {
			out = append(out, "- "+ln)
		}
	}
	for ln := range a {
		if !b[ln] {
			out = append(out, "+ "+ln)
		}
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

func TestSaveItemTwoUsers(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.db.Exec(`INSERT INTO users(id, created_at) VALUES (2, 't')`); err != nil {
		t.Fatal(err)
	}
	one, err := e.lib.SaveItem(ctx, "book", "book", bookData("dune"))
	if err != nil {
		t.Fatal(err)
	}
	two, err := New(e.db, e.reg).For(2).SaveItem(ctx, "book", "book", bookData("dune"))
	if err != nil {
		t.Fatalf("user 2 saving user 1's identity: %v", err)
	}
	if two == one {
		t.Fatalf("user 2 got user 1's item %d", one)
	}
	for id, want := range map[int64]int64{one: 1, two: 2} {
		var got int64
		if err := e.db.QueryRow(`SELECT user_id FROM items WHERE id = ?`, id).Scan(&got); err != nil || got != want {
			t.Errorf("item %d: user_id = %d (%v), want %d", id, got, err, want)
		}
	}
	// the same identity again for user 1 is still refused
	if _, err := e.lib.SaveItem(ctx, "book", "book", bookData("dune")); !errors.Is(err, ErrAlreadySaved) {
		t.Fatalf("second save for user 1: %v", err)
	}
}

// readFixture extends the scope fixture with what the aggregate reads need:
// a finished year, a sequel chain with a missing and an alerted sequel, a
// notified release, a flagged item, an own tag and a list.
func readFixture(t *testing.T, e *env) *scopeFixture {
	t.Helper()
	f := newScopeFixture(t, e)
	l := e.lib
	if _, err := e.db.Exec(`UPDATE entry_runs SET finished_on = '2025-06-01' WHERE id = ?`, f.pastRun); err != nil {
		t.Fatal(err)
	}
	addSeq(t, l, sequelBook("q1", "Q1", rel("sequel", "q2", "Q2"), rel("sequel", "q3", "Q3")), Completed)
	if err := l.MarkSequelsNotified(bg, []SequelKey{{"book", "books", "q3"}}); err != nil {
		t.Fatal(err)
	}
	if err := l.MarkNotified(bg, []ReleaseKey{{f.show, 0, 1}}, f.now); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`INSERT INTO item_fields(item_id, key, vtype, text, seq) VALUES (?, 'adult', 'enum', 'yes', 0)`, f.other); err != nil {
		t.Fatal(err)
	}
	if err := l.SetEntryTags(bg, f.book, []string{"mine"}); err != nil {
		t.Fatal(err)
	}
	list, err := l.CreateList(bg, "Shelf")
	if err != nil {
		t.Fatal(err)
	}
	if err := l.AddToCustomList(bg, list.ID, f.book); err != nil {
		t.Fatal(err)
	}
	return f
}

// TestUserTwoReadsNothingOfUserOne: every query and aggregate of user 2's
// (empty) view returns nothing of user 1's library. Each check first shows
// that user 1 gets something, so the check means something.
func TestUserTwoReadsNothingOfUserOne(t *testing.T) {
	e, u1, u2 := twoUsers(t)
	f := readFixture(t, e)
	books := Query{PluginID: "book", Kind: "book"}
	shows := Query{PluginID: "tv", Kind: "show"}
	wide := []ScheduleSource{{"tv", "tvdata"}, {"book", "books"}}
	scope := []KindRef{{"book", "book"}, {"tv", "show"}}
	past, future := day(2000, 1, 1), day(2100, 1, 1)
	releases := []ReleaseKey{{f.show, 0, 1}, {f.show, 0, 2}}
	for _, check := range []struct {
		name string
		run  func(u *Library) (int, error)
	}{
		{"List", func(u *Library) (int, error) { p, err := u.List(bg, books, ""); return p.Total + len(p.Rows), err }},
		{"List shows", func(u *Library) (int, error) { p, err := u.List(bg, shows, ""); return p.Total + len(p.Rows), err }},
		{"Rows", func(u *Library) (int, error) { rs, err := u.Rows(bg, books, "", -1, 0); return len(rs), err }},
		{"StatsRows", func(u *Library) (int, error) { rs, err := u.StatsRows(bg, books, ""); return len(rs), err }},
		{"Counts", func(u *Library) (int, error) {
			m, err := u.Counts(bg, books)
			n := 0
			for _, c := range m {
				n += c
			}
			return n, err
		}},
		{"Terms", func(u *Library) (int, error) { ts, err := u.Terms(bg, books, "genre"); return len(ts), err }},
		{"FlaggedItems", func(u *Library) (int, error) {
			m, err := u.FlaggedItems(bg, "book", "book", "adult")
			return len(m), err
		}},
		{"FlaggedSources", func(u *Library) (int, error) {
			m, err := u.FlaggedSources(bg, "book", map[string]string{"book": "adult"})
			return len(m), err
		}},
		{"ListedSourceIDs", func(u *Library) (int, error) {
			m, err := u.ListedSourceIDs(bg, "book", "book", "books", []string{"s1", "s1-dup", "s2"})
			return len(m), err
		}},
		{"ActivityDays", func(u *Library) (int, error) { m, err := u.ActivityDays(bg, past, future, nil); return len(m), err }},
		{"ActivityDays scoped", func(u *Library) (int, error) {
			m, err := u.ActivityDays(bg, past, future, scope)
			return len(m), err
		}},
		{"FirstActivityDay", func(u *Library) (int, error) {
			_, ok, err := u.FirstActivityDay(bg)
			if ok {
				return 1, err
			}
			return 0, err
		}},
		{"FinishedYears", func(u *Library) (int, error) { ys, err := u.FinishedYears(bg, scope); return len(ys), err }},
		{"Timeline", func(u *Library) (int, error) { es, err := u.Timeline(bg, f.run); return len(es), err }},
		{"Appearances", func(u *Library) (int, error) { as, err := u.Appearances(bg, f.person); return len(as), err }},
		{"ExportEntries", func(u *Library) (int, error) { xs, err := u.ExportEntries(bg, "book", ""); return len(xs), err }},
		{"ScheduleEntries", func(u *Library) (int, error) { ss, err := u.ScheduleEntries(bg, time.Now()); return len(ss), err }},
		{"ScheduleBetween", func(u *Library) (int, error) {
			ss, err := u.ScheduleBetween(bg, past, future, wide, 100)
			return len(ss), err
		}},
		{"AiredCounts", func(u *Library) (int, error) {
			m, err := u.AiredCounts(bg, []int64{f.show, f.book}, f.now)
			return len(m), err
		}},
		{"StaleSchedules", func(u *Library) (int, error) { ss, err := u.StaleSchedules(bg, future); return len(ss), err }},
		{"ReleasedBetween", func(u *Library) (int, error) { rs, err := u.ReleasedBetween(bg, past, f.now); return len(rs), err }},
		{"NotNotified", func(u *Library) (int, error) { ks, err := u.NotNotified(bg, releases); return len(ks), err }},
		{"SequelChainEnds", func(u *Library) (int, error) { cs, err := u.SequelChainEnds(bg, []string{"book"}); return len(cs), err }},
		{"MissingSequels", func(u *Library) (int, error) {
			ms, err := u.MissingSequels(bg, []string{"book"}, nil)
			return len(ms), err
		}},
		{"RefreshCandidates", func(u *Library) (int, error) { return u.RefreshCandidates(bg, "book") }},
		{"LatestRefreshRun", func(u *Library) (int, error) {
			r, err := u.LatestRefreshRun(bg, "book")
			if r != nil {
				return 1, err
			}
			return 0, err
		}},
		{"RefreshRunByID", func(u *Library) (int, error) {
			r, err := u.RefreshRunByID(bg, f.refresh)
			if r != nil {
				return 1, err
			}
			return 0, err
		}},
	} {
		if n, err := check.run(u1); err != nil || n == 0 {
			t.Errorf("%s for user 1 = %d, %v; the fixture should give some", check.name, n, err)
			continue
		}
		if n, err := check.run(u2); err != nil || n != 0 {
			t.Errorf("%s for user 2 = %d, %v; want none", check.name, n, err)
		}
	}
}

// TestNotifiedIsPerUser: the alerted sequels and notified releases are each
// user's own.
func TestNotifiedIsPerUser(t *testing.T) {
	e, u1, u2 := twoUsers(t)
	chain := sequelBook("c1", "C1", rel("sequel", "c2", "C2"))
	addSeq(t, u1, chain, Completed)
	addSeq(t, u2, chain, Completed)
	k := SequelKey{"book", "books", "c2"}
	if err := u1.MarkSequelsNotified(bg, []SequelKey{k}); err != nil {
		t.Fatal(err)
	}
	missing := func(u *Library) int {
		t.Helper()
		ms, err := u.MissingSequels(bg, []string{"book"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return len(ms)
	}
	if n := missing(u1); n != 0 {
		t.Errorf("user 1 is offered its alerted sequel again (%d)", n)
	}
	if n := missing(u2); n != 1 {
		t.Errorf("user 2 MissingSequels = %d, want the sequel user 1 was alerted about", n)
	}
	if err := u2.MarkSequelsNotified(bg, []SequelKey{k}); err != nil {
		t.Fatal(err)
	}
	if n := missing(u2); n != 0 {
		t.Errorf("user 2 is offered its alerted sequel again (%d)", n)
	}
	if n := count(t, e.db, `SELECT COUNT(*) FROM notified_sequels WHERE kind = 'book' AND source = 'books' AND source_id = 'c2'`); n != 2 {
		t.Errorf("notified_sequels rows = %d, want one per user", n)
	}

	show, now := releaseShow(t, u1, "r1", Entry{Status: Active})
	keys := []ReleaseKey{{show, 0, 1}}
	if err := u1.MarkNotified(bg, keys, now.Add(-200*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	// user 2 can neither record nor read user 1's releases
	if err := u2.MarkNotified(bg, []ReleaseKey{{show, 0, 2}}, now); err != nil {
		t.Fatal(err)
	}
	if n := count(t, e.db, `SELECT COUNT(*) FROM notified_releases WHERE item_id = ?`, show); n != 1 {
		t.Errorf("notified_releases of user 1's show = %d after user 2 marked one, want 1", n)
	}
	if ks, err := u2.NotNotified(bg, []ReleaseKey{{show, 0, 1}, {show, 0, 3}}); err != nil || len(ks) != 0 {
		t.Errorf("user 2 NotNotified of user 1's releases = %v, %v; want none", ks, err)
	}
	if n, err := u2.PruneNotified(bg, now); err != nil || n != 0 {
		t.Errorf("user 2 PruneNotified = %d, %v; want 0", n, err)
	}
	if n := count(t, e.db, `SELECT COUNT(*) FROM notified_releases`); n != 1 {
		t.Errorf("user 2's prune removed user 1's records: %d left", n)
	}
	if n, err := u1.PruneNotified(bg, now); err != nil || n != 1 {
		t.Errorf("user 1 PruneNotified = %d, %v; want 1", n, err)
	}
}

// TestRefreshRunPerUser: "one open run per plugin" holds per user, and a run
// is reachable only by its user.
func TestRefreshRunPerUser(t *testing.T) {
	_, u1, u2 := twoUsers(t)
	addBook(t, u1, "a1", fp(10), Entry{Status: Active})
	addBook(t, u2, "a1", fp(10), Entry{Status: Active})
	r1, ids1, err := u1.StartRefreshRun(bg, "book")
	if err != nil || len(ids1) != 1 {
		t.Fatalf("user 1 start = %v, %v", ids1, err)
	}
	if _, _, err := u1.StartRefreshRun(bg, "book"); !errors.Is(err, ErrRefreshRunning) {
		t.Fatalf("user 1 second start = %v, want ErrRefreshRunning", err)
	}
	r2, ids2, err := u2.StartRefreshRun(bg, "book")
	if err != nil {
		t.Fatalf("user 2 start while user 1 runs: %v", err)
	}
	if len(ids2) != 1 || ids2[0].ID == ids1[0].ID {
		t.Fatalf("user 2 targets = %v, user 1's = %v", ids2, ids1)
	}
	if err := u2.RecordRefresh(bg, r1.ID, RefreshUpdated, ""); !errors.Is(err, ErrNoRefreshRun) {
		t.Errorf("user 2 RecordRefresh on user 1's run = %v, want ErrNoRefreshRun", err)
	}
	if err := u2.StopRefreshRun(bg, r1.ID, RefreshStoppedCredential); err != nil {
		t.Fatal(err)
	}
	got, err := u1.RefreshRunByID(bg, r1.ID)
	if err != nil || got == nil || got.Done() != 0 || got.FinishedAt != nil || got.Stopped != "" {
		t.Fatalf("user 1's run after user 2's calls = %+v, %v; want untouched", got, err)
	}
	for _, c := range []struct {
		u    *Library
		want int64
	}{{u1, r1.ID}, {u2, r2.ID}} {
		if r, err := c.u.LatestRefreshRun(bg, "book"); err != nil || r == nil || r.ID != c.want {
			t.Errorf("user %d LatestRefreshRun = %+v, %v; want run %d", c.u.UserID(), r, err, c.want)
		}
	}
}

// TestTwoUsersSameListShape: two users with the same source item and entry
// each see exactly their own row, and counts agree with the rows.
func TestTwoUsersSameListShape(t *testing.T) {
	_, u1, u2 := twoUsers(t)
	d := bookWith("same", fp(10))
	d.Genres = []string{"Drama"}
	e := Entry{Status: Active, Progress: map[string]float64{"pages": 3}}
	own := map[int64]int64{}
	for _, u := range []*Library{u1, u2} {
		id, err := u.AddToList(bg, "book", "book", d, e)
		if err != nil {
			t.Fatal(err)
		}
		own[u.UserID()] = id
	}
	if own[1] == own[2] {
		t.Fatal("both users share one item")
	}
	q := Query{PluginID: "book", Kind: "book"}
	for _, u := range []*Library{u1, u2} {
		want := own[u.UserID()]
		rows, err := u.Rows(bg, q, "", -1, 0)
		if err != nil || len(rows) != 1 || rows[0].Item.ID != want {
			t.Errorf("user %d Rows = %v, %v; want only item %d", u.UserID(), rows, err, want)
		}
		pg, err := u.List(bg, q, "")
		if err != nil || pg.Total != 1 || len(pg.Rows) != 1 || pg.Rows[0].Item.ID != want {
			t.Errorf("user %d List = total %d, %d rows, %v", u.UserID(), pg.Total, len(pg.Rows), err)
		}
		stats, err := u.StatsRows(bg, q, "")
		if err != nil || len(stats) != 1 || stats[0].Item.ID != want {
			t.Errorf("user %d StatsRows = %d rows, %v", u.UserID(), len(stats), err)
		}
		counts, err := u.Counts(bg, q)
		sum := 0
		for _, n := range counts {
			sum += n
		}
		if err != nil || sum != 1 || counts[Active] != 1 {
			t.Errorf("user %d Counts = %v, %v; want active 1", u.UserID(), counts, err)
		}
		terms, err := u.Terms(bg, q, "genre")
		if err != nil || len(terms) != 1 || terms[0].Count != 1 {
			t.Errorf("user %d Terms = %v, %v; want Drama 1", u.UserID(), terms, err)
		}
		xs, err := u.ExportEntries(bg, "book", "book")
		if err != nil || len(xs) != 1 {
			t.Errorf("user %d ExportEntries = %d, %v; want 1", u.UserID(), len(xs), err)
		}
		listed, err := u.ListedSourceIDs(bg, "book", "book", "books", []string{"same"})
		if err != nil || !listed["same"] {
			t.Errorf("user %d ListedSourceIDs = %v, %v", u.UserID(), listed, err)
		}
	}
}
