package library

import (
	"testing"

	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
)

// sequelBook is a book item with the given relations of the given kinds
// (relation target ids "id" on source "books").
func sequelBook(id, title string, rels ...plugin.Relation) plugin.ItemData {
	d := bookData(id)
	d.Titles = []plugin.Title{{Lang: "en", Text: title}}
	d.Relations = rels
	return d
}

func rel(kind, id, title string) plugin.Relation {
	return plugin.Relation{Kind: kind, Item: plugin.ItemSummary{Source: "books", ID: id, Kind: "book", Titles: []plugin.Title{{Lang: "en", Text: title}}}}
}

func addSeq(t *testing.T, l *Library, d plugin.ItemData, st Status) int64 {
	t.Helper()
	e := Entry{Status: st}
	if st == Completed {
		e.Progress = map[string]float64{"pages": 10}
	}
	id, err := l.AddToList(bg, "book", "book", d, e)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func chainEndIDs(t *testing.T, l *Library, plugins ...string) []int64 {
	t.Helper()
	got, err := l.SequelChainEnds(bg, plugins)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, c := range got {
		if c.PluginID != "book" {
			t.Errorf("plugin of %d = %q", c.ItemID, c.PluginID)
		}
		ids = append(ids, c.ItemID)
	}
	return ids
}

// TestSequelChainEndsNeedRelatedSection: only kinds whose manifest declares a
// related section report relations, so only they are asked again.
func TestSequelChainEndsNeedRelatedSection(t *testing.T) {
	norel := plugintest.BookPlugin(plugintest.WithID("norel"))
	e := newEnvWith(t, norel)
	if _, err := e.lib.AddToList(bg, "norel", "book", sequelBook("n1", "N1"), Entry{Status: Completed, Progress: map[string]float64{"pages": 10}}); err != nil {
		t.Fatal(err)
	}
	id := addSeq(t, e.lib, sequelBook("r1", "R1"), Completed)
	got, err := e.lib.SequelChainEnds(bg, []string{"norel", "book"})
	if err != nil || len(got) != 1 || got[0].ItemID != id || got[0].PluginID != "book" {
		t.Fatalf("chain ends = %+v, %v; want only the item of the kind with a related section (%d)", got, err, id)
	}
}

func TestSequelChainEnds(t *testing.T) {
	e := newEnv(t)
	l := e.lib
	addSeq(t, l, sequelBook("s1", "S1", rel("sequel", "s2", "S2")), Completed)
	addSeq(t, l, sequelBook("s2", "S2"), Planned) // S2 is in the library as planned
	s3 := addSeq(t, l, sequelBook("t1", "T1", rel("sequel", "t2", "T2")), Completed)
	solo := addSeq(t, l, sequelBook("u1", "U1"), Completed) // no sequel stored at all
	addSeq(t, l, sequelBook("a1", "A1", rel("sequel", "a2", "A2")), Active)
	addSeq(t, l, sequelBook("b1", "B1", rel("sequel", "b2-old", "B2")), Completed)
	b2 := addSeq(t, l, sequelBook("b2", "B2"), Dropped)
	if _, err := e.db.Exec(`INSERT INTO item_aliases(item_id, plugin_id, kind, source, source_id) VALUES(?, 'book', 'book', 'books', 'b2-old')`, b2); err != nil {
		t.Fatal(err)
	}
	// an item in the library without an entry does not end the chain
	if _, err := l.SaveItem(bg, "book", "book", sequelBook("n2", "N2")); err != nil {
		t.Fatal(err)
	}
	noEntry := addSeq(t, l, sequelBook("n1", "N1", rel("sequel", "n2", "N2")), Completed)
	// a manual item (no source) is never asked
	manual := sequelBook("man1", "Mine", rel("sequel", "zz", "ZZ"))
	manual.Source = "manual"
	if _, err := l.AddToList(bg, "book", "book", manual, Entry{Status: Completed, Progress: map[string]float64{"pages": 1}}, WithSyncState("done")); err != nil {
		t.Fatal(err)
	}
	// a prequel or other relation to a library item does not end the chain
	pre := addSeq(t, l, sequelBook("p1", "P1", rel("prequel", "s2", "S2")), Completed)

	got := chainEndIDs(t, l, "book")
	want := map[int64]bool{s3: true, solo: true, noEntry: true, pre: true}
	if len(got) != len(want) {
		t.Fatalf("chain ends = %v, want %v", got, want)
	}
	for _, id := range got {
		if !want[id] {
			t.Errorf("unexpected chain end %d (all %v)", id, got)
		}
	}
	if got := chainEndIDs(t, l, "tv"); len(got) != 0 {
		t.Errorf("other plugin = %v", got)
	}
	if got := chainEndIDs(t, l); len(got) != 0 {
		t.Errorf("no plugins = %v", got)
	}
}

func TestMissingSequelsDedupe(t *testing.T) {
	l := newLib(t)
	addSeq(t, l, sequelBook("m1", "Movie", rel("sequel", "x2", "Season 2")), Completed)
	addSeq(t, l, sequelBook("a1", "Anime One", rel("sequel", "x2", "Season 2")), Completed)
	got, err := l.MissingSequels(bg, []string{"book"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %+v, want one row", got)
	}
	m := got[0]
	if m.FromTitle != "Anime One" || m.Source != "books" || m.SourceID != "x2" || m.Kind != "book" || m.PluginID != "book" || m.Adult {
		t.Fatalf("row = %+v", m)
	}
	if len(m.Titles) != 1 || m.Titles[0].Text != "Season 2" {
		t.Errorf("titles = %+v", m.Titles)
	}
}

func TestMissingSequelsItemWithoutEntry(t *testing.T) {
	l := newLib(t)
	x2, err := l.SaveItem(bg, "book", "book", sequelBook("x2", "Season 2"))
	if err != nil {
		t.Fatal(err)
	}
	addSeq(t, l, sequelBook("a1", "One", rel("sequel", "x2", "Season 2")), Completed)
	got, err := l.MissingSequels(bg, []string{"book"}, nil)
	if err != nil || len(got) != 1 {
		t.Fatalf("got %+v, %v; want the item without entry listed", got, err)
	}
	// once it has an entry it is no longer missing
	if err := l.CreateEntry(bg, Entry{ItemID: x2, Status: Planned}); err != nil {
		t.Fatal(err)
	}
	if got, err := l.MissingSequels(bg, []string{"book"}, nil); err != nil || len(got) != 0 {
		t.Fatalf("got %+v, %v; want none", got, err)
	}
}

func TestMissingSequelsIgnoresOtherKinds(t *testing.T) {
	l := newLib(t)
	addSeq(t, l, sequelBook("a1", "One",
		rel("prequel", "p", "P"), rel("other", "o", "O"), rel("source", "s", "S"), rel("side_story", "q", "Q")), Completed)
	addSeq(t, l, sequelBook("b1", "Active", rel("sequel", "z", "Z")), Active)
	if got, err := l.MissingSequels(bg, []string{"book"}, nil); err != nil || len(got) != 0 {
		t.Fatalf("got %+v, %v; want none", got, err)
	}
	if got, err := l.MissingSequels(bg, []string{"tv"}, nil); err != nil || len(got) != 0 {
		t.Fatalf("other plugin: %+v, %v", got, err)
	}
}

func TestMissingSequelsUnknownKind(t *testing.T) {
	l := newLib(t)
	r := rel("sequel", "x2", "Season 2")
	r.Item.Fields = map[string]plugin.FieldValue{"adult": {Text: "yes"}}
	odd := rel("sequel", "x3", "Elsewhere")
	odd.Item.Kind = "nokind"
	addSeq(t, l, sequelBook("a1", "One", r, odd), Completed)
	got, err := l.MissingSequels(bg, []string{"book"}, nil)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v, %v", got, err)
	}
	// the book fixture declares no adult field: the flag is only read when the
	// target's kind names one
	if got[0].Adult {
		t.Errorf("adult without a declared adult field: %+v", got[0])
	}
	if got[1].PluginID != "" {
		t.Errorf("unknown kind has plugin %q", got[1].PluginID)
	}
}

func TestMissingSequelsAdultFlag(t *testing.T) {
	c := richBook(plugintest.WithID("comicp"))
	k := &c.M.Kinds[0]
	k.Key = "comic"
	k.Fields = append(k.Fields, plugin.FieldDef{Key: "adult", Label: "Adult", Type: plugin.FieldEnum, EnumValues: []string{"yes", "no"}, Editable: true})
	k.AdultField = "adult"
	c.M.Sources[0].ID = "comics"
	c.M.Importers[0].ResolveVia = "comics"
	c.Sources["comics"] = c.Sources["books"]
	e := newEnvWith(t, c)
	l := e.lib
	r := rel("sequel", "x2", "Season 2")
	r.Item.Kind = "comic"
	r.Item.Source = "comics"
	r.Item.Fields = map[string]plugin.FieldValue{"adult": {Text: "yes"}}
	r2 := r
	r2.Item.ID = "x3"
	r2.Item.Fields = map[string]plugin.FieldValue{"adult": {Text: "no"}}
	addSeq(t, l, sequelBook("a1", "One", r, r2), Completed)
	got, err := l.MissingSequels(bg, []string{"book"}, nil)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v, %v", got, err)
	}
	for _, m := range got {
		if m.PluginID != "comicp" || m.Kind != "comic" || m.Adult != (m.SourceID == "x2") {
			t.Errorf("row = %+v", m)
		}
	}
}

