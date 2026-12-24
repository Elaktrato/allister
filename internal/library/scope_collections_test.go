package library

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/allister/allister/internal/plugin"
)

// isNotFound reports whether err is one of the library's "no such row"
// answers (each user-rooted table keeps its own sentinel).
func isNotFound(err error) bool {
	for _, nf := range []error{ErrNoEntry, ErrNoRun, ErrNoRefreshRun, ErrNoSeries, ErrNoList, ErrNoUserTag, ErrNoGoal} {
		if errors.Is(err, nf) {
			return true
		}
	}
	return false
}

// allScopeCases is scopeCases (item-keyed files) plus collectionCases.
func allScopeCases() map[string]func(f *scopeFixture, u *Library) error {
	out := maps.Clone(scopeCases)
	maps.Copy(out, collectionCases)
	return out
}

// bulkRefused is ErrNoEntry when the bulk call changed nothing and skipped
// all n ids as not in the library, errLeak when it changed any.
func bulkRefused(res BulkResult, err error, n int) error {
	if err != nil {
		return err
	}
	if res.Changed != 0 || len(res.Skipped) != n {
		return errLeak
	}
	for _, s := range res.Skipped {
		if s.Reason != reasonNotInLibrary {
			return fmt.Errorf("skip reason %q", s.Reason)
		}
	}
	return ErrNoEntry
}

