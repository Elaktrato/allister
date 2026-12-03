package web

// The generic search page: GET /{plugin}/search?q=&source=&kind= asks one of
// the plugin's sources (the first configured one by default) for items of one
// of its kinds (the first by default) and renders result cards from the kind's
// schema.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/allister/allister/internal/covers"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

const (
	maxQueryRunes    = 200
	maxSynopsisRunes = 200
	maxSearchResults = 20
)

// searchCard is one result: Meta joins the kind's shown fields with " · ",
// Text is the truncated text-section field, Badge the source name (only
// when the plugin has several sources). ID is the source id of the result
// (the match dialog posts it).
type searchCard struct {
	ID, Title, Meta, Text, Cover, Href, Badge string
	// DomID identifies the result's button (the add response swaps it out
	// of band); AddURL opens the add dialog over the search ("" when the
	// search carries a series or list: the item page then adds); InList
	// marks an item that is already in the list.
	DomID, AddURL string
	InList        bool
}

// choice is one option of a select (source or kind switch).
type choice struct {
	Value, Label string
	Selected     bool
}

// searchView is the data for search.html and search_results.html.
type searchView struct {
	// Heading ("Search books"), Action (/{plugin}/search), Placeholder,
	// EmptyHint and ManualURL are fixed per plugin, source and kind.
	Heading, Action, Placeholder, EmptyHint, ManualURL string
	Query                                              string
	// Series is the uid of the series results are added into ("" for none),
	// List the id of the custom list ("" for none); carry is both.
	Series   string
	List     string
	carry    addCarry
	Searched bool
	Results  []searchCard
	// Message is a user-facing error; Retry says whether to offer a retry
	// button requesting RetryURL. Status is the answer's status when the
	// search fails for a reason the page itself should carry (a missing
	// credential: 503), else 0 for 200.
	Message  string
	Retry    bool
	RetryURL string
	Status   int
	// Sources and Kinds are the switches, set only when there are several.
	Sources, Kinds []choice
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n])) + "…"
}

// cleanQuery trims the search text and caps it at maxQueryRunes.
func cleanQuery(raw string) string {
	q := strings.TrimSpace(raw)
	if rs := []rune(q); len(rs) > maxQueryRunes {
		q = strings.TrimSpace(string(rs[:maxQueryRunes]))
	}
	return q
}

// lowerFirst lower-cases the first letter of a label for use inside a
// sentence ("Books" -> "books"), but leaves acronyms ("TV shows") alone.
func lowerFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	if next, _ := utf8.DecodeRuneInString(s[n:]); unicode.IsUpper(next) {
		return s
	}
	return string(unicode.ToLower(r)) + s[n:]
}

// textField is the field key of the kind's first text section ("" if none).
func textField(k plugin.KindDef) string {
	for _, sec := range k.Sections {
		if sec.Type == plugin.SectionText && sec.Field != "" {
			return sec.Field
		}
	}
	return ""
}

// isTextSectionField reports whether key is shown by a text section (long
// text, never part of a one-line summary).
func isTextSectionField(k plugin.KindDef, key string) bool {
	for _, sec := range k.Sections {
		if sec.Type == plugin.SectionText && sec.Field == key {
			return true
		}
	}
	return false
}

// sourceServesKind reports whether a source declares the kind (or declares
// no restriction at all).
func sourceServesKind(si plugin.SourceInfo, kind string) bool {
	if len(si.Kinds) == 0 {
		return true
	}
	for _, k := range si.Kinds {
		if k == kind {
			return true
		}
	}
	return false
}

// sourcesForKind returns the sources in manifest order that serve kind.
func sourcesForKind(m plugin.Manifest, kind string) []plugin.SourceInfo {
	var out []plugin.SourceInfo
	for _, si := range m.Sources {
		if sourceServesKind(si, kind) {
			out = append(out, si)
		}
	}
	return out
}

// sourceChoiceLabel is a source's name in a source switch, marked with
// " (needs key)" while the source is not configured (a key label with no
// effective key, or a multi-field source with a field missing). It never
// changes the heading or the result badges. A failing credential read is
// returned (sourceConfigured).
func (s *server) sourceChoiceLabel(ctx context.Context, si plugin.SourceInfo) (string, error) {
	ok, err := s.sourceConfigured(ctx, si)
	if err != nil || ok {
		return si.Name, err
	}
	return si.Name + " (needs key)", nil
}

// manifestDefaultSourceForKind is the manifest's first source serving kind
// that supports lookup, else the first one serving it. It ignores credentials:
// the server's defaultSourceForKind prefers a configured source on top.
func manifestDefaultSourceForKind(m plugin.Manifest, kind string) plugin.SourceInfo {
	valid := sourcesForKind(m, kind)
	for _, si := range valid {
		if si.SupportsLookup {
			return si
		}
	}
	if len(valid) > 0 {
		return valid[0]
	}
	return plugin.SourceInfo{}
}

