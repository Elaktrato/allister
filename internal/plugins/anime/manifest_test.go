package anime

import (
	"reflect"
	"testing"

	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
)

func TestManifestIsValid(t *testing.T) {
	if err := plugin.Validate(New(Options{}).Manifest()); err != nil {
		t.Fatal(err)
	}
}

func TestManifestMatchesBaseline(t *testing.T) {
	m := New(Options{}).Manifest()
	if m.ID != "anime" || m.Name != "Anime" || m.Version != "1.0.0" || m.ContractVersion != plugin.ContractVersion || !m.DefaultEnabled || m.Icon != "live_tv" {
		t.Errorf("header = %+v", m)
	}
	if len(m.Kinds) != 1 {
		t.Fatalf("kinds = %d", len(m.Kinds))
	}
	k := m.Kinds[0]
	if k.Key != "anime" || k.Label != "Anime" || k.LabelPlural != "Anime" {
		t.Errorf("kind = %+v", k)
	}
	if !reflect.DeepEqual(k.TitleLanguages, []string{"ja", "ja-latn", "en"}) {
		t.Errorf("title languages = %v", k.TitleLanguages)
	}
	// the table columns: today's table by default (type, year, progress,
	// score, status, updated), the other fields on offer
	var cols, defaults []string
	for _, c := range k.Columns {
		cols = append(cols, c.Key)
		if c.Default {
			defaults = append(defaults, c.Key)
		}
	}
	if want := []string{"type", "year", "progress", "rating", "status", "updated", "episodes", "studio", "source_material", "started_on", "ended_on", "release_status"}; !reflect.DeepEqual(cols, want) {
		t.Errorf("columns = %v", cols)
	}
	if want := []string{"type", "year", "progress", "rating", "status", "updated"}; !reflect.DeepEqual(defaults, want) {
		t.Errorf("default columns = %v", defaults)
	}
	// the fallback order the core used to hard-code, now declared as data
	if !reflect.DeepEqual(k.TitleFallback, []string{"ja", "ja-latn", "en"}) {
		t.Errorf("title fallback = %v", k.TitleFallback)
	}
	if want := (plugin.StatusLabels{Planned: "Plan to watch", Active: "Watching", Paused: "Paused", Completed: "Completed", Dropped: "Dropped"}); k.Statuses != want {
		t.Errorf("statuses = %+v", k.Statuses)
	}
	if want := (plugin.TermDef{Enabled: true, Label: "Genres", Editable: true, Filterable: true}); k.Genres != want {
		t.Errorf("genres = %+v", k.Genres)
	}
	if want := (plugin.TermDef{Enabled: true, Label: "Tags", Editable: true, Filterable: true}); k.Tags != want {
		t.Errorf("tags = %+v", k.Tags)
	}
	f := map[string]plugin.FieldDef{}
	var keys []string
	for _, d := range k.Fields {
		f[d.Key] = d
		keys = append(keys, d.Key)
	}
	if want := []string{"type", "release_status", "episodes", "duration", "year", "season", "studio", "synopsis", "source_material", "started_on", "ended_on",
		"country", "adult", "community_score", "popularity"}; !reflect.DeepEqual(keys, want) {
		t.Errorf("fields = %v", keys)
	}
	if ty := f["type"]; ty.Type != plugin.FieldEnum || ty.Label != "Type" ||
		!reflect.DeepEqual(ty.EnumValues, []string{"TV", "TV_SHORT", "MOVIE", "SPECIAL", "OVA", "ONA", "MUSIC"}) {
		t.Errorf("type = %+v", ty)
	}
	if ep := f["episodes"]; ep.Type != plugin.FieldNumber || ep.Min == nil || *ep.Min != 1 || ep.Max == nil || *ep.Max != 10000 {
		t.Errorf("episodes = %+v", ep)
	}
	if du := f["duration"]; du.Type != plugin.FieldNumber || du.Label != "Episode duration" || du.Unit != "min" ||
		du.Min == nil || *du.Min != 1 || du.Max == nil || *du.Max != 10000 {
		t.Errorf("duration = %+v", du)
	}
	if y := f["year"]; y.Type != plugin.FieldNumber || y.Min == nil || *y.Min != 1900 || y.Max == nil || *y.Max != 2100 {
		t.Errorf("year = %+v", y)
	}
	for _, d := range []struct {
		key                                  string
		typ                                  plugin.FieldType
		show, editable, filterable, sortable bool
		unit                                 string
		required                             bool
	}{
		// type is required: a manual entry must choose one (Task 10)
		{"type", plugin.FieldEnum, true, true, true, false, "", true},
		{"episodes", plugin.FieldNumber, true, true, false, false, "eps", false},
		{"duration", plugin.FieldNumber, true, true, false, false, "min", false},
		{"year", plugin.FieldNumber, true, true, true, true, "", false},
		{"studio", plugin.FieldList, true, true, true, false, "", false},
		{"synopsis", plugin.FieldText, false, true, false, false, "", false},
		{"source_material", plugin.FieldText, true, true, false, false, "", false},
		{"started_on", plugin.FieldDate, true, true, false, false, "", false},
		{"ended_on", plugin.FieldDate, true, true, false, false, "", false},
		{"release_status", plugin.FieldEnum, true, true, true, false, "", false},
		{"season", plugin.FieldEnum, true, true, true, false, "", false},
		{"country", plugin.FieldText, true, true, true, false, "", false},
		{"adult", plugin.FieldEnum, true, true, true, false, "", false},
		{"community_score", plugin.FieldNumber, true, false, false, true, "%", false},
		{"popularity", plugin.FieldNumber, true, false, false, true, "", false},
	} {
		g := f[d.key]
		if g.Type != d.typ || g.Show != d.show || g.Editable != d.editable || g.Filterable != d.filterable || g.Sortable != d.sortable || g.Required != d.required || g.Unit != d.unit {
			t.Errorf("%s flags = %+v, want %+v", d.key, g, d)
		}
	}
	for key, want := range map[string]string{"release_status": "Release status", "season": "Season", "country": "Country",
		"adult": "Adult", "community_score": "Community score", "popularity": "Popularity", "studio": "Studio"} {
		if f[key].Label != want {
			t.Errorf("%s label = %q, want %q", key, f[key].Label, want)
		}
	}
	for key, want := range map[string][]string{
		"release_status": {"finished", "releasing", "upcoming", "hiatus", "cancelled"},
		"season":         {"winter", "spring", "summer", "fall"},
		"adult":          {"yes", "no"},
	} {
		if !reflect.DeepEqual(f[key].EnumValues, want) {
			t.Errorf("%s values = %q", key, f[key].EnumValues)
		}
	}
	if cs := f["community_score"]; cs.Min == nil || *cs.Min != 0 || cs.Max == nil || *cs.Max != 100 {
		t.Errorf("community score = %+v", cs)
	}
	if p := f["popularity"]; p.Min == nil || *p.Min != 0 || p.Max == nil || *p.Max != 100000000 {
		t.Errorf("popularity = %+v", p)
	}
	if !k.AltTitles || !k.Banner || !k.Trailer || k.AdultField != "adult" {
		t.Errorf("alt titles/banner/trailer/adult = %v/%v/%v/%q", k.AltTitles, k.Banner, k.Trailer, k.AdultField)
	}
	wantProgress := plugin.ProgressSpec{
		Eligible:     []plugin.ProgressDef{{Key: "episode", Type: plugin.Count, Label: "Episode", TotalField: "episodes"}},
		Defaults:     []string{"episode"},
		Combinations: [][]string{{"episode"}},
		PrimaryKey:   "episode",
	}
	if !reflect.DeepEqual(k.Progress, wantProgress) {
		t.Errorf("progress = %+v", k.Progress)
	}
	wantStats := &plugin.StatsDef{
		Time:  &plugin.StatsTimeDef{Label: "Watchtime", UnitsKey: "episode", PerUnitField: "duration"},
		Units: &plugin.StatsUnitsDef{Key: "episode", LabelPlural: "Episodes"},
	}
	if !reflect.DeepEqual(k.Stats, wantStats) {
		t.Errorf("stats = %+v", k.Stats)
	}
	wantSections := []plugin.SectionDef{
		{Type: plugin.SectionInfo, Label: "Information"},
		{Type: plugin.SectionText, Field: "synopsis", Label: "Synopsis"},
		{Type: plugin.SectionTitles, Label: "Titles"},
		{Type: plugin.SectionGenres, Label: "Genres"},
		{Type: plugin.SectionTags, Label: "Tags"},
		{Type: plugin.SectionRelated, Label: "Related"},
		{Type: plugin.SectionPeople, Label: "Characters", Roles: []string{"character"}},
		{Type: plugin.SectionRecommendations, Label: "Recommendations"},
		{Type: plugin.SectionLinks},
	}
	if !reflect.DeepEqual(k.Sections, wantSections) {
		t.Errorf("sections = %+v", k.Sections)
	}
	wantSource := plugin.SourceInfo{ID: "anilist", Name: "AniList", RequestsPerMinute: 30, ExternalIDTypes: []string{"mal", "anilist"},
		SupportsLookup: true, SupportsSchedule: true, LinkLabel: "View on AniList", URLPatterns: []string{"anilist.co/anime/{id}"}}
	if len(m.Sources) != 1 || !reflect.DeepEqual(m.Sources[0], wantSource) {
		t.Errorf("sources = %+v", m.Sources)
	}
	if len(m.Importers) != 3 {
		t.Fatalf("importers = %+v", m.Importers)
	}
	acc := m.Importers[1]
	if acc.ID != "anilist-user" || acc.AccountLabel != "AniList username" || acc.ExternalIDType != "anilist" ||
		acc.ResolveVia != "anilist" || acc.FallbackTitleLang != "ja-latn" || acc.UnmatchedNote == "" {
		t.Errorf("account importer = %+v", acc)
	}
	xmlImp := m.Importers[2]
	if xmlImp.ID != "mal-xml" || xmlImp.AccountLabel != "" || !reflect.DeepEqual(xmlImp.Accept, []string{".xml"}) ||
		xmlImp.ExternalIDType != "mal" || xmlImp.FileHint == "" {
		t.Errorf("xml importer = %+v", xmlImp)
	}
	im := m.Importers[0]
	if im.ID != "yamtrack" || im.Name != "Yamtrack CSV" || !reflect.DeepEqual(im.Accept, []string{".csv"}) || im.ExternalIDType != "mal" || im.ExternalIDLabel != "MyAnimeList" ||
		im.ResolveVia != "anilist" || im.FallbackTitleLang != "ja-latn" || im.FileHint == "" ||
		im.UnmatchedNote != "Imported from Yamtrack; AniList had no match for MyAnimeList #{id}." {
		t.Errorf("importer = %+v", im)
	}
	if want := (plugin.ExporterInfo{ID: "json", Name: "JSON", Extension: ".json", MIME: "application/json"}); len(m.Exporters) != 1 || m.Exporters[0] != want {
		t.Errorf("exporters = %+v", m.Exporters)
	}
}

