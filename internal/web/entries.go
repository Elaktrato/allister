package web

// The generic entry routes, core routes guarded by the plugin of the item
// {id} (itemPluginGuard): POST /list/{id}/increment (+1 on the primary
// progress), GET|POST /list/{id}/edit (the list entry: status, rating,
// dates, notes, the display run's review, progress values and the active
// progress combination among the kind's allowed ones) and POST
// /list/{id}/remove (deletes the item). They never change the item's own
// data; the edit may only switch its active progress combination.

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

// progressKeysField is the edit form field naming the active progress
// combination: the keys of one allowed combination joined by commas.
const progressKeysField = "progress_keys"

// userTagField is the edit form's repeated own-tag input (one name each;
// blank inputs are skipped).
const userTagField = "user_tag"

// blankTagInputs is the number of empty own-tag inputs the dialog offers
// for new names.
const blankTagInputs = 2

// entryDialog is the data of entry_dialog.html.
type entryDialog struct {
	entryValues
	Action, CancelURL, Return, Heading, Submit string
	Statuses                                   []statusOpt
	Progress                                   []progressInput
	// Combos offers the kind's allowed progress combinations (only when
	// there are several); SeveralTracks: the selected one has more than one.
	Combos        []statusOpt
	SeveralTracks bool
	Error         string
	// TagInputs are the values of the own-tag inputs (the entry's names,
	// then blankTagInputs empty ones); TagNames every existing own tag, the
	// inputs' suggestions. TagPreview names the entry's own on one line.
	TagInputs, TagNames []string
	TagPreview          string
	// Ask is set while the dialog asks whether moving a completed run back
	// starts a new run or corrects the current one (see postEdit).
	Ask *runQuestion
	// RemoveURL, RemoveConfirm and RemoveReturn drive the dialog's "Remove
	// from library" form; RemoveReturn is Return, except that the item's
	// own page (which the removal ends) falls back to the plugin's list.
	RemoveURL, RemoveConfirm, RemoveReturn string
}

// runQuestion is the confirm state of the entry dialog: the question and the
// label of the button that starts a new run (run_choice=new). OnlyNew drops
// the "correct" answer: the shown run is an earlier run behind a dropped
// repeat, which only the latest run may leave completed.
type runQuestion struct {
	Completed, Action string
	OnlyNew           bool
	StillAiring       bool // the item has upcoming releases: no new run, only "correct"
}

// runChoiceField is the entry dialog's answer to its question: "new" starts
// the entry again, "correct" changes the completed run in place.
const runChoiceField = "run_choice"

// entryTarget is the item of an entry route with its list row.
type entryTarget struct {
	man  plugin.Manifest
	kind plugin.KindDef
	row  *library.Row
}

// loadEntry loads the list row of the guarded item; an item without an
// entry gets the 404 page.
func (s *server) loadEntry(w http.ResponseWriter, r *http.Request) (*entryTarget, bool) {
	ref := entryOf(r)
	ctx := r.Context()
	m, ok := s.deps.Registry.Manifest(ref.PluginID)
	if !ok {
		s.entryNotFound(w, r)
		return nil, false
	}
	row, err := s.libFor(ctx).Row(ctx, ref.ID, s.titleLang(ctx, m))
	if err != nil {
		s.internalError(w, r, err)
		return nil, false
	}
	if row == nil {
		s.entryNotFound(w, r)
		return nil, false
	}
	k, ok := m.Kind(row.Item.Kind)
	if !ok {
		s.entryNotFound(w, r)
		return nil, false
	}
	return &entryTarget{man: m, kind: k, row: row}, true
}

// done answers a successful change: HX-Redirect with 204 for htmx (a 303
// target would be swapped into the dialog), 303 otherwise.
func (s *server) done(w http.ResponseWriter, r *http.Request, ret string) {
	if isPartialRequest(r) {
		w.Header().Set("HX-Redirect", ret)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, ret, http.StatusSeeOther)
}

