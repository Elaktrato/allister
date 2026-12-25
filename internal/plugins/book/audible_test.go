package book

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/allister/allister/internal/plugin"
)

const audibleHeavensRiver = `{"asin":"B088C4DBYP","title":"Heaven's River","subtitle":"Bobiverse, Book 4","language":"english",
	"authors":[{"asin":"B010ETTBJC","name":"Dennis E. Taylor"}],"narrators":[{"name":"Ray Porter"}],
	"runtime_length_min":1017,"release_date":"2020-09-24","publisher_name":"Audible Originals","format_type":"original_recording",
	"publisher_summary":"<p>Civil war looms.</p> <p>Bob &amp; his allies.</p>",
	"series":[{"asin":"B01M1RDL6W","sequence":"4","title":"Bobiverse"}],
	"product_images":{"500":"https://m.media-amazon.com/images/I/s.jpg","1024":"https://m.media-amazon.com/images/I/l.jpg"},
	"category_ladders":[
		{"root":"Genres","ladder":[{"name":"Science Fiction & Fantasy"},{"name":"Science Fiction"},{"name":"Adventure"}]},
		{"root":"Genres","ladder":[{"name":"Science Fiction & Fantasy"},{"name":"Science Fiction"},{"name":"Space Opera"}]}]}`

const audibleAstronaut = `{"asin":"383715565X","title":"Der Astronaut","language":"german",
	"authors":[{"name":"Andy Weir"},{"name":"Jürgen Langowski — Translator"},{"name":"Katrin Frey - Übersetzer"},{"name":"Someone - Editor"}],
	"narrators":[{"name":"Richard Barenberg"}],"runtime_length_min":930,"format_type":"abridged"}`

