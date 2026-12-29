package importer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

// Achievements of an importer with ImporterInfo.AchievementSource. For each
// row that may have some, the job asks the importer for them and stores them
// with the item under every import mode (they are the source's data, not the
// user's entry). When all of them are unlocked the entry is completed, with
// the day of the last unlock as its finish date when it has none:
//
//   - a new entry is saved that way;
//   - an existing one is changed under every mode but skip, also without a
//     newer row, but only ONCE per number of achievements: an entry the user
//     reopens stays open until the source has more achievements and all of
//     them are unlocked again. A repeat run in progress is left alone.
//
// Later rows never take such an entry out of Completed (see idleStatus).
// Achievements that cannot be fetched cost the row nothing but a note.

// achState is what is known of a row's achievements.
type achState struct {
	list []plugin.Achievement // nil: none, or not fetched
	note string               // why they could not be fetched
}

// fetchAchievements asks the importer for the row's achievements, once more
// after a pause when the source is rate limiting. It returns an error only
// when the job must stop. It does not wait for a source that is down: some
// items always fail, and one of them must not hold up the import.
func (r *Runner) fetchAchievements(ctx context.Context, rc *rowCtx, account string) error {
	if rc.ref.achievements == nil || !rc.entry.HasAchievements {
		return nil
	}
	for attempt := 0; ; attempt++ {
		if err := r.pace(ctx, rc.ref, rc.ref.achSource); err != nil {
			return fmt.Errorf("import %d: %w", rc.importID, err)
		}
		list, err := rc.ref.achievements.Achievements(ctx, account, rc.entry)
		if err == nil {
			rc.ach.list = list
			return nil
		}
		if ctx.Err() != nil {
			return fmt.Errorf("import %d: %w", rc.importID, ctx.Err())
		}
		if attempt == 0 && errors.Is(err, plugin.ErrRateLimited) {
			if err := r.sleep(ctx, rateLimitWait); err != nil {
				return fmt.Errorf("import %d: %w", rc.importID, err)
			}
			continue
		}
		reason := strings.TrimPrefix(err.Error(), plugin.ErrBadInput.Error()+": ")
		rc.ach.note = "achievements not imported: " + plugin.SingleLine(reason, maxNoteRunes)
		return nil
	}
}

// allUnlocked reports whether the row's item has achievements and every one
// is unlocked.
func (rc *rowCtx) allUnlocked() bool {
	for _, a := range rc.ach.list {
		if !a.Unlocked {
			return false
		}
	}
	return len(rc.ach.list) > 0
}

// lastUnlockDay is the calendar day of the latest unlock in the import
// owner's time zone, nil when no unlock time is known.
func (rc *rowCtx) lastUnlockDay() *time.Time {
	var last *time.Time
	for _, a := range rc.ach.list {
		if a.UnlockedAt != nil && (last == nil || a.UnlockedAt.After(*last)) {
			last = a.UnlockedAt
		}
	}
	if last == nil {
		return nil
	}
	day := plugin.DateOnly(last.In(rc.ref.loc))
	return &day
}

// completeNote is the row message of an entry completed for its achievements.
func (rc *rowCtx) completeNote() string {
	return fmt.Sprintf("all %d achievements unlocked: set to %s", len(rc.ach.list), rc.kind.Statuses.Completed)
}

// saveAchievements stores the row's achievements with the item. It returns a
// note when they could not be fetched or stored.
func (r *Runner) saveAchievements(ctx context.Context, rc *rowCtx, itemID int64) string {
	if len(rc.ach.list) == 0 {
		return rc.ach.note
	}
	if err := rc.lib.SaveAchievements(ctx, itemID, rc.ach.list); err != nil {
		return "achievements not saved: " + err.Error()
	}
	return ""
}

// saveNewAchievements is saveAchievements for an entry the row created: one
// with every achievement was completed by build, which is recorded.
func (r *Runner) saveNewAchievements(ctx context.Context, rc *rowCtx, itemID int64) string {
	note := r.saveAchievements(ctx, rc, itemID)
	if rc.allUnlocked() {
		if err := rc.lib.SetAchievementsCompleted(ctx, itemID, len(rc.ach.list)); err != nil {
			return joinNotes(note, "achievements not saved: "+err.Error())
		}
	}
	return note
}

// completesEntry reports whether the row's achievements complete the existing
// entry le now. An entry with nothing left to change (completed with a finish
// date, or a repeat run) is only recorded as completed.
func (r *Runner) completesEntry(ctx context.Context, rc *rowCtx, itemID int64, le *library.Entry) (bool, error) {
	if rc.mode == ModeSkip || !rc.allUnlocked() {
		return false, nil
	}
	seen, err := rc.lib.AchievementsCompleted(ctx, itemID)
	if err != nil {
		return false, fmt.Errorf("import %d: %w", rc.importID, err)
	}
	total := len(rc.ach.list)
	if total <= seen {
		return false, nil
	}
	if le.RunNumber > 1 || (le.Status == library.Completed && (le.FinishedOn != nil || rc.lastUnlockDay() == nil)) {
		if err := rc.lib.SetAchievementsCompleted(ctx, itemID, total); err != nil {
			return false, fmt.Errorf("import %d: %w", rc.importID, err)
		}
		return false, nil
	}
	return true, nil
}
