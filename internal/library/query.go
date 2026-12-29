package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/allister/allister/internal/plugin"
)

// FilterOp is the operator of a field Filter.
type FilterOp string

const (
	// OpEq: the single value equals the field value (enum, number, date).
	OpEq FilterOp = "eq"
	// OpIn: the field value is one of the values (enum); for a list field any
	// listed value matches.
	OpIn FilterOp = "in"
	// OpRange: one value "a..b", "a.." or "..b" (number, date).
	OpRange FilterOp = "range"
	// OpContains: case-insensitive substring (text, url).
	OpContains FilterOp = "contains"
)

// Filter restricts a Filterable field of the kind. Values are strings; their
// meaning depends on the op and the field type (see FilterOp). All filters of a
// query must match (AND).
type Filter struct {
	Key    string
	Op     FilterOp
	Values []string
}

// SortKind selects the sort key of a Query.
type SortKind string

const (
	// SortUpdated sorts by the entry's last update.
	SortUpdated SortKind = "updated"
	// SortTitle sorts by the lower-cased title the row displays: the title
	// in the caller's language when the item has one, else the kind's
	// TitleFallback languages in order, else its first stored title.
	// Lower-casing is ASCII-only.
	SortTitle SortKind = "title"
	// SortRating sorts by rating, unrated entries last.
	SortRating SortKind = "rating"
	// SortProgress sorts by the value of the kind's primary progress key (when
	// active for the item), items without a value last.
	SortProgress SortKind = "progress"
	// SortField sorts by a Sortable number, date or text field, items without a
	// value last.
	SortField SortKind = "field"
)

// Sort orders the rows. The zero Sort (empty Kind) is the default: newest
// update first, ignoring Desc. An explicit Kind follows Desc (false =
// ascending; for SortUpdated that means oldest first). Every order ends with
// the item id DESC so it is total and stable.
type Sort struct {
	Kind  SortKind
	Field string // SortField only
	Desc  bool
}

// ProgressState filters by the progress of the item's active tracks, with the
// semantics of the Finished and NotStarted helpers.
type ProgressState string

const (
	ProgressAny        ProgressState = "any" // also the zero value
	ProgressNotStarted ProgressState = "not_started"
	ProgressInProgress ProgressState = "in_progress" // neither not started nor finished
	ProgressFinished   ProgressState = "finished"
)

// Query selects entries of ONE plugin kind (PluginID and Kind are required).
//
// Case handling: text search and the "contains" operator fold ASCII only
// (SQLite lower()); term filters (genres, tags) fold Unicode; list "in" and
// enum values are case-sensitive exact matches. Filter values over 200 runes
// are a FilterError, while Text and term values over 200 runes are truncated.
//
// Sort: the zero Sort{} means newest first and ignores Desc, whereas an
// explicit Sort{Kind: SortUpdated} honours Desc, so a caller that wants
// newest first with an explicit kind must set Desc: true.
//
// Text is a case-insensitive substring over all stored titles (longer than 200
// runes is truncated); % _ and \ are literal. Case-insensitivity is ASCII
// only (SQLite lower()); other scripts match by exact case.
//
// Genres and Tags match case-insensitively on the term key; "any" (default)
// needs one selected term, GenresAll/TagsAll every selected term. UserTags
// (the owner's own tags, offered by every kind) match the same way on the
// tag's name key, UserTagsAll needing every selected tag.
//
// The rating conditions RatingMin/RatingMax (an inclusive range), Unrated
// (rating NULL) and RatingZero (rating explicitly 0) are alternatives: an
// entry matches when it satisfies ANY selected one. Unmatched and PartialSync
// narrow the rows (AND with everything else).
type Query struct {
	PluginID, Kind     string
	Text               string
	Status             *Status
	Filters            []Filter
	Genres, Tags       []string
	GenresAll, TagsAll bool
	UserTags           []string
	UserTagsAll        bool
	RatingMin          *int
	RatingMax          *int
	Unrated            bool
	RatingZero         bool
	Unmatched          bool
	PartialSync        bool
	Progress           ProgressState
	// HideField names an enum field of the kind: rows whose value of it is
	// "yes" are left out (rows without a value stay). The web layer sets
	// it to the kind's AdultField while its plugin hides those items.
	HideField      string
	Sort           Sort
	Page, PageSize int
}

// FilterError is the typed error for a rejected filter, term filter or sort:
// an unknown key, an operator that does not suit the field type, a malformed
// value or a limit that is exceeded. It matches ErrInvalid. Callers decide
// whether to ignore the offending part of the query.
type FilterError struct{ Key, Reason string }

func (e *FilterError) Error() string {
	return fmt.Sprintf("%s: filter %q: %s", ErrInvalid.Error(), e.Key, e.Reason)
}

// Is makes errors.Is(err, ErrInvalid) true.
func (e *FilterError) Is(target error) bool { return target == ErrInvalid }

func filterErr(key, format string, a ...any) error {
	return &FilterError{Key: key, Reason: fmt.Sprintf(format, a...)}
}

// RowFlags marks list rows that need attention.
type RowFlags struct {
	// Unmatched: a manual item carrying the external id of an importer of its
	// plugin, i.e. an import row that matched nothing at the source.
	Unmatched bool
	// PartialSync: sync_state is not "done".
	PartialSync bool
}

// Row is one list row. Item has titles, fields, external ids, genres, tags,
// cover and sync state (no relations or credits); Entry.Progress holds the
// active keys only. Title is resolved for the requested language.
type Row struct {
	Item  Item
	Entry Entry
	Title string
	Flags RowFlags
	// UserTags are the entry's own tags (ordered by name key), nil for none.
	UserTags []string
	// PastRuns are the entry's runs other than the display run, newest
	// first. Only StatsRows fills them; every other loader leaves it nil.
	PastRuns []Run
	// AddedAt is when the entry was added to the library (UTC): the earlier
	// of the entry's added time and the item's creation, because entries
	// older than the runs migration carry their last change as added time.
	// Only StatsRows fills it; every other loader leaves it zero.
	AddedAt time.Time
	// Achievements counts the item's achievements. Only the loaders of a
	// list page and of a single row fill it; every other leaves it zero.
	Achievements AchievementCount
}

// Page is one page of rows. PageNo is the page actually returned (requests
// beyond the last page return the last page); Pages is at least 1.
type Page struct {
	Rows                 []Row
	Total, PageNo, Pages int
}

