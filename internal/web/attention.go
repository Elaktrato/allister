package web

// The needs-attention page: GET /{plugin}/attention lists the list entries
// with missing or inconsistent data (library.AttentionRows), grouped by
// problem type, each row with its cover, title, what is wrong and the fix
// inline. POST /{plugin}/attention/{item} applies one fix of the problem
// "type" (form fields "type" and "action") through the existing library writes, re-checks the item
// and answers the re-rendered row (still a problem, with a note) or nothing
// (resolved, the row goes away) plus the counts as out-of-band swaps. Labels
// come from the kind's own field, progress and status labels.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/allister/allister/internal/covers"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

// attentionFillTimeout bounds one "Fill from source" (details and people).
const attentionFillTimeout = 30 * time.Second

// attentionTypes is the order the page groups its rows in.
var attentionTypes = []string{library.ProblemRating, library.ProblemProgress, library.ProblemLength, library.ProblemCover, library.ProblemYear}

// The fix actions (the form field "action").
const (
	actRate            = "rate"
	actProgressToTotal = "progress_to_total"
	actTotalToProgress = "total_to_progress"
	actNotCompleted    = "not_completed"
	actFields          = "fields"
	actFill            = "fill"
	actDismiss         = "dismiss"   // "It's fine": hide the problem
	actUndismiss       = "undismiss" // "Show again"
)

// attentionActions are the actions each problem type accepts.
var attentionActions = map[string][]string{
	library.ProblemRating:   {actRate, actDismiss, actUndismiss},
	library.ProblemProgress: {actProgressToTotal, actTotalToProgress, actNotCompleted, actDismiss, actUndismiss},
	library.ProblemLength:   {actFields, actFill, actDismiss, actUndismiss},
	library.ProblemCover:    {actFill, actDismiss, actUndismiss},
	library.ProblemYear:     {actFields, actFill, actDismiss, actUndismiss},
}

// attentionGroupTitles are the group headings (generic: the rows carry the
// kind's own words).
var attentionGroupTitles = map[string]string{
	library.ProblemRating:   "Completed without a rating",
	library.ProblemProgress: "Completed, but short of the total",
	library.ProblemLength:   "Missing length or total",
	library.ProblemCover:    "Missing cover",
	library.ProblemYear:     "Missing year",
}

// attentionNote is the short message under a row.
type attentionNote struct {
	Text, LinkText, LinkURL string
}

// attentionRowView is one problem of one entry.
type attentionRowView struct {
	DomID, Type, Action    string
	Title, Href, Cover     string
	Detail                 string
	Note                   *attentionNote
	RateOptions            []statusOpt // rating
	ToTotal, TotalToProg   string      // progress: button labels ("" = not offered)
	NotDone                string
	Form                   itemForm // length, year: the empty fields
	HasInputs              bool
	Hidden                 bool // a dismissed problem under "Show hidden"
	CanFill                bool
	UploadURL, EditURL     string
	rowID                  int64
	rowType                string
	problem                library.Problem
	kind                   plugin.KindDef
	man                    plugin.Manifest
	item                   library.Item
	entry                  library.Entry
	primary                plugin.ProgressDef
	totalValue, progressAt float64
}

// attentionGroup is one problem type with its rows.
type attentionGroup struct {
	Type, Title string
	Count       int
	Rows        []attentionRowView
}

// attentionCounts are the numbers shown in the page: the total and one per
// type. They are the only parts a fix swaps out of band.
type attentionCounts struct {
	Total int
	ByTyp map[string]int
}

// Types are the problem types in page order.
func (attentionCounts) Types() []string { return attentionTypes }

// Count is the number of problems of type typ.
func (c attentionCounts) Count(typ string) int { return c.ByTyp[typ] }

// attentionView is the page's data.
type attentionView struct {
	Heading, ListURL string
	Hidden           bool   // "Show hidden": the dismissed problems
	ToggleURL        string // the other view
	Counts           attentionCounts
	Groups           []attentionGroup
}

// attentionURL is the plugin's needs-attention page.
func attentionURL(pluginID string) string {
	return "/" + url.PathEscape(pluginID) + "/attention"
}