// collectionCases calls each id-taking method of the user-rooted files
// (series, lists, own tags, goals, bulk, schedule) on view u with user 1's
// ids from f, like scopeCases.
var collectionCases = map[string]func(f *scopeFixture, u *Library) error{
	"CreateSeries": func(f *scopeFixture, u *Library) error { _, err := u.CreateSeries(bg, f.book, "Taken"); return err },
	"SeriesByID": func(f *scopeFixture, u *Library) error {
		s, err := u.SeriesByID(bg, f.series)
		return leakIf(s != nil, err)
	},
	"SeriesTitles": func(f *scopeFixture, u *Library) error {
		m, err := u.SeriesTitles(bg, []int64{f.series, f.spin})
		return leakIf(len(m) > 0, err)
	},
	"SeriesOfItem": func(f *scopeFixture, u *Library) error {
		s, _, _, err := u.SeriesOfItem(bg, f.book)
		return leakIf(s != nil, err)
	},
	"SeriesOfItems": func(f *scopeFixture, u *Library) error {
		m, err := u.SeriesOfItems(bg, []int64{f.book})
		return leakIf(len(m) > 0, err)
	},
	"SetSeriesCoverIf": func(f *scopeFixture, u *Library) error {
		ok, err := u.SetSeriesCoverIf(bg, f.series, f.seriesVal.CoverPath, "local.jpg")
		return leakIf(ok, err)
	},
	"UpdateSeriesDetails": func(f *scopeFixture, u *Library) error {
		return u.UpdateSeriesDetails(bg, f.series, f.kind, SeriesDetails{Title: "Taken"})
	},
	"SpinOffsOf": func(f *scopeFixture, u *Library) error {
		ss, err := u.SpinOffsOf(bg, f.series)
		return leakIf(len(ss) > 0, err)
	},
	"RenameSeries": func(f *scopeFixture, u *Library) error { return u.RenameSeries(bg, f.series, "Taken") },
	"AddPart":      func(f *scopeFixture, u *Library) error { return u.AddPart(bg, f.series, f.dupA, "") },
	"MovePart":     func(f *scopeFixture, u *Library) error { return u.MovePart(bg, f.series, f.book, 1) },
	"SetPartSpinOff": func(f *scopeFixture, u *Library) error {
		return u.SetPartSpinOff(bg, f.series, f.book, true)
	},
	"RemovePart":   func(f *scopeFixture, u *Library) error { return u.RemovePart(bg, f.series, f.book) },
	"DeleteSeries": func(f *scopeFixture, u *Library) error { return u.DeleteSeries(bg, f.series, true) },
	"SeriesPartsOrder": func(f *scopeFixture, u *Library) error {
		ps, err := u.SeriesPartsOrder(bg, f.series)
		return leakIf(len(ps) > 0, err)
	},
	"SeriesParts": func(f *scopeFixture, u *Library) error {
		rs, err := u.SeriesParts(bg, f.series, "")
		return leakIf(len(rs) > 0, err)
	},
	"LoadResolvedSeries": func(f *scopeFixture, u *Library) error {
		s := *f.seriesVal
		r, err := u.LoadResolvedSeries(bg, &s, "")
		return leakIf(r.MainParts+r.SpinOffParts+r.Completed > 0, err)
	},
	"CustomList": func(f *scopeFixture, u *Library) error { _, err := u.CustomList(bg, f.list); return err },
	"ListsOfItem": func(f *scopeFixture, u *Library) error {
		ls, err := u.ListsOfItem(bg, f.book)
		return leakIf(len(ls) > 0, err)
	},
	"RenameList":      func(f *scopeFixture, u *Library) error { return u.RenameList(bg, f.list, "Taken") },
	"SetListOrder":    func(f *scopeFixture, u *Library) error { return u.SetListOrder(bg, f.list, true) },
	"DeleteList":      func(f *scopeFixture, u *Library) error { return u.DeleteList(bg, f.list) },
	"AddToCustomList": func(f *scopeFixture, u *Library) error { return u.AddToCustomList(bg, f.list, f.other) },
	"RemoveFromCustomList": func(f *scopeFixture, u *Library) error {
		return u.RemoveFromCustomList(bg, f.list, f.book)
	},
	"MoveInList": func(f *scopeFixture, u *Library) error { return u.MoveInList(bg, f.list, f.book, 1) },
	"SetListsOfItem": func(f *scopeFixture, u *Library) error {
		return u.SetListsOfItem(bg, f.book, []int64{f.list}, nil)
	},
	"ListRows": func(f *scopeFixture, u *Library) error {
		rs, err := u.ListRows(bg, f.list, "", nil)
		return leakIf(len(rs) > 0, err)
	},
	"MergeCandidates": func(f *scopeFixture, u *Library) error {
		rs, err := u.MergeCandidates(bg, "book", "book", f.book, "Book", nil, 10)
		return leakIf(len(rs) > 0, err)
	},
	"SetEntryTags":  func(f *scopeFixture, u *Library) error { return u.SetEntryTags(bg, f.book, []string{"mine"}) },
	"RenameUserTag": func(f *scopeFixture, u *Library) error { return u.RenameUserTag(bg, f.tag, "Taken") },
	"DeleteUserTag": func(f *scopeFixture, u *Library) error { return u.DeleteUserTag(bg, f.tag) },
	"EntryTags": func(f *scopeFixture, u *Library) error {
		m, err := u.EntryTags(bg, []int64{f.book})
		return leakIf(len(m) > 0, err)
	},
	"Goal":       func(f *scopeFixture, u *Library) error { _, err := u.Goal(bg, f.goal); return err },
	"DeleteGoal": func(f *scopeFixture, u *Library) error { return u.DeleteGoal(bg, f.goal) },
	"SaveGoal": func(f *scopeFixture, u *Library) error {
		_, err := u.SaveGoal(bg, Goal{ID: f.goal, Year: 2026, Metric: GoalFinished, Target: 9})
		return err
	},
	"BulkSetStatus": func(f *scopeFixture, u *Library) error {
		res, err := u.BulkSetStatus(bg, []int64{f.book, f.other}, Dropped, day(2026, 12, 1))
		return bulkRefused(res, err, 2)
	},
	"BulkAddToList": func(f *scopeFixture, u *Library) error {
		_, err := u.BulkAddToList(bg, []int64{f.other}, f.list)
		return err
	},
	"BulkTags": func(f *scopeFixture, u *Library) error {
		res, err := u.BulkTags(bg, []int64{f.book, f.other}, []string{"mine"}, []string{"re-read"})
		return bulkRefused(res, err, 2)
	},
	"BulkAddToSeries": func(f *scopeFixture, u *Library) error {
		_, err := u.BulkAddToSeries(bg, []int64{f.dupA}, f.series)
		return err
	},
	"BulkRemove": func(f *scopeFixture, u *Library) error {
		res, err := u.BulkRemove(bg, []int64{f.book, f.other})
		return bulkRefused(res, err, 2)
	},
	"AiredCounts": func(f *scopeFixture, u *Library) error {
		m, err := u.AiredCounts(bg, []int64{f.show}, f.now)
		return leakIf(len(m) > 0, err)
	},
	"ValidateEntry": func(f *scopeFixture, u *Library) error {
		// pure validation of what the caller hands in: it reads nothing
		return u.ValidateEntry(f.kind, &Item{ID: f.book, PluginID: "book", Kind: "book"}, Entry{ItemID: f.book, Status: Planned})
	},
}