// TermCount is a genre or tag with the number of matching items.
type TermCount struct {
	Term  string
	Count int
}

const (
	defaultPageSize = 100
	maxPageSize     = 200
	maxFilters      = 20
	maxFilterRunes  = 200
	maxFilterValues = 50
	maxTermsListed  = 1000
)

// ResolveTitle returns the title in the preferred language. If it is missing
// it tries the languages of fallback in order (the kind's TitleFallback,
// plugin data), then takes the first stored title. Alternative titles
// (plugin.AltTitleLang) are never chosen while the item has another title:
// they are matched by neither language nor the first-title rule. It returns
// "" only for an empty slice.
func ResolveTitle(ts []plugin.Title, preferred string, fallback []string) string {
	if i := ResolveTitleIndex(ts, preferred, fallback); i >= 0 {
		return ts[i].Text
	}
	return ""
}

// ResolveTitleIndex returns the index in ts of the title ResolveTitle
// chooses, or -1 for an empty slice.
func ResolveTitleIndex(ts []plugin.Title, preferred string, fallback []string) int {
	for _, lang := range append([]string{preferred}, fallback...) {
		if lang == plugin.AltTitleLang {
			continue
		}
		for i, t := range ts {
			if t.Lang == lang {
				return i
			}
		}
	}
	for i, t := range ts {
		if t.Lang != plugin.AltTitleLang {
			return i
		}
	}
	if len(ts) > 0 {
		return 0
	}
	return -1
}

// titleFallback is the TitleFallback of an item's kind (nil when the plugin
// or kind is not installed).
func (l *Library) titleFallback(pluginID, kind string) []string {
	k, err := l.kindDef(pluginID, kind)
	if err != nil {
		return nil
	}
	return k.TitleFallback
}

// clause is one WHERE condition with its bound arguments. Only constants and
// placeholders are ever concatenated into SQL; keys and values are arguments.
type clause struct {
	name string
	sql  string
	args []any
}

type compiled struct {
	pluginID, kind string
	def            plugin.KindDef
	man            plugin.Manifest
	clauses        []clause
	unmatched      clause
}

// fromSQL is the base of every query over the view user's entries. Its one
// placeholder is the user: callers bind l.userID first (userArgs).
const fromSQL = ` FROM items JOIN ` + viewEntryState + ` e ON e.item_id = items.id AND items.user_id = ?`

// userArgs is args behind the view's user, for SQL that starts with fromSQL.
func (l *Library) userArgs(args ...any) []any { return append([]any{l.userID}, args...) }

