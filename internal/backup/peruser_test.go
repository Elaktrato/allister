package backup

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/allister/allister/internal/library"
)

// fillShared stores the data TestRoundTripPerUser backs up: books with a
// cover, an entry, an own tag and a merged-away alias, a show with credits,
// a series, a custom list, a dismissed duplicate pair, a dismissed problem
// and a goal.
func fillShared(e *env, coverSeed uint8) {
	t := e.t
	t.Helper()
	b1 := e.book("shared", e.saveCover(coverSeed), &library.Entry{Status: library.Completed, Rating: ip(8),
		Progress: map[string]float64{"pages": 300}})
	b2 := e.book("two", "", &library.Entry{Status: library.Planned})
	dup := e.book("dup", "", nil)
	if err := e.lib.MergeItems(bg, b2, dup, nil); err != nil {
		t.Fatal(err)
	}
	b3 := e.book("three", "", &library.Entry{Status: library.Active, Progress: map[string]float64{"pages": 10}})
	e.show("shared", &library.Entry{Status: library.Active, Progress: map[string]float64{"episode": 2}})
	if err := e.lib.SetEntryTags(bg, b1, []string{"re-read"}); err != nil {
		t.Fatal(err)
	}
	e.seriesOf("Saga", b1, b2)
	ls, err := e.lib.CreateList(bg, "Favourites")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{b3, b1} {
		if err := e.lib.AddToCustomList(bg, ls.ID, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.lib.DismissDuplicate(bg, b1, b3); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.DismissAttention(bg, b3, library.ProblemCover); err != nil {
		t.Fatal(err)
	}
	if _, err := e.lib.SaveGoal(bg, library.Goal{Year: 2026, Metric: library.GoalFinished, Target: 12}); err != nil {
		t.Fatal(err)
	}
}

// members decodes backup.json into its top-level members, without the
// creation stamp.
func members(t *testing.T, data []byte) map[string]json.RawMessage {
	t.Helper()
	_, files := open(t, data)
	var m map[string]json.RawMessage
	if err := json.Unmarshal(files["backup.json"], &m); err != nil {
		t.Fatal(err)
	}
	delete(m, "created_at")
	return m
}

// TestRoundTripPerUser: user 2's backup holds exactly user 2's data (none of
// user 1's, which shares identities, names and a uid-free shape with it),
// has the shape of a single-user backup of the same data, and restores in
// merge mode into a fresh database's user 1 as the same backup.
func TestRoundTripPerUser(t *testing.T) {
	a := newEnv(t)
	if _, err := a.db.Exec(`INSERT INTO users(id, created_at) VALUES (2, 't')`); err != nil {
		t.Fatal(err)
	}
	fillShared(a, 1) // user 1: the same identities and names
	if err := a.lib.SetEntryTags(bg, a.book("only-one", "", &library.Entry{Status: library.Planned}), []string{"mine"}); err != nil {
		t.Fatal(err)
	}
	two := &env{db: a.db, lib: library.New(a.db, a.reg).For(2), reg: a.reg, covers: a.covers, root: a.root, t: t}
	fillShared(two, 2)
	data := two.archive()

	ref := newEnv(t) // today's single-user backup of the same data
	fillShared(ref, 2)
	want, got := members(t, ref.archive()), members(t, data)
	if !slices.Equal(sortedKeys(want), sortedKeys(got)) {
		t.Fatalf("members = %v, want %v", sortedKeys(got), sortedKeys(want))
	}
	d, files := open(t, data)
	dr, filesRef := open(t, ref.archive())
	if len(d.Items) != len(dr.Items) || len(d.Items) != 4 {
		t.Fatalf("user 2's backup has %d items, the single-user one %d", len(d.Items), len(dr.Items))
	}
	for i := range d.Items {
		if d.Items[i].SourceID != dr.Items[i].SourceID || d.Items[i].Kind != dr.Items[i].Kind {
			t.Errorf("item %d = %s/%s, want %s/%s", i, d.Items[i].Kind, d.Items[i].SourceID, dr.Items[i].Kind, dr.Items[i].SourceID)
		}
	}
	if !slices.Equal(sortedKeys(files), sortedKeys(filesRef)) {
		t.Fatalf("files = %v, want %v (user 1's cover must not be in it)", sortedKeys(files), sortedKeys(filesRef))
	}
	for _, name := range []string{"series", "lists", "aliases", "dismissed_duplicates", "goals"} {
		if strings.Count(string(got[name]), `"plugin_id"`) != strings.Count(string(want[name]), `"plugin_id"`) {
			t.Errorf("%s: %s, want the shape of %s", name, got[name], want[name])
		}
	}
	if strings.Contains(string(files["backup.json"]), "only-one") || strings.Contains(string(files["backup.json"]), `"mine"`) {
		t.Fatalf("user 2's backup holds user 1's data: %s", files["backup.json"])
	}

	b := newEnv(t)
	rep := mustRestore(t, b, data)
	if rep.Created != 4 || rep.Failed+rep.Skipped != 0 || rep.SeriesCreated != 1 {
		t.Fatalf("report = %+v", rep)
	}
	again := members(t, b.archive())
	for _, name := range sortedKeys(got) {
		if !reflect.DeepEqual(got[name], again[name]) {
			t.Errorf("%s after the round trip:\n%s\nwant\n%s", name, again[name], got[name])
		}
	}
	var n int
	if err := b.db.QueryRow(`SELECT count(*) FROM items WHERE user_id <> 1`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d restored items not of user 1 (%v)", n, err)
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