// silentCollectionCases may answer with nil (an empty read).
var silentCollectionCases = map[string]bool{
	"SeriesTitles": true, "SeriesOfItem": true, "SeriesOfItems": true, "SpinOffsOf": true, "SeriesPartsOrder": true,
	"SeriesParts": true, "LoadResolvedSeries": true, "ListsOfItem": true, "MergeCandidates": true, "EntryTags": true,
	"AiredCounts": true, "ValidateEntry": true,
}

// lostLines lists the lines of before that after no longer has: rows of
// user 1 that another user's calls changed or deleted (rows they added for
// themselves do not count).
func lostLines(before, after string) string {
	have := map[string]bool{}
	for _, ln := range strings.Split(after, "\n") {
		have[ln] = true
	}
	var out []string
	for _, ln := range strings.Split(before, "\n") {
		if !have[ln] {
			out = append(out, "- "+ln)
		}
	}
	return strings.Join(out, "\n")
}

// ownData is user 2's own item with an entry in its own series, list and tag.
type ownData struct{ item, manual, series, list int64 }

func newOwnData(t *testing.T, u2 *Library) ownData {
	t.Helper()
	var o ownData
	o.item = addBook(t, u2, "u2-1", fp(10), Entry{Status: Planned})
	md := bookData("u2-m")
	md.Source, md.ID = manualSource, "u2-m"
	o.manual = mustSave(t, u2, "book", "book", md, WithSyncState("done"))
	if err := u2.CreateEntry(bg, Entry{ItemID: o.manual, Status: Planned}); err != nil {
		t.Fatal(err)
	}
	s, err := u2.CreateSeries(bg, o.item, "Mine")
	if err != nil {
		t.Fatal(err)
	}
	o.series = s.ID
	ls, err := u2.CreateList(bg, "Favourites")
	if err != nil {
		t.Fatal(err)
	}
	o.list = ls.ID
	if err := u2.AddToCustomList(bg, o.list, o.item); err != nil {
		t.Fatal(err)
	}
	return o
}