// where renders the conditions, skipping the named clauses.
func (c *compiled) where(skip ...string) (string, []any) {
	parts := []string{"items.plugin_id = ?", "items.kind = ?"}
	args := []any{c.pluginID, c.kind}
	for _, cl := range c.clauses {
		if slices.Contains(skip, cl.name) {
			continue
		}
		parts = append(parts, "("+cl.sql+")")
		args = append(args, cl.args...)
	}
	return " WHERE " + strings.Join(parts, " AND "), args
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// asciiLower lower-cases A-Z only, matching SQLite's lower().
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// containsPattern is the LIKE pattern for a case-insensitive substring match
// (use with ESCAPE '\' against lower(column)).
func containsPattern(s string) string {
	return "%" + likeEscaper.Replace(asciiLower(s)) + "%"
}

func (l *Library) compile(q Query) (*compiled, error) {
	def, err := l.kindDef(q.PluginID, q.Kind)
	if err != nil {
		return nil, err
	}
	man, _ := l.reg.Manifest(q.PluginID)
	c := &compiled{pluginID: q.PluginID, kind: q.Kind, def: def, man: man}
	add := func(name, sql string, args ...any) { c.clauses = append(c.clauses, clause{name, sql, args}) }

	if text := strings.TrimSpace(plugin.TruncateRunes(q.Text, maxFilterRunes)); strings.ContainsRune(text, 0) {
		// a NUL would end the bound string early in SQLite; no stored title has one
		add("text", `0`)
	} else if text != "" {
		add("text", `EXISTS (SELECT 1 FROM item_titles t WHERE t.item_id = items.id AND lower(t.text) LIKE ? ESCAPE '\')`, containsPattern(text))
	}
	if q.Status != nil {
		if !validStatus(*q.Status) {
			return nil, invalid("status %q must be one of planned, active, paused, completed, dropped", *q.Status)
		}
		add("status", `e.status = ?`, string(*q.Status))
	}
	if len(q.Filters) > maxFilters {
		return nil, filterErr("", "more than %d filters", maxFilters)
	}
	for _, f := range q.Filters {
		cl, err := compileFilter(def, f)
		if err != nil {
			return nil, err
		}
		c.clauses = append(c.clauses, cl)
	}
	for _, t := range []struct {
		name, kind string
		vals       []string
		all        bool
		def        plugin.TermDef
	}{{"genres", "genre", q.Genres, q.GenresAll, def.Genres}, {"tags", "tag", q.Tags, q.TagsAll, def.Tags}} {
		cl, ok, err := compileTerms(t.name, t.kind, t.vals, t.all, t.def)
		if err != nil {
			return nil, err
		}
		if ok {
			c.clauses = append(c.clauses, cl)
		}
	}
	cl, ok, err := compileUserTags(l.userID, q.UserTags, q.UserTagsAll)
	if err != nil {
		return nil, err
	}
	if ok {
		c.clauses = append(c.clauses, cl)
	}
	if err := c.compileRating(q); err != nil {
		return nil, err
	}
	c.unmatched = unmatchedClause(man)
	if q.Unmatched {
		c.clauses = append(c.clauses, clause{"unmatched", c.unmatched.sql, c.unmatched.args})
	}
	if q.PartialSync {
		add("partial", `items.sync_state <> 'done'`)
	}
	if q.HideField != "" {
		if i := slices.IndexFunc(def.Fields, func(f plugin.FieldDef) bool { return f.Key == q.HideField }); i < 0 || def.Fields[i].Type != plugin.FieldEnum {
			return nil, filterErr(q.HideField, "no enum field of this name in kind %q", def.Key)
		}
		add("hide", `NOT EXISTS (SELECT 1 FROM item_fields f WHERE f.item_id = items.id AND f.key = ? AND f.text = 'yes')`, q.HideField)
	}
	if err := c.compileProgress(q.Progress); err != nil {
		return nil, err
	}
	if _, _, err := c.orderBy(q.Sort, ""); err != nil { // reject a bad sort here, for Counts and Terms too
		return nil, err
	}
	return c, nil
}

func (c *compiled) compileRating(q Query) error {
	if q.RatingMin != nil && (*q.RatingMin < 0 || *q.RatingMin > 10) {
		return invalid("minimum rating %d must be between 0 and 10", *q.RatingMin)
	}
	if q.RatingMax != nil && (*q.RatingMax < 0 || *q.RatingMax > 10) {
		return invalid("maximum rating %d must be between 0 and 10", *q.RatingMax)
	}
	if q.RatingMin != nil && q.RatingMax != nil && *q.RatingMin > *q.RatingMax {
		return invalid("minimum rating %d is above the maximum %d", *q.RatingMin, *q.RatingMax)
	}
	var alts []string
	var args []any
	switch {
	case q.RatingMin != nil && q.RatingMax != nil:
		alts, args = append(alts, `e.rating BETWEEN ? AND ?`), append(args, *q.RatingMin, *q.RatingMax)
	case q.RatingMin != nil:
		alts, args = append(alts, `e.rating >= ?`), append(args, *q.RatingMin)
	case q.RatingMax != nil:
		alts, args = append(alts, `e.rating <= ?`), append(args, *q.RatingMax)
	}
	if q.Unrated {
		alts = append(alts, `e.rating IS NULL`)
	}
	if q.RatingZero {
		alts = append(alts, `e.rating = 0`)
	}
	if len(alts) > 0 {
		c.clauses = append(c.clauses, clause{"rating", strings.Join(alts, " OR "), args})
	}
	return nil
}

// unmatchedClause: a manual item with an external id of a type that an importer
// of its plugin declares.
func unmatchedClause(man plugin.Manifest) clause {
	var types []string
	for _, im := range man.Importers {
		if im.ExternalIDType != "" && !slices.Contains(types, im.ExternalIDType) {
			types = append(types, im.ExternalIDType)
		}
	}
	if len(types) == 0 {
		return clause{sql: `0`}
	}
	args := make([]any, len(types))
	for i, t := range types {
		args[i] = t
	}
	return clause{sql: `(items.source = 'manual' AND EXISTS (SELECT 1 FROM external_ids x WHERE x.item_id = items.id AND x.type IN (` + placeholders(len(types)) + `)))`, args: args}
}

// filterKeys are the distinct term keys of a term filter's values (blanks
// skipped); nul reports a value with a NUL, which no stored name has.
func filterKeys(name, kind string, vals []string) (keys []string, nul bool, err error) {
	seen := map[string]bool{}
	for _, v := range vals {
		k := termKey(strings.TrimSpace(plugin.TruncateRunes(v, maxFilterRunes)))
		switch {
		case k == "":
		case strings.ContainsRune(k, 0):
			nul = true // a NUL would end the bound string early; no stored term has one
		case !seen[k]:
			seen[k] = true
			keys = append(keys, k)
			if len(keys) > maxFilterValues { // fail fast, before looking at the rest
				return nil, false, filterErr(name, "more than %d %s values", maxFilterValues, kind)
			}
		}
	}
	return keys, nul, nil
}

func compileTerms(name, kind string, vals []string, all bool, td plugin.TermDef) (clause, bool, error) {
	keys, nul, err := filterKeys(name, kind, vals)
	if err != nil {
		return clause{}, false, err
	}
	if len(keys) == 0 && !nul {
		return clause{}, false, nil
	}
	if !td.Enabled || !td.Filterable {
		return clause{}, false, filterErr(name, "the kind does not offer a %s filter", kind)
	}
	if len(keys) == 0 || (nul && all) {
		return clause{name, `0`, nil}, true, nil
	}
	args := []any{kind}
	for _, k := range keys {
		args = append(args, k)
	}
	in := `x.item_id = items.id AND x.kind = ? AND x.term_key IN (` + placeholders(len(keys)) + `)`
	if all {
		return clause{name, `(SELECT COUNT(DISTINCT x.term_key) FROM item_terms x WHERE ` + in + `) = ` + strconv.Itoa(len(keys)), args}, true, nil
	}
	return clause{name, `EXISTS (SELECT 1 FROM item_terms x WHERE ` + in + `)`, args}, true, nil
}

func compileFilter(def plugin.KindDef, f Filter) (clause, error) {
	var fd *plugin.FieldDef
	for i := range def.Fields {
		if def.Fields[i].Key == f.Key {
			fd = &def.Fields[i]
		}
	}
	if fd == nil || !fd.Filterable {
		return clause{}, filterErr(f.Key, "no filterable field of this name in kind %q", def.Key)
	}
	if len(f.Values) == 0 || len(f.Values) > maxFilterValues {
		return clause{}, filterErr(f.Key, "needs between 1 and %d values", maxFilterValues)
	}
	for _, v := range f.Values {
		if v == "" {
			return clause{}, filterErr(f.Key, "empty value")
		}
		if strings.ContainsRune(v, 0) {
			return clause{}, filterErr(f.Key, "a value contains a NUL character")
		}
		if utf8.RuneCountInString(v) > maxFilterRunes {
			return clause{}, filterErr(f.Key, "a value is longer than %d characters", maxFilterRunes)
		}
	}
	bad := func() error { return filterErr(f.Key, "operator %q does not suit a %s field", f.Op, fd.Type) }
	single := func() (string, error) {
		if len(f.Values) != 1 {
			return "", filterErr(f.Key, "operator %q takes exactly one value", f.Op)
		}
		return f.Values[0], nil
	}
	var cond string
	args := []any{f.Key}
	switch fd.Type {
	case plugin.FieldEnum:
		for _, v := range f.Values {
			if !slices.Contains(fd.EnumValues, v) {
				return clause{}, filterErr(f.Key, "%q is not one of %s", v, strings.Join(fd.EnumValues, ", "))
			}
		}
		switch f.Op {
		case OpEq:
			v, err := single()
			if err != nil {
				return clause{}, err
			}
			cond, args = `f.text = ?`, append(args, v)
		case OpIn:
			cond = `f.text IN (` + placeholders(len(f.Values)) + `)`
			args = appendStrings(args, f.Values)
		default:
			return clause{}, bad()
		}
	case plugin.FieldList:
		if f.Op != OpIn {
			return clause{}, bad()
		}
		cond = `f.text IN (` + placeholders(len(f.Values)) + `)`
		args = appendStrings(args, f.Values)
	case plugin.FieldText, plugin.FieldURL:
		if f.Op != OpContains {
			return clause{}, bad()
		}
		v, err := single()
		if err != nil {
			return clause{}, err
		}
		cond, args = `lower(f.text) LIKE ? ESCAPE '\'`, append(args, containsPattern(v))
	case plugin.FieldNumber, plugin.FieldDate:
		col, parse := `f.num`, parseNumber
		if fd.Type == plugin.FieldDate {
			col, parse = `f.date`, parseDate
		}
		v, err := single()
		if err != nil {
			return clause{}, err
		}
		switch f.Op {
		case OpEq:
			x, err := parse(v)
			if err != nil {
				return clause{}, filterErr(f.Key, "%v", err)
			}
			cond, args = col+` = ?`, append(args, x)
		case OpRange:
			lo, hi, ok := strings.Cut(v, "..")
			if !ok || (lo == "" && hi == "") {
				return clause{}, filterErr(f.Key, "a range looks like a..b, a.. or ..b")
			}
			var conds []string
			var bounds []any
			for _, b := range []struct{ s, op string }{{lo, ">="}, {hi, "<="}} {
				if b.s == "" {
					continue
				}
				x, err := parse(b.s)
				if err != nil {
					return clause{}, filterErr(f.Key, "%v", err)
				}
				conds, bounds = append(conds, col+" "+b.op+" ?"), append(bounds, x)
			}
			if len(bounds) == 2 && greater(bounds[0], bounds[1]) {
				return clause{}, filterErr(f.Key, "the range start is above its end")
			}
			cond, args = strings.Join(conds, " AND "), append(args, bounds...)
		default:
			return clause{}, bad()
		}
	default:
		return clause{}, filterErr(f.Key, "field type %q cannot be filtered", fd.Type)
	}
	return clause{"filter", `EXISTS (SELECT 1 FROM item_fields f WHERE f.item_id = items.id AND f.key = ? AND ` + cond + `)`, args}, nil
}

// CheckFilter reports whether f is a valid filter of the kind def with the
// rules List applies (a *FilterError when not). It does not touch the
// database, so callers can drop an offending filter before querying.
func CheckFilter(def plugin.KindDef, f Filter) error {
	_, err := compileFilter(def, f)
	return err
}

// CheckSort reports whether s is a valid sort of the kind def with the rules
// List applies (a *FilterError when not). It does not touch the database.
func CheckSort(def plugin.KindDef, s Sort) error {
	_, _, err := (&compiled{def: def, kind: def.Key}).orderBy(s, "")
	return err
}

func appendStrings(args []any, vals []string) []any {
	for _, v := range vals {
		args = append(args, v)
	}
	return args
}

func greater(a, b any) bool {
	switch x := a.(type) {
	case float64:
		return x > b.(float64)
	case string:
		return x > b.(string)
	}
	return false
}

func parseNumber(s string) (any, error) {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, fmt.Errorf("%q is not a number", s)
	}
	return f, nil
}

