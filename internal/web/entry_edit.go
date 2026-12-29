package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/allister/allister/internal/library"
)

// entryEdit is one save of the entry dialog on its way from the form to the
// library.
type entryEdit struct {
	*entryTarget
	ret    string
	stored map[string]float64 // the item's stored progress, for the dialog

	keys    []string // the target combination
	change  []string // the combination to write; nil keeps the active one
	cleared []string // tracks of keys posted blank
	values  entryValues
	entry   library.Entry
	// tags are the own tags; a form without their inputs (an older page)
	// keeps them (tagsPosted false).
	tags       []string
	tagsPosted bool

	// movesBack: the save takes a completed run back to an unfinished
	// status. That asks first (choice): start a new run ("new"), or correct
	// this one ("correct"). pastRun: the shown run is not the latest one.
	movesBack, pastRun bool
	choice             string
	today              time.Time // a new run's start, in the configured time zone
}

// startsNew reports whether the changes go to a new run.
func (e *entryEdit) startsNew() bool { return e.movesBack && e.choice == "new" }

// asks reports whether the run question is still open.
func (e *entryEdit) asks() bool { return e.movesBack && e.choice != "new" && e.choice != "correct" }

// finishes reports whether a completed save may fill the progress: the entry
// becomes completed, or none of its target tracks has any progress yet (it
// was completed before without any, or switched to another track). A
// completed entry with progress keeps it.
func (e *entryEdit) finishes() bool {
	if e.row.Entry.Status != library.Completed {
		return true
	}
	return !slices.ContainsFunc(e.keys, func(key string) bool { return e.stored[key] > 0 })
}

// dialog is the edit dialog with the posted values.
func (e *entryEdit) dialog() entryDialog {
	return e.entryTarget.dialog(e.values, e.keys, e.ret, e.stored)
}