// postIncrement adds 1 to the item's primary progress (capped at a known
// total). For htmx it answers the re-rendered row, else 303 to the return
// path. A kind without a primary key, or whose primary key is not active
// for the item, makes it a no-op that answers the unchanged row (the +1
// button is not shown for such rows anyway).
func (s *server) postIncrement(w http.ResponseWriter, r *http.Request) {
	ref := entryOf(r)
	if !parseForm(w, r) {
		return
	}
	ret := returnTarget(r.PostFormValue("return"), ref.PluginID)
	if err := s.libFor(r.Context()).Increment(r.Context(), ref.ID); err != nil {
		if errors.Is(err, library.ErrNoEntry) {
			s.entryNotFound(w, r)
			return
		}
		s.internalError(w, r, err)
		return
	}
	s.answerChange(w, r, ret, true)
}

// entryChanged answers a change made from a list row or card (+1, start
// again): 303 to the return path, for htmx the re-rendered row, or the card
// when the form posted view=cards (with the plugin badge when the return
// path is the home page or a custom list).
func (s *server) entryChanged(w http.ResponseWriter, r *http.Request, ret string) {
	s.answerChange(w, r, ret, false)
}

// answerChange is entryChanged; offerNote adds the +1 answer's link to a
// note on the unit just logged (see noteOffer).
func (s *server) answerChange(w http.ResponseWriter, r *http.Request, ret string, offerNote bool) {
	// the home page and a custom list mix plugins: their cards carry a badge
	mixed := ret == "/" || listReturn(ret)
	if !isPartialRequest(r) {
		http.Redirect(w, r, ret, http.StatusSeeOther)
		return
	}
	t, ok := s.loadEntry(w, r)
	if !ok {
		return
	}
	rvs := []rowView{s.rowView(t.man, *t.row, ret, s.visibleColumns(r.Context(), t.man, t.kind))}
	if err := s.markSeries(r.Context(), t.man, rvs, []library.Row{*t.row}); err != nil {
		s.internalError(w, r, err)
		return
	}
	rv := rvs[0]
	if offerNote {
		rv.NoteURL, rv.NoteLabel = t.noteOffer(ret)
	}
	if mixed {
		rv.BadgeIcon, rv.BadgeLabel = badge(t.man, t.kind)
	}
	if ret == "/" { // an Up next card on the home page
		aired, err := s.libFor(r.Context()).AiredCounts(r.Context(), []int64{t.row.Item.ID}, s.now())
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		applyUpNext(&rv, t.kind, *t.row, aired)
	}
	// a row of the plugin's own list keeps its bulk edit checkbox
	if u, err := url.Parse(ret); err == nil && u.Path == "/"+t.man.ID {
		rv.SelectID = strconv.FormatInt(t.row.Item.ID, 10)
	}
	// a +1 from a card answers the card, one from the table the row
	partial := "list_row"
	if r.PostFormValue("view") == "cards" {
		partial = "list_card"
	}
	s.renderPartial(w, "list", partial, rv)
}

// comboValue encodes a progress combination for the form.
func comboValue(keys []string) string { return strings.Join(keys, ",") }

// comboLabel names a combination by its tracks' labels: "Part + Unit".
func comboLabel(k plugin.KindDef, keys []string) string {
	labels := make([]string, 0, len(keys))
	for _, key := range keys {
		if def, ok := progressDefOf(k, key); ok {
			labels = append(labels, def.Label)
		} else {
			labels = append(labels, key)
		}
	}
	return strings.Join(labels, " + ")
}

// progressText formats a stored progress value as the parser reads it
// back: durations h:mm:ss (plain seconds above the 999:59:59 display cap,
// so they round-trip exactly), everything else a whole number.
func progressText(def plugin.ProgressDef, val float64) string {
	if def.Type == plugin.Duration && val <= maxShownSeconds {
		return fmtDuration(val)
	}
	return fmtNum(max(val, 0))
}

// entryFormValues prefills the edit form from a stored entry and the item's
// stored progress values (active and retained), rating blank when unrated.
func entryFormValues(k plugin.KindDef, e library.Entry, stored map[string]float64) entryValues {
	v := entryValues{Status: string(e.Status), StartedOn: fmtDay(e.StartedOn), FinishedOn: fmtDay(e.FinishedOn),
		Comment: e.Notes, Review: e.Review, Progress: map[string]string{}}
	if e.Rating != nil {
		v.Rating = strconv.Itoa(*e.Rating)
	}
	for key, val := range stored {
		if def, ok := progressDefOf(k, key); ok {
			v.Progress[key] = progressText(def, val)
		}
	}
	return v
}