func parseDate(s string) (any, error) {
	t, err := time.Parse(dateLayout, strings.TrimSpace(s))
	if err != nil {
		return nil, fmt.Errorf("%q is not a date (YYYY-MM-DD)", s)
	}
	return t.Format(dateLayout), nil
}

// compileProgress adds the progress-state condition. For every eligible key
// of the kind it builds, with the key as a bound argument, "is active for the
// item", the stored value (absent = 0) and the total (percent 100, a total
// field's numeric value, else none), exactly mirroring Finished and NotStarted.
func (c *compiled) compileProgress(st ProgressState) error {
	switch st {
	case "", ProgressAny:
		return nil
	case ProgressNotStarted, ProgressInProgress, ProgressFinished:
	default:
		return filterErr("progress", "unknown progress state %q", st)
	}
	elig := c.def.Progress.Eligible
	notStarted := func() clause {
		var parts []string
		var args []any
		for _, d := range elig {
			parts = append(parts, `NOT (`+activeSQL+` AND `+valueSQL+` <> 0)`)
			args = append(args, d.Key, d.Key)
		}
		if len(parts) == 0 {
			return clause{sql: `1`}
		}
		return clause{sql: strings.Join(parts, " AND "), args: args}
	}
	finished := func() clause {
		var anyB, allB []string
		var anyArgs, allArgs []any
		for _, d := range elig {
			total, bounded, targs := totalSQL(d)
			anyB = append(anyB, `(`+activeSQL+` AND `+bounded+`)`)
			anyArgs = append(anyArgs, d.Key)
			anyArgs = append(anyArgs, targs...)
			allB = append(allB, `(NOT (`+activeSQL+` AND `+bounded+`) OR `+valueSQL+` >= `+total+`)`)
			allArgs = append(allArgs, d.Key)
			allArgs = append(allArgs, targs...)
			allArgs = append(allArgs, d.Key)
			allArgs = append(allArgs, targs...)
		}
		if len(elig) == 0 {
			return clause{sql: `0`}
		}
		return clause{sql: `(` + strings.Join(anyB, " OR ") + `) AND ` + strings.Join(allB, " AND "), args: append(anyArgs, allArgs...)}
	}
	var cl clause
	switch st {
	case ProgressNotStarted:
		cl = notStarted()
	case ProgressFinished:
		cl = finished()
	case ProgressInProgress:
		n, f := notStarted(), finished()
		cl = clause{sql: `NOT (` + n.sql + `) AND NOT (` + f.sql + `)`, args: append(n.args, f.args...)}
	default:
		// ProgressAny adds no condition
	}
	cl.name = "progress"
	c.clauses = append(c.clauses, cl)
	return nil
}

const (
	activeSQL = `EXISTS (SELECT 1 FROM json_each(items.progress_keys) j WHERE j.value = ?)`
	valueSQL  = `COALESCE((SELECT p.value FROM ` + viewDisplayProgress + ` p WHERE p.item_id = items.id AND p.key = ?), 0)`
)