// audibleTest serves one body and status and records the last request.
func audibleTest(t *testing.T, store string, status int, body string) (plugin.Source, *url.URL) {
	t.Helper()
	got := &url.URL{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*got = *r.URL
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return New(Options{HTTP: srv.Client(), AudibleURL: srv.URL}).Source(store), got
}

func TestAudibleSearchMapsSummaries(t *testing.T) {
	s, got := audibleTest(t, SourceAudible, 200, `{"products":[`+audibleHeavensRiver+`,{"asin":"B000000000"},{"title":"No id"},{"asin":"B0POD00000","title":"A show","content_type":"Podcast"}]}`)
	res, err := s.Search(context.Background(), KindAudiobook, " ray porter ")
	if err != nil || len(res) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if got.Path != "/1.0/catalog/products" || got.Query().Get("keywords") != "ray porter" || got.Query().Get("num_results") != "20" {
		t.Errorf("request = %s", got)
	}
	it := res[0]
	if it.Source != SourceAudible || it.ID != "B088C4DBYP" || it.Kind != KindAudiobook ||
		!reflect.DeepEqual(it.Titles, []plugin.Title{{Lang: "en", Text: "Heaven's River"}}) ||
		!slices.Equal(it.Fields["narrator"].List, []string{"Ray Porter"}) || *it.Fields["length"].Num != 1017 ||
		it.CoverURL != "https://m.media-amazon.com/images/I/l.jpg" || it.URL != "https://www.audible.com/pd/B088C4DBYP" {
		t.Fatalf("summary = %+v", it)
	}
}

func TestAudibleEmptySearchAsksNothing(t *testing.T) {
	s := New(Options{HTTP: noNetwork(t)}).Source(SourceAudible)
	if res, err := s.Search(context.Background(), KindAudiobook, "  "); err != nil || len(res) != 0 {
		t.Fatalf("%v %v", res, err)
	}
}

func TestAudibleDetailsMapsProduct(t *testing.T) {
	s, got := audibleTest(t, SourceAudible, 200, `{"product":`+audibleHeavensRiver+`}`)
	d, err := s.Details(context.Background(), KindAudiobook, "b088c4dbyp")
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != "/1.0/catalog/products/B088C4DBYP" {
		t.Errorf("path = %s", got.Path)
	}
	f := d.Fields
	if f["author"].Text != "Dennis E. Taylor" || *f["year"].Num != 2020 || f["published_on"].Date.Format("2006-01-02") != "2020-09-24" ||
		f["publisher"].Text != "Audible Originals" || f["series"].Text != "Bobiverse" || *f["series_number"].Num != 4 ||
		f["synopsis"].Text != "Civil war looms.\n\nBob & his allies." {
		t.Errorf("fields = %+v", f)
	}
	if _, ok := f["version"]; ok {
		t.Errorf("an original recording has a version: %+v", f["version"])
	}
	if !slices.Equal(d.Genres, []string{"Science Fiction & Fantasy"}) {
		t.Errorf("genres = %v", d.Genres)
	}
	var tags []string
	for _, tag := range d.Tags {
		tags = append(tags, tag.Name)
	}
	if !slices.Equal(tags, []string{"Science Fiction", "Adventure", "Space Opera"}) {
		t.Errorf("tags = %v", tags)
	}
	if d.ExternalIDs["asin"] != "B088C4DBYP" || d.ExternalURL != "https://www.audible.com/pd/B088C4DBYP" {
		t.Errorf("ids = %v url = %s", d.ExternalIDs, d.ExternalURL)
	}
}

func TestAudibleGermanStore(t *testing.T) {
	s, _ := audibleTest(t, SourceAudibleDE, 200, `{"product":`+audibleAstronaut+`}`)
	d, err := s.Lookup(context.Background(), KindAudiobook, "asin", "383715565X")
	if err != nil {
		t.Fatal(err)
	}
	if d.Source != SourceAudibleDE || d.Titles[0].Lang != "de" || d.Fields["version"].Text != "abridged" ||
		d.Fields["author"].Text != "Andy Weir" || d.ExternalURL != "https://www.audible.de/pd/383715565X" {
		t.Errorf("data = %+v", d)
	}
	people, err := s.People(context.Background(), KindAudiobook, "383715565X")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range people {
		got = append(got, c.Role+":"+c.Person.Name)
		if !strings.HasPrefix(c.Person.ID, "aud-") {
			t.Errorf("person id = %q", c.Person.ID)
		}
	}
	if want := []string{"author:Andy Weir", "narrator:Richard Barenberg", "translator:Jürgen Langowski", "translator:Katrin Frey"}; !slices.Equal(got, want) {
		t.Errorf("credits = %v", got)
	}
}

// The Japanese store puts a contributor's role in brackets.
func TestAudibleJapaneseStore(t *testing.T) {
	s, _ := audibleTest(t, SourceAudibleJP, 200, `{"product":{"asin":"B07XLSPZVD","title":"三体","language":"japanese",
		"authors":[{"name":"劉 慈欣 (著)"},{"name":"立原 透耶［監修］"},{"name":"大森 望"},{"name":"ワン チャイ［訳］"},{"name":"柴田 元幸（編訳）"},{"name":"梅澤乃奈【訳】"},{"name":"Somebody (Jr.)"}],
		"narrators":[{"name":"祐仙 勇"}],"runtime_length_min":1051,"release_date":"2019-10-18"}}`)
	d, err := s.Details(context.Background(), KindAudiobook, "B07XLSPZVD")
	if err != nil {
		t.Fatal(err)
	}
	if d.Titles[0] != (plugin.Title{Lang: "ja", Text: "三体"}) || d.Fields["author"].Text != "劉 慈欣" || d.ExternalURL != "https://www.audible.co.jp/pd/B07XLSPZVD" {
		t.Errorf("data = %+v", d)
	}
	people, err := s.People(context.Background(), KindAudiobook, "B07XLSPZVD")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range people {
		got = append(got, c.Role+":"+c.Person.Name)
	}
	if want := []string{"author:劉 慈欣", "author:大森 望", "author:Somebody (Jr.)", "narrator:祐仙 勇",
		"translator:ワン チャイ", "translator:柴田 元幸", "translator:梅澤乃奈"}; !slices.Equal(got, want) {
		t.Errorf("credits = %v", got)
	}
}

// Ids that are all digits lose their leading zeros when typed into the match
// dialog; an ASIN always has ten characters.
func TestAudibleIDs(t *testing.T) {
	for in, want := range map[string]string{"b088c4dbyp": "B088C4DBYP", "62345678": "0062345678", "0062345678": "0062345678",
		"": "", "short": "", "../../x/yz": "", "B088C4DBYP1": ""} {
		if got := audibleID(in); got != want {
			t.Errorf("audibleID(%q) = %q, want %q", in, got, want)
		}
	}
	s := New(Options{HTTP: noNetwork(t)}).Source(SourceAudible)
	if _, err := s.Details(context.Background(), KindAudiobook, "Heavens-River"); !errors.Is(err, plugin.ErrNotFound) {
		t.Errorf("bad id: %v", err)
	}
	if _, err := s.Lookup(context.Background(), KindAudiobook, "isbn", "9780000000000"); err == nil {
		t.Error("isbn lookup accepted")
	}
}

func TestAudibleErrors(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"unknown id", 200, `{"product":{"asin":"B088C4DBYP","asset_details":[]}}`, plugin.ErrNotFound},
		{"404", 404, `{}`, plugin.ErrNotFound},
		{"429", 429, `{}`, plugin.ErrRateLimited},
		{"403", 403, `{}`, plugin.ErrRateLimited},
		{"503", 503, ``, plugin.ErrUnavailable},
		{"400", 400, `{}`, plugin.ErrBadResponse},
		{"not json", 200, `<html>`, plugin.ErrBadResponse},
		{"too large", 200, strings.Repeat(" ", audibleMaxBody+1), plugin.ErrBadResponse},
	} {
		s, _ := audibleTest(t, SourceAudible, c.status, c.body)
		if _, err := s.Details(context.Background(), KindAudiobook, "B088C4DBYP"); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s, _ := audibleTest(t, SourceAudible, 200, `{}`)
	if _, err := s.Details(ctx, KindAudiobook, "B088C4DBYP"); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}

