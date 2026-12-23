package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

// KindRefreshItem is the job kind handled by RefreshItem: one item of a
// bulk "Update from source" run (library.StartRefreshRun).
const KindRefreshItem = library.RefreshJobKind

// RefreshPayload is the payload of a refresh_item job. PluginID names the
// item's plugin: the queue pauses the job while the plugin is disabled
// (WithPluginGate).
type RefreshPayload struct {
	UserID   int64  `json:"user_id"`
	RunID    int64  `json:"run_id"`
	ItemID   int64  `json:"item_id"`
	PluginID string `json:"plugin_id"`
}

// RefreshJobFor returns the kind and payload of the refresh_item job of
// user userID's item itemID of the plugin in run runID.
func RefreshJobFor(userID int64, pluginID string, runID int64) func(itemID int64) (kind string, payload any) {
	return func(itemID int64) (string, any) {
		return KindRefreshItem, RefreshPayload{UserID: userID, RunID: runID, ItemID: itemID, PluginID: pluginID}
	}
}

// RefreshItem returns the handler of refresh_item jobs. It asks the item's
// source (Details, and People when the item's kind has a people section),
// fills the item without changing a stored value (library.FillFromSource)
// and records the item in its run: "updated" when something was written,
// "unchanged" when nothing was new (or the item is gone), "failed" with its
// title when the source does not know it (ErrNotFound), answered with
// unusable data (ErrBadResponse, or values the library refuses) or the item
// has no source to ask. Rate limits and unavailability retry later
// (ErrRetryLater). ErrNotConfigured records the item failed and stops the
// run (reason library.RefreshStoppedCredential), which finishes it at once
// with the items not asked counted as failed; every later job of a
// finished or stopped run returns without asking the source or counting.
// A People answer
// other than a rate limit, unavailability or a missing credential fills
// without credits. When the fill wrote a cover, banner or trailer whose
// stored image is a remote URL, enqueueSync is asked to download it (the
// plugin's cover-only sync of the same user); its failure is logged. The
// job works on the payload's user's library, so another user's run or item
// reads as gone; a payload without a user fails at once.
func RefreshItem(deps SyncDeps, enqueueSync func(ctx context.Context, userID int64, pluginID string, itemID int64) error) Handler {
	return endIfUserGone(deps.Library, refreshItem(deps, enqueueSync))
}

// refreshItem is RefreshItem without the end for a deleted user.
func refreshItem(deps SyncDeps, enqueueSync func(ctx context.Context, userID int64, pluginID string, itemID int64) error) Handler {
	return func(ctx context.Context, raw json.RawMessage) error {
		var p RefreshPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return fmt.Errorf("refresh item: bad payload: %w: %w", err, ErrPermanent)
		}
		if err := checkUser(fmt.Sprintf("refresh item %d", p.ItemID), p.UserID); err != nil {
			return err
		}
		lib := deps.Library.For(p.UserID)
		run, err := lib.RefreshRunByID(ctx, p.RunID)
		if err != nil {
			return fmt.Errorf("refresh item %d: %w", p.ItemID, err)
		}
		if run == nil || run.FinishedAt != nil || run.Stopped != "" {
			// gone, or finished (stopped) before this job: the run counted
			// its item already, so neither ask the source nor count
			return nil
		}
		r := &itemRefresh{deps: deps, enqueueSync: enqueueSync, lib: lib, job: p}
		if err := r.run(ctx); !errors.Is(err, errRecorded) {
			return err
		}
		return nil
	}
}

// errRecorded ends an item's refresh early: its outcome is recorded in the
// run, so the job is done.
var errRecorded = errors.New("item recorded")

// itemRefresh is the refresh of one item of a run.
type itemRefresh struct {
	deps        SyncDeps
	enqueueSync func(ctx context.Context, userID int64, pluginID string, itemID int64) error
	lib         *library.Library
	job         RefreshPayload

	// set by load
	it    *library.Item
	kind  plugin.KindDef
	title string // names the item in the run's failures
}

// run refreshes the item and records its outcome (errRecorded when a step
// recorded it early).
func (r *itemRefresh) run(ctx context.Context) error {
	if err := r.load(ctx); err != nil {
		return err
	}
	src := r.source()
	if src == nil {
		return r.end(ctx, library.RefreshFailed, r.title)
	}
	data, err := r.details(ctx, src)
	if err != nil {
		return err
	}
	credits, withCredits, err := r.credits(ctx, src)
	if err != nil {
		return err
	}
	applied, err := r.lib.FillFromSource(ctx, r.it.ID, data, credits, withCredits)
	switch {
	case errors.Is(err, library.ErrNoEntry):
		return r.end(ctx, library.RefreshUnchanged, "")
	case errors.Is(err, library.ErrInvalid):
		log.Printf("refresh item %d: %v", r.it.ID, err)
		return r.end(ctx, library.RefreshFailed, r.title)
	case err != nil:
		return r.wrap(err)
	case len(applied) == 0:
		return r.end(ctx, library.RefreshUnchanged, "")
	}
	if err := r.record(ctx, library.RefreshUpdated, ""); err != nil {
		return err
	}
	r.syncImages(ctx, applied)
	return nil
}