// totalSQL returns the SQL of a track's total and of "is bounded" and the
// arguments each of the two needs (the same list for either).
func totalSQL(d plugin.ProgressDef) (total, bounded string, args []any) {
	switch {
	case d.Type == plugin.Percent:
		return `100`, `1`, nil
	case d.TotalField != "":
		t := `(SELECT f.num FROM item_fields f WHERE f.item_id = items.id AND f.key = ? AND f.num > 0 ORDER BY f.seq LIMIT 1)`
		return t, t + ` IS NOT NULL`, []any{d.TotalField}
	}
	return `NULL`, `0`, nil
}

func (c *compiled) orderBy(s Sort, lang string) (string, []any, error) {
	dir := "ASC"
	if s.Desc {
		dir = "DESC"
	}
	var expr string
	var args []any
	nullsLast := false
	switch s.Kind {
	case "":
		return " ORDER BY e.updated_at DESC, items.id DESC", nil, nil
	case SortUpdated:
		expr = `e.updated_at`
	case SortTitle:
		// The same chain ResolveTitle picks for the rows: the chosen
		// language, the kind's TitleFallback in order, then the first
		// stored title that is not an alternative one, then the first
		// stored title — so the rows sort by the titles they display.
		langs := c.def.TitleFallback
		if lang != "" {
			langs = append([]string{lang}, langs...)
		}
		var picks []string
		for _, l := range langs {
			if l == plugin.AltTitleLang {
				continue
			}
			picks = append(picks, `(SELECT t.text FROM item_titles t WHERE t.item_id = items.id AND t.lang = ? ORDER BY t.rowid LIMIT 1)`)
			args = append(args, l)
		}
		picks = append(picks,
			`(SELECT t.text FROM item_titles t WHERE t.item_id = items.id AND t.lang <> ? ORDER BY t.rowid LIMIT 1)`,
			`(SELECT t.text FROM item_titles t WHERE t.item_id = items.id ORDER BY t.rowid LIMIT 1)`, `''`)
		args = append(args, plugin.AltTitleLang)
		expr = `lower(COALESCE(` + strings.Join(picks, ", ") + `))`
	case SortRating:
		expr, nullsLast = `e.rating`, true
	case SortProgress:
		key := c.def.Progress.PrimaryKey
		if key == "" {
			return "", nil, filterErr("progress", "the kind has no primary progress to sort by")
		}
		expr = `CASE WHEN ` + activeSQL + ` THEN (SELECT p.value FROM ` + viewDisplayProgress + ` p WHERE p.item_id = items.id AND p.key = ?) END`
		args, nullsLast = []any{key, key}, true
	case SortField:
		var fd *plugin.FieldDef
		for i := range c.def.Fields {
			if c.def.Fields[i].Key == s.Field {
				fd = &c.def.Fields[i]
			}
		}
		if fd == nil || !fd.Sortable {
			return "", nil, filterErr(s.Field, "no sortable field of this name in kind %q", c.kind)
		}
		var col string
		switch fd.Type {
		case plugin.FieldNumber:
			col = `f.num`
		case plugin.FieldDate:
			col = `f.date`
		case plugin.FieldText, plugin.FieldEnum, plugin.FieldURL:
			col = `lower(f.text)`
		default:
			return "", nil, filterErr(s.Field, "a %s field cannot be sorted", fd.Type)
		}
		expr = `(SELECT ` + col + ` FROM item_fields f WHERE f.item_id = items.id AND f.key = ? ORDER BY f.seq LIMIT 1)`
		args, nullsLast = []any{s.Field}, true
	default:
		return "", nil, filterErr(string(s.Kind), "unknown sort")
	}
	if nullsLast {
		// the expression appears twice, so its arguments do too
		return ` ORDER BY (` + expr + `) IS NULL, ` + expr + ` ` + dir + `, items.id DESC`, append(slices.Clone(args), args...), nil
	}
	return ` ORDER BY ` + expr + ` ` + dir + `, items.id DESC`, args, nil
}

// List returns one page of the user's entries matching q. Titles are
// resolved for lang. Rows are loaded with a fixed number of queries per page.
// Page size defaults to 100 and is capped at 200; a page beyond the last
// returns the last page, a page below 1 the first.
func (l *Library) List(ctx context.Context, q Query, lang string) (Page, error) {
	c, err := l.compile(q)
	if err != nil {
		return Page{}, err
	}
	whereSQL, whereArgs := c.where()
	order, orderArgs, err := c.orderBy(q.Sort, lang)
	if err != nil {
		return Page{}, err
	}
	var total int
	if err := l.db.QueryRowContext(ctx, `SELECT COUNT(*)`+fromSQL+whereSQL, l.userArgs(whereArgs...)...).Scan(&total); err != nil {
		return Page{}, fmt.Errorf("list: %w", err)
	}
	size := q.PageSize
	if size <= 0 {
		size = defaultPageSize
	}
	size = min(size, maxPageSize)
	pages := max(1, (total+size-1)/size)
	pageNo := min(max(q.Page, 1), pages)
	pg := Page{Total: total, PageNo: pageNo, Pages: pages}
	if total == 0 {
		return pg, nil
	}
	if pg.Rows, err = l.loadRows(ctx, c.unmatched, whereSQL, whereArgs, order, orderArgs, size, (pageNo-1)*size, lang); err != nil {
		return Page{}, err
	}
	if err := l.loadAchievementCounts(ctx, pg.Rows); err != nil {
		return Page{}, err
	}
	return pg, nil
}

// Rows returns the matching entries like List, but as one slice cut by limit
// and offset instead of pages: limit < 0 means no limit, an offset beyond the
// last row yields no rows. q.Page and q.PageSize are ignored.
func (l *Library) Rows(ctx context.Context, q Query, lang string, limit, offset int) ([]Row, error) {
	c, err := l.compile(q)
	if err != nil {
		return nil, err
	}
	whereSQL, whereArgs := c.where()
	order, orderArgs, err := c.orderBy(q.Sort, lang)
	if err != nil {
		return nil, err
	}
	if limit < 0 {
		limit = -1
	}
	return l.loadRows(ctx, c.unmatched, whereSQL, whereArgs, order, orderArgs, limit, max(offset, 0), lang)
}

// ErrTooManyRows is returned by StatsRows when more entries match than it loads.
var ErrTooManyRows = errors.New("too many rows to aggregate")

const maxStatsRows = 20000