// attentionPostURL is where a fix of the item is posted; the problem type
// travels in the form field "type" (a third path segment would overlap the
// plugin's /{source}/{id}/add route).
func attentionPostURL(pluginID string, itemID int64) string {
	return attentionURL(pluginID) + "/" + strconv.FormatInt(itemID, 10)
}

func attentionDomID(itemID int64, typ string) string {
	return "attn-" + strconv.FormatInt(itemID, 10) + "-" + typ
}

// attentionCount is the number of problems the plugin's page shows.
func (s *server) attentionCount(r *http.Request, pluginID string) (int, error) {
	ps, err := s.libFor(r.Context()).Attention(r.Context(), pluginID)
	return len(ps), err
}

func countProblems(ps []library.Problem) attentionCounts {
	c := attentionCounts{Total: len(ps), ByTyp: map[string]int{}}
	for _, p := range ps {
		c.ByTyp[p.Type]++
	}
	return c
}

func (s *server) getAttention(w http.ResponseWriter, r *http.Request, pluginID string) {
	m, ok := s.deps.Registry.Manifest(pluginID)
	if !ok || len(m.Kinds) == 0 {
		s.errorPage(w, r, http.StatusNotFound, "Not found", "There is no such list.", "")
		return
	}
	s.showAttention(w, r, m, http.StatusOK, nil)
}

// showAttention renders the whole page; notes are keyed by row DOM id.
func (s *server) showAttention(w http.ResponseWriter, r *http.Request, m plugin.Manifest, status int, notes map[string]*attentionNote) {
	hidden := r.URL.Query().Get("hidden") == "1"
	load := s.libFor(r.Context()).AttentionRows
	if hidden {
		load = s.libFor(r.Context()).AttentionHidden
	}
	rows, err := load(r.Context(), m.ID, s.titleLang(r.Context(), m))
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	v := attentionView{Heading: "Needs attention", ListURL: "/" + url.PathEscape(m.ID), Hidden: hidden, ToggleURL: attentionURL(m.ID) + "?hidden=1"}
	if hidden {
		v.Heading, v.ToggleURL = "Hidden problems", attentionURL(m.ID)
	}
	var all []library.Problem
	byType := map[string][]attentionRowView{}
	kindInputs := map[string][]fieldInput{}
	for _, ar := range rows {
		k, ok := kindDef(m, ar.Row.Item.Kind)
		if !ok {
			continue
		}
		inputs, ok := kindInputs[k.Key]
		if !ok {
			inputs = s.newItemForm(k, nil, nil).Fields // once per kind
			kindInputs[k.Key] = inputs
		}
		for _, p := range ar.Problems {
			all = append(all, p)
			rv := s.attentionRow(r, m, k, inputs, ar.Row, p)
			rv.Hidden = hidden
			rv.Note = notes[rv.DomID]
			byType[p.Type] = append(byType[p.Type], rv)
		}
	}
	v.Counts = countProblems(all)
	for _, typ := range attentionTypes {
		if rs := byType[typ]; len(rs) > 0 {
			v.Groups = append(v.Groups, attentionGroup{Type: typ, Title: attentionGroupTitles[typ], Count: len(rs), Rows: rs})
		}
	}
	s.renderStatus(w, r, status, "attention", v)
}