func TestMarkSequelsNotified(t *testing.T) {
	l := newLib(t)
	addSeq(t, l, sequelBook("a1", "One", rel("sequel", "x2", "Two"), rel("sequel", "x3", "Three")), Completed)
	if err := l.MarkSequelsNotified(bg, []SequelKey{{"book", "books", "x2"}}); err != nil {
		t.Fatal(err)
	}
	if err := l.MarkSequelsNotified(bg, []SequelKey{{"book", "books", "x2"}}); err != nil { // idempotent
		t.Fatal(err)
	}
	if err := l.MarkSequelsNotified(bg, nil); err != nil {
		t.Fatal(err)
	}
	got, err := l.MissingSequels(bg, []string{"book"}, nil)
	if err != nil || len(got) != 1 || got[0].SourceID != "x3" {
		t.Fatalf("got %+v, %v", got, err)
	}
	var n int
	if err := l.db.QueryRow(`SELECT COUNT(*) FROM notified_sequels`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows = %d, %v", n, err)
	}
	// the record survives the finished item
	items, _ := l.SequelChainEnds(bg, []string{"book"})
	if err := l.DeleteItem(bg, items[0].ItemID); err != nil {
		t.Fatal(err)
	}
	if err := l.db.QueryRow(`SELECT COUNT(*) FROM notified_sequels`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows after delete = %d, %v", n, err)
	}
}