// TestMixedOwnershipIsRefused: calls that combine user 2's own rows with
// user 1's ids refuse user 1's part and change none of user 1's rows.
func TestMixedOwnershipIsRefused(t *testing.T) {
	e, _, u2 := twoUsers(t)
	f := newScopeFixture(t, e)
	o := newOwnData(t, u2)
	cases := []struct {
		name string
		run  func() error
		want func(error) bool // nil: a not-found answer
	}{
		{"MergeItems(own, foreign)", func() error { return u2.MergeItems(bg, o.item, f.book, nil) }, nil},
		{"MergeItems(foreign, own)", func() error { return u2.MergeItems(bg, f.book, o.item, nil) }, nil},
		{"MergeChanges(own, foreign)", func() error { _, err := u2.MergeChanges(bg, o.item, f.book); return err }, nil},
		{"DismissDuplicate(own, foreign)", func() error { return u2.DismissDuplicate(bg, o.item, f.book) }, nil},
		{"DismissDuplicate(foreign, own)", func() error { return u2.DismissDuplicate(bg, f.book, o.item) }, nil},
		{"AddPart(own series, foreign item)", func() error { return u2.AddPart(bg, o.series, f.dupA, "") }, nil},
		{"MovePart(own series, foreign item)", func() error { return u2.MovePart(bg, o.series, f.book, 1) }, nil},
		{"SetPartSpinOff(own series, foreign item)", func() error { return u2.SetPartSpinOff(bg, o.series, f.book, true) }, nil},
		{"RemovePart(own series, foreign item)", func() error { return u2.RemovePart(bg, o.series, f.book) }, nil},
		{"AddToCustomList(own list, foreign item)", func() error { return u2.AddToCustomList(bg, o.list, f.book) }, nil},
		{"MoveInList(own list, foreign item)", func() error {
			if err := u2.SetListOrder(bg, o.list, true); err != nil {
				return err
			}
			return u2.MoveInList(bg, o.list, f.book, 1)
		}, nil},
		{"RemoveFromCustomList(own list, foreign item)", func() error { return u2.RemoveFromCustomList(bg, o.list, f.book) }, nil},
		{"SetListsOfItem(own item, foreign list)", func() error {
			return u2.SetListsOfItem(bg, o.item, []int64{f.list}, []int64{f.list})
		}, func(err error) bool { return err == nil }},
		{"UpdateSeriesDetails(own series, foreign link)", func() error {
			return u2.UpdateSeriesDetails(bg, o.series, f.kind, SeriesDetails{Title: "Mine", LinkedItemID: f.other})
		}, func(err error) bool { return errors.Is(err, ErrInvalid) }},
		{"UpdateSeriesDetails(own series, foreign parent)", func() error {
			return u2.UpdateSeriesDetails(bg, o.series, f.kind, SeriesDetails{Title: "Mine", ParentID: f.series})
		}, func(err error) bool { return errors.Is(err, ErrInvalid) }},
		{"BulkAddToList(foreign item, own list)", func() error {
			res, err := u2.BulkAddToList(bg, []int64{f.book}, o.list)
			return bulkRefused(res, err, 1)
		}, nil},
		{"BulkAddToSeries(foreign item, own series)", func() error {
			res, err := u2.BulkAddToSeries(bg, []int64{f.dupA}, o.series)
			return bulkRefused(res, err, 1)
		}, nil},
		{"BulkTags(own and foreign items)", func() error {
			res, err := u2.BulkTags(bg, []int64{o.item, f.book}, []string{"re-read"}, nil)
			if err != nil || res.Changed != 1 || len(res.Skipped) != 1 || res.Skipped[0].ItemID != f.book {
				return fmt.Errorf("res %+v, %v", res, err)
			}
			return nil
		}, func(err error) bool { return err == nil }},
		{"ItemChanges(own item, foreign identity)", func() error {
			// user 1's identity is free for user 2: no conflict with user 1's item
			_, err := u2.ItemChanges(bg, o.item, bookData("s1"), nil, false)
			var dup *AlreadySavedError
			if errors.As(err, &dup) {
				return fmt.Errorf("conflict with item %d", dup.ExistingID)
			}
			return err
		}, func(err error) bool { return err == nil }},
		{"ConvertToSource(own manual, foreign identity)", func() error {
			err := u2.ConvertToSource(bg, o.manual, bookData("s1"))
			var dup *AlreadySavedError
			if errors.As(err, &dup) {
				return fmt.Errorf("conflict with item %d", dup.ExistingID)
			}
			return err
		}, func(err error) bool { return err == nil }},
		{"AddToList(foreign identity)", func() error {
			_, err := u2.AddToList(bg, "book", "book", bookData("s2"), Entry{Status: Planned})
			var dup *AlreadySavedError
			if errors.As(err, &dup) {
				return fmt.Errorf("existing id %d", dup.ExistingID)
			}
			return err
		}, func(err error) bool { return err == nil }},
	}
	for _, c := range cases {
		before := dumpTables(t, e.db)
		err := c.run()
		ok := isNotFound(err)
		if c.want != nil {
			ok = c.want(err)
		}
		if !ok {
			t.Errorf("%s: err = %v", c.name, err)
		}
		// user 2's own rows may change; none of user 1's may
		if lost := lostLines(before, dumpTables(t, e.db)); lost != "" {
			for _, ln := range strings.Split(lost, "\n") {
				if touchesUserOne(t, e, ln) {
					t.Errorf("%s changed user 1's row:\n%s", c.name, ln)
				}
			}
		}
	}
	// user 2's list never gained user 1's item, user 1's list never user 2's
	if n := count(t, e.db, `SELECT count(*) FROM list_items li JOIN lists l ON l.id = li.list_id JOIN items i ON i.id = li.item_id WHERE l.user_id <> i.user_id`); n != 0 {
		t.Fatalf("%d cross-user list places", n)
	}
}

