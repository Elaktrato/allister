package backup

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/allister/allister/internal/library"
)

// A replace restore (Options.Replace) makes the library the backup's:
// inside one database transaction (library.InTransaction) it deletes the
// library (library.WipeForReplace: items with entries, runs, notes, own
// tags and events, series, custom lists, aliases, dismissed duplicates and problems, the
// progress-upgrade record), restores the backup as a merge restore would
// into an empty library, and records every installed progress upgrade as
// applied. The transaction is committed only when the whole backup.json was
// read and every item restored: a damaged or oversized backup.json, an item
// that is not valid or belongs to a plugin that is not installed, a refused
// header, a database or cover error, or a cancelled ctx roll everything back
// (nothing was changed). Afterwards the General settings the backup carries
// (time zone, list paging) overwrite the stored ones and the created items
// are queued for their sync. Kept as they are: every other setting (source
// credentials, plugin settings, appearance and fonts; the appearance member
// is not read), the jobs, the import history and every image file (a file
// stored for the backup stays on disk too when the replace rolls back; the
// image cleanup removes unused files).

// queuedSync is a created item whose sync a replace queues after its commit.
type queuedSync struct {
	itemID   int64
	pluginID string
}

// maxNamedRefusals is how many items a refused replace names.
const maxNamedRefusals = 3

// nothingChanged ends the message of every refused or failed replace.
const nothingChanged = "Nothing was changed."

// replace runs a replace restore of the opened archive.
func (rs *restorer) replace(ctx context.Context, jsonFile *zip.File) (*Report, error) {
	lib := rs.opts.Library
	err := lib.InTransaction(ctx, func(tx *library.Library) error {
		rs.opts.Library = tx
		if err := tx.WipeForReplace(ctx); err != nil {
			return err
		}
		if err := rs.run(ctx, jsonFile); err != nil && !errors.Is(err, errStopped) {
			return err
		}
		if err := rs.refusal(); err != nil {
			return err
		}
		return tx.RecordRestoredUpgrades(ctx)
	})
	rs.opts.Library = lib
	var rej *RejectError
	switch {
	case errors.As(err, &rej):
		return rs.rep, replaceRefused(rej)
	case err != nil:
		return rs.rep, fmt.Errorf("replace restore rolled back: %w", err)
	}
	rs.applyGeneral(ctx)
	if rs.opts.Enqueue != nil {
		for _, q := range rs.queued {
			rs.opts.Enqueue(ctx, q.itemID, q.pluginID)
		}
	}
	return rs.rep, nil
}

// replaceRefused is the refusal of a replace: the reason and that nothing
// was changed.
func replaceRefused(rej *RejectError) error {
	msg := strings.TrimSpace(rej.Msg)
	if !strings.HasSuffix(msg, ".") {
		msg += "."
	}
	return &RejectError{Msg: msg + " " + nothingChanged}
}

// refusal is the RejectError of a backup that did not restore completely.
func (rs *restorer) refusal() error {
	if rs.rep.Aborted != "" {
		return reject("The backup cannot be restored: %s", rs.rep.Aborted)
	}
	n := rs.rep.Failed + rs.rep.UnknownPlugin
	if n == 0 {
		return nil
	}
	var named []string
	for _, r := range append(append([]Row(nil), rs.rep.FailedRows...), rs.rep.UnknownRows...) {
		if len(named) == maxNamedRefusals {
			break
		}
		label := fmt.Sprintf("item %d", r.Index)
		if r.Title != "" {
			label += " " + r.Title
		}
		named = append(named, label+": "+r.Reason)
	}
	more := ""
	if n > len(named) {
		more = fmt.Sprintf("; and %d more", n-len(named))
	}
	return reject("%d item(s) of the backup cannot be restored (%s%s)", n, strings.Join(named, "; "), more)
}

// applyGeneral stores the General settings the backup carries, overwriting
// the current ones; a value that is not valid is a note.
func (rs *restorer) applyGeneral(ctx context.Context) {
	if v := rs.general.TimeZone; v != "" && rs.opts.TimeZone != nil {
		if err := rs.opts.TimeZone.SetTimeZone(ctx, v); err != nil {
			rs.note("The time zone of the backup was not restored: %s is not a time zone.", clip(v, 60))
		} else {
			rs.note("Time zone restored.")
		}
	}
	if v := rs.general.ListPaging; v != "" && rs.opts.ListPaging != nil {
		if err := rs.opts.ListPaging.SetListPaging(ctx, v); err != nil {
			rs.note("The Lists setting of the backup was not restored: %s is not a list paging.", clip(v, 60))
		} else {
			rs.note("Lists setting restored.")
		}
	}
}
