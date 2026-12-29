package web

// The generic list page GET /{plugin}?status=&page=&kind=: one kind of one
// plugin at a time (the first kind unless ?kind= names another kind of a
// plugin with several), tabs per core status class with the kind's status
// labels and counts, 100 rows per page, and the schema-generated search and
// filters of filters.go (kept by the tab, pagination and row links). Rows
// are built by rowView and rendered by the list_row template, shared with
// the +1 response.

import (
	"cmp"
	"context"
	"errors"
	"log"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/allister/allister/internal/covers"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

const listPageSize = 100

// listTabOrder is the order of the status tabs after "All".
var listTabOrder = []library.Status{library.Active, library.Completed, library.Planned, library.Paused, library.Dropped}

type tabView struct {
	Label, Href string
	Count       int
	Current     bool
	Status      string // the core status class ("" for All), the tab's colour
}

// progressCell is one active progress track of a row.
type progressCell struct {
	Label, Value string
	Short        string // the label on a card
	// Empty: nothing to tell yet, so a card leaves the track out. The +1
	// track with a known total is never empty ("0 / 12").
	Empty bool
}

// CardProgress are the tracks a card shows: those that are not empty.
func (v rowView) CardProgress() []progressCell {
	return slices.DeleteFunc(slices.Clone(v.Progress), func(c progressCell) bool { return c.Empty })
}

// rowView is one table row; Return is the list URL the row's forms send back.
type rowView struct {
	Title, Href, Cover string
	Status             string
	StatusKey          string    // the core status class, the card corner's color
	Cells              []rowCell // the visible columns, in order
	Updated            string    // the day the entry was last changed (2006-01-02)
	// Started and Finished are the entry's calendar days (2006-01-02, "" when unset)
	Started, Finished string
	Progress          []progressCell
	Achievements      string // "23 / 50", "" for an item without any
	ShowLabels        bool   // more than one track: labels are visible
	BarPct            int    // the card's progress bar (0-100; -1: no bounded total)
	CanIncrement      bool
	IncrementLabel    string
	Score, ScoreAttr  string
	Rated             bool // the entry has a rating (0 included): the card shows Score
	PartialSync       bool
	Unmatched         bool
	UnmatchedHint     string
	Return            string
	IncrementURL      string
	// NoteURL and NoteLabel: the "Note on <Label> <n>" link of a +1 answer
	// (the unit just logged); "" everywhere else.
	NoteURL, NoteLabel string
	EditURL, RemoveURL string
	RemoveConfirm      string
	// the part badge "N · <series>" on the kind tabs (Series "" for an entry in no series)
	Series, SeriesHref string
	SeriesPos          int
	SeriesSpinOff      bool
	// the plugin icon and kind label on a home page card ("" on the lists)
	BadgeIcon, BadgeLabel string
	// RepeatMarker is the kind's badge of an active repeat run (the
	// display run is active and not the first); "" otherwise.
	RepeatMarker string
	// Repeats counts the completed runs, shown as "x<n>" from 2 on, with
	// RepeatsTitle as its explanation.
	Repeats      int
	RepeatsTitle string
	// NextLabel ("<unit> <n>") and Aired (releases aired beyond the
	// progress) are set by the home page's Up next cards only.
	NextLabel string
	Aired     int
	// SelectID is the item id of the row's bulk edit checkbox on a plugin's
	// list ("" elsewhere: no checkbox).
	SelectID string
}

// headView is one cell of the table head: Href ("" when the column does
// not sort) sorts by the column, toggling the direction of the sorted
// column; Sort is the aria-sort of the sorted column ("ascending" or
// "descending", "" for the others).
type headView struct {
	Label, ID, Href, Sort string
	Hide                  string // "sm", "md" or "lg": the column shows from that screen width on
}

// listHead is the table head: the title and the visible columns, in order.
type listHead struct {
	Title   headView
	Columns []headView
}

type listView struct {
	Heading          string // the kind's plural label
	Title            string // the page title when it is not "<Heading> list"
	AddLabel         string // "Add book": the search link's text
	Kinds            []tabView
	Head             listHead
	Tabs             []tabView
	TabsOOB          bool   // the tabs ride along with a rows partial
	PushURL          string // the canonical URL of what is shown (filters applied, page clamped)
	View             string // "cards" or "table": how the rows are shown
	Filters          filterBar
	Filtered         bool     // a filter narrows the rows
	Notice           []string // rejected parameter keys (shown escaped)
	NoticeMore       int      // rejected keys beyond Notice
	Rows             []rowView
	AnyEntries       bool
	Total, From, To  int
	PrevURL, NextURL string
	// Page is the page shown (after clamping). Scroll is the scroll mode
	// (Settings > General): the rows end with a sentinel that loads NextURL's
	// rows (list_more) instead of the pager's Next link; MoreColSpan is the
	// number of table columns the sentinel row spans.
	Page                 int
	Scroll               bool
	MoreColSpan          int
	ViewCardsURL         string // the view switch: the same list in cards
	ViewTableURL         string // … and in the table
	SearchURL, ManualURL string
	EmptyNoun            string
	Dialog               *entryDialog
	// Exports links the plugin's exporters (the whole list of the plugin).
	Exports []exportLink
	// the Series tab (tab=series): one row per series instead of entries
	SeriesTab  bool
	SeriesRows []seriesRowView
	Search     seriesSearch
	// Bulk is the bulk edit bar of the rows shown (nil without rows);
	// BulkNotice reports an applied bulk change.
	Bulk       *bulkBar
	BulkNotice *bulkNotice
	// Duplicates is the number of possible duplicate pairs (full pages only;
	// the link shows when it is above 0).
	Duplicates    int
	DuplicatesURL string
	// Attention is the number of needs-attention problems (full pages only).
	Attention    int
	AttentionURL string
	// Pick is the randomiser's result panel (nil: an empty panel).
	Pick *pickView
}

// seriesRowView is one series of the Series tab.
type seriesRowView struct {
	Title, Href, Cover, PartsURL string
	ParentTitle, ParentHref      string // the series this one is a spin-off of
	Progress                     string // "3/7"
	Status, StatusKey            string // derived
	Updated                      string
	BarPct                       int
}

// seriesSearch is the Series tab's search form: the text and sort it
// shows, and the parameters it keeps.
type seriesSearch struct {
	Action, Q, Sort, Status, View string
}

// listQuery is a parsed list request: Kind is the kind key shown, Status ""
// for All, "all" for an explicit All, View "cards" or "table", Filters the
// valid search, filter and sort state and Rejected the parameter keys that
// were ignored.
type listQuery struct {
	Kind, Status, View string
	Tab                string // "series" for the Series tab, else ""
	Page               int
	// More marks the scroll sentinel's request (the next page's rows only):
	// its rows return to the list's first page, the URL the address bar keeps.
	More    bool
	Filters listFilters
	// Length is the randomiser's length filter (parsed for every list so the
	// filter bar keeps it; only the pick applies it).
	Length   lengthFilter
	Rejected []string
}

// listURL builds the list URL of a plugin for a kind (only for plugins with
// several kinds), a status filter, a view and a page (page 1 omitted).
func listURL(m plugin.Manifest, kind, status, view string, page int) string {
	return filteredListURL(m, kind, status, view, page, listFilters{})
}

// filteredListURL is listURL keeping the filters f (canonical form).
func filteredListURL(m plugin.Manifest, kind, status, view string, page int, f listFilters) string {
	return lengthListURL(m, kind, status, view, page, f, lengthFilter{})
}

// lengthListURL is filteredListURL keeping the length filter lf as well (only
// the randomiser reads it, but it survives navigation like the other filters).
func lengthListURL(m plugin.Manifest, kind, status, view string, page int, f listFilters, lf lengthFilter) string {
	q := f.values()
	for k, v := range lf.values() {
		q[k] = v
	}
	if len(m.Kinds) > 1 && kind != "" {
		q.Set("kind", kind)
	}
	if status != "" {
		q.Set("status", status)
	}
	if view != "" {
		q.Set("view", view)
	}
	if page > 1 {
		q.Set("page", strconv.Itoa(page))
	}
	base := "/" + url.PathEscape(m.ID)
	if len(q) == 0 {
		return base
	}
	return base + "?" + q.Encode()
}

// parseListQuery reads the kind (unknown values and single-kind plugins mean
// the first kind), the status filter ("all" is an explicit All, anything
// but a core status class means All), the view ("cards" or "table",
// anything else means the plugin's default), the requested page (invalid
// values mean 1, an overflowing number the last page) and the filters
// (parseFilters) from a query. An unknown kind, status or view is named in
// Rejected like any other ignored key.
func parseListQuery(m plugin.Manifest, q url.Values) listQuery {
	lq := listQuery{Kind: m.Kinds[0].Key, Status: q.Get("status")}
	k := q.Get("kind")
	switch {
	case len(m.Kinds) > 1 && hasKind(m, k):
		lq.Kind = k
	case k != "" && k != lq.Kind:
		lq.Rejected = append(lq.Rejected, "kind")
	}
	switch {
	case lq.Status == "all":
	case slices.Contains(library.Statuses(), library.Status(lq.Status)):
	default:
		if lq.Status != "" {
			lq.Rejected = append(lq.Rejected, "status")
		}
		lq.Status = ""
	}
	switch t := q.Get("tab"); t {
	case "", "series":
		lq.Tab = t
	default:
		lq.Rejected = append(lq.Rejected, "tab")
	}
	switch v := q.Get("view"); v {
	case "", "cards", "table":
		lq.View = v
	default:
		lq.Rejected = append(lq.Rejected, "view")
	}
	kd, _ := m.Kind(lq.Kind)
	var rejected []string
	lq.Filters, rejected = parseFilters(kd, withoutLengthParams(q))
	lq.Rejected = append(lq.Rejected, rejected...)
	lq.Length, rejected = parseLengthFilter(kd, q)
	lq.Rejected = append(lq.Rejected, rejected...)
	slices.Sort(lq.Rejected)
	raw := q.Get("page")
	page, err := strconv.Atoi(raw)
	switch {
	case errors.Is(err, strconv.ErrRange) && isASCIIDigits(raw, 0):
		page = math.MaxInt32 // overflow: clamped to the last page by the library
	case err != nil || page < 1:
		page = 1
	}
	lq.Page = page
	return lq
}

// typeField is the field shown as the type column: the kind's first Show
// enum field, else its first Show text field.
func typeField(k plugin.KindDef) (plugin.FieldDef, bool) {
	for _, t := range []plugin.FieldType{plugin.FieldEnum, plugin.FieldText} {
		for _, fd := range k.Fields {
			if fd.Show && fd.Type == t {
				return fd, true
			}
		}
	}
	return plugin.FieldDef{}, false
}

// sortFields are the fields shown as sortable columns: the kind's Sortable
// fields the library can sort by, except the type column's field and a key
// that a core sort name (title, rating, ...) would shadow.
func sortFields(k plugin.KindDef) []plugin.FieldDef {
	tf, hasType := typeField(k)
	var out []plugin.FieldDef
	for _, fd := range k.Fields {
		if !fd.Sortable || (hasType && fd.Key == tf.Key) || coreSort(fd.Key) ||
			library.CheckSort(k, library.Sort{Kind: library.SortField, Field: fd.Key}) != nil {
			continue
		}
		out = append(out, fd)
	}
	return out
}

// coreSort reports whether key is a core sort name.
func coreSort(key string) bool {
	switch library.SortKind(key) {
	case library.SortUpdated, library.SortTitle, library.SortRating, library.SortProgress:
		return true
	default:
		// a field sort is not a core sort
	}
	return false
}

// sortHead builds the head cell of the column sorting by key. The sorted
// column links to the other direction, every other column to its default
// direction (titles A to Z, the rest highest first); the links keep the
// filters, kind, status and view and start at page 1 (filteredListURL), in
// the canonical form parseSort reads.
func sortHead(m plugin.Manifest, kind, status, view string, f listFilters, lf lengthFilter, key, label string) headView {
	cur, dir := f.Sort, f.Dir
	if cur == "" {
		cur = string(library.SortUpdated)
	}
	if dir == "" {
		dir = defaultDir(cur)
	}
	h := headView{Label: label, ID: "sort-" + key}
	next := defaultDir(key)
	if cur == key {
		h.Sort, next = "descending", "asc"
		if dir == "asc" {
			h.Sort, next = "ascending", "desc"
		}
	}
	g := f
	g.Sort, g.Dir = key, next
	if next == defaultDir(key) {
		g.Dir = ""
	}
	if key == string(library.SortUpdated) && g.Dir == "" { // the default order
		g.Sort = ""
	}
	h.Href = lengthListURL(m, kind, status, view, 1, g, lf)
	return h
}

// primaryTrack is the kind's +1 track when it is a count or pages track
// active for the item.
func primaryTrack(k plugin.KindDef, keys []string) (plugin.ProgressDef, bool) {
	def, ok := progressDefOf(k, k.Progress.PrimaryKey)
	if !ok || !slices.Contains(keys, def.Key) || (def.Type != plugin.Count && def.Type != plugin.Pages) {
		return plugin.ProgressDef{}, false
	}
	return def, true
}

// rowView builds the row of one list entry with the columns cols. It is THE
// row builder: the list page and the +1 response both render its result
// with list_row.
func (s *server) rowView(m plugin.Manifest, row library.Row, ret string, cols []listColumn) rowView {
	k, ok := m.Kind(row.Item.Kind)
	if !ok {
		k = m.Kinds[0]
	}
	it, e := row.Item, row.Entry
	id := strconv.FormatInt(it.ID, 10)
	v := rowView{
		Title: row.Title, Href: itemURL(m, it.Source, it.SourceID, it.Kind), Cover: covers.Src(it.CoverPath),
		Status: statusLabel(k, e.Status), StatusKey: string(e.Status), Score: "–", ScoreAttr: "none",
		BarPct:      -1,
		PartialSync: row.Flags.PartialSync, Unmatched: row.Flags.Unmatched, UnmatchedHint: unmatchedRowHint(m),
		Return: ret, IncrementURL: "/list/" + id + "/increment", RemoveURL: "/list/" + id + "/remove",
		EditURL:       "/list/" + id + "/edit?" + url.Values{"return": {ret}}.Encode(),
		RemoveConfirm: removeConfirm(k),
	}
	if v.Title == "" {
		v.Title = "(untitled)"
	}
	for _, c := range cols {
		cell := rowCell{Core: c.Core, Hide: phoneHide(c)}
		switch c.Core {
		case "":
			cell.Text, _ = fieldText(c.Field, it.Fields[c.Key])
		case plugin.ColumnAchievements: // drawn as a text cell
			cell.Core, cell.Text = "", achievementsText(row.Achievements)
		case userTagsColumn: // drawn as a text cell
			cell.Core, cell.Text = "", strings.Join(row.UserTags, ", ")
		}
		v.Cells = append(v.Cells, cell)
	}
	if !e.UpdatedAt.IsZero() {
		v.Updated = e.UpdatedAt.Format("2006-01-02")
	}
	v.Progress, v.BarPct = rowProgress(k, row)
	v.ShowLabels = len(v.Progress) > 1
	v.Achievements = achievementsText(row.Achievements)
	if def, ok := primaryTrack(k, it.ProgressKeys); ok {
		total, bounded := progressTotal(def, it.Fields)
		v.CanIncrement = !bounded || e.Progress[def.Key] < total
		v.IncrementLabel = "Add one " + lowerFirst(def.Label) + " to " + v.Title
	}
	v.Score, v.ScoreAttr, v.Rated = rowScore(e)
	v.RepeatMarker, v.Repeats, v.RepeatsTitle = repeatBadges(k, e)
	return v
}

// rowProgress are the progress cells of a row (one per track the item
// uses, in the kind's order) and the card's bar (cardBar). The owner's row
// and the profile row share it.
func rowProgress(k plugin.KindDef, row library.Row) (cells []progressCell, barPct int) {
	it, e := row.Item, row.Entry
	for _, def := range k.Progress.Eligible {
		if !slices.Contains(it.ProgressKeys, def.Key) {
			continue
		}
		cell := progressCell{Label: def.Label, Short: cmp.Or(def.ShortLabel, def.Label), Value: fmtProgress(def, e.Progress[def.Key], it.Fields)}
		primary := def.Key == k.Progress.PrimaryKey
		// a secondary track never set reads "–" rather than "0 / 12";
		// the primary (+1) track keeps its 0
		if _, stored := e.Progress[def.Key]; !stored && k.Progress.PrimaryKey != "" && !primary {
			cell.Value = "–"
		}
		_, bounded := progressTotal(def, it.Fields)
		cell.Empty = !(e.Progress[def.Key] > 0) && !(primary && bounded)
		cells = append(cells, cell)
	}
	return cells, cardBar(k, row)
}

// cardBar is how far the entry is, 0-100, or -1 without a known total: of
// the +1 track when the item uses it, else of its first track with a total
// (a percentage, or a listened time of a known length).
func cardBar(k plugin.KindDef, row library.Row) int {
	it, e := row.Item, row.Entry
	totals := library.CompletedProgress(k, &it)
	pct := func(key string) int { return min(100, max(0, int(e.Progress[key]/totals[key]*100))) }
	if def, ok := primaryTrack(k, it.ProgressKeys); ok {
		if totals[def.Key] > 0 {
			return pct(def.Key)
		}
		return -1
	}
	for _, def := range k.Progress.Eligible {
		if totals[def.Key] > 0 {
			if e.Status == library.Completed && e.Progress[def.Key] == 0 {
				return 100 // finished without tracking it
			}
			return pct(def.Key)
		}
	}
	return -1
}

// rowScore is the score cell of an entry, its sort attribute and whether it
// is rated (an explicit 0 is rated, no rating reads "–").
func rowScore(e library.Entry) (score, attr string, rated bool) {
	if e.Rating == nil {
		return "–", "none", false
	}
	score = strconv.Itoa(*e.Rating)
	return score, score, true
}

// repeatBadges are the repeat marker (an active repeat run) and the repeat
// count with its title ("<Completed label> 2 times") of an entry.
func repeatBadges(k plugin.KindDef, e library.Entry) (marker string, repeats int, title string) {
	if e.Status == library.Active && e.RunNumber > 1 {
		marker = k.RepeatMarker()
	}
	if e.Repeats >= 2 {
		repeats, title = e.Repeats, statusLabel(k, library.Completed)+" "+strconv.Itoa(e.Repeats)+" times"
	}
	return marker, repeats, title
}

// unmatchedRowHint explains the "unmatched" badge.
func unmatchedRowHint(m plugin.Manifest) string {
	if len(m.Sources) > 0 && m.Sources[0].Name != "" {
		return "Added manually; no " + m.Sources[0].Name + " match yet"
	}
	return "Added manually; not matched yet"
}

// listLibraryQuery is the library query of a parsed list request: the
// plugin and kind, the status tab, the filters and sort, and the page. The
// list page and a bulk change of everything a filter matches both use it,
// so a filter selection is exactly what the list shows (the random pick too).
// Items the plugin hides (hiddenField) are left out.
func (s *server) listLibraryQuery(ctx context.Context, m plugin.Manifest, k plugin.KindDef, lq listQuery) library.Query {
	q := library.Query{PluginID: m.ID, Kind: k.Key, Page: lq.Page, PageSize: listPageSize, HideField: s.hiddenField(ctx, m, k)}
	lq.Filters.apply(k, &q)
	if lq.Status != "" && lq.Status != "all" {
		st := library.Status(lq.Status)
		q.Status = &st
	}
	return q
}

// buildList loads the list page of a plugin for a parsed query.
func (s *server) buildList(r *http.Request, m plugin.Manifest, lq listQuery) (listView, error) {
	ctx := r.Context()
	k, _ := m.Kind(lq.Kind)
	has, err := s.libFor(ctx).HasSeries(ctx, m.ID)
	if err != nil {
		return listView{}, err
	}
	if lq.Tab == "series" {
		if has {
			return s.buildSeriesTab(r, m, lq)
		}
		lq.Tab = "" // no series: the normal list
	}
	f := lq.Filters
	q := s.listLibraryQuery(ctx, m, k, lq)
	counts, err := s.libFor(ctx).Counts(ctx, q)
	if errors.Is(err, library.ErrInvalid) && f.active() {
		// parseFilters checks every part against the schema, so this is a
		// safety net: show the list without filters and say so
		log.Printf("list %s: filters refused: %s", m.ID, logSafe(err))
		lq.Filters, lq.Rejected = listFilters{}, append(lq.Rejected, "filters")
		return s.buildList(r, m, lq)
	}
	if err != nil {
		return listView{}, err
	}
	all := 0
	for _, n := range counts {
		all += n
	}
	anyEntries := all > 0
	if !anyEntries && f.narrows() {
		plain, err := s.libFor(ctx).Counts(ctx, library.Query{PluginID: m.ID, Kind: k.Key, HideField: q.HideField})
		if err != nil {
			return listView{}, err
		}
		for _, n := range plain {
			anyEntries = anyEntries || n > 0
		}
	}
	pg, err := s.libFor(ctx).List(ctx, q, s.titleLang(ctx, m))
	if err != nil {
		return listView{}, err
	}
	var genres, tags []library.TermCount
	if anyEntries && k.Genres.Enabled && k.Genres.Filterable {
		if genres, err = s.libFor(ctx).Terms(ctx, q, "genre"); err != nil {
			return listView{}, err
		}
	}
	if anyEntries && k.Tags.Enabled && k.Tags.Filterable {
		if tags, err = s.libFor(ctx).Terms(ctx, q, "tag"); err != nil {
			return listView{}, err
		}
	}
	var userTags []library.TermCount
	hasUserTags := false
	if anyEntries {
		if hasUserTags, err = s.libFor(ctx).HasUserTags(ctx); err != nil {
			return listView{}, err
		}
	}
	if hasUserTags || len(f.UserTags) > 0 {
		if userTags, err = s.libFor(ctx).UserTagTerms(ctx, q); err != nil {
			return listView{}, err
		}
	}
	ret := lengthListURL(m, k.Key, lq.Status, lq.View, pg.PageNo, f, lq.Length)
	v := listView{Heading: k.LabelPlural, AnyEntries: anyEntries, Total: pg.Total, Filtered: f.narrows(), PushURL: ret, View: lq.View,
		Filters:   buildFilterBar(m, k, lq, genres, tags, userTags, hasUserTags),
		SearchURL: "/" + url.PathEscape(m.ID) + "/search", EmptyNoun: lowerFirst(k.LabelPlural), Exports: s.exportLinks(m)}
	v.Notice, v.NoticeMore = noticeKeys(lq.Rejected)
	// the manual-add link only while the plugin has the manual route
	if manual := "/" + m.ID + "/manual/new"; slices.Contains(s.pluginRoutes[m.ID], "GET "+manual) {
		v.ManualURL = manual
	}
	v.AddLabel = "Add " + lowerFirst(k.Label)
	// the head sorts only by visible columns; the compact sort control
	// (sortOptions) keeps every sort key
	cols := s.visibleColumns(ctx, m, k)
	v.Head.Title = sortHead(m, k.Key, lq.Status, lq.View, f, lq.Length, string(library.SortTitle), "Title")
	for _, c := range cols {
		h := headView{Label: c.Label}
		if key := columnSort(k, c); key != "" {
			h = sortHead(m, k.Key, lq.Status, lq.View, f, lq.Length, key, c.Label)
		}
		h.Hide = phoneHide(c)
		v.Head.Columns = append(v.Head.Columns, h)
	}
	rowRet := ret
	if lq.More {
		rowRet = lengthListURL(m, k.Key, lq.Status, lq.View, 1, f, lq.Length)
	}
	for _, row := range pg.Rows {
		rv := s.rowView(m, row, rowRet, cols)
		rv.SelectID = strconv.FormatInt(row.Item.ID, 10)
		v.Rows = append(v.Rows, rv)
	}
	if anyEntries {
		if v.Bulk, err = s.bulkBar(ctx, m, k, lq, pg.PageNo, pg.Total); err != nil {
			return listView{}, err
		}
	}
	if err := s.markSeries(ctx, m, v.Rows, pg.Rows); err != nil {
		return listView{}, err
	}
	if pg.Total > 0 {
		v.From, v.To = (pg.PageNo-1)*listPageSize+1, (pg.PageNo-1)*listPageSize+len(pg.Rows)
	}
	v.Page, v.Scroll = pg.PageNo, s.scrollLists(ctx)
	// select (with the bulk bar), cover, title, the columns, actions
	v.MoreColSpan = 3 + len(cols)
	if v.Bulk != nil {
		v.MoreColSpan++
	}
	if pg.PageNo > 1 {
		v.PrevURL = lengthListURL(m, k.Key, lq.Status, lq.View, pg.PageNo-1, f, lq.Length)
	}
	if pg.PageNo < pg.Pages {
		v.NextURL = lengthListURL(m, k.Key, lq.Status, lq.View, pg.PageNo+1, f, lq.Length)
	}
	// the view switch keeps the filters, the status and the page
	v.ViewCardsURL = lengthListURL(m, k.Key, lq.Status, "cards", pg.PageNo, f, lq.Length)
	v.ViewTableURL = lengthListURL(m, k.Key, lq.Status, "table", pg.PageNo, f, lq.Length)
	v.Tabs = append(v.Tabs, tabView{Label: "All", Count: all,
		Href: lengthListURL(m, k.Key, "all", lq.View, 1, f, lq.Length), Current: lq.Status == "" || lq.Status == "all"})
	for _, st := range listTabOrder {
		v.Tabs = append(v.Tabs, tabView{Label: statusLabel(k, st), Count: counts[st],
			Href:    lengthListURL(m, k.Key, string(st), lq.View, 1, f, lq.Length),
			Current: string(st) == lq.Status, Status: string(st)})
	}
	v.Kinds = kindTabs(m, k, has, lq.View, false)
	return v, nil
}

// resolveView returns the view the list opens in: the URL's view, else the
// plugin's home setting, else cards.
func (s *server) resolveView(ctx context.Context, m plugin.Manifest, view string) string {
	if view == "table" {
		return "table"
	}
	if view == "cards" {
		return "cards"
	}
	return s.setFor(ctx).HomeView(ctx, m.ID)
}

// homeStatus returns the status class the plugin's list opens with when the
// URL names none ("" for every status); a stored value that is not a core
// status counts as none.
func (s *server) homeStatus(ctx context.Context, m plugin.Manifest) string {
	st := s.setFor(ctx).HomeStatuses(ctx, m.ID)
	if st == "" || !slices.Contains(library.Statuses(), library.Status(st)) {
		return ""
	}
	return st
}

// getList renders the list page. The filter bar's htmx requests (HX-Target
// list-rows) get only the rows region, with the tabs, the Clear link and the
// genre/tag option lists as out-of-band swaps and the canonical URL for the
// address bar; every other request, a history restore included, gets the
// full page. Both carry Vary: HX-Request, HX-Target, HX-History-Restore-Request.
func (s *server) getList(w http.ResponseWriter, r *http.Request, pluginID string) {
	m, ok := s.deps.Registry.Manifest(pluginID)
	if !ok || len(m.Kinds) == 0 {
		s.errorPage(w, r, http.StatusNotFound, "Not found", "There is no such list.", "")
		return
	}
	vals, err := url.ParseQuery(r.URL.RawQuery) // keeps the readable pairs
	lq := parseListQuery(m, vals)
	// the plugin's home settings fill what the URL does not name: the view
	// (cards by default) and, when no status is given at all, the status
	lq.View = s.resolveView(r.Context(), m, lq.View)
	if !vals.Has("status") && lq.Tab != "series" {
		if st := s.homeStatus(r.Context(), m); st != "" {
			lq.Status = st
		}
	}
	// the answer depends on all three (rows partial, full page, restore)
	w.Header().Set("Vary", "HX-Request, HX-Target, HX-History-Restore-Request")
	if err != nil {
		lq.Rejected = append(lq.Rejected, "(unreadable parameter)")
	}
	if isPartialRequest(r) && r.Header.Get("HX-Target") == listMoreID {
		s.listMore(w, r, m, lq)
		return
	}
	if isPartialRequest(r) && r.Header.Get("HX-Target") == listRowsID {
		v, err := s.buildList(r, m, lq)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		v.TabsOOB = true
		v.Filters.outOfBand()
		w.Header().Set("HX-Push-Url", v.PushURL)
		s.renderPartial(w, "list", "list_partial", v)
		return
	}
	s.showList(w, r, m, lq, nil, http.StatusOK)
}

// listRowsID is the id of the rows region the filter bar targets.
const listRowsID = "list-rows"

// listMoreID is the id of the scroll sentinel at the end of the rows.
const listMoreID = "list-more"

// listMore answers the scroll sentinel: the rows (or cards, or series) of the
// requested page and the next sentinel, without pushing a URL (the address
// bar keeps the list's filters). A page past the end (the list shrank since
// the sentinel was rendered) answers nothing rather than the last page
// again.
func (s *server) listMore(w http.ResponseWriter, r *http.Request, m plugin.Manifest, lq listQuery) {
	lq.More = true
	v, err := s.buildList(r, m, lq)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if v.Page < lq.Page {
		w.WriteHeader(http.StatusOK)
		return
	}
	s.renderPartial(w, "list", "list_more_partial", v)
}

// showList renders the full list page, with the edit dialog open when dialog is set.
func (s *server) showList(w http.ResponseWriter, r *http.Request, m plugin.Manifest, lq listQuery, dialog *entryDialog, code int) {
	s.showListWith(w, r, m, lq, dialog, code, nil)
}

// showListPick renders the full list page with the pick panel filled.
func (s *server) showListPick(w http.ResponseWriter, r *http.Request, m plugin.Manifest, lq listQuery, pick *pickView) {
	s.showListWith(w, r, m, lq, nil, http.StatusOK, pick)
}

func (s *server) showListWith(w http.ResponseWriter, r *http.Request, m plugin.Manifest, lq listQuery, dialog *entryDialog, code int, pick *pickView) {
	v, err := s.buildList(r, m, lq)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	v.Dialog, v.Pick = dialog, pick
	v.BulkNotice = bulkNoticeOf(r, v.PushURL)
	// the duplicate check is an extra: a failure is logged and hides the link
	if n, err := s.duplicateCount(r, m.ID); err != nil {
		log.Printf("duplicates of %s: %v", logSafe(m.ID), logSafe(err))
	} else if n > 0 {
		v.Duplicates, v.DuplicatesURL = n, duplicatesURL(m.ID)
	}
	// likewise the needs-attention count: one pass over the plugin's rows
	if n, err := s.attentionCount(r, m.ID); err != nil {
		log.Printf("attention of %s: %v", logSafe(m.ID), logSafe(err))
	} else if n > 0 {
		v.Attention, v.AttentionURL = n, attentionURL(m.ID)
	}
	s.renderStatus(w, r, code, "list", v)
}

// kindTabs is the tab bar above the status tabs: the kinds of a plugin with
// several, plus the Series tab once the plugin has a series (has; a one-kind
// plugin then shows "All | Series").
func kindTabs(m plugin.Manifest, cur plugin.KindDef, has bool, view string, onSeries bool) []tabView {
	var tabs []tabView
	// another kind has another schema: its link starts without filters
	switch {
	case len(m.Kinds) > 1:
		for _, mk := range m.Kinds {
			tabs = append(tabs, tabView{Label: mk.LabelPlural, Href: listURL(m, mk.Key, "", view, 1), Current: !onSeries && mk.Key == cur.Key})
		}
	case has:
		tabs = append(tabs, tabView{Label: "All", Href: listURL(m, "", "", view, 1), Current: !onSeries})
	}
	if has {
		tabs = append(tabs, tabView{Label: "Series", Href: seriesTabURL(m.ID, "", view, "", "", 1), Current: onSeries})
	}
	return tabs
}

// seriesTabURL is the Series tab of a plugin (defaults omitted).
func seriesTabURL(pluginID, status, view, q, sort string, page int) string {
	v := url.Values{"tab": {"series"}}
	for k, val := range map[string]string{"status": status, "view": view, "q": q, "sort": sort} {
		if val != "" {
			v.Set(k, val)
		}
	}
	if page > 1 {
		v.Set("page", strconv.Itoa(page))
	}
	return "/" + url.PathEscape(pluginID) + "?" + v.Encode()
}

// buildSeriesTab loads the Series tab: the plugin's series with derived
// progress and status, status tabs by the derived status, text search and
// sort by title or last update. Entry filters do not apply to series.
func (s *server) buildSeriesTab(r *http.Request, m plugin.Manifest, lq listQuery) (listView, error) {
	ctx := r.Context()
	k, _ := m.Kind(lq.Kind)
	sort := ""
	if lq.Filters.Sort == string(library.SortTitle) {
		sort = "title"
	}
	sq := library.SeriesQuery{PluginID: m.ID, Text: lq.Filters.Q, Sort: sort, Page: lq.Page, PageSize: listPageSize}
	counts, err := s.libFor(ctx).SeriesCounts(ctx, sq)
	if err != nil {
		return listView{}, err
	}
	all := 0
	for _, n := range counts {
		all += n
	}
	if lq.Status != "" && lq.Status != "all" {
		sq.Status = library.Status(lq.Status)
	}
	pg, err := s.libFor(ctx).ListSeries(ctx, sq)
	if err != nil {
		return listView{}, err
	}
	at := func(status string, page int) string {
		return seriesTabURL(m.ID, status, lq.View, sq.Text, sort, page)
	}
	v := listView{Heading: "Series", Title: m.Name + " series", SeriesTab: true, AnyEntries: all > 0, Total: pg.Total, View: lq.View,
		Filtered: sq.Text != "", PushURL: at(lq.Status, pg.Page),
		SearchURL: "/" + url.PathEscape(m.ID) + "/search", EmptyNoun: "series", Exports: s.exportLinks(m),
		ViewCardsURL: seriesTabURL(m.ID, lq.Status, "cards", sq.Text, sort, pg.Page),
		ViewTableURL: seriesTabURL(m.ID, lq.Status, "table", sq.Text, sort, pg.Page),
		Search:       seriesSearch{Action: "/" + url.PathEscape(m.ID), Q: sq.Text, Sort: sort, Status: lq.Status, View: lq.View}}
	v.Notice, v.NoticeMore = noticeKeys(append(lq.Rejected, ignoredByTab(r.URL.Query(), lq)...))
	if manual := "/" + m.ID + "/manual/new"; slices.Contains(s.pluginRoutes[m.ID], "GET "+manual) {
		v.ManualURL = manual
	}
	parents, err := s.seriesParents(ctx, pg.Rows)
	if err != nil {
		return listView{}, err
	}
	for _, row := range pg.Rows {
		sk, ok := m.Kind(row.Series.Kind)
		if !ok {
			sk = k
		}
		rv := seriesRowView{Title: row.Series.Title, Href: seriesURL(m.ID, row.Series.UID), Cover: covers.Src(row.Cover),
			PartsURL: seriesURL(m.ID, row.Series.UID) + "/parts", Progress: seriesProgress(row.Completed, row.PartsTotal),
			Status: statusLabel(sk, row.Status), StatusKey: string(row.Status), BarPct: -1}
		if row.PartsTotal > 0 {
			rv.BarPct = min(row.Completed*100/row.PartsTotal, 100)
		}
		if p, ok := parents[row.ParentID]; ok {
			rv.ParentTitle, rv.ParentHref = p.Title, seriesURL(p.PluginID, p.UID)
		}
		if !row.Updated.IsZero() {
			rv.Updated = row.Updated.Format("2006-01-02")
		}
		v.SeriesRows = append(v.SeriesRows, rv)
	}
	if pg.Total > 0 {
		v.From, v.To = (pg.Page-1)*listPageSize+1, (pg.Page-1)*listPageSize+len(pg.Rows)
	}
	v.Page, v.Scroll = pg.Page, s.scrollLists(ctx)
	if pg.Page > 1 {
		v.PrevURL = at(lq.Status, pg.Page-1)
	}
	if pg.Page < pg.Pages {
		v.NextURL = at(lq.Status, pg.Page+1)
	}
	v.Tabs = append(v.Tabs, tabView{Label: "All", Count: all, Href: at("all", 1), Current: lq.Status == "" || lq.Status == "all"})
	for _, st := range listTabOrder {
		v.Tabs = append(v.Tabs, tabView{Label: statusLabel(k, st), Count: counts[st], Href: at(string(st), 1),
			Current: string(st) == lq.Status, Status: string(st)})
	}
	v.Kinds = kindTabs(m, k, true, lq.View, true)
	return v, nil
}

// seriesParents loads the parent series of the rows in one query.
func (s *server) seriesParents(ctx context.Context, rows []library.SeriesRow) (map[int64]library.Series, error) {
	var ids []int64
	for _, row := range rows {
		if row.ParentID != 0 {
			ids = append(ids, row.ParentID)
		}
	}
	return s.libFor(ctx).SeriesTitles(ctx, ids)
}

// ignoredByTab names the entry parameters q carries that the Series tab does
// not use (entry filters, terms, rating and progress bounds, a sort other than
// by title, the kind), without those parseListQuery already rejected.
func ignoredByTab(q url.Values, lq listQuery) []string {
	var out []string
	for key, vals := range q {
		if strings.TrimSpace(strings.Join(vals, "")) == "" || slices.Contains(lq.Rejected, key) {
			continue
		}
		switch {
		case strings.HasPrefix(key, "f."), key == "kind", key == "genre", key == "genre_mode", key == "tag", key == "tag_mode",
			key == "progress", key == "rmin", key == "rmax", key == "dir":
			out = append(out, key)
		case key == "sort" && lq.Filters.Sort != string(library.SortTitle):
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return out
}

// markSeries sets the part badge (series title, position, link) on the row
// views built from rows, with one membership query. The list page and the
// +1 answer both use it.
func (s *server) markSeries(ctx context.Context, m plugin.Manifest, views []rowView, rows []library.Row) error {
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.Item.ID)
	}
	member, err := s.libFor(ctx).SeriesOfItems(ctx, ids)
	if err != nil {
		return err
	}
	for i, row := range rows {
		if ms, ok := member[row.Item.ID]; ok {
			views[i].Series, views[i].SeriesPos, views[i].SeriesHref, views[i].SeriesSpinOff = ms.Title, ms.Position, seriesURL(m.ID, ms.UID), ms.SpinOff
		}
	}
	return nil
}