// touchesUserOne reports whether a dump line belongs to user 1: it names
// user_id=1, or an item_id/series_id/list_id/tag_id of user 1.
func touchesUserOne(t *testing.T, e *env, line string) bool {
	t.Helper()
	if strings.Contains(line, "user_id=1 ") || strings.HasSuffix(line, "user_id=1") {
		return true
	}
	for _, ref := range []struct{ col, table string }{{"item_id", "items"}, {"series_id", "series"}, {"list_id", "lists"}, {"tag_id", "user_tags"}} {
		for _, f := range strings.Fields(line) {
			var id int64
			if _, err := fmt.Sscanf(f, ref.col+"=%d", &id); err == nil {
				if count(t, e.db, `SELECT count(*) FROM `+ref.table+` WHERE id = ? AND user_id = 1`, id) > 0 {
					return true
				}
			}
		}
	}
	return false
}

func TestCollectionsArePerUser(t *testing.T) {
	_, u1, u2 := twoUsers(t)
	for i, u := range []*Library{u1, u2} {
		item := addBook(t, u, "same", fp(10), Entry{Status: Planned})
		ls, err := u.CreateList(bg, "Favourites")
		if err != nil {
			t.Fatalf("user %d CreateList: %v", u.UserID(), err)
		}
		if err := u.AddToCustomList(bg, ls.ID, item); err != nil {
			t.Fatalf("user %d AddToCustomList: %v", u.UserID(), err)
		}
		if err := u.SetEntryTags(bg, item, []string{"re-read"}); err != nil {
			t.Fatalf("user %d SetEntryTags: %v", u.UserID(), err)
		}
		res, err := u.RestoreSeries(bg, BackupSeries{UID: "shared-uid", PluginID: "book", Kind: "book", Title: "Saga",
			Parts: []BackupPartRef{{PluginID: "book", Kind: "book", Source: "books", SourceID: "same"}}}, RestoreOptions{})
		if err != nil || !res.Created {
			t.Fatalf("user %d RestoreSeries = %+v, %v", u.UserID(), res, err)
		}
		if _, err := u.SaveGoal(bg, Goal{Year: 2026, Metric: GoalFinished, Target: 3 + i}); err != nil {
			t.Fatal(err)
		}
	}
	for i, u := range []*Library{u1, u2} {
		ls, err := u.Lists(bg)
		if err != nil || len(ls) != 1 || ls[0].Items != 1 {
			t.Errorf("user %d Lists = %+v, %v", u.UserID(), ls, err)
		}
		tags, err := u.UserTags(bg)
		if err != nil || len(tags) != 1 || tags[0].Count != 1 {
			t.Errorf("user %d UserTags = %+v, %v", u.UserID(), tags, err)
		}
		pg, err := u.ListSeries(bg, SeriesQuery{PluginID: "book"})
		if err != nil || pg.Total != 1 || pg.Rows[0].Parts != 1 {
			t.Errorf("user %d ListSeries = %+v, %v", u.UserID(), pg, err)
		}
		s, err := u.SeriesByUID(bg, "book", "shared-uid")
		if err != nil || s == nil {
			t.Fatalf("user %d SeriesByUID = %v, %v", u.UserID(), s, err)
		}
		gs, err := u.Goals(bg, 2026)
		if err != nil || len(gs) != 1 || gs[0].Target != 3+i {
			t.Errorf("user %d Goals = %+v, %v", u.UserID(), gs, err)
		}
		if has, err := u.HasSeries(bg, "book"); err != nil || !has {
			t.Errorf("user %d HasSeries = %v, %v", u.UserID(), has, err)
		}
		if has, err := u.HasUserTags(bg); err != nil || !has {
			t.Errorf("user %d HasUserTags = %v, %v", u.UserID(), has, err)
		}
	}
	s1, _ := u1.SeriesByUID(bg, "book", "shared-uid")
	s2, _ := u2.SeriesByUID(bg, "book", "shared-uid")
	if s1.ID == s2.ID {
		t.Fatalf("both users got series %d", s1.ID)
	}
	// a third user without data sees none of it
	e3 := New(u1.db, u1.reg).For(3)
	if ls, err := e3.Lists(bg); err != nil || len(ls) != 0 {
		t.Errorf("user 3 Lists = %v, %v", ls, err)
	}
	if has, err := e3.HasSeries(bg, "book"); err != nil || has {
		t.Errorf("user 3 HasSeries = %v, %v", has, err)
	}
	if has, err := e3.HasUserTags(bg); err != nil || has {
		t.Errorf("user 3 HasUserTags = %v, %v", has, err)
	}
	if as, err := e3.ActiveSeries(bg, []string{"book"}, 10); err != nil || len(as) != 0 {
		t.Errorf("user 3 ActiveSeries = %v, %v", as, err)
	}
}

