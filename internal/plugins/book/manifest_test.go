package book

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/allister/allister/internal/plugin"
)

func TestBooksManifest(t *testing.T) {
	m := New(Options{}).Manifest()
	if err := plugin.Validate(m); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if m.ID != PluginID || m.Name != "Books" || m.DefaultEnabled || m.Icon != "auto_stories" {
		t.Fatalf("manifest = %+v", m)
	}
	if len(m.Kinds) != 3 || m.Kinds[0].Key != KindBook || m.Kinds[1].Key != KindSeries {
		t.Fatalf("kinds = %+v", m.Kinds)
	}
	book := m.Kinds[0]
	if book.Label != "Book" || book.LabelPlural != "Books" || !book.Genres.Enabled || !book.Tags.Enabled {
		t.Fatalf("book kind = %+v", book)
	}
	for _, key := range []string{"author", "pages", "year", "publisher", "isbn", "series", "series_number", "synopsis", "published_on"} {
		if !hasField(book, key) {
			t.Errorf("book field %q missing", key)
		}
	}
	wantBook := [][]string{{"pages"}, {"percent"}}
	if !equalCombos(book.Progress.Combinations, wantBook) || book.Progress.PrimaryKey != "pages" ||
		!slices.Equal(book.Progress.Defaults, []string{"pages"}) {
		t.Fatalf("book progress = %+v", book.Progress)
	}
	if h := book.SeriesHint; h == nil || h.TitleField != "series" || h.PositionField != "series_number" || h.ReleaseField != "published_on" {
		t.Fatalf("book series hint = %+v", h)
	}
	wantSF := []plugin.FieldDef{
		{Key: "volumes", Label: "Volumes", Type: plugin.FieldNumber, Min: num(1), Max: num(10000), Show: true, Editable: true},
		{Key: "chapters", Label: "Chapters", Type: plugin.FieldNumber, Min: num(1), Max: num(100000), Show: true, Editable: true},
		{Key: "author", Label: "Author", Type: plugin.FieldText, Show: true, Editable: true},
	}
	if !reflect.DeepEqual(book.SeriesFields, wantSF) {
		t.Fatalf("book series fields = %+v", book.SeriesFields)
	}
	wantLink := &plugin.SeriesLinkDef{Kind: "series", DescriptionField: "synopsis", StartField: "published_on", EndField: "ended_on", PartsField: "volumes"}
	if !reflect.DeepEqual(book.SeriesLink, wantLink) {
		t.Fatalf("book series link = %+v", book.SeriesLink)
	}
	series := m.Kinds[1]
	if series.Key != "series" || series.Label != "Light novel" || series.LabelPlural != "Light novels" {
		t.Fatalf("series kind = %+v", series)
	}
	for _, key := range []string{"author", "volumes", "chapters", "year", "synopsis", "published_on", "ended_on"} {
		if !hasField(series, key) {
			t.Errorf("series field %q missing", key)
		}
	}
	wantEnded := plugin.FieldDef{Key: "ended_on", Label: "Ended", Type: plugin.FieldDate, Show: true, Editable: true}
	if i := slices.IndexFunc(series.Fields, func(f plugin.FieldDef) bool { return f.Key == "ended_on" }); i < 0 || !reflect.DeepEqual(series.Fields[i], wantEnded) {
		t.Errorf("ended_on = %+v", series.Fields)
	}
	wantExtras := []plugin.FieldDef{
		{Key: "release_status", Label: "Release status", Type: plugin.FieldEnum, EnumValues: []string{"finished", "releasing", "upcoming", "hiatus", "cancelled"}, Show: true, Editable: true, Filterable: true},
		{Key: "country", Label: "Country", Type: plugin.FieldText, Show: true, Editable: true, Filterable: true},
		{Key: "adult", Label: "Adult", Type: plugin.FieldEnum, EnumValues: []string{"yes", "no"}, Show: true, Editable: true, Filterable: true},
		{Key: "community_score", Label: "Community score", Type: plugin.FieldNumber, Unit: "%", Min: num(0), Max: num(100), Show: true, Sortable: true, SourceRefresh: true},
		{Key: "popularity", Label: "Popularity", Type: plugin.FieldNumber, Min: num(0), Max: num(100000000), Show: true, Sortable: true, SourceRefresh: true},
	}
	for _, w := range wantExtras {
		if i := slices.IndexFunc(series.Fields, func(f plugin.FieldDef) bool { return f.Key == w.Key }); i < 0 || !reflect.DeepEqual(series.Fields[i], w) {
			t.Errorf("series field %s missing or different, want %+v", w.Key, w)
		}
		if hasField(book, w.Key) {
			t.Errorf("book kind has %s", w.Key)
		}
	}
	for _, key := range []string{"season", "studio"} {
		if hasField(series, key) {
			t.Errorf("series kind has %s", key)
		}
	}
	if !series.AltTitles || !series.Banner || !series.Trailer || series.AdultField != "adult" {
		t.Errorf("series alt titles/banner/trailer/adult = %v/%v/%v/%q", series.AltTitles, series.Banner, series.Trailer, series.AdultField)
	}
	if book.AltTitles || book.Banner || book.Trailer || book.AdultField != "" {
		t.Errorf("book kind declares extras: %+v", book)
	}
	var cols, defaults []string
	for _, c := range series.Columns {
		cols = append(cols, c.Key)
		if c.Default {
			defaults = append(defaults, c.Key)
		}
	}
	if want := []string{"author", "year", "progress", "rating", "status", "updated", "volumes", "chapters", "published_on", "release_status"}; !slices.Equal(cols, want) {
		t.Errorf("series columns = %v", cols)
	}
	if want := []string{"author", "year", "progress", "rating", "status", "updated"}; !slices.Equal(defaults, want) {
		t.Errorf("series default columns = %v", defaults)
	}
	wantSeries := [][]string{{"volume", "chapter"}, {"chapter"}, {"volume"}}
	if !equalCombos(series.Progress.Combinations, wantSeries) || series.Progress.PrimaryKey != "chapter" ||
		!slices.Equal(series.Progress.Defaults, []string{"volume", "chapter"}) {
		t.Fatalf("series progress = %+v", series.Progress)
	}

	if len(m.Sources) != 6 {
		t.Fatalf("sources = %+v", m.Sources)
	}
	for id, wantKinds := range map[string][]string{
		SourceOpenLibrary: {KindBook},
		SourceGoogleBooks: {KindBook},
		SourceAniList:     {KindSeries},
	} {
		si, ok := sourceInfo(m, id)
		if !ok || !slices.Equal(si.Kinds, wantKinds) || si.RequestsPerMinute != 30 {
			t.Errorf("source %s = %+v ok=%v", id, si, ok)
		}
	}
	if si, _ := sourceInfo(m, SourceOpenLibrary); !slices.Equal(si.URLPatterns, []string{"openlibrary.org/works/{id}"}) {
		t.Errorf("open library patterns = %v", si.URLPatterns)
	}
	if si, _ := sourceInfo(m, SourceAniList); !slices.Equal(si.ExternalIDTypes, []string{"anilist", "mal"}) {
		t.Errorf("anilist ids = %v", si.ExternalIDTypes)
	}

	if si, _ := sourceInfo(m, SourceOpenLibrary); !slices.Equal(si.ExternalIDTypes, []string{"isbn", "olid"}) {
		t.Errorf("open library ids = %v", si.ExternalIDTypes)
	}

	if len(m.Importers) != 4 {
		t.Fatalf("importers = %+v", m.Importers)
	}
	goodreads := m.Importers[0]
	if goodreads.ID != ImporterGoodreads || goodreads.ExternalIDType != "isbn" ||
		goodreads.ResolveVia != SourceOpenLibrary || !slices.Equal(goodreads.ResolveViaFallback, []string{SourceGoogleBooks}) ||
		!goodreads.ManualRows {
		t.Fatalf("goodreads = %+v", goodreads)
	}
	anilist := m.Importers[1]
	if anilist.ID != ImporterAniList || anilist.ExternalIDType != "anilist" || anilist.ResolveVia != SourceAniList {
		t.Fatalf("anilist = %+v", anilist)
	}
	wantYamtrack := plugin.ImporterInfo{
		ID:                ImporterYamtrack,
		Name:              "Yamtrack Novel CSV",
		FileHint:          "Upload the Yamtrack general CSV. Only manga rows that AniList reports as novels are imported into Light novels.",
		Accept:            []string{".csv"},
		ExternalIDType:    "mal",
		ExternalIDLabel:   "MyAnimeList",
		ResolveVia:        SourceAniList,
		ManualRows:        false,
		FallbackTitleLang: "ja-latn",
		UnmatchedNote:     "Imported from Yamtrack; AniList had no match for MyAnimeList #{id}.",
	}
	if yamtrack := m.Importers[2]; !reflect.DeepEqual(yamtrack, wantYamtrack) {
		t.Fatalf("yamtrack = %+v, want %+v", yamtrack, wantYamtrack)
	}
	if b := m.Importers[3]; b.ID != ImporterYamtrackBook || b.ExternalIDType != "olid" || b.ResolveVia != SourceOpenLibrary ||
		!b.ManualRows || len(b.ResolveViaFallback) != 0 || !strings.Contains(b.UnmatchedNote, "{id}") {
		t.Fatalf("yamtrack book = %+v", b)
	}
	if len(m.Exporters) != 1 || m.Exporters[0].ID != ExporterJSON {
		t.Fatalf("exporters = %+v", m.Exporters)
	}
}

