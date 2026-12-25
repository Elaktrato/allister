package book

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugins/anilist"
)

const (
	audibleMaxBody = 8 << 20
	audibleGroups  = "contributors,product_attrs,product_desc,product_extended_attrs,media,series,category_ladders"
	maxNarrators   = 50
)

// audibleStore is one Audible marketplace. Each is a source of its own: the
// catalogues, the languages and most ids differ between them.
type audibleStore struct {
	source, name, domain string
}

var audibleStores = []audibleStore{
	{SourceAudible, "Audible", "audible.com"},
	{SourceAudibleUK, "Audible UK", "audible.co.uk"},
	{SourceAudibleDE, "Audible Germany", "audible.de"},
	{SourceAudibleJP, "Audible Japan", "audible.co.jp"},
}

// audibleSource reads the public catalogue of one store. The API is
// unofficial and needs no credential.
type audibleSource struct {
	store audibleStore
	base  string
	hc    *http.Client
}

func newAudibleSource(store audibleStore, base string, hc *http.Client) *audibleSource {
	if base == "" {
		base = "https://api." + store.domain
	}
	return &audibleSource{store: store, base: strings.TrimRight(base, "/"), hc: hc}
}

type audibleName struct {
	Name string `json:"name"`
}

type audibleProduct struct {
	ASIN        string        `json:"asin"`
	Title       string        `json:"title"`
	Language    string        `json:"language"`
	ContentType string        `json:"content_type"`
	FormatType  string        `json:"format_type"`
	Authors     []audibleName `json:"authors"`
	Narrators   []audibleName `json:"narrators"`
	Minutes     int           `json:"runtime_length_min"`
	ReleaseDate string        `json:"release_date"`
	Publisher   string        `json:"publisher_name"`
	Summary     string        `json:"publisher_summary"`
	Series      []struct {
		Title    string `json:"title"`
		Sequence string `json:"sequence"`
	} `json:"series"`
	Images     map[string]string `json:"product_images"`
	Categories []struct {
		Ladder []audibleName `json:"ladder"`
	} `json:"category_ladders"`
}

func (s *audibleSource) get(ctx context.Context, path string, values url.Values, out any) error {
	values.Set("response_groups", audibleGroups)
	values.Set("image_sizes", "500,1024")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+"/1.0/catalog/products"+path+"?"+values.Encode(), nil)
	if err != nil {
		return fmt.Errorf("audible: %w", plugin.ErrUnavailable)
	}
	resp, err := s.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("audible: %w", plugin.ErrUnavailable)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusNotFound:
		return plugin.ErrNotFound
	case resp.StatusCode == http.StatusTooManyRequests, resp.StatusCode == http.StatusForbidden:
		return plugin.ErrRateLimited
	case resp.StatusCode >= 500, resp.StatusCode == http.StatusRequestTimeout:
		return plugin.ErrUnavailable
	default:
		return fmt.Errorf("%w: audible status %d", plugin.ErrBadResponse, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, audibleMaxBody+1))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("audible: %w", plugin.ErrUnavailable)
	}
	if len(body) > audibleMaxBody {
		return fmt.Errorf("%w: audible response too large", plugin.ErrBadResponse)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%w: audible: %v", plugin.ErrBadResponse, err)
	}
	return nil
}

// product fetches one product. The store answers an unknown id with 200 and
// a product that has no title.
func (s *audibleSource) product(ctx context.Context, id string) (audibleProduct, error) {
	id = audibleID(id)
	if id == "" {
		return audibleProduct{}, plugin.ErrNotFound
	}
	var out struct {
		Product audibleProduct `json:"product"`
	}
	if err := s.get(ctx, "/"+id, url.Values{}, &out); err != nil {
		return audibleProduct{}, err
	}
	if plugin.SingleLine(out.Product.Title, maxTitleRunes) == "" {
		return audibleProduct{}, plugin.ErrNotFound
	}
	out.Product.ASIN = id
	return out.Product, nil
}

func (s *audibleSource) Search(ctx context.Context, kind, q string) ([]plugin.ItemSummary, error) {
	if kind != KindAudiobook {
		return nil, plugin.ErrNotFound
	}
	q = strings.TrimSpace(q)
	if q == "" {
		return []plugin.ItemSummary{}, nil
	}
	var out struct {
		Products []audibleProduct `json:"products"`
	}
	v := url.Values{"keywords": {q}, "num_results": {"20"}, "products_sort_by": {"Relevance"}}
	if err := s.get(ctx, "", v, &out); err != nil {
		return nil, err
	}
	res := make([]plugin.ItemSummary, 0, len(out.Products))
	for _, p := range out.Products {
		p.ASIN = audibleID(p.ASIN)
		// the store also sells podcasts, which have no length
		if p.ASIN == "" || plugin.SingleLine(p.Title, maxTitleRunes) == "" || p.ContentType == "Podcast" {
			continue
		}
		d := s.data(p)
		d.URL = d.ExternalURL
		res = append(res, d.ItemSummary)
	}
	return res, nil
}