func TestBulkRefusesForeignTargets(t *testing.T) {
	e, u1, u2 := twoUsers(t)
	f := newScopeFixture(t, e)
	o := newOwnData(t, u2)
	before := dumpTables(t, e.db)
	if _, err := u2.BulkAddToList(bg, []int64{o.item}, f.list); !errors.Is(err, ErrNoList) {
		t.Errorf("BulkAddToList(own item, user 1's list) = %v, want ErrNoList", err)
	}
	if _, err := u2.BulkAddToSeries(bg, []int64{o.manual}, f.series); !errors.Is(err, ErrNoSeries) {
		t.Errorf("BulkAddToSeries(own item, user 1's series) = %v, want ErrNoSeries", err)
	}
	for name, run := range map[string]func() (BulkResult, error){
		"BulkTags": func() (BulkResult, error) {
			return u2.BulkTags(bg, []int64{f.book}, []string{"x"}, []string{"re-read"})
		},
		"BulkSetStatus": func() (BulkResult, error) { return u2.BulkSetStatus(bg, []int64{f.book}, Dropped, day(2026, 12, 1)) },
		"BulkRemove":    func() (BulkResult, error) { return u2.BulkRemove(bg, []int64{f.book}) },
	} {
		res, err := run()
		if err != nil || res.Changed != 0 || len(res.Skipped) != 1 || res.Skipped[0].Reason != reasonNotInLibrary {
			t.Errorf("%s on user 1's item = %+v, %v", name, res, err)
		}
	}
	if lost := lostLines(before, dumpTables(t, e.db)); lost != "" {
		t.Fatalf("user 2's bulk calls changed rows:\n%s", lost)
	}
	// the tag named like user 1's is user 2's own: user 1's tag keeps its entry
	if tags, err := u1.UserTags(bg); err != nil || len(tags) != 1 || tags[0].Count != 1 {
		t.Fatalf("user 1 tags = %+v, %v", tags, err)
	}
}