// defaultSourceForKind is the first source serving kind that is configured and
// supports lookup, else the first configured one, else the manifest's default
// (manifestDefaultSourceForKind). A plugin whose sources need no credentials
// keeps the old default. A failing credential read is returned
// (sourceConfigured).
func (s *server) defaultSourceForKind(ctx context.Context, m plugin.Manifest, kind string) (plugin.SourceInfo, error) {
	valid := sourcesForKind(m, kind)
	var configured []plugin.SourceInfo
	for _, si := range valid {
		ok, err := s.sourceConfigured(ctx, si)
		if err != nil {
			return plugin.SourceInfo{}, err
		}
		if ok {
			configured = append(configured, si)
		}
	}
	for _, si := range configured {
		if si.SupportsLookup {
			return si, nil
		}
	}
	if len(configured) > 0 {
		return configured[0], nil
	}
	return manifestDefaultSourceForKind(m, kind), nil
}

// chooseSourceForKind is the source a request names. An empty or non-serving
// id falls back to the kind's configured default; an unknown id is not a
// source at all. A failing credential read is returned (sourceConfigured).
func (s *server) chooseSourceForKind(ctx context.Context, m plugin.Manifest, kind, id string) (plugin.SourceInfo, bool, error) {
	if id != "" {
		si, ok := sourceInfo(m, id)
		if !ok {
			return plugin.SourceInfo{}, false, nil
		}
		if sourceServesKind(si, kind) {
			return si, true, nil
		}
	}
	si, err := s.defaultSourceForKind(ctx, m, kind)
	return si, si.ID != "", err
}

func (s *server) search(w http.ResponseWriter, r *http.Request, pluginID string) {
	m, ok := s.deps.Registry.Manifest(pluginID)
	qs := r.URL.Query()
	kindKey := qs.Get("kind")
	if ok && kindKey == "" && len(m.Kinds) > 0 {
		kindKey = m.Kinds[0].Key
	}
	k, okKind := kindDef(m, kindKey)
	if !ok || !okKind {
		s.errorPage(w, r, http.StatusNotFound, "Not found", "There is no such search.", "")
		return
	}
	si, okSrc, err := s.chooseSourceForKind(r.Context(), m, k.Key, qs.Get("source"))
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if !okSrc {
		s.errorPage(w, r, http.StatusNotFound, "Not found", "There is no such search.", "")
		return
	}
	q := cleanQuery(qs.Get("q"))
	carry := carriedAdd(r)
	v := searchView{Series: carry.series, carry: carry,
		Heading:     "Search " + lowerFirst(k.LabelPlural),
		Action:      "/" + url.PathEscape(m.ID) + "/search",
		Placeholder: "Search " + si.Name + "…",
		EmptyHint:   "Type a title to search " + si.Name + ".",
		ManualURL:   carry.on(manualPath(m, k.Key)),
		Query:       q,
	}
	if carry.list > 0 {
		v.List = strconv.FormatInt(carry.list, 10)
	}
	v.RetryURL = carry.on(v.Action + "?q=" + url.QueryEscape(q))
	validSources := sourcesForKind(m, k.Key)
	if len(validSources) > 1 {
		for _, x := range validSources {
			label, err := s.sourceChoiceLabel(r.Context(), x)
			if err != nil {
				s.internalError(w, r, err)
				return
			}
			v.Sources = append(v.Sources, choice{Value: x.ID, Label: label, Selected: x.ID == si.ID})
		}
		if si.ID != validSources[0].ID {
			v.RetryURL += "&source=" + url.QueryEscape(si.ID)
		}
	}
	if len(m.Kinds) > 1 {
		for _, x := range m.Kinds {
			v.Kinds = append(v.Kinds, choice{Value: x.Key, Label: x.LabelPlural, Selected: x.Key == k.Key})
		}
		if k.Key != m.Kinds[0].Key {
			v.RetryURL += "&kind=" + url.QueryEscape(k.Key)
		}
	}
	if q != "" {
		s.runSearch(r, m, si, k, q, true, &v)
	}
	status := http.StatusOK
	if v.Status != 0 {
		status = v.Status
	}
	if isPartialRequest(r) {
		// htmx swaps no 5xx answer outside the dialog slot, so an htmx
		// search gets the same message as a 200 partial; the full page
		// keeps the real status.
		if status == http.StatusServiceUnavailable {
			status = http.StatusOK
		}
		if r.Header.Get("HX-Target") == "search-panel" {
			s.renderPartialStatus(w, status, "search", "search_panel", v)
			return
		}
		s.renderPartialStatus(w, status, "search", "search_results", v)
		return
	}
	s.renderStatus(w, r, status, "search", v)
}

