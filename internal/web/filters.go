package web

// Search and filters of the list page, generated from the kind's schema.
//
// URL parameters: q (title text in any language), f.<field> for every
// Filterable field (enum: one or more values; number or date: "a..b", "a..",
// "..b" or one value, with f.<field>.from / f.<field>.to as the form's
// aliases; text or url: a substring), genre and tag (repeatable, with
// genre_mode / tag_mode any|all, only when the kind enables them as
// filterable), ut (the owner's own tags, every kind; repeatable, with ut_all=1
// for all of them instead of any), progress (not_started, in_progress or finished: the state of
// the item's active progress tracks), rmin / rmax (scores 0..10), unrated=1,
// zero=1, unmatched=1, partial=1, sort (updated, title, rating, progress or a
// Sortable field key) with dir asc|desc. kind, status and page belong to parseListQuery.
//
// Every parameter is checked against the schema here and the valid ones are
// handed to the library as typed values (bound there as SQL parameters).
// Unknown keys and malformed values are dropped and named in a notice. Empty
// values are absent (a plain GET form sends every input).

import (
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

const (
	maxFilterRunes   = 200 // q and every other value are cut to this many runes
	maxTermValues    = 50  // genre or tag values per request
	maxNoticeKeys    = 5   // rejected keys named in the notice
	maxNoticeKeyRune = 40  // a rejected key is shown cut to this length
)

// listParamKeys are the keys parseListQuery reads itself.
var listParamKeys = []string{"kind", "status", "view", "page", "tab"}

// fieldFilter is one valid field filter in canonical form: Values for an
// enum (one or more), else one value ("a..b" for a range).
type fieldFilter struct {
	Key    string
	Values []string
}

// listFilters is the valid filter and sort state of a list request.
type listFilters struct {
	Q                  string
	Fields             []fieldFilter // in schema order
	Genres, Tags       []string
	GenresAll, TagsAll bool
	UserTags           []string              // own tags (ut)
	UserTagsAll        bool                  // ut_all=1
	Progress           library.ProgressState // "" = any
	RatingMin          *int
	RatingMax          *int
	Unrated, Zero      bool
	Unmatched, Partial bool
	Sort, Dir          string // "" = the default (recently updated, newest first)
}

// values encodes the state canonically (defaults omitted).
func (f listFilters) values() url.Values {
	v := url.Values{}
	if f.Q != "" {
		v.Set("q", f.Q)
	}
	for _, ff := range f.Fields {
		v["f."+ff.Key] = slices.Clone(ff.Values)
	}
	for _, t := range []struct {
		key  string
		vals []string
		all  bool
	}{{"genre", f.Genres, f.GenresAll}, {"tag", f.Tags, f.TagsAll}} {
		if len(t.vals) > 0 {
			v[t.key] = slices.Clone(t.vals)
			if t.all {
				v.Set(t.key+"_mode", "all")
			}
		}
	}
	if len(f.UserTags) > 0 {
		v[userTagParam] = slices.Clone(f.UserTags)
		if f.UserTagsAll {
			v.Set(userTagAllParam, "1")
		}
	}
	if f.Progress != "" {
		v.Set("progress", string(f.Progress))
	}
	if f.RatingMin != nil {
		v.Set("rmin", strconv.Itoa(*f.RatingMin))
	}
	if f.RatingMax != nil {
		v.Set("rmax", strconv.Itoa(*f.RatingMax))
	}
	for _, b := range []struct {
		key string
		on  bool
	}{{"unrated", f.Unrated}, {"zero", f.Zero}, {"unmatched", f.Unmatched}, {"partial", f.Partial}} {
		if b.on {
			v.Set(b.key, "1")
		}
	}
	if f.Sort != "" {
		v.Set("sort", f.Sort)
	}
	if f.Dir != "" {
		v.Set("dir", f.Dir)
	}
	return v
}

// panelCount counts the filters of the panel that are set (the badge of
// the Filters toggle): each field filter, genres, tags, own tags, progress, the score
// range (rmin and rmax together), unrated, zero, unmatched and partial count
// one each; q and the sort are not in the panel and do not count.
func (f listFilters) panelCount() int {
	n := len(f.Fields)
	for _, on := range []bool{len(f.Genres) > 0, len(f.Tags) > 0, len(f.UserTags) > 0, f.Progress != "", f.RatingMin != nil || f.RatingMax != nil,
		f.Unrated, f.Zero, f.Unmatched, f.Partial} {
		if on {
			n++
		}
	}
	return n
}

// active reports whether anything is set (Clear filters is offered).
func (f listFilters) active() bool { return len(f.values()) > 0 }

// narrows reports whether a filter (not just the sort) restricts the rows.
func (f listFilters) narrows() bool {
	g := f
	g.Sort, g.Dir = "", ""
	return g.active()
}

// apply copies the state into a library query.
func (f listFilters) apply(k plugin.KindDef, q *library.Query) {
	q.Text = f.Q
	q.Filters = nil
	for _, ff := range f.Fields {
		fd, _ := k.Field(ff.Key)
		q.Filters = append(q.Filters, library.Filter{Key: ff.Key, Op: filterOp(fd, ff.Values), Values: ff.Values})
	}
	q.Genres, q.Tags, q.GenresAll, q.TagsAll = f.Genres, f.Tags, f.GenresAll, f.TagsAll
	q.UserTags, q.UserTagsAll = f.UserTags, f.UserTagsAll
	q.Progress = f.Progress
	q.RatingMin, q.RatingMax, q.Unrated, q.RatingZero = f.RatingMin, f.RatingMax, f.Unrated, f.Zero
	q.Unmatched, q.PartialSync = f.Unmatched, f.Partial
	q.Sort = f.sort()
}

// sort is the library sort of the state.
func (f listFilters) sort() library.Sort {
	if f.Sort == "" {
		return library.Sort{}
	}
	s := library.Sort{Desc: f.Dir != "asc" && (f.Dir == "desc" || f.Sort != string(library.SortTitle))}
	switch f.Sort {
	case string(library.SortUpdated), string(library.SortTitle), string(library.SortRating), string(library.SortProgress):
		s.Kind = library.SortKind(f.Sort)
	default:
		s.Kind, s.Field = library.SortField, f.Sort
	}
	return s
}

// filterOp is the operator a field filter uses: enum and list fields match
// one of the values, number and date fields a value or a range, text and url
// fields a substring.
func filterOp(fd plugin.FieldDef, vals []string) library.FilterOp {
	switch fd.Type {
	case plugin.FieldEnum:
		if len(vals) == 1 {
			return library.OpEq
		}
		return library.OpIn
	case plugin.FieldList:
		return library.OpIn
	case plugin.FieldNumber, plugin.FieldDate:
		if strings.Contains(vals[0], "..") {
			return library.OpRange
		}
		return library.OpEq
	default:
		// text and URL fields match a substring, below
	}
	return library.OpContains
}

// filterParams collects the non-empty values of a request, trimmed and cut
// to maxFilterRunes runes.
func filterParams(q url.Values) map[string][]string {
	out := map[string][]string{}
	for key, vals := range q {
		for _, v := range vals {
			if v = strings.TrimSpace(plugin.TruncateRunes(v, maxFilterRunes)); v != "" {
				out[key] = append(out[key], v)
			}
		}
	}
	return out
}

// parseFilters reads the filter and sort parameters of a request for the
// kind k. It returns the valid state and the sorted list of
// rejected keys (unknown keys, or keys with malformed values).
func parseFilters(k plugin.KindDef, q url.Values) (listFilters, []string) {
	r := newParamReader(q)
	for _, key := range listParamKeys {
		r.known[key] = true
	}
	var f listFilters
	if qs := r.all("q"); len(qs) > 0 {
		f.Q = qs[0]
	}
	f.Fields = r.fields(k)
	f.Genres, f.GenresAll = r.terms("genre", k.Genres.Enabled && k.Genres.Filterable)
	f.Tags, f.TagsAll = r.terms("tag", k.Tags.Enabled && k.Tags.Filterable)
	// own tags: every kind offers them
	allUserTags := r.flag(userTagAllParam)
	if vals := r.all(userTagParam); len(vals) > 0 {
		f.UserTags, f.UserTagsAll = r.distinct(userTagParam, vals), allUserTags
	}
	switch vals := r.all("progress"); {
	case len(vals) == 0:
	case len(vals) == 1 && slices.Contains(progressStates, library.ProgressState(vals[0])):
		f.Progress = library.ProgressState(vals[0])
	default:
		r.reject("progress")
	}
	f.RatingMin = parseScore(r.all("rmin"), "rmin", r.reject)
	f.RatingMax = parseScore(r.all("rmax"), "rmax", r.reject)
	if f.RatingMin != nil && f.RatingMax != nil && *f.RatingMin > *f.RatingMax {
		f.RatingMin, f.RatingMax = nil, nil
		r.reject("rmin")
		r.reject("rmax")
	}
	f.Unrated, f.Zero = r.flag("unrated"), r.flag("zero")
	f.Unmatched, f.Partial = r.flag("unmatched"), r.flag("partial")
	f.Sort, f.Dir = parseSort(k, r.all("sort"), r.all("dir"), r.reject)
	r.rejectUnknown(maps.Keys(q))
	return f, r.rejectedKeys()
}

// The own-tag filter's URL parameters.
const (
	userTagParam    = "ut"
	userTagAllParam = "ut_all"
)

// progressStates are the values of the progress filter, in the bar's order.
var progressStates = []library.ProgressState{library.ProgressNotStarted, library.ProgressInProgress, library.ProgressFinished}

// progressStateLabels name the progress filter's choices.
var progressStateLabels = map[library.ProgressState]string{
	library.ProgressNotStarted: "Not started", library.ProgressInProgress: "In progress", library.ProgressFinished: "Finished",
}

// parseScore reads one 0..10 score parameter.
func parseScore(vals []string, key string, reject func(string)) *int {
	if len(vals) == 0 {
		return nil
	}
	n, err := strconv.Atoi(vals[0])
	if len(vals) > 1 || err != nil || n < 0 || n > 10 {
		reject(key)
		return nil
	}
	return &n
}

// parseSort reads sort and dir. The default (recently updated, newest first)
// is "", "": so are sort=updated with dir desc or none.
func parseSort(k plugin.KindDef, sorts, dirs []string, reject func(string)) (string, string) {
	dir := ""
	switch {
	case len(dirs) == 0:
	case len(dirs) == 1 && (dirs[0] == "asc" || dirs[0] == "desc"):
		dir = dirs[0]
	default:
		reject("dir")
	}
	if len(sorts) == 0 {
		if dir == "asc" {
			return string(library.SortUpdated), dir
		}
		return "", ""
	}
	s := listFilters{Sort: sorts[0], Dir: dir}
	if len(sorts) > 1 || library.CheckSort(k, s.sort()) != nil {
		reject("sort")
		return "", ""
	}
	if s.Sort == string(library.SortUpdated) && dir != "asc" {
		return "", ""
	}
	if dir == defaultDir(s.Sort) {
		dir = ""
	}
	return s.Sort, dir
}

// defaultDir is the direction a sort uses without dir: titles A to Z,
// everything else highest (newest) first.
func defaultDir(sort string) string {
	if sort == string(library.SortTitle) {
		return "asc"
	}
	return "desc"
}

// noticeKeys returns the rejected keys shown in the notice (cut to a readable
// length) and how many more there are.
func noticeKeys(rejected []string) ([]string, int) {
	var out []string
	for _, key := range rejected {
		if len(out) == maxNoticeKeys {
			break
		}
		out = append(out, truncateRunes(key, maxNoticeKeyRune))
	}
	return out, len(rejected) - len(out)
}

// --- the filter bar ---

type option struct {
	Value, Label string
	Selected     bool
}

// filterField is the input of one Filterable field: Type "enum" (a select),
// "number" or "date" (from/to inputs) or "text".
type filterField struct {
	Label, Type      string
	Name             string // enum and text
	FromName, ToName string // number and date
	Value, From, To  string
	Options          []option
}

// termInput is the multi-select of genres or tags with the any/all switch
// (ModeName any|all), or of own tags with the all checkbox (AllName=1).
type termInput struct {
	Label, Name, ModeName string
	AllName               string
	All                   bool
	Options               []option
}

type filterBar struct {
	Action        string
	Kind, Status  string // hidden inputs (Kind only for plugins with several kinds)
	View          string // hidden input: cards or table
	Q             string
	Fields        []filterField
	Genres, Tags  *termInput
	UserTags      *termInput // own tags: shown once the library has any (or one is selected)
	Length        *lengthBar // the randomiser's length controls (nil: the kind declares none)
	PickAction    string     // the pick button's target
	Progress      []option   // the progress state select ("" = any)
	RatingMin     string
	RatingMax     string
	Unrated, Zero bool
	Unmatched     bool
	Partial       bool
	ShowUnmatched bool
	// Sorts and Dirs are the compact sort control (the form's only sort and
	// dir fields): every key the table head sorts by, the current one selected.
	Sorts, Dirs []option
	// SwapDir, DirIcon and DirLabel drive the card view's direction toggle:
	// it submits the other direction and shows the current one as an icon.
	SwapDir, DirIcon, DirLabel string
	Active                     int    // the filters set besides q and the sort (the toggle's badge)
	Open                       bool   // the panel starts open (a full page with Active filters)
	ClearURL                   string // "" when nothing is set
	OOB                        bool   // the Clear slot, the badge and the sort options are rendered as out-of-band swaps
}

// outOfBand marks the Clear slot, the badge and the sort control's option
// lists for an out-of-band swap.
// (The genre/tag option lists always go out of band in a rows partial:
// list_partial. The panel itself is never swapped, so it stays open or
// closed as the user left it.)
func (b *filterBar) outOfBand() { b.OOB = true }

// findFilter returns the filter of a field key.
func findFilter(fields []fieldFilter, key string) (fieldFilter, bool) {
	for _, ff := range fields {
		if ff.Key == key {
			return ff, true
		}
	}
	return fieldFilter{}, false
}

// fieldInputs builds the filter inputs of the kind's filterable fields, filled
// with the filters that are set.
func fieldInputs(k plugin.KindDef, fields []fieldFilter) []filterField {
	var out []filterField
	for _, fd := range k.Fields {
		if !fd.Filterable {
			continue
		}
		cur, _ := findFilter(fields, fd.Key)
		in := filterField{Label: fd.Label, Name: "f." + fd.Key}
		switch fd.Type {
		case plugin.FieldEnum:
			in.Type = "enum"
			for _, value := range fd.EnumValues {
				in.Options = append(in.Options, option{Value: value, Label: value, Selected: slices.Contains(cur.Values, value)})
			}
		case plugin.FieldNumber, plugin.FieldDate:
			in.Type = string(fd.Type)
			in.FromName, in.ToName = in.Name+".from", in.Name+".to"
			if len(cur.Values) == 1 {
				lo, hi, ok := strings.Cut(cur.Values[0], "..")
				if !ok {
					hi = lo
				}
				in.From, in.To = lo, hi
			}
		default:
			in.Type = "text"
			in.Value = strings.Join(cur.Values, " ")
		}
		out = append(out, in)
	}
	return out
}

// buildFilterBar draws the bar of kind k from the schema: only Filterable
// fields, genres and tags only when enabled and filterable (with the counts
// in genres/tags; a selected term without a count shows 0).
// The own tags (userTags, with the counts of the matching entries) are
// offered when showUserTags (the library has own tags) or one is selected.
func buildFilterBar(m plugin.Manifest, k plugin.KindDef, lq listQuery, genres, tags, userTags []library.TermCount, showUserTags bool) filterBar {
	f := lq.Filters
	b := filterBar{Action: "/" + url.PathEscape(m.ID), Status: lq.Status, View: lq.View, Q: f.Q,
		Unrated: f.Unrated, Zero: f.Zero, Unmatched: f.Unmatched, Partial: f.Partial}
	if len(m.Kinds) > 1 {
		b.Kind = k.Key
	}
	if f.active() || lq.Length.active() {
		b.ClearURL = listURL(m, k.Key, lq.Status, lq.View, 1)
	}
	for _, im := range m.Importers {
		b.ShowUnmatched = b.ShowUnmatched || im.ExternalIDType != ""
	}
	if f.RatingMin != nil {
		b.RatingMin = strconv.Itoa(*f.RatingMin)
	}
	if f.RatingMax != nil {
		b.RatingMax = strconv.Itoa(*f.RatingMax)
	}
	b.Fields = fieldInputs(k, f.Fields)
	if k.Genres.Enabled && k.Genres.Filterable {
		b.Genres = termBar(k.Genres, "genre", f.Genres, f.GenresAll, genres)
	}
	if k.Tags.Enabled && k.Tags.Filterable {
		b.Tags = termBar(k.Tags, "tag", f.Tags, f.TagsAll, tags)
	}
	if showUserTags || len(f.UserTags) > 0 {
		b.UserTags = termBar(plugin.TermDef{Label: "Own tags"}, userTagParam, f.UserTags, f.UserTagsAll, userTags)
		b.UserTags.ModeName, b.UserTags.AllName = "", userTagAllParam
	}
	if len(k.Progress.Eligible) > 0 {
		b.Progress = []option{{Value: "", Label: "Any", Selected: f.Progress == ""}}
		for _, st := range progressStates {
			b.Progress = append(b.Progress, option{Value: string(st), Label: progressStateLabels[st], Selected: f.Progress == st})
		}
	}
	b.Length, b.PickAction = buildLengthBar(k, lq.Length), b.Action+"/pick"
	b.Sorts, b.Dirs = sortOptions(k, f)
	// the card view's direction toggle submits the other direction and shows
	// the current one as an icon
	cur, dir := f.Sort, f.Dir
	if cur == "" {
		cur = string(library.SortUpdated)
	}
	if dir == "" {
		dir = defaultDir(cur)
	}
	if dir == "asc" {
		b.SwapDir, b.DirIcon, b.DirLabel = "desc", "arrow_upward", "Sort descending"
	} else {
		b.SwapDir, b.DirIcon, b.DirLabel = "asc", "arrow_downward", "Sort ascending"
	}
	b.Active = f.panelCount()
	b.Open = b.Active > 0
	return b
}

// sortOptions are the choices of the compact sort control: the keys the
// table head sorts by (the columns hidden on small screens
// included) and the three directions, the request's state selected.
func sortOptions(k plugin.KindDef, f listFilters) (sorts, dirs []option) {
	sorts = []option{{Value: "updated", Label: "Recently updated"}, {Value: "title", Label: "Title"}, {Value: "rating", Label: "Score"}}
	if k.Progress.PrimaryKey != "" {
		sorts = append(sorts, option{Value: "progress", Label: "Progress"})
	}
	for _, fd := range sortFields(k) {
		sorts = append(sorts, option{Value: fd.Key, Label: fd.Label})
	}
	cur := f.Sort
	if cur == "" {
		cur = "updated"
	}
	for i := range sorts {
		sorts[i].Selected = sorts[i].Value == cur
	}
	dirs = []option{{Value: "", Label: "Default order", Selected: f.Dir == ""},
		{Value: "asc", Label: "Ascending", Selected: f.Dir == "asc"}, {Value: "desc", Label: "Descending", Selected: f.Dir == "desc"}}
	return sorts, dirs
}

func termBar(def plugin.TermDef, name string, selected []string, all bool, counts []library.TermCount) *termInput {
	t := &termInput{Label: def.Label, Name: name, ModeName: name + "_mode", All: all}
	isSel := func(term string) bool {
		return slices.ContainsFunc(selected, func(s string) bool { return strings.EqualFold(s, term) })
	}
	for _, c := range counts {
		t.Options = append(t.Options, option{Value: c.Term, Label: c.Term + " (" + strconv.Itoa(c.Count) + ")", Selected: isSel(c.Term)})
	}
	for _, s := range selected {
		if !slices.ContainsFunc(counts, func(c library.TermCount) bool { return strings.EqualFold(c.Term, s) }) {
			t.Options = append(t.Options, option{Value: s, Label: s + " (0)", Selected: true})
		}
	}
	return t
}