// backupOf collects everything the Backup* streams of u hand out, as text.
func backupOf(t *testing.T, u *Library) []string {
	t.Helper()
	var out []string
	add := func(kind string, v any) error { out = append(out, fmt.Sprintf("%s %+v", kind, v)); return nil }
	if err := u.BackupItems(bg, 2, func(bi BackupItem) error { return add("item", bi) }); err != nil {
		t.Fatal(err)
	}
	if err := u.BackupSeries(bg, func(bs BackupSeries) error { return add("series", bs) }); err != nil {
		t.Fatal(err)
	}
	if err := u.BackupLists(bg, func(bl BackupList) error { return add("list", bl) }); err != nil {
		t.Fatal(err)
	}
	if err := u.BackupAliases(bg, func(ba BackupAlias) error { return add("alias", ba) }); err != nil {
		t.Fatal(err)
	}
	if err := u.BackupDismissedPairs(bg, func(bp BackupDismissedPair) error { return add("pair", bp) }); err != nil {
		t.Fatal(err)
	}
	if err := u.BackupAttentionDismissals(bg, func(bd BackupAttentionDismissal) error { return add("dismissal", bd) }); err != nil {
		t.Fatal(err)
	}
	if err := u.BackupGoals(bg, func(g BackupGoal) error { return add("goal", g) }); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestBackupHoldsOnlyOwnRows(t *testing.T) {
	e, u1, u2 := twoUsers(t)
	newScopeFixture(t, e)
	one := backupOf(t, u1)
	for _, kind := range []string{"item", "series", "list", "alias", "pair", "dismissal", "goal"} {
		if !slices.ContainsFunc(one, func(s string) bool { return strings.HasPrefix(s, kind+" ") }) {
			t.Fatalf("user 1's backup has no %s; the fixture should give one", kind)
		}
	}
	if two := backupOf(t, u2); len(two) != 0 {
		t.Fatalf("user 2's empty backup holds %d records, e.g. %s", len(two), two[0])
	}
	o := newOwnData(t, u2)
	two := backupOf(t, u2)
	items := 0
	for _, s := range two {
		if strings.HasPrefix(s, "item ") {
			items++
		}
		for _, mine := range []string{"SourceID:s1 ", "Name:Frank", "Saga", "re-read"} {
			if strings.Contains(s, mine) {
				t.Errorf("user 2's backup holds user 1's %q: %s", mine, s)
			}
		}
	}
	if items != 2 || o.item == 0 {
		t.Fatalf("user 2's backup has %d items, want its 2", items)
	}
}

func TestReplaceRestoreWipesOnlyOwnUser(t *testing.T) {
	e, _, u2 := twoUsers(t)
	newScopeFixture(t, e)
	if _, err := e.db.Exec(`INSERT INTO progress_upgrades(plugin_id, kind, upgrade_id, items, applied_at) VALUES ('book', 'book', 'u1', 0, 't')`); err != nil {
		t.Fatal(err)
	}
	before := dumpTables(t, e.db)
	o := newOwnData(t, u2)
	if err := u2.SetEntryTags(bg, o.item, []string{"re-read"}); err != nil {
		t.Fatal(err)
	}
	if _, err := u2.SaveGoal(bg, Goal{Year: 2026, Metric: GoalFinished, Target: 5}); err != nil {
		t.Fatal(err)
	}
	if err := u2.SaveCredits(bg, o.item, []plugin.Credit{{Role: "author", Person: plugin.PersonRef{ID: "p1", Name: "Frank"}}}); err != nil {
		t.Fatal(err)
	}
	if err := u2.InTransaction(bg, func(tx *Library) error { return tx.WipeForReplace(bg) }); err != nil {
		t.Fatal(err)
	}
	if got := dumpTables(t, e.db); got != before {
		t.Fatalf("user 2's wipe changed more than its own rows:\n%s", diffDump(before, got))
	}
	for _, tbl := range []string{"items", "people", "series", "lists", "user_tags", "goals", "item_aliases"} {
		if n := count(t, e.db, `SELECT count(*) FROM `+tbl+` WHERE user_id = 2`); n != 0 {
			t.Errorf("user 2 still has %d %s rows", n, tbl)
		}
	}
}

func TestImageReferencedAcrossUsers(t *testing.T) {
	e, u1, u2 := twoUsers(t)
	root := New(e.db, e.reg)
	const name = "0123abcd.jpg"
	var ids [2]int64
	for i, u := range []*Library{u1, u2} {
		ids[i] = addBook(t, u, "same", fp(10), Entry{Status: Planned})
		if err := u.SetCoverPath(bg, ids[i], name); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when string, want bool) {
		t.Helper()
		for _, r := range []ImageRefs{root, u1, u2} {
			if got, err := r.ImageReferenced(bg, name); err != nil || got != want {
				t.Errorf("%s: %T ImageReferenced = %v, %v; want %v", when, r, got, err, want)
			}
		}
	}
	check("both hold it", true)
	if err := u1.DeleteItem(bg, ids[0]); err != nil {
		t.Fatal(err)
	}
	check("user 2 still holds it", true)
	if err := u2.DeleteItem(bg, ids[1]); err != nil {
		t.Fatal(err)
	}
	check("nobody holds it", false)
}

// ImageRefs is what both the root and a view answer.
type ImageRefs interface {
	ImageReferenced(ctx context.Context, name string) (bool, error)
}

func TestStoreUserIDs(t *testing.T) {
	e, _, _ := twoUsers(t)
	got, err := New(e.db, e.reg).UserIDs(bg)
	if err != nil || !slices.Equal(got, []int64{1, 2}) {
		t.Fatalf("UserIDs = %v, %v", got, err)
	}
}

// TestRestoreIsPerUser: merging a backup into user 2 resolves identities,
// uids and names among user 2's rows only: user 1's same identities neither
// make rows skipped nor receive links, and user 1's rows stay.
func TestRestoreIsPerUser(t *testing.T) {
	e, _, u2 := twoUsers(t)
	f := newScopeFixture(t, e)
	before := dumpTables(t, e.db)
	ref := BackupPartRef{PluginID: "book", Kind: "book", Source: "books", SourceID: "s1"}
	if m, err := u2.RestoreAlias(bg, BackupAlias{Item: ref, Alias: BackupPartRef{PluginID: "book", Kind: "book", Source: "books", SourceID: "s9"}}); err != nil || m != MergeLeftOut {
		t.Errorf("RestoreAlias onto user 1's item = %v, %v; want left out", m, err)
	}
	if m, err := u2.RestoreDismissedPair(bg, BackupDismissedPair{A: ref, B: BackupPartRef{PluginID: "book", Kind: "book", Source: "books", SourceID: "s2"}}); err != nil || m != MergeLeftOut {
		t.Errorf("RestoreDismissedPair of user 1's items = %v, %v; want left out", m, err)
	}
	if m, err := u2.RestoreAttentionDismissal(bg, BackupAttentionDismissal{Item: ref, Problem: string(ProblemCover)}); err != nil || m != MergeLeftOut {
		t.Errorf("RestoreAttentionDismissal of user 1's item = %v, %v; want left out", m, err)
	}
	if note, err := u2.RestoreSeriesParent(bg, "book", f.seriesVal.UID, f.seriesVal.UID); err != nil || note != "" {
		t.Errorf("RestoreSeriesParent of user 1's series = %q, %v", note, err)
	}
	if ok, err := u2.DeleteSeriesIfEmpty(bg, "book", f.seriesVal.UID); err != nil || ok {
		t.Errorf("DeleteSeriesIfEmpty of user 1's series = %v, %v", ok, err)
	}
	if lost := lostLines(before, dumpTables(t, e.db)); lost != "" {
		t.Fatalf("user 2's restores changed user 1's rows:\n%s", lost)
	}
	// identities, uids, names and goals user 1 has are new for user 2
	res, err := u2.RestoreItem(bg, BackupItem{PluginID: "book", Kind: "book", Source: "books", SourceID: "s1",
		Titles: []plugin.Title{{Lang: "en", Text: "Mine"}}, Entry: &BackupEntry{UserTags: []string{"re-read"},
			Runs: []BackupRun{{Number: 1, Status: Planned}}}}, RestoreOptions{})
	if err != nil || res.Outcome != RestoreCreated || res.ItemID == f.book {
		t.Fatalf("RestoreItem of user 1's identity = %+v, %v; want created", res, err)
	}
	sr, err := u2.RestoreSeries(bg, BackupSeries{UID: f.seriesVal.UID, PluginID: "book", Kind: "book", Title: "Saga",
		Linked: &BackupItemRef{PluginID: "book", Kind: "book", Source: "books", SourceID: "s2"}, Parts: []BackupPartRef{ref}}, RestoreOptions{})
	if err != nil || !sr.Created || len(sr.LeftOut) != 0 {
		t.Fatalf("RestoreSeries of user 1's uid = %+v, %v; want created with user 2's part", sr, err)
	}
	if len(sr.Notes) != 1 || !strings.Contains(sr.Notes[0], "not in the library") {
		t.Errorf("RestoreSeries notes = %q; want user 1's linked entry missing", sr.Notes)
	}
	added, leftOut, err := u2.RestoreList(bg, BackupList{Name: "Favourites", Items: []BackupListItem{{BackupPartRef: ref, Position: 1},
		{BackupPartRef: BackupPartRef{PluginID: "book", Kind: "book", Source: "books", SourceID: "s2"}, Position: 2}}})
	if err != nil || added != 1 || leftOut != 1 {
		t.Errorf("RestoreList = %d added, %d left out, %v; want user 2's own item only", added, leftOut, err)
	}
	if m, err := u2.RestoreGoal(bg, BackupGoal{Year: 2026, Metric: GoalFinished, Target: 5}); err != nil || m != MergeAdded {
		t.Errorf("RestoreGoal equal to user 1's = %v, %v; want added", m, err)
	}
	if lost := lostLines(before, dumpTables(t, e.db)); lost != "" {
		t.Fatalf("user 2's restores changed user 1's rows:\n%s", lost)
	}
	for _, tbl := range []string{"items", "series", "lists", "user_tags", "goals"} {
		if n := count(t, e.db, `SELECT count(*) FROM `+tbl+` WHERE user_id = 2`); n != 1 {
			t.Errorf("user 2 has %d %s rows, want 1", n, tbl)
		}
	}
}
