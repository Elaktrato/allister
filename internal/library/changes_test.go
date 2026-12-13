package library

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
)

// changesBook stores a richBook item with every part set.
func changesBook(t *testing.T, e *env) int64 {
	t.Helper()
	d := bookData("c1")
	d.Fields = map[string]plugin.FieldValue{
		"author": {Text: "Frank Herbert"},
		"pages":  {Num: fp(412)},
		"isbn":   {Text: "978-0"},
	}
	d.Genres = []string{"Sci-Fi", "Classic"}
	d.Relations = []plugin.Relation{{Kind: "sequel", Item: plugin.ItemSummary{Source: "books", ID: "c2", Kind: "book", Titles: []plugin.Title{{Lang: "en", Text: "Dune Messiah"}}}}}
	return mustSave(t, e.lib, "book", "book", d)
}

func changeKeys(cs []Change) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Key)
	}
	return out
}

func changeByKey(cs []Change, key string) *Change {
	for i := range cs {
		if cs[i].Key == key {
			return &cs[i]
		}
	}
	return nil
}

func TestItemChangesFields(t *testing.T) {
	e := newEnv(t)
	id := changesBook(t, e)
	in := plugin.ItemData{ItemSummary: plugin.ItemSummary{Fields: map[string]plugin.FieldValue{
		"author":   {Text: "Frank Herbert"}, // unchanged
		"pages":    {Num: fp(500)},          // changed
		"isbn":     {},                      // no value: never a difference
		"released": {Date: ptrTime(time.Date(1965, 8, 1, 0, 0, 0, 0, time.UTC))},
		"bogus":    {Text: "dropped silently"},
	}}}
	cs, err := e.lib.ItemChanges(ctx, id, in, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := changeKeys(cs), []string{"field.pages", "field.released"}; !slices.Equal(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	p := changeByKey(cs, "field.pages")
	if p.Label != "Pages" || p.Stored != "412" || p.Incoming != "500" || p.StoredEmpty {
		t.Fatalf("pages = %+v", *p)
	}
	r := changeByKey(cs, "field.released")
	if r.Label != "Released" || r.Stored != "" || r.Incoming != "1965-08-01" || !r.StoredEmpty {
		t.Fatalf("released = %+v", *r)
	}
}

func TestItemChangesSameAfterNormalisation(t *testing.T) {
	e := newEnv(t)
	id := changesBook(t, e)
	in := plugin.ItemData{
		ItemSummary: plugin.ItemSummary{
			// same titles after trimming, lower-casing the language and dropping a duplicate
			Titles:   []plugin.Title{{Lang: " EN ", Text: " Dune "}, {Lang: "ja", Text: "デューン"}, {Lang: "de", Text: "Der Wüstenplanet"}, {Lang: "en", Text: "Dune"}},
			Fields:   map[string]plugin.FieldValue{"author": {Text: "Frank Herbert"}, "pages": {Num: fp(412)}},
			CoverURL: "https://img.example/c1.jpg",
		},
		Genres:    []string{" Sci-Fi ", "Classic", "classic"},
		Relations: []plugin.Relation{{Kind: "sequel", Item: plugin.ItemSummary{Source: "books", ID: "c2", Kind: "book", Titles: []plugin.Title{{Lang: "en", Text: "Dune Messiah"}}}}},
	}
	cs, err := e.lib.ItemChanges(ctx, id, in, nil, false)
	if err != nil || len(cs) != 0 {
		t.Fatalf("changes = %+v, %v", cs, err)
	}
}

func TestItemChangesEmptyIncomingIsNoDifference(t *testing.T) {
	e := newEnv(t)
	id := changesBook(t, e)
	in := plugin.ItemData{Genres: []string{}, Relations: []plugin.Relation{}}
	cs, err := e.lib.ItemChanges(ctx, id, in, nil, false)
	if err != nil || len(cs) != 0 {
		t.Fatalf("changes = %+v, %v", cs, err)
	}
	// credits are only compared with withCredits and a non-empty list
	sid := tvItem(t, e.lib, "1")
	if err := e.lib.SaveCredits(ctx, sid, []plugin.Credit{{Role: "actor", Person: plugin.PersonRef{ID: "p1", Name: "A"}}}); err != nil {
		t.Fatal(err)
	}
	other := []plugin.Credit{{Role: "actor", Person: plugin.PersonRef{ID: "p2", Name: "B"}}}
	for _, tc := range []struct {
		credits []plugin.Credit
		with    bool
	}{{nil, true}, {[]plugin.Credit{}, true}, {other, false}} {
		cs, err := e.lib.ItemChanges(ctx, sid, plugin.ItemData{}, tc.credits, tc.with)
		if err != nil || len(cs) != 0 {
			t.Fatalf("%+v: changes = %+v, %v", tc, cs, err)
		}
	}
}

func TestItemChangesListsAndOrder(t *testing.T) {
	e := newEnv(t)
	id := changesBook(t, e)
	in := plugin.ItemData{
		ItemSummary: plugin.ItemSummary{
			Titles:   []plugin.Title{{Lang: "en", Text: "Dune"}, {Lang: "fr", Text: "Dune (fr)"}},
			Fields:   map[string]plugin.FieldValue{"pages": {Num: fp(1)}, "author": {Text: "F. Herbert"}},
			CoverURL: "https://img.example/new.jpg",
		},
		Genres:    []string{"Sci-Fi", "Adventure"},
		Relations: []plugin.Relation{{Kind: "prequel", Item: plugin.ItemSummary{Source: "books", ID: "c0", Kind: "book", Titles: []plugin.Title{{Lang: "en", Text: "Dune Zero"}}}}},
	}
	cs, err := e.lib.ItemChanges(ctx, id, in, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := changeKeys(cs), []string{"titles", "field.author", "field.pages", "genres", "cover", "relations"}; !slices.Equal(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	ti := changeByKey(cs, "titles")
	if !slices.Equal(ti.Added, []string{"fr: Dune (fr)"}) || !slices.Equal(ti.Removed, []string{"ja: デューン", "de: Der Wüstenplanet"}) || ti.StoredEmpty {
		t.Fatalf("titles = %+v", *ti)
	}
	g := changeByKey(cs, "genres")
	if !slices.Equal(g.Added, []string{"Adventure"}) || !slices.Equal(g.Removed, []string{"Classic"}) {
		t.Fatalf("genres = %+v", *g)
	}
	r := changeByKey(cs, "relations")
	if !slices.Equal(r.Added, []string{"prequel: Dune Zero"}) || !slices.Equal(r.Removed, []string{"sequel: Dune Messiah"}) {
		t.Fatalf("relations = %+v", *r)
	}
	c := changeByKey(cs, "cover")
	if c.Stored != "https://img.example/c1.jpg" || c.Incoming != "https://img.example/new.jpg" || c.StoredEmpty {
		t.Fatalf("cover = %+v", *c)
	}
	// a local cover file shows as such
	if _, err := e.db.Exec(`UPDATE items SET cover_path = 'abc.jpg', cover_source = 'https://img.example/c1.jpg' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	cs, _ = e.lib.ItemChanges(ctx, id, in, nil, false)
	if c := changeByKey(cs, "cover"); c == nil || c.Stored != "local cover" {
		t.Fatalf("cover = %+v", c)
	}
}

func TestItemChangesTagsAndCredits(t *testing.T) {
	e := newEnv(t)
	d := plugin.ItemData{ItemSummary: plugin.ItemSummary{Source: "tvdata", ID: "1", Kind: "show", Titles: []plugin.Title{{Lang: "en", Text: "S1"}}}}
	id := mustSave(t, e.lib, "tv", "show", d)
	if err := e.lib.SaveCredits(ctx, id, []plugin.Credit{{Role: "actor", Person: plugin.PersonRef{ID: "p1", Name: "Anna"}}}); err != nil {
		t.Fatal(err)
	}
	in := plugin.ItemData{Tags: []plugin.Tag{{Name: "Time Travel", Rank: ip(80)}}}
	credits := []plugin.Credit{{Role: "actor", Person: plugin.PersonRef{ID: "p1", Name: "Anna"}}, {Role: "director", Person: plugin.PersonRef{ID: "p2", Name: "Ben"}}}
	cs, err := e.lib.ItemChanges(ctx, id, in, credits, true)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := changeKeys(cs), []string{"tags", "credits"}; !slices.Equal(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	tg := changeByKey(cs, "tags")
	if !tg.StoredEmpty || !slices.Equal(tg.Added, []string{"Time Travel"}) || len(tg.Removed) != 0 {
		t.Fatalf("tags = %+v", *tg)
	}
	cr := changeByKey(cs, "credits")
	if cr.StoredEmpty || !slices.Equal(cr.Added, []string{"director: Ben"}) || len(cr.Removed) != 0 {
		t.Fatalf("credits = %+v", *cr)
	}
	applied, err := e.lib.ApplyChanges(ctx, id, in, credits, true, []string{"credits", "tags"})
	if err != nil || !slices.Equal(applied, []string{"tags", "credits"}) {
		t.Fatalf("apply = %v, %v", applied, err)
	}
	it, _ := e.lib.Item(ctx, id)
	if len(it.Tags) != 1 || it.Tags[0].Name != "Time Travel" || it.Tags[0].Rank == nil || *it.Tags[0].Rank != 80 {
		t.Fatalf("tags = %+v", it.Tags)
	}
	got, _ := e.lib.Credits(ctx, id)
	if len(got) != 2 || got[1].Role != "director" || got[1].Person.Name != "Ben" {
		t.Fatalf("credits = %+v", got)
	}
	if cs, _ := e.lib.ItemChanges(ctx, id, in, credits, true); len(cs) != 0 {
		t.Fatalf("after apply = %+v", cs)
	}
}

func TestItemChangesIncludesNonEditableFields(t *testing.T) {
	e := newEnv(t)
	p := richBook(plugintest.WithID("locked"))
	p.M.Kinds[0].Fields[2].Editable = false // isbn
	if err := e.reg.Register(p); err != nil {
		t.Fatal(err)
	}
	id := mustSave(t, e.lib, "locked", "book", bookData("l1"))
	in := plugin.ItemData{ItemSummary: plugin.ItemSummary{Fields: map[string]plugin.FieldValue{"isbn": {Text: "123"}}}}
	cs, err := e.lib.ItemChanges(ctx, id, in, nil, false)
	if err != nil || !slices.Equal(changeKeys(cs), []string{"field.isbn"}) {
		t.Fatalf("changes = %+v, %v", cs, err)
	}
}

func TestApplyChangesWritesOnlySelected(t *testing.T) {
	e := newEnv(t)
	id := changesBook(t, e)
	in := plugin.ItemData{
		ItemSummary: plugin.ItemSummary{
			Titles:   []plugin.Title{{Lang: "en", Text: "Dune!"}},
			Fields:   map[string]plugin.FieldValue{"pages": {Num: fp(500)}, "author": {Text: "F. Herbert"}},
			CoverURL: "https://img.example/new.jpg",
		},
		Genres: []string{"Adventure"},
	}
	before, err := e.lib.Item(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	applied, err := e.lib.ApplyChanges(ctx, id, in, nil, false, []string{"genres", "field.pages"})
	if err != nil || !slices.Equal(applied, []string{"field.pages", "genres"}) {
		t.Fatalf("apply = %v, %v", applied, err)
	}
	after, _ := e.lib.Item(ctx, id)
	want := *before
	want.Fields = map[string]plugin.FieldValue{}
	for k, v := range before.Fields {
		want.Fields[k] = v
	}
	want.Fields["pages"] = plugin.FieldValue{Num: fp(500)}
	want.Genres = []string{"Adventure"}
	if !reflect.DeepEqual(*after, want) {
		t.Fatalf("after = %+v\nwant  %+v", *after, want)
	}
	cs, _ := e.lib.ItemChanges(ctx, id, in, nil, false)
	if got, want := changeKeys(cs), []string{"titles", "field.author", "cover"}; !slices.Equal(got, want) {
		t.Fatalf("left = %v, want %v", got, want)
	}
}

func TestApplyChangesSkipsKeysNoLongerDiffering(t *testing.T) {
	e := newEnv(t)
	id := changesBook(t, e)
	in := plugin.ItemData{ItemSummary: plugin.ItemSummary{Fields: map[string]plugin.FieldValue{"pages": {Num: fp(500)}, "isbn": {Text: "999"}}}}
	// meanwhile the stored pages became equal to the incoming value
	if err := e.lib.UpdateDetails(ctx, id, DetailsUpdate{
		Titles: bookData("c1").Titles,
		Fields: map[string]plugin.FieldValue{"author": {Text: "Frank Herbert"}, "pages": {Num: fp(500)}, "isbn": {Text: "978-0"}},
		Genres: []string{"Sci-Fi", "Classic"},
	}); err != nil {
		t.Fatal(err)
	}
	applied, err := e.lib.ApplyChanges(ctx, id, in, nil, false, []string{"field.pages", "field.isbn"})
	if err != nil || !slices.Equal(applied, []string{"field.isbn"}) {
		t.Fatalf("apply = %v, %v", applied, err)
	}
	it, _ := e.lib.Item(ctx, id)
	if it.Fields["isbn"].Text != "999" || *it.Fields["pages"].Num != 500 {
		t.Fatalf("fields = %+v", it.Fields)
	}
}

func TestApplyChangesInvalidWritesNothing(t *testing.T) {
	e := newEnv(t)
	id := changesBook(t, e)
	before, _ := e.lib.Item(ctx, id)
	bad := plugin.ItemData{ItemSummary: plugin.ItemSummary{Fields: map[string]plugin.FieldValue{
		"isbn":  {Text: "999"},
		"score": {Num: fp(11)}, // above the field's max of 10
	}}}
	if _, err := e.lib.ApplyChanges(ctx, id, bad, nil, false, []string{"field.isbn", "field.score"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
	if _, err := e.lib.ItemChanges(ctx, id, bad, nil, false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("changes err = %v, want ErrInvalid", err)
	}
	for _, keys := range [][]string{{"nope"}, {"field.bogus"}, {"field.isbn", "credits2"}} {
		if _, err := e.lib.ApplyChanges(ctx, id, bad, nil, false, keys); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%v: err = %v, want ErrInvalid", keys, err)
		}
	}
	after, _ := e.lib.Item(ctx, id)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("written: %+v", after)
	}
	if _, err := e.lib.ApplyChanges(ctx, 9999, bad, nil, false, []string{"field.isbn"}); !errors.Is(err, ErrNoEntry) {
		t.Fatalf("unknown item err = %v", err)
	}
	if _, err := e.lib.ItemChanges(ctx, 9999, bad, nil, false); !errors.Is(err, ErrNoEntry) {
		t.Fatalf("unknown item err = %v", err)
	}
}

// coverSource reads the recorded origin of the item's local cover.
func coverSource(t *testing.T, e *env, id int64) string {
	t.Helper()
	var s string
	if err := e.db.QueryRow(`SELECT cover_source FROM items WHERE id = ?`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestApplyChangesCoverKeepsSyncStateAndCredits(t *testing.T) {
	e := newEnv(t)
	d := plugin.ItemData{ItemSummary: plugin.ItemSummary{Source: "tvdata", ID: "1", Kind: "show", Titles: []plugin.Title{{Lang: "en", Text: "S1"}},
		CoverURL: "https://img.example/old.jpg"}}
	id := mustSave(t, e.lib, "tv", "show", d, WithSyncState("done"))
	if err := e.lib.SaveCredits(ctx, id, []plugin.Credit{{Role: "actor", Person: plugin.PersonRef{ID: "p1", Name: "Anna"}}}); err != nil {
		t.Fatal(err)
	}
	credsBefore, _ := e.lib.Credits(ctx, id)
	if ok, err := e.lib.SetCoverPathIf(ctx, id, "https://img.example/old.jpg", "old.jpg"); err != nil || !ok {
		t.Fatalf("set cover = %v, %v", ok, err)
	}
	in := plugin.ItemData{ItemSummary: plugin.ItemSummary{CoverURL: "https://img.example/new.jpg", Titles: []plugin.Title{{Lang: "en", Text: "S2"}}}}
	other := []plugin.Credit{{Role: "actor", Person: plugin.PersonRef{ID: "p2", Name: "Ben"}}}
	applied, err := e.lib.ApplyChanges(ctx, id, in, other, true, []string{"cover", "titles"})
	if err != nil || !slices.Equal(applied, []string{"titles", "cover"}) {
		t.Fatalf("apply = %v, %v", applied, err)
	}
	it, _ := e.lib.Item(ctx, id)
	if it.CoverPath != "https://img.example/new.jpg" || it.SyncState != "done" {
		t.Fatalf("cover = %q, sync = %q", it.CoverPath, it.SyncState)
	}
	if src := coverSource(t, e, id); src != "" {
		t.Fatalf("cover source = %q, want cleared for a URL", src)
	}
	if credsAfter, _ := e.lib.Credits(ctx, id); !reflect.DeepEqual(credsBefore, credsAfter) {
		t.Fatalf("credits changed: %+v", credsAfter)
	}
}

func TestItemChangesCoverRule(t *testing.T) {
	e := newEnv(t)
	id := changesBook(t, e) // cover https://img.example/c1.jpg
	cover := func(in string) *Change {
		t.Helper()
		cs, err := e.lib.ItemChanges(ctx, id, plugin.ItemData{ItemSummary: plugin.ItemSummary{CoverURL: in}}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		return changeByKey(cs, "cover")
	}
	set := func(path, source string) {
		t.Helper()
		if _, err := e.db.Exec(`UPDATE items SET cover_path = ?, cover_source = ? WHERE id = ?`, path, source, id); err != nil {
			t.Fatal(err)
		}
	}
	// stored is a URL: differs only when the incoming URL differs
	if c := cover("https://img.example/c1.jpg"); c != nil {
		t.Fatalf("same URL = %+v", *c)
	}
	if c := cover("https://img.example/c9.jpg"); c == nil || c.StoredEmpty {
		t.Fatalf("other URL = %+v", c)
	}
	// stored is a local file with a recorded origin: compared with the origin
	set("c1.jpg", "https://img.example/c1.jpg")
	if c := cover("https://img.example/c1.jpg"); c != nil {
		t.Fatalf("same origin = %+v", *c)
	}
	if c := cover("https://img.example/c9.jpg"); c == nil || c.Stored != "local cover" || c.StoredEmpty {
		t.Fatalf("other origin = %+v", c)
	}
	// a local file without a recorded origin (downloaded before 00020): never
	set("c1.jpg", "")
	if c := cover("https://img.example/c9.jpg"); c != nil {
		t.Fatalf("unknown origin = %+v", *c)
	}
	// stored empty: any incoming cover is a difference
	set("", "")
	if c := cover("https://img.example/c9.jpg"); c == nil || !c.StoredEmpty || c.Stored != "" {
		t.Fatalf("empty = %+v", c)
	}
}

func TestCoverSourceFollowsTheCover(t *testing.T) {
	e := newEnv(t)
	id := changesBook(t, e)
	// a download of the remote cover records where it came from
	if ok, err := e.lib.SetCoverPathIf(ctx, id, "https://img.example/c1.jpg", "c1.jpg"); err != nil || !ok {
		t.Fatalf("set = %v, %v", ok, err)
	}
	if src := coverSource(t, e, id); src != "https://img.example/c1.jpg" {
		t.Fatalf("after download = %q", src)
	}
	// a cover set by hand forgets it
	if err := e.lib.UpdateDetails(ctx, id, DetailsUpdate{Titles: bookData("c1").Titles, Fields: map[string]plugin.FieldValue{"author": {Text: "Frank Herbert"}},
		CoverPath: sp("upload.jpg")}); err != nil {
		t.Fatal(err)
	}
	if src := coverSource(t, e, id); src != "" {
		t.Fatalf("after edit = %q", src)
	}
	if ok, err := e.lib.SetCoverPathIf(ctx, id, "upload.jpg", "c2.jpg"); err != nil || !ok || coverSource(t, e, id) != "" {
		t.Fatalf("local to local = %v, %v, %q", ok, err, coverSource(t, e, id))
	}
	if _, err := e.db.Exec(`UPDATE items SET cover_source = 'https://x.example/a.jpg' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.SetCoverPath(ctx, id, "https://img.example/c3.jpg"); err != nil || coverSource(t, e, id) != "" {
		t.Fatalf("set cover path = %v, %q", err, coverSource(t, e, id))
	}
	// an edit that keeps the cover (nil) keeps the origin
	if _, err := e.lib.SetCoverPathIf(ctx, id, "https://img.example/c3.jpg", "c3.jpg"); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.UpdateDetails(ctx, id, DetailsUpdate{Titles: bookData("c1").Titles, Fields: map[string]plugin.FieldValue{"author": {Text: "Frank Herbert"}}}); err != nil {
		t.Fatal(err)
	}
	if src := coverSource(t, e, id); src != "https://img.example/c3.jpg" {
		t.Fatalf("after edit without cover = %q", src)
	}
}

func TestApplyChangesWithoutCreditsKeepsCredits(t *testing.T) {
	e := newEnv(t)
	id := tvItem(t, e.lib, "1")
	if err := e.lib.SaveCredits(ctx, id, []plugin.Credit{{Role: "actor", Person: plugin.PersonRef{ID: "p1", Name: "Anna"}}}); err != nil {
		t.Fatal(err)
	}
	before, _ := e.lib.Credits(ctx, id)
	in := plugin.ItemData{ItemSummary: plugin.ItemSummary{Titles: []plugin.Title{{Lang: "en", Text: "New"}}}}
	other := []plugin.Credit{{Role: "actor", Person: plugin.PersonRef{ID: "p2", Name: "Ben"}}}
	if applied, err := e.lib.ApplyChanges(ctx, id, in, other, true, []string{"titles"}); err != nil || len(applied) != 1 {
		t.Fatalf("apply = %v, %v", applied, err)
	}
	if after, _ := e.lib.Credits(ctx, id); !reflect.DeepEqual(before, after) {
		t.Fatalf("credits changed: %+v", after)
	}
}

// TestItemChangesBannerTrailerLinks: the banner, the trailer and the links
// are whole-part rows; an empty incoming value is never a difference.
func TestItemChangesBannerTrailerLinks(t *testing.T) {
	e := newEnv(t)
	id := changesBook(t, e)
	in := plugin.ItemData{
		BannerURL: "https://img.example/banner.jpg",
		Trailer:   &plugin.Trailer{URL: "https://v.example/watch?v=x", ThumbnailURL: "https://img.example/thumb.jpg"},
		Links:     []plugin.Link{{Label: "Stream A", URL: "https://a.example/1"}, {Label: "Stream B", URL: "https://b.example/1"}},
	}
	cs, err := e.lib.ItemChanges(ctx, id, in, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := changeKeys(cs), []string{"banner", "trailer", "links"}; !slices.Equal(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	for _, c := range cs {
		if !c.StoredEmpty || c.Stored != "" {
			t.Fatalf("%s: stored side = %+v, want empty", c.Key, c)
		}
	}
	if b := changeByKey(cs, "banner"); b.Label != "Banner" || b.Incoming != "https://img.example/banner.jpg" {
		t.Fatalf("banner = %+v", *b)
	}
	if tr := changeByKey(cs, "trailer"); tr.Label != "Trailer" || tr.Incoming != "https://v.example/watch?v=x" {
		t.Fatalf("trailer = %+v", *tr)
	}
	if l := changeByKey(cs, "links"); l.Label != "Links" || !slices.Equal(l.Added, []string{"Stream A (a.example)", "Stream B (b.example)"}) {
		t.Fatalf("links = %+v", *l)
	}
	// an empty incoming value is no difference
	for name, empty := range map[string]plugin.ItemData{
		"nothing":       {},
		"empty trailer": {Trailer: &plugin.Trailer{}, Links: []plugin.Link{}},
	} {
		if cs, err := e.lib.ItemChanges(ctx, id, empty, nil, false); err != nil || len(cs) != 0 {
			t.Fatalf("%s: changes = %+v, %v", name, cs, err)
		}
	}
	// apply the links only
	applied, err := e.lib.ApplyChanges(ctx, id, in, nil, false, []string{"links"})
	if err != nil || !slices.Equal(applied, []string{"links"}) {
		t.Fatalf("apply = %v, %v", applied, err)
	}
	it := mustItem(t, e.lib, id)
	if !reflect.DeepEqual(it.Links, in.Links) || it.BannerPath != "" || it.Trailer != nil {
		t.Fatalf("after links: links %+v banner %q trailer %+v", it.Links, it.BannerPath, it.Trailer)
	}
	if applied, err = e.lib.ApplyChanges(ctx, id, in, nil, false, []string{"banner", "trailer"}); err != nil || !slices.Equal(applied, []string{"banner", "trailer"}) {
		t.Fatalf("apply = %v, %v", applied, err)
	}
	it = mustItem(t, e.lib, id)
	if it.BannerPath != in.BannerURL || it.Trailer == nil || *it.Trailer != *in.Trailer {
		t.Fatalf("after banner, trailer: %q %+v", it.BannerPath, it.Trailer)
	}
	// stored equal: no difference (links in another order neither)
	same := in
	same.Links = []plugin.Link{in.Links[1], in.Links[0]}
	if cs, err := e.lib.ItemChanges(ctx, id, same, nil, false); err != nil || len(cs) != 0 {
		t.Fatalf("equal: changes = %+v, %v", cs, err)
	}
	// downloaded images (local files of unknown origin) are no difference
	// from a URL, like a cover; another trailer link is
	mustExec(t, e.db, `UPDATE items SET banner_path = 'b.jpg', trailer_thumb = 't.jpg' WHERE id = ?`, id)
	if cs, err := e.lib.ItemChanges(ctx, id, same, nil, false); err != nil || len(cs) != 0 {
		t.Fatalf("downloaded: changes = %+v, %v", cs, err)
	}
	other := same
	other.BannerURL = "https://img.example/banner2.jpg"
	other.Trailer = &plugin.Trailer{URL: "https://v.example/watch?v=y", ThumbnailURL: "https://img.example/thumb2.jpg"}
	other.Links = []plugin.Link{{Label: "Stream A", URL: "https://a.example/2"}}
	cs, err = e.lib.ItemChanges(ctx, id, other, nil, false)
	if err != nil || !slices.Equal(changeKeys(cs), []string{"trailer", "links"}) {
		t.Fatalf("changed: keys = %v, %v", changeKeys(cs), err)
	}
	if tr := changeByKey(cs, "trailer"); tr.Stored != "https://v.example/watch?v=x" || tr.Incoming != "https://v.example/watch?v=y" || tr.StoredEmpty {
		t.Fatalf("trailer = %+v", *tr)
	}
	// an incoming value that cannot be stored is ErrInvalid
	bad := plugin.ItemData{Links: []plugin.Link{{Label: "L", URL: "http://l.example/"}}}
	if _, err := e.lib.ItemChanges(ctx, id, bad, nil, false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad link: err = %v", err)
	}
}

// TestItemChangesLinksShowWhere: a link row names each link with its host,
// so a link whose address changed under the same label reads as two
// different links; where the host does not tell them apart, the whole
// address does.
func TestItemChangesLinksShowWhere(t *testing.T) {
	e := newEnv(t)
	id := changesBook(t, e)
	stored := plugin.ItemData{Links: []plugin.Link{{Label: "Stream", URL: "https://a.example/1"}, {Label: "Shop", URL: "https://shop.example/x"}}}
	if _, err := e.lib.ApplyChanges(ctx, id, stored, nil, false, []string{"links"}); err != nil {
		t.Fatal(err)
	}
	in := plugin.ItemData{Links: []plugin.Link{{Label: "Stream", URL: "https://b.example/1"}, {Label: "Shop", URL: "https://shop.example/y"}}}
	cs, err := e.lib.ItemChanges(ctx, id, in, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	l := changeByKey(cs, "links")
	if l == nil {
		t.Fatalf("no links row: %+v", cs)
	}
	if want := []string{"Stream (b.example)", "Shop (https://shop.example/y)"}; !slices.Equal(l.Added, want) {
		t.Errorf("added = %q, want %q", l.Added, want)
	}
	if want := []string{"Stream (a.example)", "Shop (https://shop.example/x)"}; !slices.Equal(l.Removed, want) {
		t.Errorf("removed = %q, want %q", l.Removed, want)
	}
	if l.Stored == l.Incoming {
		t.Errorf("both sides read %q", l.Stored)
	}
}

// TestItemChangesTrailerThumbnailOnly: a trailer whose link stays but whose
// thumbnail changed says so, instead of showing the same link on both
// sides.
func TestItemChangesTrailerThumbnailOnly(t *testing.T) {
	e := newEnv(t)
	id := changesBook(t, e)
	in := plugin.ItemData{Trailer: &plugin.Trailer{URL: "https://v.example/watch?v=x", ThumbnailURL: "https://img.example/a.jpg"}}
	if _, err := e.lib.ApplyChanges(ctx, id, in, nil, false, []string{"trailer"}); err != nil {
		t.Fatal(err)
	}
	in.Trailer = &plugin.Trailer{URL: "https://v.example/watch?v=x", ThumbnailURL: "https://img.example/b.jpg"}
	cs, err := e.lib.ItemChanges(ctx, id, in, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	tr := changeByKey(cs, "trailer")
	if tr == nil {
		t.Fatalf("no trailer row: %+v", cs)
	}
	if tr.Stored != "https://v.example/watch?v=x" || tr.Incoming != "https://v.example/watch?v=x (new thumbnail)" {
		t.Errorf("trailer = %q -> %q", tr.Stored, tr.Incoming)
	}
}
