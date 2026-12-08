package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

// KindSequelCheck is the job kind handled by SequelCheck: one chain end of
// a weekly sequel check (notify.SequelChecker).
const KindSequelCheck = "sequel_check"

// SequelCheckPayload is the payload of a sequel_check job. PluginID names
// the item's plugin: the queue pauses the job while the plugin is disabled
// (WithPluginGate).
type SequelCheckPayload struct {
	UserID   int64  `json:"user_id"`
	ItemID   int64  `json:"item_id"`
	PluginID string `json:"plugin_id"`
}

// QueuedSequelChecks lists the payloads of the pending and running
// sequel_check jobs (unreadable ones are skipped).
func QueuedSequelChecks(ctx context.Context, q *Queue) ([]SequelCheckPayload, error) {
	raw, err := q.ActivePayloads(ctx, KindSequelCheck)
	if err != nil {
		return nil, err
	}
	out := make([]SequelCheckPayload, 0, len(raw))
	for _, r := range raw {
		var p SequelCheckPayload
		if json.Unmarshal(r, &p) == nil {
			out = append(out, p)
		}
	}
	return out, nil
}

// SequelCheck returns the handler of sequel_check jobs. It asks the item's
// source for its details once and takes only the relations from the answer
// (library.FillFromSource: new relations are appended, a stored one only
// gains missing fields, nothing else changes). Rate limits and
// unavailability retry later; an unknown item, a missing credential and an
// unusable answer are permanent (the next weekly run asks again). A gone
// item, another plugin's item or an item without a source end the job
// quietly. A sequel check never counts in the sync digest. It works on the
// payload's user's library (another user's item reads as gone); a payload
// without a user fails at once.
func SequelCheck(deps SyncDeps) Handler {
	return endIfUserGone(deps.Library, sequelCheck(deps))
}

// sequelCheck is SequelCheck without the end for a deleted user.
func sequelCheck(deps SyncDeps) Handler {
	return func(ctx context.Context, raw json.RawMessage) error {
		var p SequelCheckPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return fmt.Errorf("sequel check: bad payload: %w: %w", err, ErrPermanent)
		}
		if err := checkUser(fmt.Sprintf("sequel check %d", p.ItemID), p.UserID); err != nil {
			return err
		}
		lib := deps.Library.For(p.UserID)
		it, err := lib.Item(ctx, p.ItemID)
		if err != nil {
			return fmt.Errorf("sequel check %d: %w", p.ItemID, err)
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
			return fmt.Errorf("sequel check %d: %w: %w", it.ID, err, ErrRetryLater)
		case errors.Is(err, plugin.ErrNotFound), errors.Is(err, plugin.ErrNotConfigured), errors.Is(err, plugin.ErrBadResponse):
			return fmt.Errorf("sequel check %d: %w: %w", it.ID, err, ErrPermanent)
		default:
			return fmt.Errorf("sequel check %d: details: %w", it.ID, err)
		}
		_, err = lib.FillFromSource(ctx, it.ID, plugin.ItemData{Relations: d.Relations}, nil, false)
		switch {
		case errors.Is(err, library.ErrNoEntry):
			return nil
		case errors.Is(err, library.ErrInvalid):
			log.Printf("sequel check %d: %v", it.ID, err)
			return nil
		case err != nil:
			return fmt.Errorf("sequel check %d: %w", it.ID, err)
		}
		return nil
	}
}