func TestAudibleSeriesNumber(t *testing.T) {
	for in, want := range map[string]float64{"4": 4, "2.5": 2.5, "0": 0, "": 0, "1-3": 0, "3巻": 3, "第12巻": 12, "第3部 上": 0, "上": 0, "NaN": 0, "Inf": 0, "20000": 0} {
		if got := audibleSeriesNumber(in); got != want {
			t.Errorf("%q = %v, want %v", in, got, want)
		}
	}
}

func TestAudiobookKind(t *testing.T) {
	m := manifest()
	i := slices.IndexFunc(m.Kinds, func(k plugin.KindDef) bool { return k.Key == KindAudiobook })
	if i < 0 {
		t.Fatal("no audiobook kind")
	}
	k := m.Kinds[i]
	if k.LabelPlural != "Audiobooks" || !equalCombos(k.Progress.Combinations, [][]string{{"listened"}, {"percent"}}) ||
		!slices.Equal(k.Progress.Defaults, []string{"listened"}) || k.Progress.PrimaryKey != "" {
		t.Errorf("kind = %+v", k)
	}
	if want := (&plugin.StatsDef{Time: &plugin.StatsTimeDef{Label: "Listening", DurationKey: "listened", CompletedField: "length"}}); !reflect.DeepEqual(k.Stats, want) {
		t.Errorf("stats = %+v", k.Stats)
	}
	if want := []plugin.LengthDef{{Key: "length", Label: "Length", Field: "length"}}; !reflect.DeepEqual(k.Length, want) {
		t.Errorf("length = %+v", k.Length)
	}
	for _, key := range []string{"author", "narrator", "length", "version", "year", "publisher", "series", "series_number", "synopsis", "published_on"} {
		if !hasField(k, key) {
			t.Errorf("field %q missing", key)
		}
	}
	for _, id := range []string{SourceAudible, SourceAudibleUK, SourceAudibleDE, SourceAudibleJP} {
		if si, ok := sourceInfo(m, id); !ok || !slices.Equal(si.Kinds, []string{KindAudiobook}) || !slices.Equal(si.ExternalIDTypes, []string{"asin"}) || !si.SupportsLookup {
			t.Errorf("source %s = %+v", id, si)
		}
	}
}