// postEdit validates the whole form before anything is written:
//   - progress_keys must name one of the kind's allowed combinations (absent
//     keeps the active one); that is the TARGET combination;
//   - inputs of the kind's tracks outside the target are ignored (not even
//     parsed): their stored values stay as they are;
//   - an input of a target track that is posted BLANK clears it to 0 (a
//     field that is not posted at all keeps its value), in the same write;
//   - completing the entry fills the target tracks with a known total, unless
//     a progress value was changed in the form (fillCompleted);
//   - the target values are checked against the item's totals and
//     library.UpdateEntry switches the combination and writes the entry in
//     one transaction.
//
// The save is last-write-wins: the dialog posts the values it loaded, so a
// +1 made meanwhile (another tab) is overwritten by the posted value.
func (s *server) postEdit(w http.ResponseWriter, r *http.Request) {
	if !parseTextForm(w, r) {
		return
	}
	t, ok := s.loadEntry(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	stored, err := s.libFor(ctx).StoredProgress(ctx, t.row.Item.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	e := &entryEdit{entryTarget: t, ret: returnTarget(r.PostFormValue("return"), t.man.ID), stored: stored}
	msg := s.readEdit(e, r)
	if err := s.readRunChoice(e, r); err != nil {
		s.internalError(w, r, err)
		return
	}
	if msg == "" {
		msg = s.checkEdit(ctx, e)
	}
	if msg == "" && e.asks() {
		s.askRunChoice(w, r, e)
		return
	}
	if msg == "" {
		var answered bool
		if msg, answered = s.saveEdit(w, r, e); answered {
			return
		}
	}
	d := e.dialog()
	d.Error = msg
	s.editResponse(w, r, t, d, http.StatusUnprocessableEntity)
}

// readEdit reads the posted form into e. msg is a user-facing refusal, ""
// when every field is acceptable on its own.
func (s *server) readEdit(e *entryEdit, r *http.Request) (msg string) {
	msg = e.readCombination(r)
	e.readCleared(r)
	var refused string
	e.values, e.entry, refused = s.parseEntryForm(e.kind, e.keys, r)
	if msg == "" {
		msg = refused
	}
	if _, posted := r.PostForm["review"]; !posted {
		// a form without the review field (an older page) keeps the review
		e.values.Review, e.entry.Review = e.row.Entry.Review, e.row.Entry.Review
	}
	e.values.UserTags = e.row.UserTags
	if e.tags, e.tagsPosted = r.PostForm[userTagField]; e.tagsPosted {
		e.values.UserTags = e.tags
	}
	return msg
}

// readCombination reads the target combination of progress keys.
func (e *entryEdit) readCombination(r *http.Request) (msg string) {
	e.keys = e.row.Item.ProgressKeys
	raw := strings.TrimSpace(r.PostFormValue(progressKeysField))
	if raw == "" {
		return ""
	}
	i := library.CombinationIndex(e.kind, strings.Split(raw, ","))
	if i < 0 {
		return "Please choose one of the offered progress combinations."
	}
	e.keys = slices.Clone(e.kind.Progress.Combinations[i])
	e.change = e.keys // UpdateEntry leaves an unchanged combination alone
	return ""
}

// readCleared notes the target tracks posted blank and drops the inputs of
// the tracks outside the target from the form.
func (e *entryEdit) readCleared(r *http.Request) {
	for _, def := range e.kind.Progress.Eligible {
		name := progressField + def.Key
		vals, posted := r.PostForm[name]
		switch {
		case !slices.Contains(e.keys, def.Key):
			delete(r.PostForm, name)
		case posted && len(vals) > 0 && strings.TrimSpace(vals[0]) == "":
			e.cleared = append(e.cleared, def.Key)
		}
	}
}

// readRunChoice finds out whether the save moves a completed run back, and
// what the user answered to the question that asks about it.
func (s *server) readRunChoice(e *entryEdit, r *http.Request) error {
	e.choice = r.PostFormValue(runChoiceField)
	e.movesBack = e.row.Entry.Status == library.Completed && e.entry.Status != library.Completed && e.entry.Status != library.Dropped
	if !e.movesBack {
		return nil
	}
	ctx := r.Context()
	runs, err := s.libFor(ctx).Runs(ctx, e.row.Item.ID)
	if err != nil {
		return err
	}
	e.pastRun = len(runs) > 0 && runs[0].Number != e.row.Entry.RunNumber
	if e.startsNew() {
		e.today = s.now().In(s.location(ctx))
	}
	return nil
}

// checkEdit completes the entry to write and validates it against the item.
// For a new run that is the new run's entry: the dialog's changes go there.
func (s *server) checkEdit(ctx context.Context, e *entryEdit) (msg string) {
	if e.pastRun && e.choice == "correct" {
		// a forged answer the question never offered: refused before
		// anything is written
		return "This is an earlier run behind a dropped repeat: it can only be completed or dropped. Start it again instead."
	}
	for _, key := range e.cleared {
		if _, typed := e.entry.Progress[key]; !typed {
			e.entry.Progress[key] = 0
		}
	}
	if e.startsNew() {
		e.entry = newRunEntry(e.row.Entry, e.entry, e.today)
	}
	pc := progressContext{Keys: e.keys, Fields: e.row.Item.Fields}
	if e.finishes() {
		fillCompleted(e.kind, pc, &e.entry, e.stored)
	}
	if msg := s.validateAgainstItem(ctx, e.kind, pc, e.entry); msg != "" {
		return msg
	}
	if e.tagsPosted {
		if err := library.CheckEntryTags(e.tags); err != nil {
			return invalidMessage(err)
		}
	}
	return ""
}

// askRunChoice shows the dialog again with the run question; nothing is
// written.
func (s *server) askRunChoice(w http.ResponseWriter, r *http.Request, e *entryEdit) {
	ctx := r.Context()
	d := e.dialog()
	airing, err := s.libFor(ctx).StillAiring(ctx, e.row.Item.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	d.Ask = &runQuestion{Completed: statusLabel(e.kind, library.Completed), Action: e.kind.RepeatAction(), OnlyNew: e.pastRun, StillAiring: airing}
	s.editResponse(w, r, e.entryTarget, d, http.StatusOK)
}

// saveEdit writes the validated edit. answered reports that the response is
// written; otherwise msg is a user-facing refusal for the dialog.
func (s *server) saveEdit(w http.ResponseWriter, r *http.Request, e *entryEdit) (msg string, answered bool) {
	ctx := r.Context()
	e.entry.ItemID = e.row.Item.ID
	if e.startsNew() {
		return s.startAgainWith(w, r, e)
	}
	if err := s.writeEdit(ctx, e); err != nil {
		return s.saveRefused(w, r, err)
	}
	s.done(w, r, e.ret)
	return "", true
}

// writeEdit writes the entry with its own tags, when the form posted them,
// in one transaction.
func (s *server) writeEdit(ctx context.Context, e *entryEdit) error {
	if e.tagsPosted {
		return s.libFor(ctx).UpdateEntryTags(ctx, e.entry, e.change, e.tags)
	}
	return s.libFor(ctx).UpdateEntry(ctx, e.entry, e.change)
}

// saveRefused handles a failed write of the dialog: a refusal of the library
// is msg, everything else is answered with its error page.
func (s *server) saveRefused(w http.ResponseWriter, r *http.Request, err error) (msg string, answered bool) {
	switch {
	case errors.Is(err, library.ErrNoEntry):
		s.entryNotFound(w, r)
	case errors.Is(err, library.ErrInvalid):
		return invalidMessage(err), false
	default:
		s.internalError(w, r, err)
	}
	return "", true
}