func (s *audibleSource) Details(ctx context.Context, kind, id string) (plugin.ItemData, error) {
	if kind != KindAudiobook {
		return plugin.ItemData{}, plugin.ErrNotFound
	}
	p, err := s.product(ctx, id)
	if err != nil {
		return plugin.ItemData{}, err
	}
	return s.data(p), nil
}

func (s *audibleSource) People(ctx context.Context, kind, id string) ([]plugin.Credit, error) {
	if kind != KindAudiobook {
		return nil, plugin.ErrNotFound
	}
	p, err := s.product(ctx, id)
	if err != nil {
		return nil, err
	}
	authors, translators := audibleAuthors(p.Authors)
	var credits []plugin.Credit
	add := func(role string, names []string) {
		for _, name := range names {
			credits = append(credits, plugin.Credit{Role: role, Person: plugin.PersonRef{ID: audiblePersonID(name), Name: name}})
		}
	}
	add("author", authors)
	add("narrator", audibleNarrators(p.Narrators))
	add("translator", translators)
	return bookCredits(bookRecord{Credits: credits}), nil
}

func (s *audibleSource) Recommendations(context.Context, string, string) ([]plugin.ItemSummary, error) {
	return nil, nil
}

func (s *audibleSource) Lookup(ctx context.Context, kind, idType, value string) (plugin.ItemData, error) {
	if kind != KindAudiobook {
		return plugin.ItemData{}, plugin.ErrNotFound
	}
	if idType != "asin" {
		return plugin.ItemData{}, fmt.Errorf("audible: cannot look up %q ids", idType)
	}
	return s.Details(ctx, kind, value)
}

// data maps a product with a valid id and a title to the audiobook kind. The
// subtitle is left out: it mostly repeats the series and the number.
func (s *audibleSource) data(p audibleProduct) plugin.ItemData {
	fields := map[string]plugin.FieldValue{}
	text := func(key, value string) {
		if v := plugin.SingleLine(value, maxNameRunes); v != "" {
			fields[key] = plugin.FieldValue{Text: v}
		}
	}
	number := func(key string, value float64) {
		if value > 0 {
			fields[key] = plugin.FieldValue{Num: &value}
		}
	}
	if authors, _ := audibleAuthors(p.Authors); len(authors) > 0 {
		text("author", authors[0])
	}
	if narrators := audibleNarrators(p.Narrators); len(narrators) > 0 {
		fields["narrator"] = plugin.FieldValue{List: narrators}
	}
	if p.Minutes <= maxAudiobookMinutes {
		number("length", float64(p.Minutes))
	}
	if slices.Contains(audiobookVersions, p.FormatType) {
		text("version", p.FormatType)
	}
	text("publisher", p.Publisher)
	if len(p.Series) > 0 {
		text("series", p.Series[0].Title)
		number("series_number", audibleSeriesNumber(p.Series[0].Sequence))
	}
	summary := strings.TrimSpace(paragraphEnd.ReplaceAllString(p.Summary, "\n\n"))
	if v := plugin.MultiLine(anilist.PlainText(summary), maxTextRunes); v != "" {
		fields["synopsis"] = plugin.FieldValue{Text: v}
	}
	year, day := bookDate(p.ReleaseDate)
	number("year", float64(year))
	if day != nil {
		fields["published_on"] = plugin.FieldValue{Date: day}
	}
	genres, tags := audibleTerms(p)
	return plugin.ItemData{
		ItemSummary: plugin.ItemSummary{
			Source: s.store.source, ID: p.ASIN, Kind: KindAudiobook,
			Titles:   []plugin.Title{{Lang: audibleLanguage(p.Language), Text: plugin.SingleLine(p.Title, maxTitleRunes)}},
			Fields:   fields,
			CoverURL: audibleCover(p.Images),
		},
		ExternalURL: "https://www." + s.store.domain + "/pd/" + p.ASIN,
		ExternalIDs: map[string]string{"asin": p.ASIN},
		Genres:      genres,
		Tags:        tags,
	}
}

var (
	asinPattern  = regexp.MustCompile(`^[A-Z0-9]{10}$`)
	digits       = regexp.MustCompile(`^[0-9]{1,10}$`)
	paragraphEnd = regexp.MustCompile(`(?i)</p>\s*`)
)