// combinationTracks are the keys of every track used by one of the kind's
// allowed combinations, in manifest order, each once.
func combinationTracks(k plugin.KindDef) []string {
	var out []string
	for _, def := range k.Progress.Eligible {
		for _, c := range k.Progress.Combinations {
			if slices.Contains(c, def.Key) {
				out = append(out, def.Key)
				break
			}
		}
	}
	return out
}

// dialog builds the edit dialog of t from the values v for the combination
// keys (the active one, or the one just posted). A kind with several allowed
// combinations gets an input for EVERY track of its combinations, so a
// switch and the new track's value fit in one save: tracks outside keys are
// hidden until the selector picks them (without JavaScript they show and name
// a combination that uses them) and hold their stored (retained) value, never a typed one (those are ignored on save).
func (t *entryTarget) dialog(v entryValues, keys []string, ret string, stored map[string]float64) entryDialog {
	k := t.kind
	d := entryDialog{entryValues: v, Action: "/list/" + strconv.FormatInt(t.row.Item.ID, 10) + "/edit",
		CancelURL: ret, Return: ret, Heading: "Edit list entry", Submit: "Save",
		RemoveURL:     "/list/" + strconv.FormatInt(t.row.Item.ID, 10) + "/remove",
		RemoveConfirm: removeConfirm(k), RemoveReturn: t.removeReturn(ret)}
	for _, st := range library.Statuses() {
		d.Statuses = append(d.Statuses, statusOpt{Value: string(st), Label: statusLabel(k, st), Selected: string(st) == v.Status})
	}
	shown := keys
	if len(k.Progress.Combinations) > 1 {
		shown = combinationTracks(k)
	}
	values := map[string]string{}
	for _, key := range shown {
		if slices.Contains(keys, key) {
			values[key] = v.Progress[key]
		} else if val, ok := stored[key]; ok {
			def, _ := progressDefOf(k, key)
			values[key] = progressText(def, val)
		}
	}
	d.Progress = progressInputs(k, progressContext{Keys: shown, Fields: t.row.Item.Fields}, values)
	for i := range d.Progress {
		key := strings.TrimPrefix(d.Progress[i].Name, progressField)
		if slices.Contains(keys, key) {
			continue
		}
		d.Progress[i].Inactive = true
		for _, c := range k.Progress.Combinations {
			if slices.Contains(c, key) {
				d.Progress[i].Hint = "used when tracking " + comboLabel(k, c)
				break
			}
		}
	}
	if len(k.Progress.Combinations) > 1 {
		d.SeveralTracks = len(keys) > 1
		cur := library.CombinationIndex(k, keys)
		for i, c := range k.Progress.Combinations {
			d.Combos = append(d.Combos, statusOpt{Value: comboValue(c), Label: comboLabel(k, c), Selected: i == cur})
		}
	}
	return d
}

// removeConfirm is the question asked before an entry of kind k is removed.
func removeConfirm(k plugin.KindDef) string {
	return "Remove this " + lowerFirst(k.Label) + " and all its saved details from your list?"
}

// removeReturn is where removing t's entry returns to: ret, unless ret is
// the item's own page, which then shows the plugin's list of its kind.
func (t *entryTarget) removeReturn(ret string) string {
	path, _, _ := strings.Cut(ret, "?")
	it := t.row.Item
	if path != itemPath(t.man.ID, it.Source, it.SourceID) {
		return ret
	}
	if len(t.man.Kinds) > 1 {
		return "/" + t.man.ID + "?" + url.Values{"kind": {it.Kind}}.Encode()
	}
	return "/" + t.man.ID
}