func TestMissingSequelsKeyedByKind(t *testing.T) {
	l := newLib(t)
	other := rel("sequel", "x2", "Two (other kind)")
	other.Item.Kind = "nokind"
	addSeq(t, l, sequelBook("a1", "One", rel("sequel", "x2", "Two"), other), Completed)
	got, err := l.MissingSequels(bg, []string{"book"}, nil)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v, %v; want both kinds", got, err)
	}
	if got[0].Key() != (SequelKey{"book", "books", "x2"}) {
		t.Fatalf("key = %+v", got[0].Key())
	}
	if err := l.MarkSequelsNotified(bg, []SequelKey{got[0].Key()}); err != nil {
		t.Fatal(err)
	}
	got, err = l.MissingSequels(bg, []string{"book"}, nil)
	if err != nil || len(got) != 1 || got[0].Kind != "nokind" {
		t.Fatalf("after marking one kind: %+v, %v", got, err)
	}
}

func TestSequelToItself(t *testing.T) {
	l := newLib(t)
	id := addSeq(t, l, sequelBook("s1", "Loop", rel("sequel", "s1", "Loop")), Completed)
	if ends, err := l.SequelChainEnds(bg, []string{"book"}); err != nil || len(ends) != 0 {
		t.Fatalf("chain ends = %+v, %v (item %d)", ends, err, id)
	}
	if got, err := l.MissingSequels(bg, []string{"book"}, nil); err != nil || len(got) != 0 {
		t.Fatalf("missing = %+v, %v", got, err)
	}
}

// TestMissingSequelsFromTitleLanguage: the finished item's title is in the
// language given for its plugin.
func TestMissingSequelsFromTitleLanguage(t *testing.T) {
	l := newLib(t)
	d := sequelBook("a1", "Dune", rel("sequel", "a2", "Dune 2"))
	d.Titles = []plugin.Title{{Lang: "en", Text: "Dune"}, {Lang: "de", Text: "Der Wüstenplanet"}}
	addSeq(t, l, d, Completed)
	for lang, want := range map[string]string{"de": "Der Wüstenplanet", "en": "Dune", "": "Dune"} {
		got, err := l.MissingSequels(bg, []string{"book"}, func(id string) string {
			if id != "book" {
				t.Errorf("language asked for plugin %q", id)
			}
			return lang
		})
		if err != nil || len(got) != 1 || got[0].FromTitle != want {
			t.Fatalf("lang %q: %+v, %v; want from title %q", lang, got, err, want)
		}
	}
}
