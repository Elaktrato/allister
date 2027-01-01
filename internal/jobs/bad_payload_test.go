package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// TestBadPayloadIsPermanent: a payload that does not decode can never
// succeed, so sync_item, sync_schedule and scheduled_import fail it at once
// (ErrPermanent) instead of retrying it, like refresh_item and sequel_check.
func TestBadPayloadIsPermanent(t *testing.T) {
	handlers := map[string]Handler{
		KindSyncItem:        SyncItem(SyncDeps{}),
		KindSeriesCover:     SeriesCover(SyncDeps{}),
		KindSyncGroups:      SyncGroups(SyncDeps{}),
		KindSchedule:        Schedule(ScheduleDeps{}),
		KindScheduledImport: ScheduledImport(ScheduledImportDeps{}),
	}
	for kind, h := range handlers {
		for _, raw := range []string{`nope`, `{"item_id":"x"}`, `{"user_id":[1]}`, `[]`} {
			err := h(context.Background(), json.RawMessage(raw))
			if !errors.Is(err, ErrPermanent) {
				t.Errorf("%s %s: %v, want ErrPermanent", kind, raw, err)
			}
		}
	}
}