// attentionRow builds the row of one problem from the entry's list row.
func (s *server) attentionRow(r *http.Request, m plugin.Manifest, k plugin.KindDef, kindInputs []fieldInput, row library.Row, p library.Problem) attentionRowView {
	it := row.Item
	title := row.Title
	if title == "" {
		title = "(untitled)"
	}
	rv := attentionRowView{DomID: attentionDomID(it.ID, p.Type), Type: p.Type, Action: attentionPostURL(m.ID, it.ID),
		Title: title, Href: itemURL(m, it.Source, it.SourceID, it.Kind), Cover: covers.Src(it.CoverPath),
		rowID: it.ID, rowType: p.Type, problem: p, kind: k, man: m, item: it, entry: row.Entry}
	switch p.Type {
	case library.ProblemRating:
		rv.Detail = statusLabel(k, library.Completed) + ", but not rated."
		rv.RateOptions = []statusOpt{}
		for n := 0; n <= 10; n++ {
			rv.RateOptions = append(rv.RateOptions, statusOpt{Value: strconv.Itoa(n), Label: strconv.Itoa(n)})
		}
	case library.ProblemProgress:
		def, ok := progressDef(k, k.Progress.PrimaryKey)
		total, _ := fieldNumOf(it, def.TotalField)
		at := row.Entry.Progress[def.Key]
		rv.primary, rv.totalValue, rv.progressAt = def, total, at
		rv.Detail = fmt.Sprintf("%s, but only %s %s of %s.", statusLabel(k, library.Completed), lowerFirst(def.Label), fmtNum(at), fmtNum(total))
		if ok {
			rv.ToTotal = "Set to " + fmtNum(total) + " of " + fmtNum(total)
			if fd, has := fieldDef(k, def.TotalField); has && fd.Editable && at > 0 {
				rv.TotalToProg = "Set total to " + fmtNum(at)
			}
			rv.NotDone = "Not " + lowerFirst(statusLabel(k, library.Completed))
		}
	case library.ProblemLength, library.ProblemYear:
		var labels []string
		var inputs []fieldInput
		all := kindInputs
		for _, key := range p.Fields {
			fd, ok := fieldDef(k, key)
			if !ok {
				continue
			}
			labels = append(labels, lowerFirst(fd.Label))
			if i := slices.IndexFunc(all, func(f fieldInput) bool { return f.Name == fieldPrefix+key }); i >= 0 {
				in := all[i]
				in.Required = false
				inputs = append(inputs, in)
			}
		}
		switch {
		case len(labels) > 0:
			rv.Detail = "No " + joinWords(labels) + "."
		case p.Type == library.ProblemLength:
			rv.Detail = "The time cannot be worked out from what is stored."
		}
		rv.Form, rv.HasInputs = itemForm{Fields: inputs}, len(inputs) > 0
		if !rv.HasInputs {
			rv.EditURL = itemAction(m, it.Source, it.SourceID, it.Kind, "edit", nil)
		}
	case library.ProblemCover:
		rv.Detail = "No cover."
		if s.deps.CoversDir != "" {
			rv.UploadURL = itemAction(m, it.Source, it.SourceID, it.Kind, "edit", nil)
		}
	}
	rv.CanFill = p.Type != library.ProblemRating && p.Type != library.ProblemProgress && s.canFill(m, it)
	return rv
}

// canFill: the item has a source of its plugin to ask.
func (s *server) canFill(m plugin.Manifest, it library.Item) bool {
	return it.Source != manualSource && hasSource(m, it.Source) && s.source(m.ID, it.Source) != nil
}

func fieldNumOf(it library.Item, key string) (float64, bool) {
	if key == "" {
		return 0, false
	}
	v, ok := it.Fields[key]
	if !ok || v.Num == nil {
		return 0, false
	}
	return *v.Num, true
}

// joinWords is "a", "a and b", "a, b and c".
func joinWords(ws []string) string {
	switch len(ws) {
	case 0:
		return ""
	case 1:
		return ws[0]
	}
	return strings.Join(ws[:len(ws)-1], ", ") + " and " + ws[len(ws)-1]
}