func TestManifestIsFreshPerCall(t *testing.T) {
	p := New(Options{})
	m := p.Manifest()
	m.Kinds[0].Fields[0].EnumValues[0] = "X"
	m.Kinds[0].TitleLanguages[0] = "X"
	if p.Manifest().Kinds[0].Fields[0].EnumValues[0] != "TV" || p.Manifest().Kinds[0].TitleLanguages[0] != "ja" {
		t.Error("mutating a returned manifest must not leak into the next one")
	}
}

func TestPluginRegistersInRegistry(t *testing.T) {
	reg := plugin.NewRegistry(plugin.OneStore(plugintest.NewMemEnabled()))
	if err := reg.Register(New(Options{})); err != nil {
		t.Fatal(err)
	}
	if got, ok := reg.Get("anime"); !ok || got == nil {
		t.Fatal("anime not registered")
	}
	if !reg.For(1).IsEnabled("anime") {
		t.Error("anime must be enabled by default")
	}
	if len(reg.Problems()) != 0 {
		t.Errorf("problems = %v", reg.Problems())
	}
	if m, ok := reg.Manifest("anime"); !ok || m.Kinds[0].Key != "anime" {
		t.Errorf("manifest = %+v", m)
	}
}

func TestSeriesHintReleaseField(t *testing.T) {
	k := New(Options{}).Manifest().Kinds[0]
	want := &plugin.SeriesHintDef{ReleaseField: "started_on"}
	if !reflect.DeepEqual(k.SeriesHint, want) {
		t.Fatalf("series hint = %+v, want %+v", k.SeriesHint, want)
	}
	if k.SeriesFields != nil || k.SeriesLink != nil {
		t.Fatalf("series fields/link = %+v %+v", k.SeriesFields, k.SeriesLink)
	}
}

func TestManifestLength(t *testing.T) {
	k := New(Options{}).Manifest().Kinds[0]
	want := []plugin.LengthDef{
		{Key: "total", Label: "Total time", UnitsField: "episodes", PerUnitField: "duration"},
		{Key: "episodes", Label: "Episodes", UnitsField: "episodes"},
	}
	if !reflect.DeepEqual(k.Length, want) {
		t.Fatalf("length = %+v", k.Length)
	}
	if k.Progress.GroupKey != "" {
		t.Fatalf("group key = %q", k.Progress.GroupKey)
	}
}
