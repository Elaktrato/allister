package jobs

// The refresh_totals job keeps an ongoing item (library.Ongoing) up to date:
// it asks the source for the item's totals once a day, so an entry that is
// caught up gets something next again when a new unit is announced.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

// KindRefreshTotals is the job kind handled by RefreshTotals.
const KindRefreshTotals = "refresh_totals"

// TotalsPayload is the payload of a refresh_totals job. The queue pauses the
// job while the user has the plugin disabled (WithPluginGate).
type TotalsPayload struct {
	UserID   int64  `json:"user_id"`
	ItemID   int64  `json:"item_id"`
	PluginID string `json:"plugin_id"`
}

// RefreshTotals returns the handler of refresh_totals jobs: it asks the
// item's source (Details) and raises the item's totals
// (library.RaiseTotals) and its group counts (library.SaveGroups). Only an active entry of an ongoing item is asked.
// Rate limits and outages retry later. Every other trouble of the source
// ends the job as done, because the next day asks again.
func RefreshTotals(deps SyncDeps) Handler {
	return endIfUserGone(deps.Library, func(ctx context.Context, raw json.RawMessage) error {
		var p TotalsPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return fmt.Errorf("refresh totals: bad payload: %w: %w", err, ErrPermanent)
		}
		what := fmt.Sprintf("refresh totals of item %d", p.ItemID)
		if err := checkUser(what, p.UserID); err != nil {
			return err
		}
		if err := refreshTotals(ctx, deps, p); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		return nil
	})
}

func refreshTotals(ctx context.Context, deps SyncDeps, p TotalsPayload) error {
	lib := deps.Library.For(p.UserID)
	it, err := lib.Item(ctx, p.ItemID)
	if err != nil || it == nil || it.PluginID != p.PluginID {
		return err // without an error the item is gone: nothing to ask
	}
	en, err := lib.Entry(ctx, it.ID)
	if err != nil {
		return err
	}
	m, _ := deps.Registry.Manifest(it.PluginID)
	kind, _ := m.Kind(it.Kind)
	pl, ok := deps.Registry.Get(it.PluginID)
	if !ok || en == nil || en.Status != library.Active || !library.Ongoing(kind, it) {
		return nil
	}
	src := pl.Source(it.Source)
	if src == nil {
		return nil
	}
	data, err := src.Details(ctx, it.Kind, it.SourceID)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, plugin.ErrNotConfigured):
		return nil
	case (errors.Is(err, plugin.ErrRateLimited) || errors.Is(err, plugin.ErrUnavailable)) && !lastRun(ctx):
		return fmt.Errorf("details: %w: %w", err, ErrRetryLater)
	case err != nil:
		log.Printf("refresh totals of item %d: %v", it.ID, err)
		return nil
	}
	if _, err = lib.RaiseTotals(ctx, it.ID, data); err == nil && len(data.Groups) > 0 {
		err = lib.SaveGroups(ctx, it.ID, data.Groups, time.Now())
	}
	switch {
	case errors.Is(err, library.ErrNoEntry):
		return nil // deleted meanwhile
	case errors.Is(err, library.ErrInvalid):
		log.Printf("refresh totals of item %d: %v", it.ID, err)
		return nil
	}
	return err
}

// EnqueueOngoingTotals enqueues one refresh_totals job for every active
// entry of an ongoing item, of any user, that was not asked since olderThan
// (library.Library.OngoingEntries). The jobs run spacing apart from start, so
// a large library does not flood its sources. It reports how many jobs it
// enqueued. An item with a pending job is skipped.
func (q *Queue) EnqueueOngoingTotals(ctx context.Context, store *library.Store, olderThan, start time.Time, spacing time.Duration) (int, error) {
	users, err := store.UserIDs(ctx)
	if err != nil {
		return 0, fmt.Errorf("ongoing totals: %w", err)
	}
	n := 0
	for _, uid := range users {
		due, err := store.For(uid).OngoingEntries(ctx, olderThan, KindRefreshTotals)
		if err != nil {
			return n, fmt.Errorf("ongoing totals: %w", err)
		}
		for _, d := range due {
			at := start.Add(time.Duration(n) * spacing)
			if err := q.EnqueueAt(ctx, KindRefreshTotals, TotalsPayload{UserID: uid, ItemID: d.ItemID, PluginID: d.PluginID}, at); err != nil {
				return n, fmt.Errorf("ongoing totals: %w", err)
			}
			n++
		}
	}
	return n, nil
}