// load reads the item, its kind and its title.
func (r *itemRefresh) load(ctx context.Context) error {
	it, err := r.lib.Item(ctx, r.job.ItemID)
	if err != nil {
		return r.wrap(err)
	}
	if it == nil {
		return r.end(ctx, library.RefreshUnchanged, "") // deleted meanwhile
	}
	r.it = it
	m, _ := r.deps.Registry.Manifest(it.PluginID)
	if i := slices.IndexFunc(m.Kinds, func(k plugin.KindDef) bool { return k.Key == it.Kind }); i >= 0 {
		r.kind = m.Kinds[i]
	}
	r.title = library.ResolveTitle(it.Titles, "", r.kind.TitleFallback)
	if r.title == "" && len(it.Titles) > 0 {
		r.title = it.Titles[0].Text
	}
	return nil
}

// source is the item's source, or nil when there is none to ask: a manual
// item, a job that names another plugin, or a source no longer provided.
func (r *itemRefresh) source() plugin.Source {
	if r.it.PluginID != r.job.PluginID || r.it.Source == manualSource {
		return nil
	}
	pl, ok := r.deps.Registry.Get(r.it.PluginID)
	if !ok {
		return nil
	}
	return pl.Source(r.it.Source)
}

// details asks the source for the item's data.
func (r *itemRefresh) details(ctx context.Context, src plugin.Source) (plugin.ItemData, error) {
	d, err := src.Details(ctx, r.it.Kind, r.it.SourceID)
	if err == nil {
		return d, nil
	}
	if terr := r.sourceTrouble(ctx, "details", err); terr != nil {
		return plugin.ItemData{}, terr
	}
	if errors.Is(err, plugin.ErrNotFound) || errors.Is(err, plugin.ErrBadResponse) {
		return plugin.ItemData{}, r.end(ctx, library.RefreshFailed, r.title)
	}
	return plugin.ItemData{}, r.wrap(fmt.Errorf("details: %w", err))
}

// credits asks the source for the item's credits when its kind shows people.
// known is false when there are none to fill in.
func (r *itemRefresh) credits(ctx context.Context, src plugin.Source) (credits []plugin.Credit, known bool, err error) {
	if !slices.ContainsFunc(r.kind.Sections, func(s plugin.SectionDef) bool { return s.Type == plugin.SectionPeople }) {
		return nil, false, nil
	}
	credits, err = src.People(ctx, r.it.Kind, r.it.SourceID)
	if err == nil {
		return credits, true, nil
	}
	if terr := r.sourceTrouble(ctx, "people", err); terr != nil {
		return nil, false, terr
	}
	// unknown or unusable credits: fill the rest without them
	log.Printf("refresh item %d: people: %v", r.it.ID, err)
	return nil, false, nil
}

// sourceTrouble handles an error of the source that is not about the item:
// it asks for a later retry, or records the item failed and stops the run
// when the source needs its credential. It returns nil for any other error.
func (r *itemRefresh) sourceTrouble(ctx context.Context, op string, err error) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, plugin.ErrRateLimited), errors.Is(err, plugin.ErrUnavailable):
		return r.wrap(fmt.Errorf("%s: %w: %w", op, err, ErrRetryLater))
	case errors.Is(err, plugin.ErrNotConfigured):
		// counted first, so the stop keeps its title
		if err := r.record(ctx, library.RefreshFailed, r.title); err != nil {
			return err
		}
		if err := r.lib.StopRefreshRun(ctx, r.job.RunID, library.RefreshStoppedCredential); err != nil {
			return r.wrap(err)
		}
		return errRecorded
	}
	return nil
}

// syncImages enqueues the download of the remote images the fill wrote. The
// item is counted already, so a failed enqueue is only logged: it must not
// count the item again.
func (r *itemRefresh) syncImages(ctx context.Context, applied []string) {
	if r.enqueueSync == nil || !tookRemoteImage(ctx, r.lib, r.it.ID, applied) {
		return
	}
	if err := r.enqueueSync(ctx, r.job.UserID, r.it.PluginID, r.it.ID); err != nil {
		log.Printf("refresh item %d: image sync: %v", r.it.ID, err)
	}
}

// record counts the item in its run.
func (r *itemRefresh) record(ctx context.Context, outcome, title string) error {
	if err := r.lib.RecordRefresh(ctx, r.job.RunID, outcome, title); err != nil {
		return r.wrap(err)
	}
	return nil
}

// end records the item and ends its refresh.
func (r *itemRefresh) end(ctx context.Context, outcome, title string) error {
	if err := r.record(ctx, outcome, title); err != nil {
		return err
	}
	return errRecorded
}

func (r *itemRefresh) wrap(err error) error {
	return fmt.Errorf("refresh item %d: %w", r.job.ItemID, err)
}

// tookRemoteImage reports whether applied wrote the cover, the banner or
// the trailer and the item now stores that image as a remote URL.
func tookRemoteImage(ctx context.Context, lib *library.Library, itemID int64, applied []string) bool {
	it, err := lib.Item(ctx, itemID)
	if err != nil || it == nil {
		return false
	}
	for _, k := range applied {
		switch {
		case k == "cover" && isRemote(it.CoverPath),
			k == "banner" && isRemote(it.BannerPath),
			k == "trailer" && it.Trailer != nil && isRemote(it.Trailer.ThumbnailURL):
			return true
		}
	}
	return false
}
