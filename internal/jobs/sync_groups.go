package jobs

// The sync_groups job asks an item's source how many units each of its
// groups has (plugin.ItemData.Groups) and stores the answer. It fills the
// items saved before the counts were stored, once. New items bring their
// counts along, and refresh_totals keeps those of ongoing items current.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

// KindSyncGroups is the job kind handled by SyncGroups.
const KindSyncGroups = "sync_groups"

// SyncGroupsPayload is the payload of a sync_groups job.
type SyncGroupsPayload struct {
	UserID   int64  `json:"user_id"`
	ItemID   int64  `json:"item_id"`
	PluginID string `json:"plugin_id"`
}

// SyncGroups returns the handler of sync_groups jobs. It asks the item's
// source for its details once and takes only the groups from the answer
// (library.SaveGroups). Rate limits and unavailability retry later. An
// unknown item and an unusable answer count as asked. A missing credential
// does not, so the item is asked again once there is one. A gone item,
// another plugin's item or an item without a source ends the job quietly. It
// works on the payload's user's library (another user's item
// reads as gone); a payload without a user fails at once.
func SyncGroups(deps SyncDeps) Handler {
	return endIfUserGone(deps.Library, syncGroups(deps))
}

// syncGroups is SyncGroups without the end for a deleted user.
func syncGroups(deps SyncDeps) Handler {
	return func(ctx context.Context, raw json.RawMessage) error {
		var p SyncGroupsPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return fmt.Errorf("sync groups: bad payload: %w: %w", err, ErrPermanent)
		}
		if err := checkUser(fmt.Sprintf("sync groups %d", p.ItemID), p.UserID); err != nil {
			return err
		}
		lib := deps.Library.For(p.UserID)
		it, err := lib.Item(ctx, p.ItemID)
		if err != nil {
			return fmt.Errorf("sync groups %d: %w", p.ItemID, err)
		}
		if it == nil || it.PluginID != p.PluginID || it.Source == manualSource {
			return nil
		}
		var src plugin.Source
		if pl, ok := deps.Registry.Get(it.PluginID); ok {
			src = pl.Source(it.Source)
		}
		if src == nil {
			return nil
		}
		d, err := src.Details(ctx, it.Kind, it.SourceID)
		switch {
		case err == nil:
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, plugin.ErrRateLimited), errors.Is(err, plugin.ErrUnavailable):
			return fmt.Errorf("sync groups %d: %w: %w", it.ID, err, ErrRetryLater)
		case errors.Is(err, plugin.ErrNotConfigured):
			return nil
		case errors.Is(err, plugin.ErrNotFound), errors.Is(err, plugin.ErrBadResponse):
			d.Groups = nil
		default:
			return fmt.Errorf("sync groups %d: details: %w", it.ID, err)
		}
		err = lib.SaveGroups(ctx, it.ID, d.Groups, time.Now())
		if errors.Is(err, library.ErrInvalid) {
			// the source's counts cannot be stored: count it as asked
			err = lib.SaveGroups(ctx, it.ID, nil, time.Now())
		}
		if err != nil && !errors.Is(err, library.ErrNoEntry) {
			return fmt.Errorf("sync groups %d: %w", it.ID, err)
		}
		return nil
	}
}

// EnqueueMissingGroups enqueues one sync_groups job for every item, of any
// user, whose source was never asked for its groups
// (library.Library.MissingGroups), when provided says that the plugin provides
// the item's source. The jobs run spacing apart from start, so a large
// library does not flood its sources. It reports how many jobs it enqueued.
// An item that already has a pending job is skipped.
func (q *Queue) EnqueueMissingGroups(ctx context.Context, store *library.Store, provided func(pluginID, source string) bool,
	start time.Time, spacing time.Duration) (int, error) {
	users, err := store.UserIDs(ctx)
	if err != nil {
		return 0, fmt.Errorf("missing groups: %w", err)
	}
	n := 0
	for _, uid := range users {
		missing, err := store.For(uid).MissingGroups(ctx, KindSyncGroups)
		if err != nil {
			return n, fmt.Errorf("missing groups: %w", err)
		}
		for _, st := range missing {
			if !provided(st.PluginID, st.Source) {
				continue
			}
			at := start.Add(time.Duration(n) * spacing)
			if err := q.EnqueueAt(ctx, KindSyncGroups, SyncGroupsPayload{UserID: uid, ItemID: st.ItemID, PluginID: st.PluginID}, at); err != nil {
				return n, fmt.Errorf("missing groups: %w", err)
			}
			n++
		}
	}
	return n, nil
}
