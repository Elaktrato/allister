package library

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/allister/allister/internal/plugin"
)

// replaceTables are the library tables a replace empties (of the view's
// user; progress_upgrades is instance-wide and stays).
var replaceTables = []string{"items", "entries", "entry_runs", "run_progress", "unit_notes", "entry_events", "entry_user_tags",
	"user_tags", "lists", "list_items", "series", "series_parts", "series_fields", "item_aliases", "dismissed_duplicates", "dismissed_attention",
	"credits", "people", "item_titles", "item_fields", "item_terms", "external_ids", "goals", "achievements", "achievement_sets", "item_groups", "item_group_syncs"}

// fillLibrary stores items with entries, notes, own tags, a list, a series,
// an alias, a dismissed pair, credits and a progress upgrade record.
func fillLibrary(t *testing.T, e *env) (a, b int64) {
	t.Helper()
	ctx := context.Background()
	da := bookData("a")
	da.Genres = []string{"Fantasy"}
	da.ExternalIDs = map[string]string{"isbn": "123"}
	a, err := e.lib.AddToList(ctx, "book", "book", da, Entry{Status: Active, Notes: "mine", Progress: map[string]float64{"pages": 10}})
	if err != nil {
		t.Fatal(err)
	}
	b, err = e.lib.AddToList(ctx, "book", "book", bookData("b"), Entry{Status: Planned})
	if err != nil {
		t.Fatal(err)
	}
	c, err := e.lib.AddToList(ctx, "book", "book", bookData("c"), Entry{Status: Planned})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.lib.UpdateEntry(ctx, Entry{ItemID: a, Status: Completed, Progress: map[string]float64{"pages": 20}}, nil); err != nil {
		t.Fatal(err)
	}
	var run int64
	if err := e.db.QueryRow(`SELECT id FROM entry_runs WHERE item_id = ?`, a).Scan(&run); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.SetUnitNote(ctx, run, "pages", 1, "a note"); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.SetEntryTags(ctx, a, []string{"Favourite"}); err != nil {
		t.Fatal(err)
	}
	l, err := e.lib.CreateList(ctx, "Shelf")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.lib.AddToCustomList(ctx, l.ID, a); err != nil {
		t.Fatal(err)
	}
	sr, err := e.lib.CreateSeries(ctx, a, "Saga")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`INSERT INTO series_fields(series_id, key, vtype, text) VALUES (?, 'publisher', 'text', 'House')`, sr.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.SaveCredits(ctx, a, []plugin.Credit{{Role: "author", Person: plugin.PersonRef{ID: "p1", Name: "Writer"}}}); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.MergeItems(ctx, b, c, nil); err != nil {
		t.Fatal(err)
	}
	d, err := e.lib.AddToList(ctx, "book", "book", bookData("d"), Entry{Status: Planned})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.lib.DismissDuplicate(ctx, a, d); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.DismissAttention(ctx, a, "year"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`INSERT INTO goals(year, plugin_id, metric, target, label, created_at) VALUES (2026, 'gone', 'finished', 5, '', 't')`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`INSERT INTO progress_upgrades(plugin_id, kind, upgrade_id, items, applied_at) VALUES ('book', 'book', 'u1', 0, '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`INSERT INTO item_groups(item_id, number, units) VALUES (?, 1, 5)`, a); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`INSERT INTO item_group_syncs(item_id, synced_at) VALUES (?, '2026-01-01T00:00:00Z')`, a); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.SaveAchievements(ctx, a, []plugin.Achievement{{Key: "x", Name: "First"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.SetAchievementsCompleted(ctx, a, 1); err != nil {
		t.Fatal(err)
	}
	for _, tbl := range append(slices.Clone(replaceTables), "progress_upgrades") {
		if count(t, e.db, `SELECT count(*) FROM `+tbl) == 0 {
			t.Fatalf("fixture has no %s rows", tbl)
		}
	}
	return a, b
}

func TestWipeForReplaceEmptiesTheLibraryOnly(t *testing.T) {
	e := newEnv(t)
	fillLibrary(t, e)
	for _, q := range []string{
		`INSERT INTO settings(key, value) VALUES ('source.books.key', 'secret')`,
		`INSERT INTO jobs(kind) VALUES ('sync')`,
		`INSERT INTO imports(filename) VALUES ('x.csv')`,
	} {
		if _, err := e.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.lib.WipeForReplace(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, tbl := range replaceTables {
		if n := count(t, e.db, `SELECT count(*) FROM `+tbl); n != 0 {
			t.Errorf("%s: %d rows left", tbl, n)
		}
	}
	for _, tbl := range []string{"settings", "imports", "progress_upgrades"} {
		if count(t, e.db, `SELECT count(*) FROM `+tbl) == 0 {
			t.Errorf("%s was emptied", tbl)
		}
	}
}

func TestInTransactionRollsBackAWipe(t *testing.T) {
	e := newEnv(t)
	fillLibrary(t, e)
	before := map[string]int{}
	for _, tbl := range replaceTables {
		before[tbl] = count(t, e.db, `SELECT count(*) FROM `+tbl)
	}
	boom := errors.New("boom")
	err := e.lib.InTransaction(context.Background(), func(tx *Library) error {
		if err := tx.WipeForReplace(context.Background()); err != nil {
			return err
		}
		if _, err := tx.AddToList(context.Background(), "book", "book", bookData("z"), Entry{Status: Planned}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	for _, tbl := range replaceTables {
		if n := count(t, e.db, `SELECT count(*) FROM `+tbl); n != before[tbl] {
			t.Errorf("%s: %d rows, want %d", tbl, n, before[tbl])
		}
	}
}

func TestInTransactionCommitsAWipe(t *testing.T) {
	e := newEnv(t)
	fillLibrary(t, e)
	err := e.lib.InTransaction(context.Background(), func(tx *Library) error {
		if err := tx.WipeForReplace(context.Background()); err != nil {
			return err
		}
		_, err := tx.AddToList(context.Background(), "book", "book", bookData("z"), Entry{Status: Planned})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, e.db, `SELECT count(*) FROM items`); n != 1 {
		t.Errorf("items = %d", n)
	}
}

// After a replace the record lists every installed upgrade (a restore ran
// the ones its backup had not applied over the items it created), so none
// runs again at the next start.
func TestRecordRestoredUpgrades(t *testing.T) {
	e := newEnvWith(t, upgradingTV())
	for range 2 { // idempotent
		if err := e.lib.RecordRestoredUpgrades(bg); err != nil {
			t.Fatal(err)
		}
	}
	got, err := e.lib.BackupProgressUpgrades(bg)
	if err != nil {
		t.Fatal(err)
	}
	if want := (BackupProgressUpgrade{PluginID: "tv2", Kind: "show", ID: "add_season"}); len(got) != 1 || got[0] != want {
		t.Errorf("record = %v", got)
	}
}