func hasField(k plugin.KindDef, key string) bool {
	for _, f := range k.Fields {
		if f.Key == key {
			return true
		}
	}
	return false
}

func sourceInfo(m plugin.Manifest, id string) (plugin.SourceInfo, bool) {
	for _, si := range m.Sources {
		if si.ID == id {
			return si, true
		}
	}
	return plugin.SourceInfo{}, false
}

func equalCombos(a, b [][]string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !slices.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}

func TestBooksKindStats(t *testing.T) {
	m := New(Options{}).Manifest()
	wantBook := &plugin.StatsDef{Units: &plugin.StatsUnitsDef{Key: "pages", LabelPlural: "Pages"}}
	if !reflect.DeepEqual(m.Kinds[0].Stats, wantBook) {
		t.Fatalf("book stats = %+v", m.Kinds[0].Stats)
	}
	if m.Kinds[1].Stats != nil {
		t.Fatalf("series stats = %+v, want nil", m.Kinds[1].Stats)
	}
}

func TestGoogleBooksKeyIsOptional(t *testing.T) {
	for _, src := range New(Options{}).Manifest().Sources {
		if src.ID != SourceGoogleBooks {
			continue
		}
		if src.KeyLabel != "API key" || !src.KeyOptional || !strings.Contains(src.KeyHelp, "Optional") {
			t.Fatalf("google books key = %q optional=%v help=%q", src.KeyLabel, src.KeyOptional, src.KeyHelp)
		}
		return
	}
	t.Fatal("no google books source")
}

func TestReadKindsDeclareNoLength(t *testing.T) {
	for _, k := range New(Options{}).Manifest().Kinds {
		if k.Key != KindAudiobook && len(k.Length) != 0 {
			t.Fatalf("%s length = %+v", k.Key, k.Length)
		}
	}
}