// StatsRows returns every entry matching q in item-id order, for the
// statistics aggregation, with each row's PastRuns (every run except the
// display run) loaded for all rows at once. A status filter matches an entry
// when ANY of its runs has that status, because the statistics narrow each
// run by its own status; the caller narrows the display runs. It fails with
// ErrTooManyRows above maxStatsRows.
func (l *Library) StatsRows(ctx context.Context, q Query, lang string) ([]Row, error) {
	rows, err := l.statsRows(ctx, q, lang, maxStatsRows)
	if err != nil {
		return nil, err
	}
	if err := l.loadPastRuns(ctx, rows); err != nil {
		return nil, err
	}
	if err := l.loadAddedAt(ctx, rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// loadAddedAt fills the rows' AddedAt from their entries and items, in chunks.
func (l *Library) loadAddedAt(ctx context.Context, rows []Row) error {
	for start := 0; start < len(rows); start += pastRunChunk {
		chunk := rows[start:min(start+pastRunChunk, len(rows))]
		ids := make([]any, len(chunk))
		byItem := make(map[int64]*Row, len(chunk))
		for i := range chunk {
			ids[i] = chunk[i].Item.ID
			byItem[chunk[i].Item.ID] = &chunk[i]
		}
		//nolint:gosec // G202: constant SQL and placeholders; values are bound
		q, err := l.db.QueryContext(ctx, `SELECT e.item_id, e.added_at, i.created_at FROM `+tableEntries+` e
			JOIN items i ON i.id = e.item_id AND i.user_id = ? WHERE e.item_id IN (`+placeholders(len(ids))+`)`, l.userArgs(ids...)...)
		if err != nil {
			return fmt.Errorf("load added: %w", err)
		}
		for q.Next() {
			var id int64
			var added, created string
			if err := q.Scan(&id, &added, &created); err != nil {
				q.Close()
				return fmt.Errorf("load added: %w", err)
			}
			t, err := time.Parse(time.RFC3339, added)
			if err != nil {
				q.Close()
				return fmt.Errorf("stored entry added time %q: %w", added, err)
			}
			c, err := time.Parse(time.RFC3339, created)
			if err != nil {
				q.Close()
				return fmt.Errorf("stored item created time %q: %w", created, err)
			}
			if c.Before(t) {
				t = c
			}
			byItem[id].AddedAt = t
		}
		if err := closeRows(q); err != nil {
			return fmt.Errorf("load added: %w", err)
		}
	}
	return nil
}

func (l *Library) statsRows(ctx context.Context, q Query, lang string, limit int) ([]Row, error) {
	status := q.Status
	q.Status = nil
	if status != nil && !validStatus(*status) {
		return nil, invalid("status %q must be one of planned, active, paused, completed, dropped", *status)
	}
	c, err := l.compile(q)
	if err != nil {
		return nil, err
	}
	if status != nil {
		c.clauses = append(c.clauses, clause{"status",
			`e.status = ? OR EXISTS (SELECT 1 FROM ` + tableRuns + ` sr WHERE sr.item_id = items.id AND sr.status = ?)`,
			[]any{string(*status), string(*status)}})
	}
	whereSQL, whereArgs := c.where()
	var total int
	if err := l.db.QueryRowContext(ctx, `SELECT COUNT(*)`+fromSQL+whereSQL, l.userArgs(whereArgs...)...).Scan(&total); err != nil {
		return nil, fmt.Errorf("stats rows: %w", err)
	}
	if total > limit {
		return nil, ErrTooManyRows
	}
	return l.loadRows(ctx, c.unmatched, whereSQL, whereArgs, ` ORDER BY items.id`, nil, -1, 0, lang)
}

// Row returns the list row of one item (of any plugin), or nil, nil when the
// item does not exist or has no entry.
func (l *Library) Row(ctx context.Context, itemID int64, lang string) (*Row, error) {
	var pluginID string
	err := l.db.QueryRowContext(ctx, `SELECT i.plugin_id FROM items i JOIN `+tableEntries+` e ON e.item_id = i.id WHERE i.id = ? AND i.user_id = ?`, itemID, l.userID).Scan(&pluginID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list row: %w", err)
	}
	man, _ := l.reg.Manifest(pluginID) // an uninstalled plugin has no importers: never unmatched
	rows, err := l.loadRows(ctx, unmatchedClause(man), ` WHERE items.id = ?`, []any{itemID}, "", nil, 1, 0, lang)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	if err := l.loadAchievementCounts(ctx, rows); err != nil {
		return nil, err
	}
	return &rows[0], nil
}

// loadRows runs the row query over the view user's items with the given
// conditions and order and loads the rows' parts with a fixed number of
// queries.
func (l *Library) loadRows(ctx context.Context, unmatched clause, whereSQL string, whereArgs []any, order string, orderArgs []any, limit, offset int, lang string) ([]Row, error) {
	args := append(slices.Clone(unmatched.args), l.userID)
	args = append(args, whereArgs...)
	args = append(args, orderArgs...)
	args = append(args, limit, offset)
	//nolint:gosec // G202: the query builder joins constant SQL and placeholders; values are bound
	rows, err := l.db.QueryContext(ctx, `SELECT items.id, items.plugin_id, items.kind, items.source, items.source_id, items.cover_path,
		items.external_url, items.sync_state, items.progress_keys, `+stateCols+`,
		(`+unmatched.sql+`), (items.sync_state <> 'done')`+fromSQL+whereSQL+order+` LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}
	var out []Row
	var ids []any
	for rows.Next() {
		var r Row
		var pk string
		var st stateScan
		dest := []any{&r.Item.ID, &r.Item.PluginID, &r.Item.Kind, &r.Item.Source, &r.Item.SourceID, &r.Item.CoverPath,
			&r.Item.ExternalURL, &r.Item.SyncState, &pk}
		dest = append(append(dest, st.dest(&r.Entry)...), &r.Flags.Unmatched, &r.Flags.PartialSync)
		if err := rows.Scan(dest...); err != nil {
			rows.Close()
			return nil, fmt.Errorf("list: %w", err)
		}
		if err := decodeKeys(pk, &r.Item.ProgressKeys); err != nil {
			rows.Close()
			return nil, err
		}
		r.Entry.ItemID = r.Item.ID
		r.Entry.Progress = map[string]float64{}
		if err := st.fill(&r.Entry); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, r)
		ids = append(ids, r.Item.ID)
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}
	if len(out) == 0 {
		return nil, nil
	}
	byID := map[int64]*Row{}
	for i := range out {
		byID[out[i].Item.ID] = &out[i]
	}
	if err := l.loadRowParts(ctx, ids, byID); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Title = ResolveTitle(out[i].Item.Titles, lang, l.titleFallback(out[i].Item.PluginID, out[i].Item.Kind))
	}
	return out, nil
}

// loadRowParts loads titles, fields, terms, external ids and progress of the listed items
// with one query each.
func (l *Library) loadRowParts(ctx context.Context, ids []any, byID map[int64]*Row) error {
	in := ` WHERE item_id IN (` + placeholders(len(ids)) + `)`
	// extra are bound after the ids
	query := func(what, q string, each func(*sql.Rows) error, extra ...any) error {
		rows, err := l.db.QueryContext(ctx, q, append(slices.Clone(ids), extra...)...)
		if err != nil {
			return fmt.Errorf("load %s: %w", what, err)
		}
		for rows.Next() {
			if err := each(rows); err != nil {
				rows.Close()
				return fmt.Errorf("load %s: %w", what, err)
			}
		}
		if err := closeRows(rows); err != nil {
			return fmt.Errorf("load %s: %w", what, err)
		}
		return nil
	}
	if err := query("titles", `SELECT item_id, lang, text FROM item_titles`+in+` ORDER BY rowid`, func(r *sql.Rows) error {
		var id int64
		var t plugin.Title
		if err := r.Scan(&id, &t.Lang, &t.Text); err != nil {
			return err
		}
		byID[id].Item.Titles = append(byID[id].Item.Titles, t)
		return nil
	}); err != nil {
		return err
	}
	accs := map[int64]*fieldAcc{}
	if err := query("fields", `SELECT item_id, key, vtype, text, num, date FROM item_fields`+in+` ORDER BY item_id, key, seq`, func(r *sql.Rows) error {
		var id int64
		var key, vtype string
		var text, date sql.NullString
		var num sql.NullFloat64
		if err := r.Scan(&id, &key, &vtype, &text, &num, &date); err != nil {
			return err
		}
		if accs[id] == nil {
			accs[id] = newFieldAcc()
		}
		var tp, dp *string
		var np *float64
		if text.Valid {
			tp = &text.String
		}
		if date.Valid {
			dp = &date.String
		}
		if num.Valid {
			np = &num.Float64
		}
		return accs[id].add(key, vtype, tp, np, dp)
	}); err != nil {
		return err
	}
	for id, a := range accs {
		it := &byID[id].Item
		it.Fields = a.vals
		l.listCompat(it.PluginID, it.Kind, it.Fields)
	}
	if err := query("terms", `SELECT item_id, kind, term, rank, spoiler FROM item_terms`+in+` ORDER BY item_id, kind, seq`, func(r *sql.Rows) error {
		var id int64
		var kind, term string
		var rank sql.NullInt64
		var spoiler int
		if err := r.Scan(&id, &kind, &term, &rank, &spoiler); err != nil {
			return err
		}
		it := &byID[id].Item
		if kind == "genre" {
			it.Genres = append(it.Genres, term)
			return nil
		}
		t := plugin.Tag{Name: term, Spoiler: spoiler != 0}
		if rank.Valid {
			rk := int(rank.Int64)
			t.Rank = &rk
		}
		it.Tags = append(it.Tags, t)
		return nil
	}); err != nil {
		return err
	}
	if err := query("external ids", `SELECT item_id, type, value FROM external_ids`+in, func(r *sql.Rows) error {
		var id int64
		var k, v string
		if err := r.Scan(&id, &k, &v); err != nil {
			return err
		}
		it := &byID[id].Item
		if it.ExternalIDs == nil {
			it.ExternalIDs = map[string]string{}
		}
		it.ExternalIDs[k] = v
		return nil
	}); err != nil {
		return err
	}
	if err := query("own tags", `SELECT x.item_id, u.name FROM entry_user_tags x JOIN user_tags u ON u.id = x.tag_id
		WHERE x.item_id IN (`+placeholders(len(ids))+`) AND u.user_id = ? ORDER BY x.item_id, u.name_key`, func(r *sql.Rows) error {
		var id int64
		var name string
		if err := r.Scan(&id, &name); err != nil {
			return err
		}
		byID[id].UserTags = append(byID[id].UserTags, name)
		return nil
	}, l.userID); err != nil {
		return err
	}
	return query("progress", `SELECT item_id, key, value FROM `+viewDisplayProgress+in, func(r *sql.Rows) error {
		var id int64
		var k string
		var v float64
		if err := r.Scan(&id, &k, &v); err != nil {
			return err
		}
		if row := byID[id]; slices.Contains(row.Item.ProgressKeys, k) {
			row.Entry.Progress[k] = v
		}
		return nil
	})
}

// Counts returns the number of matching entries per status (all five
// statuses are present). The query's Status filter is ignored; every other
// filter applies.
func (l *Library) Counts(ctx context.Context, q Query) (map[Status]int, error) {
	c, err := l.compile(q)
	if err != nil {
		return nil, err
	}
	whereSQL, args := c.where("status")
	rows, err := l.db.QueryContext(ctx, `SELECT e.status, COUNT(*)`+fromSQL+whereSQL+` GROUP BY e.status`, l.userArgs(args...)...) //nolint:gosec // G202: constant SQL and placeholders; values are bound
	if err != nil {
		return nil, fmt.Errorf("counts: %w", err)
	}
	out := map[Status]int{}
	for _, s := range Statuses() {
		out[s] = 0
	}
	for rows.Next() {
		var s string
		var n int
		if err := rows.Scan(&s, &n); err != nil {
			rows.Close()
			return nil, fmt.Errorf("counts: %w", err)
		}
		out[Status(s)] = n
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("counts: %w", err)
	}
	return out, nil
}

// CoverShown reports whether an entry q lists (on any page; the sort and
// the paging do not matter) has an item whose cover file is name. q is
// compiled like List, so its plugin, kind, status, filters and HideField
// apply, and the user is bound like every query of the view. Series covers,
// person images and banners never count. An empty name is false without a
// query.
func (l *Library) CoverShown(ctx context.Context, q Query, name string) (bool, error) {
	if name == "" {
		return false, nil
	}
	query, args, err := l.coverShownSQL(q, name)
	if err != nil {
		return false, err
	}
	var shown bool
	if err := l.db.QueryRowContext(ctx, query, args...).Scan(&shown); err != nil {
		return false, fmt.Errorf("cover shown: %w", err)
	}
	return shown, nil
}

// coverShownSQL is CoverShown's statement and its arguments.
func (l *Library) coverShownSQL(q Query, name string) (string, []any, error) {
	c, err := l.compile(q)
	if err != nil {
		return "", nil, err
	}
	whereSQL, args := c.where()
	return `SELECT EXISTS (SELECT 1` + fromSQL + whereSQL + ` AND items.cover_path = ?)`, l.userArgs(append(args, name)...), nil
}

// Terms returns the genres (kind "genre") or tags (kind "tag") of the
// matching entries with their item counts, for a filter bar: the items are
// those matching q WITHOUT that term type's own filter (genre counts ignore
// the genre filter, tag counts the tag filter). Ordered by count descending,
// then by the lower-cased term; the display spelling is the first stored
// spelling in binary order (MIN). At most 1000 rows are returned (LIMIT).
// Spoiler tags count like any other. A kind
// that does not enable the term type yields no rows.
func (l *Library) Terms(ctx context.Context, q Query, kind string) ([]TermCount, error) {
	var skip string
	switch kind {
	case "genre":
		skip = "genres"
	case "tag":
		skip = "tags"
	default:
		return nil, invalid("term kind %q must be genre or tag", kind)
	}
	c, err := l.compile(q)
	if err != nil {
		return nil, err
	}
	if (kind == "genre" && !c.def.Genres.Enabled) || (kind == "tag" && !c.def.Tags.Enabled) {
		return nil, nil
	}
	whereSQL, whereArgs := c.where(skip)
	args := l.userArgs(kind)
	args = append(append(args, whereArgs...), maxTermsListed)
	//nolint:gosec // G202: the query builder joins constant SQL and placeholders; values are bound
	rows, err := l.db.QueryContext(ctx, `SELECT MIN(t.term), COUNT(DISTINCT items.id) AS n`+fromSQL+
		` JOIN item_terms t ON t.item_id = items.id AND t.kind = ?`+whereSQL+
		` GROUP BY t.term_key ORDER BY n DESC, t.term_key LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("terms: %w", err)
	}
	var out []TermCount
	for rows.Next() {
		var tc TermCount
		if err := rows.Scan(&tc.Term, &tc.Count); err != nil {
			rows.Close()
			return nil, fmt.Errorf("terms: %w", err)
		}
		out = append(out, tc)
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("terms: %w", err)
	}
	return out, nil
}

// SourceKey names an item by its source and source id.
type SourceKey struct{ Source, ID string }

// FlaggedSources returns the source and source id of the items of
// pluginID whose kind's field (fields maps a kind to its field key) has the
// value "yes", in one query: the summaries a page shows (stored relations,
// which carry no flag of their own) are hidden when they name such an
// item. Kinds with an empty key are skipped; no kinds name none.
func (l *Library) FlaggedSources(ctx context.Context, pluginID string, fields map[string]string) (map[SourceKey]bool, error) {
	out := map[SourceKey]bool{}
	var (
		conds []string
		args  = []any{l.userID, pluginID}
	)
	for kind, key := range fields {
		if key != "" {
			conds = append(conds, `(items.kind = ? AND f.key = ?)`)
			args = append(args, kind, key)
		}
	}
	if len(conds) == 0 {
		return out, nil
	}
	//nolint:gosec // G202: constant SQL conditions and placeholders; values are bound
	rows, err := l.db.QueryContext(ctx, `SELECT DISTINCT items.source, items.source_id FROM items
		JOIN item_fields f ON f.item_id = items.id
		WHERE items.user_id = ? AND items.plugin_id = ? AND f.text = 'yes' AND (`+strings.Join(conds, " OR ")+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("flagged sources: %w", err)
	}
	for rows.Next() {
		var k SourceKey
		if err := rows.Scan(&k.Source, &k.ID); err != nil {
			rows.Close()
			return nil, fmt.Errorf("flagged sources: %w", err)
		}
		out[k] = true
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("flagged sources: %w", err)
	}
	return out, nil
}

// FlaggedItems returns the ids of the items of pluginID and kind whose field
// key has the value "yes" (the rows Query.HideField leaves out), for views
// that do not read through a Query. An empty key names none.
func (l *Library) FlaggedItems(ctx context.Context, pluginID, kind, key string) (map[int64]bool, error) {
	out := map[int64]bool{}
	if key == "" {
		return out, nil
	}
	rows, err := l.db.QueryContext(ctx, `SELECT DISTINCT items.id FROM items JOIN item_fields f ON f.item_id = items.id
		WHERE items.user_id = ? AND items.plugin_id = ? AND items.kind = ? AND f.key = ? AND f.text = 'yes'`, l.userID, pluginID, kind, key)
	if err != nil {
		return nil, fmt.Errorf("flagged items: %w", err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("flagged items: %w", err)
		}
		out[id] = true
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("flagged items: %w", err)
	}
	return out, nil
}

// ListedSourceIDs returns which of the source ids ids (of source, kind and
// pluginID) are in the list, in one query: an item with an entry under that
// identity (or under an alias of a merged item). Search results use it to
// show "In your list".
func (l *Library) ListedSourceIDs(ctx context.Context, pluginID, kind, source string, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := []any{l.userID, pluginID, kind, source}
	for _, id := range ids {
		args = append(args, id)
	}
	args = append(args, l.userID, pluginID, kind, source)
	for _, id := range ids {
		args = append(args, id)
	}
	//nolint:gosec // G202: only placeholders are joined into the SQL; values are bound
	rows, err := l.db.QueryContext(ctx, `SELECT i.source_id FROM items i JOIN entries e ON e.item_id = i.id
		WHERE i.user_id = ? AND i.plugin_id = ? AND i.kind = ? AND i.source = ? AND i.source_id IN (`+marks+`)
		UNION SELECT a.source_id FROM item_aliases a JOIN entries e ON e.item_id = a.item_id
		WHERE a.user_id = ? AND a.plugin_id = ? AND a.kind = ? AND a.source = ? AND a.source_id IN (`+marks+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("listed source ids: %w", err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("listed source ids: %w", err)
		}
		out[id] = true
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("listed source ids: %w", err)
	}
	return out, nil
}