func (s *server) postAttention(w http.ResponseWriter, r *http.Request, pluginID string) {
	m, ok := s.deps.Registry.Manifest(pluginID)
	if !ok || !parseForm(w, r) {
		if !ok {
			s.errorPage(w, r, http.StatusNotFound, "Not found", "There is no such list.", "")
		}
		return
	}
	typ, action := r.PostFormValue("type"), r.PostFormValue("action")
	raw := r.PathValue("item")
	id, err := strconv.ParseInt(raw, 10, 64)
	if !isASCIIDigits(raw, maxIDDigits) || err != nil || id <= 0 || !slices.Contains(attentionTypes, typ) {
		s.errorPage(w, r, http.StatusNotFound, "Not found", "There is no such problem.", "")
		return
	}
	owner, err := s.libFor(r.Context()).ItemPluginID(r.Context(), id)
	if err != nil || owner != pluginID {
		s.errorPage(w, r, http.StatusNotFound, "Not found", "There is no such item.", "")
		return
	}
	if !slices.Contains(attentionActions[typ], action) {
		s.errorPage(w, r, http.StatusBadRequest, "Needs attention", "That fix does not belong to this problem.", attentionURL(pluginID))
		return
	}
	// the counts before the fix: an answer that would leave the page
	// inconsistent (see attentionStale) reloads it instead of swapping a row
	var pre *attentionCounts
	if isPartialRequest(r) && r.PostFormValue("hidden") != "1" {
		c := s.currentAttentionCounts(r, m.ID)
		pre = &c
	}
	if action == actDismiss || action == actUndismiss {
		s.postAttentionDismissal(w, r, m, id, typ, action, pre)
		return
	}
	ctx := r.Context()
	lang := s.titleLang(ctx, m)
	ps, row, err := s.libFor(ctx).AttentionOf(ctx, id, lang)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if row == nil {
		s.entryNotFound(w, r)
		return
	}
	k, ok := kindDef(m, row.Item.Kind)
	if !ok {
		s.entryNotFound(w, r)
		return
	}
	var note *attentionNote
	status := http.StatusOK
	// a stale form (the problem is gone already) writes nothing
	if p, still := findProblem(ps, typ); still {
		rv := s.attentionRow(r, m, k, s.newItemForm(k, nil, nil).Fields, *row, p)
		note, status = s.applyAttention(w, r, m, k, rv, action)
		if note == nil && status != http.StatusOK { // answered already
			return
		}
	}
	ps, row, err = s.libFor(ctx).AttentionOf(ctx, id, lang)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	p, still := findProblem(ps, typ)
	if row == nil || !still {
		s.attentionResolved(w, r, m, false, pre)
		return
	}
	if note == nil {
		note = &attentionNote{Text: "Still " + attentionStillText(typ) + "."}
	}
	rv := s.attentionRow(r, m, k, s.newItemForm(k, nil, nil).Fields, *row, p)
	rv.Note = note
	if !isPartialRequest(r) {
		s.showAttention(w, r, m, status, map[string]*attentionNote{rv.DomID: note})
		return
	}
	counts := s.currentAttentionCounts(r, m.ID)
	if attentionStale(pre, counts) {
		attentionReload(w)
		return
	}
	s.renderPartialStatus(w, http.StatusOK, "attention", "attention_answer", attentionAnswer{Row: &rv, Counts: counts})
}

// attentionStale reports whether the page, with only one row swapped and the
// counts updated, would be inconsistent after the fix: a type whose group is
// not rendered now has problems, a group is left empty or the page is
// (pre is nil when there is nothing to compare, "Show hidden").
func attentionStale(pre *attentionCounts, post attentionCounts) bool {
	if pre == nil {
		return false
	}
	if post.Total == 0 {
		return true
	}
	for _, t := range attentionTypes {
		if (pre.Count(t) == 0) != (post.Count(t) == 0) {
			return true
		}
	}
	return false
}

// attentionReload answers with a full reload of the page (htmx HX-Refresh).
func attentionReload(w http.ResponseWriter) {
	w.Header().Set("HX-Refresh", "true")
	w.WriteHeader(http.StatusOK)
}