// editResponse writes the edit dialog (htmx) or the full list page of the
// item's plugin with the dialog open (no JavaScript). The list shown is the
// one the return path names (its kind, status and page), else the first
// page of the item's kind.
func (s *server) editResponse(w http.ResponseWriter, r *http.Request, t *entryTarget, d entryDialog, code int) {
	tags, err := s.libFor(r.Context()).UserTags(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	for _, tg := range tags {
		d.TagNames = append(d.TagNames, tg.Name)
	}
	for _, name := range d.UserTags {
		if strings.TrimSpace(name) != "" {
			d.TagInputs = append(d.TagInputs, name)
		}
	}
	d.TagPreview = strings.Join(d.TagInputs, ", ")
	d.TagInputs = append(d.TagInputs, make([]string, blankTagInputs)...)
	if isPartialRequest(r) {
		s.renderPartialStatus(w, code, "list", "entry_dialog", d)
		return
	}
	lq := listQuery{Kind: t.kind.Key, Page: 1}
	if u, err := url.Parse(d.Return); err == nil && u.Path == "/"+t.man.ID {
		lq = parseListQuery(t.man, u.Query())
	}
	s.showList(w, r, t.man, lq, &d, code)
}

func (s *server) getEdit(w http.ResponseWriter, r *http.Request) {
	t, ok := s.loadEntry(w, r)
	if !ok {
		return
	}
	stored, err := s.libFor(r.Context()).StoredProgress(r.Context(), t.row.Item.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	ret := returnTarget(r.URL.Query().Get("return"), t.man.ID)
	v := entryFormValues(t.kind, t.row.Entry, stored)
	v.UserTags = t.row.UserTags
	d := t.dialog(v, t.row.Item.ProgressKeys, ret, stored)
	s.editResponse(w, r, t, d, http.StatusOK)
}

// postRemove deletes the item with everything attached to it (entry,
// progress, titles, credit links); people and image files stay.
func (s *server) postRemove(w http.ResponseWriter, r *http.Request) {
	ref := entryOf(r)
	if !parseForm(w, r) {
		return
	}
	if err := s.libFor(r.Context()).DeleteItem(r.Context(), ref.ID); err != nil {
		if errors.Is(err, library.ErrNoEntry) {
			s.entryNotFound(w, r)
			return
		}
		s.internalError(w, r, err)
		return
	}
	s.done(w, r, returnTarget(r.PostFormValue("return"), ref.PluginID))
}

// newRunEntry is what the entry dialog's "start again instead" writes to the
// new run: the posted status, rating and notes, and of the dates, the
// review and the progress only what the dialog CHANGED against the
// completed run (posted e against the display run old). Unchanged values are
// the completed run's and stay there: the new run keeps its own start
// (today), no finish, no review and no progress.
func newRunEntry(old library.Entry, e library.Entry, today time.Time) library.Entry {
	started := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
	if fmtDay(e.StartedOn) == fmtDay(old.StartedOn) {
		e.StartedOn = &started
	}
	if fmtDay(e.FinishedOn) == fmtDay(old.FinishedOn) {
		e.FinishedOn = nil
	}
	if e.Review == old.Review {
		e.Review = ""
	}
	progress := map[string]float64{}
	for key, val := range e.Progress {
		if prev, ok := old.Progress[key]; !ok || prev != val {
			progress[key] = val
		}
	}
	e.Progress = progress
	return e
}

// startAgainWith starts the entry again (a new run, today) and writes the
// edit e to it. answered reports that the response is written; otherwise msg is a
// user-facing refusal for the dialog. e was validated against the item
// first, so the update after the start only fails on a race (another tab);
// then the new run is deleted again.
func (s *server) startAgainWith(w http.ResponseWriter, r *http.Request, e *entryEdit) (msg string, answered bool) {
	ctx := r.Context()
	run, err := s.libFor(ctx).StartRun(ctx, e.entry.ItemID, e.today)
	switch {
	case errors.Is(err, library.ErrNoEntry):
		s.entryNotFound(w, r)
		return "", true
	case errors.Is(err, library.ErrInvalid):
		return invalidMessage(err), false
	case err != nil:
		s.internalError(w, r, err)
		return "", true
	}
	if uerr := s.writeEdit(ctx, e); uerr != nil {
		if derr := s.libFor(ctx).DeleteRun(ctx, run.ID); derr != nil {
			s.internalError(w, r, errors.Join(uerr, derr))
			return "", true
		}
		if errors.Is(uerr, library.ErrInvalid) {
			return invalidMessage(uerr), false
		}
		s.internalError(w, r, uerr)
		return "", true
	}
	s.done(w, r, e.ret)
	return "", true
}
