package jobs

import (
	"context"
	"fmt"

	"github.com/allister/allister/internal/library"
)

// SweepSync enqueues one sync_item job for every item (of any user and any
// plugin) that still needs a sync and has no pending or running one (a
// failed job does not count, which is how items whose job gave up get
// another chance). Each job carries the item's user and plugin id. Call it
// at startup after Recover. It reports how many jobs it enqueued and is
// idempotent.
func (q *Queue) SweepSync(ctx context.Context, lib *library.Store) (int, error) {
	users, err := lib.UserIDs(ctx)
	if err != nil {
		return 0, fmt.Errorf("sweep sync: %w", err)
	}
	n := 0
	for _, uid := range users {
		items, err := lib.For(uid).NeedsSync(ctx, KindSyncItem)
		if err != nil {
			return n, fmt.Errorf("sweep sync: %w", err)
		}
		for _, it := range items {
			if err := q.Enqueue(ctx, KindSyncItem, SyncPayload{UserID: uid, ItemID: it.ItemID, PluginID: it.PluginID}); err != nil {
				return n, fmt.Errorf("sweep sync: %w", err)
			}
			n++
		}
	}
	return n, nil
}