// postAttentionDismissal hides ("It's fine") or shows again one problem. The
// row goes away either way; counts are swapped out of band only on the page
// they belong to (not on "Show hidden", which has none).
func (s *server) postAttentionDismissal(w http.ResponseWriter, r *http.Request, m plugin.Manifest, id int64, typ, action string, pre *attentionCounts) {
	ctx := r.Context()
	var err error
	if action == actDismiss {
		var ps []library.Problem
		var row *library.Row
		if ps, row, err = s.libFor(ctx).AttentionOf(ctx, id, ""); err == nil {
			if row == nil {
				s.entryNotFound(w, r)
				return
			}
			// a problem that is gone already is not stored
			if _, still := findProblem(ps, typ); still {
				err = s.libFor(ctx).DismissAttention(ctx, id, typ)
			}
		}
	} else {
		err = s.libFor(ctx).UndismissAttention(ctx, id, typ)
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.attentionResolved(w, r, m, action == actUndismiss && r.PostFormValue("hidden") == "1", pre)
}

func attentionStillText(typ string) string {
	switch typ {
	case library.ProblemRating:
		return "not rated"
	case library.ProblemProgress:
		return "short of the total"
	case library.ProblemCover:
		return "without a cover"
	}
	return "missing"
}

func findProblem(ps []library.Problem, typ string) (library.Problem, bool) {
	i := slices.IndexFunc(ps, func(p library.Problem) bool { return p.Type == typ })
	if i < 0 {
		return library.Problem{}, false
	}
	return ps[i], true
}

// attentionAnswer is the htmx answer to a fix: the row (nil when resolved,
// which removes it) and the counts as out-of-band swaps.
type attentionAnswer struct {
	Row      *attentionRowView
	Counts   attentionCounts
	NoCounts bool // the page shows none ("Show hidden")
}

// currentAttentionCounts reads the plugin's current counts as out-of-band spans.
func (s *server) currentAttentionCounts(r *http.Request, pluginID string) attentionCounts {
	ps, err := s.libFor(r.Context()).Attention(r.Context(), pluginID)
	if err != nil {
		log.Printf("attention counts of %s: %s", logSafe(pluginID), logSafe(err))
	}
	return countProblems(ps)
}

// attentionResolved answers a fix that resolved its problem: the row goes
// away (an empty htmx answer) and the counts update; without htmx the page
// is shown again.
func (s *server) attentionResolved(w http.ResponseWriter, r *http.Request, m plugin.Manifest, hiddenView bool, pre *attentionCounts) {
	if !isPartialRequest(r) {
		to := attentionURL(m.ID)
		if hiddenView {
			to += "?hidden=1"
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
		return
	}
	if hiddenView {
		s.renderPartial(w, "attention", "attention_answer", attentionAnswer{NoCounts: true})
		return
	}
	counts := s.currentAttentionCounts(r, m.ID)
	if attentionStale(pre, counts) {
		attentionReload(w)
		return
	}
	s.renderPartial(w, "attention", "attention_answer", attentionAnswer{Counts: counts})
}

// applyAttention performs one action. It returns the row's note and the
// status of a non-htmx answer; a nil note with a non-OK status means the
// response was written (an internal error).
func (s *server) applyAttention(w http.ResponseWriter, r *http.Request, m plugin.Manifest, k plugin.KindDef, rv attentionRowView, action string) (*attentionNote, int) {
	ctx := r.Context()
	refuse := func(msg string) (*attentionNote, int) {
		return &attentionNote{Text: msg}, http.StatusUnprocessableEntity
	}
	fail := func(err error) (*attentionNote, int) {
		if errors.Is(err, library.ErrInvalid) {
			return refuse(invalidMessage(err))
		}
		if errors.Is(err, library.ErrNoEntry) || errors.Is(err, library.ErrNoRun) {
			return refuse("This entry no longer exists.")
		}
		s.internalError(w, r, err)
		return nil, http.StatusInternalServerError
	}
	e := rv.entry
	switch action {
	case actRate:
		raw := strings.TrimSpace(r.PostFormValue("rating"))
		if raw == "" {
			return refuse("Choose a rating.")
		}
		n, ok := parseWhole(raw, 2)
		if !ok || n > 10 {
			return refuse("Rating must be a whole number from 0 to 10.")
		}
		rating := int(n)
		return failIf(s.libFor(ctx).UpdateRun(ctx, e.RunID, library.RunUpdate{Status: e.Status, Rating: &rating, Review: e.Review, StartedOn: e.StartedOn, FinishedOn: e.FinishedOn}), fail)
	case actProgressToTotal:
		e.Progress = map[string]float64{rv.primary.Key: rv.totalValue}
		return failIf(s.libFor(ctx).UpdateEntry(ctx, e, nil), fail)
	case actTotalToProgress:
		fd, ok := fieldDef(k, rv.primary.TotalField)
		if !ok || !fd.Editable || rv.progressAt <= 0 {
			return refuse("The total cannot be changed here.")
		}
		v := rv.progressAt
		return failIf(s.libFor(ctx).SetItemFields(ctx, rv.rowID, map[string]plugin.FieldValue{fd.Key: {Num: &v}}), fail)
	case actNotCompleted:
		return failIf(s.libFor(ctx).UpdateRun(ctx, e.RunID, library.RunUpdate{Status: library.Active, Rating: e.Rating, Review: e.Review, StartedOn: e.StartedOn}), fail)
	case actFields:
		return s.applyAttentionFields(w, r, k, rv, fail, refuse)
	case actFill:
		return s.applyAttentionFill(w, r, m, k, rv)
	}
	return refuse("Unknown fix.")
}

// failIf maps err through fail; nil is success.
func failIf(err error, fail func(error) (*attentionNote, int)) (*attentionNote, int) {
	if err == nil {
		return nil, http.StatusOK
	}
	return fail(err)
}

// applyAttentionFields stores the posted values of the problem's empty
// fields; blank inputs are skipped.
func (s *server) applyAttentionFields(w http.ResponseWriter, r *http.Request, k plugin.KindDef, rv attentionRowView, fail func(error) (*attentionNote, int), refuse func(string) (*attentionNote, int)) (*attentionNote, int) {
	set := map[string]plugin.FieldValue{}
	for _, key := range rv.problem.Fields {
		fd, ok := fieldDef(k, key)
		if !ok || !fd.Editable {
			continue
		}
		raw := strings.TrimSpace(r.PostFormValue(fieldPrefix + key))
		if raw == "" {
			continue
		}
		v, msg := parseField(k, fd, raw)
		if msg != "" {
			return refuse(msg)
		}
		set[key] = v
	}
	if len(set) == 0 {
		return refuse("Enter a value first.")
	}
	return failIf(s.libFor(r.Context()).SetItemFields(r.Context(), rv.rowID, set), fail)
}

// applyAttentionFill asks the item's source once and applies the fill-only
// rule. The note says what happened when nothing was applied.
func (s *server) applyAttentionFill(w http.ResponseWriter, r *http.Request, m plugin.Manifest, k plugin.KindDef, rv attentionRowView) (*attentionNote, int) {
	busy := &attentionNote{Text: "The source is busy, try again later."}
	it := rv.item
	src := s.source(m.ID, it.Source)
	if it.Source == manualSource || src == nil || !hasSource(m, it.Source) {
		return &attentionNote{Text: "This item has no source to ask."}, http.StatusUnprocessableEntity
	}
	ctx, cancel := context.WithTimeout(r.Context(), attentionFillTimeout)
	defer cancel()
	t := &refreshTarget{man: m, kind: k, item: &it, src: src}
	d, credits, withCredits, err := t.incoming(ctx)
	switch {
	case err == nil:
	case errors.Is(err, plugin.ErrRateLimited), errors.Is(err, plugin.ErrUnavailable), errors.Is(err, context.DeadlineExceeded):
		return busy, http.StatusOK
	case errors.Is(err, plugin.ErrNotConfigured):
		return &attentionNote{Text: sourceMessage(m, it.Source, err), LinkText: "API keys", LinkURL: "/settings/plugins/" + url.PathEscape(m.ID)}, http.StatusOK
	case r.Context().Err() != nil:
		return nil, http.StatusOK
	case errors.Is(err, plugin.ErrNotFound):
		return &attentionNote{Text: "The source has no such item."}, http.StatusOK
	default:
		log.Printf("attention fill %s item %d: %s", logSafe(m.ID), it.ID, logSafe(err))
		return &attentionNote{Text: "The source returned an answer we could not use."}, http.StatusOK
	}
	applied, err := s.libFor(ctx).FillFromSource(ctx, it.ID, d, credits, withCredits)
	switch {
	case errors.Is(err, library.ErrInvalid):
		return &attentionNote{Text: "The source's answer could not be stored."}, http.StatusOK
	case errors.Is(err, library.ErrNoEntry):
		return &attentionNote{Text: "This entry no longer exists."}, http.StatusOK
	case err != nil:
		s.internalError(w, r, err)
		return nil, http.StatusInternalServerError
	}
	if takesRemoteImage(applied, d) {
		s.enqueueCover(r.Context(), m.ID, it.ID)
	}
	if len(applied) == 0 {
		return &attentionNote{Text: "The source has nothing to add."}, http.StatusOK
	}
	return nil, http.StatusOK
}