// audibleID returns the store id (ASIN) in its canonical form, "" when s is
// none. The core strips leading zeros from ids that are all digits, so they
// are put back; an ASIN always has ten characters.
func audibleID(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	if digits.MatchString(s) {
		s = strings.Repeat("0", 10-len(s)) + s
	}
	if !asinPattern.MatchString(s) {
		return ""
	}
	return s
}

// audibleAuthors splits the store's author list, which also names other
// contributors, into authors and translators. Other roles (editors,
// supervisors, forewords) are left out.
func audibleAuthors(names []audibleName) (authors, translators []string) {
	for _, n := range names {
		name, role := audibleRole(plugin.SingleLine(n.Name, maxNameRunes))
		switch {
		case name == "":
		case role == roleAuthor:
			authors = append(authors, name)
		case role == roleTranslator:
			translators = append(translators, name)
		}
	}
	return authors, translators
}

const (
	roleAuthor     = "author"
	roleTranslator = "translator"
	roleOther      = "other"
)

var (
	// "Name - Translator" (the western stores)
	dashRole = regexp.MustCompile(`^(.+?) [-–—] (.+)$`)
	// "Name (翻訳)", "Name［訳］", "Name【訳】" (the Japanese store)
	bracketRole = regexp.MustCompile(`^(.+?)\s*[(（\[［【]([^)）\]］】]+)[)）\]］】]$`)
	otherRole   = regexp.MustCompile(`監修|監督|編|解説|脚本|絵|イラスト|ノベライズ`)
)

// audibleRole separates a contributor's name from the role written after it.
// A name without one is an author, and so is one whose brackets hold no known
// role: they belong to the name.
func audibleRole(s string) (name, role string) {
	if m := dashRole.FindStringSubmatch(s); m != nil {
		r := strings.ToLower(m[2])
		if strings.HasPrefix(r, "translat") || strings.HasPrefix(r, "übersetz") {
			return m[1], roleTranslator
		}
		return m[1], roleOther
	}
	if m := bracketRole.FindStringSubmatch(s); m != nil {
		switch r := strings.TrimSpace(m[2]); {
		case strings.Contains(r, "訳"):
			return m[1], roleTranslator
		case r == "著", r == "著者", r == "作", r == "原作", r == "原著":
			return m[1], roleAuthor
		case otherRole.MatchString(r):
			return m[1], roleOther
		}
	}
	return s, roleAuthor
}

func audibleNarrators(names []audibleName) []string {
	var out []string
	for _, n := range names {
		name := plugin.SingleLine(n.Name, maxNameRunes)
		if name != "" && !slices.Contains(out, name) && len(out) < maxNarrators {
			out = append(out, name)
		}
	}
	return out
}

// audiblePersonID derives an id from the name: the store has none for
// narrators, and an author who narrates must stay one person.
func audiblePersonID(name string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(name)))
	return fmt.Sprintf("aud-%x", sum[:8])
}

// audibleSeriesNumber reads a position such as "4", "2.5" or "第3巻"; ranges ("1-3")
// and positions outside the field's bounds give 0, meaning none.
func audibleSeriesNumber(s string) float64 {
	s = strings.TrimSpace(s)
	if volume, ok := strings.CutSuffix(s, "巻"); ok {
		s = strings.TrimPrefix(volume, "第")
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || !(n >= 1 && n <= maxSeriesNumber) {
		return 0
	}
	return n
}

var audibleLanguages = map[string]string{
	"english": "en", "german": "de", "french": "fr", "spanish": "es", "italian": "it", "portuguese": "pt",
	"dutch": "nl", "japanese": "ja", "russian": "ru", "polish": "pl", "danish": "da", "swedish": "sv",
	"norwegian": "no", "finnish": "fi", "turkish": "tr", "chinese": "zh", "mandarin_chinese": "zh",
}

func audibleLanguage(s string) string {
	if lang, ok := audibleLanguages[strings.ToLower(strings.TrimSpace(s))]; ok {
		return lang
	}
	return "en"
}

func audibleCover(images map[string]string) string {
	for _, size := range []string{"1024", "500"} {
		if u := plugin.HTTPSURL(images[size]); u != "" {
			return u
		}
	}
	return ""
}

// audibleTerms turns the store's category paths into genres (the top level)
// and tags (the levels below it).
func audibleTerms(p audibleProduct) ([]string, []plugin.Tag) {
	var genres []string
	var tags []plugin.Tag
	for _, c := range p.Categories {
		for i, level := range c.Ladder {
			if i == 0 {
				genres = append(genres, level.Name)
			} else {
				tags = append(tags, plugin.Tag{Name: level.Name})
			}
		}
	}
	return plugin.CleanTerms(genres, maxTermRunes, maxGenres), plugin.CleanTags(tags, maxTermRunes, maxTags)
}