// runSearch asks the source si for q and fills v with the results. With
// hideAdult the plugin's hide-adult setting applies (the add-from-source
// search); the match search of a manual item lists every result.
func (s *server) runSearch(r *http.Request, m plugin.Manifest, si plugin.SourceInfo, k plugin.KindDef, q string, hideAdult bool, v *searchView) {
	v.Searched = true
	src := s.source(m.ID, si.ID)
	if src == nil {
		log.Printf("search %s/%s: %v", m.ID, si.ID, errNoSource)
		v.Message, v.Retry = "Search is unavailable right now, please try again", true
		return
	}
	res, err := src.Search(r.Context(), k.Key, q)
	switch {
	case err == nil, errors.Is(err, plugin.ErrNotFound):
	case errors.Is(err, plugin.ErrNotConfigured):
		// the page itself carries the status: the user must set a key
		log.Printf("search %q: %s", q, logSafe(err))
		v.Message, v.Retry, v.Status = sourceMessage(m, si.ID, err), true, http.StatusServiceUnavailable
		return
	case errors.Is(err, plugin.ErrRateLimited):
		log.Printf("search %q: %s", q, logSafe(err))
		v.Message, v.Retry = sourceMessage(m, si.ID, err), true
		return
	default:
		log.Printf("search %q: %s", q, logSafe(err))
		v.Message, v.Retry = "Search is unavailable right now, please try again", true
		return
	}
	lang := s.titleLang(r.Context(), m)
	text := textField(k)
	hidden := func(plugin.ItemSummary) bool { return false }
	if hideAdult {
		hidden = s.summaryHider(r.Context(), m, k)
	}
	listed := s.listedResults(r, m, k, si, res)
	for _, it := range res {
		if len(v.Results) == maxSearchResults {
			break
		}
		if !validPathID(it.ID) || hidden(it) {
			continue
		}
		c := searchCard{
			ID:    it.ID,
			Title: orID(library.ResolveTitle(it.Titles, lang, titleFallback(m, k, it.Kind)), it.ID),
			Cover: covers.Src(httpURL(it.CoverURL)),
			// the source that was asked (matched against the manifest), not
			// what the result claims
			Href:   v.carry.on(itemURL(m, si.ID, it.ID, k.Key)),
			DomID:  resultDomID(m.ID, si.ID, it.ID),
			InList: listed[it.ID],
		}
		if hideAdult && v.carry == (addCarry{}) {
			c.AddURL = withFromSearch(addPath(m, si.ID, it.ID, k.Key))
		}
		var meta []string
		for _, fd := range k.Fields {
			if !fd.Show || fd.Type == plugin.FieldURL || isTextSectionField(k, fd.Key) {
				continue
			}
			if t, _ := fieldText(fd, it.Fields[fd.Key]); t != "" {
				meta = append(meta, t)
			}
		}
		c.Meta = strings.Join(meta, " · ")
		if text != "" {
			c.Text = truncateRunes(strings.TrimSpace(it.Fields[text].Text), maxSynopsisRunes)
		}
		if len(sourcesForKind(m, k.Key)) > 1 {
			c.Badge = si.Name
		}
		v.Results = append(v.Results, c)
	}
}

// resultDomID is the id of a result's button: result-<plugin>-<source>-<id>
// with every character outside letters, digits, "_" and "-" replaced by "_"
// (source ids are free text), then a short hash of the raw values so two
// results whose cleaned ids are equal ("a.b", "a_b") do not share an id.
func resultDomID(pluginID, source, id string) string {
	clean := func(s string) string {
		return strings.Map(func(r rune) rune {
			if r == '-' || r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				return r
			}
			return '_'
		}, s)
	}
	sum := sha256.Sum256([]byte(pluginID + "\x00" + source + "\x00" + id))
	return "result-" + clean(pluginID) + "-" + clean(source) + "-" + clean(id) + "-" + hex.EncodeToString(sum[:4])
}

// listedResults is the set of result ids (of the first maxSearchResults
// usable results) already in the list, in one query. A failed lookup is
// logged and counts as none listed: the results are still worth showing (an
// add of a listed one answers "already in your list").
func (s *server) listedResults(r *http.Request, m plugin.Manifest, k plugin.KindDef, si plugin.SourceInfo, res []plugin.ItemSummary) map[string]bool {
	ids := make([]string, 0, len(res))
	for _, it := range res {
		if validPathID(it.ID) {
			ids = append(ids, it.ID)
		}
	}
	listed, err := s.listedLookup(r.Context(), requestUser(r.Context()), m.ID, k.Key, si.ID, ids)
	if err != nil {
		log.Printf("search %s/%s: listed results: %s", logSafe(m.ID), logSafe(si.ID), logSafe(err))
		return nil
	}
	return listed
}
