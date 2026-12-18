package jobs

// The sync_schedule job refreshes one item's stored airing schedule for the
// calendar feed. The schedule is fetched only for entries that are still
// active, or completed ones whose kind releases in groups (a new season can
// appear on them: library.GroupBounded), and whose source declares the
// optional schedule capability; the queue's plugin gate holds the job while
// the plugin is disabled.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

// KindSchedule is the job kind that refreshes an item's airing schedule.
const KindSchedule = "sync_schedule"

// SchedulePayload is the payload of a sync_schedule job.
type SchedulePayload struct {
	UserID   int64  `json:"user_id"`
	ItemID   int64  `json:"item_id"`
	PluginID string `json:"plugin_id"`
}

// ScheduleJobFor returns the schedule job of a plugin, like SyncJobFor.
func ScheduleJobFor(pluginID string) func(userID, itemID int64) (kind string, payload any) {
	return func(userID, itemID int64) (string, any) {
		return KindSchedule, SchedulePayload{UserID: userID, ItemID: itemID, PluginID: pluginID}
	}
}

// ScheduleDeps are the dependencies of the Schedule handler.
type ScheduleDeps struct {
	// Library is the instance root; each job uses its user's view.
	Library  *library.Store
	Registry *plugin.Registry
}

// Schedule returns the handler of sync_schedule jobs. It stores the
// source's air dates for active entries; a source that answers "not found"
// stores an empty schedule (the marker keeps it from being asked again), rate
// limits and outages ask for a later retry, an unusable answer fails the job
// permanently; a source without a usable credential keeps the stored schedule
// and finishes done. It works on the payload's user's library (another
// user's item reads as deleted); a payload without a user fails at once.
func Schedule(deps ScheduleDeps) Handler {
	return endIfUserGone(deps.Library, schedule(deps))
}

// schedule is Schedule without the end for a deleted user.
func schedule(deps ScheduleDeps) Handler {
	return func(ctx context.Context, raw json.RawMessage) error {
		var p SchedulePayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return fmt.Errorf("schedule: bad payload: %w: %w", err, ErrPermanent)
		}
		if err := checkUser(fmt.Sprintf("schedule item %d", p.ItemID), p.UserID); err != nil {
			return err
		}
		lib := deps.Library.For(p.UserID)
		it, err := lib.Item(ctx, p.ItemID)
		if err != nil {
			return fmt.Errorf("schedule item %d: %w", p.ItemID, err)
		}
		if it == nil {
			return nil // deleted meanwhile
		}
		if it.PluginID != p.PluginID {
			return fmt.Errorf("schedule item %d: job names plugin %q but the item belongs to plugin %q: %w",
				it.ID, p.PluginID, it.PluginID, ErrPermanent)
		}
		if err := refreshSchedule(ctx, lib, deps.Registry, it, true); err != nil {
			return fmt.Errorf("schedule item %d: %w", it.ID, err)
		}
		return nil
	}
}

// refreshSchedule stores the item's airing schedule; it is the shared path of
// the sync_schedule job and the item sync. Other entries keep whatever is
// stored (the feed ignores it): only active ones are asked, and with finished
// set (the sync_schedule job) also completed entries of a kind that releases
// in groups. Sources without the capability are skipped. A source that still
// needs its credential keeps the stored schedule and counts as done: an
// active entry is asked again by the next calendar view, a completed one is
// marked as asked and waits for the next weekly round, as after an unusable
// answer.
func refreshSchedule(ctx context.Context, lib *library.Library, reg *plugin.Registry, it *library.Item, finished bool) error {
	en, err := lib.Entry(ctx, it.ID)
	if err != nil {
		return err
	}
	switch {
	case en == nil:
		return nil
	case en.Status == library.Active:
	case en.Status == library.Completed && finished && groupBounded(reg, it):
	default:
		return nil
	}
	// a finished entry that cannot be asked now is marked as asked, so the
	// weekly refresh (FinishedSchedules) does not queue it again every round
	finished = en.Status == library.Completed
	skip := func() error {
		if finished {
			return lib.TouchSchedule(ctx, it.ID, time.Now())
		}
		return nil
	}
	src, supported := scheduleSource(reg, it)
	if !supported {
		return skip()
	}
	if src == nil {
		return skip() // the plugin is gone; nothing to ask
	}
	airings, err := src.Schedule(ctx, it.Kind, it.SourceID)
	switch {
	case errors.Is(err, plugin.ErrNotFound):
		airings = nil // the source does not know the item: record "asked"
	case errors.Is(err, plugin.ErrNotConfigured):
		// The source has no usable credential: it cannot answer until the
		// user configures it, so retrying is pointless. Keep the stored
		// schedule and finish; the key itself is never logged.
		return skip()
	case errors.Is(err, plugin.ErrRateLimited), errors.Is(err, plugin.ErrUnavailable):
		return fmt.Errorf("fetch schedule: %w: %w", err, ErrRetryLater)
	case errors.Is(err, plugin.ErrBadResponse):
		if serr := skip(); serr != nil {
			return serr
		}
		return fmt.Errorf("fetch schedule: %w: %w", err, ErrPermanent)
	case err != nil:
		return fmt.Errorf("fetch schedule: %w", err)
	}
	converted := make([]library.Airing, 0, len(airings))
	for _, a := range airings {
		converted = append(converted, library.Airing{Season: a.Season, Number: a.Number, AirsAt: a.AirsAt})
	}
	return lib.SaveSchedule(ctx, it.ID, converted, time.Now())
}

// scheduleSource returns the item's source when it declares the schedule
// capability (and is implemented); the second result reports whether the
// manifest allows asking, so a source that changed its mind is skipped rather
// than type-asserted blindly.
func scheduleSource(reg *plugin.Registry, it *library.Item) (plugin.ScheduleSource, bool) {
	m, ok := reg.Manifest(it.PluginID)
	if !ok {
		return nil, false
	}
	for _, s := range m.Sources {
		if s.ID != it.Source || !s.SupportsSchedule {
			continue
		}
		pl, ok := reg.Get(it.PluginID)
		if !ok {
			return nil, true
		}
		src, ok := pl.Source(it.Source).(plugin.ScheduleSource)
		if !ok {
			return nil, true
		}
		return src, true
	}
	return nil, false
}

// groupBounded reports whether the item's kind releases in groups whose
// count the item can know (library.GroupBounded).
func groupBounded(reg *plugin.Registry, it *library.Item) bool {
	m, ok := reg.Manifest(it.PluginID)
	if !ok {
		return false
	}
	for _, k := range m.Kinds {
		if k.Key == it.Kind {
			return library.GroupBounded(k)
		}
	}
	return false
}

// EnqueueFinishedSchedules enqueues one sync_schedule job for every
// completed entry, of any user, a new group could show up on and whose
// schedule is older than olderThan (library.Library.FinishedSchedules), when
// supports says the item's source has the schedule capability. The jobs run
// spacing apart from start, so a large library does not flood its sources.
// It reports how many jobs it enqueued; an item that already has a pending
// job is skipped, so calling it again is harmless.
func (q *Queue) EnqueueFinishedSchedules(ctx context.Context, store *library.Store, supports func(pluginID, source string) bool,
	olderThan, start time.Time, spacing time.Duration) (int, error) {
	users, err := store.UserIDs(ctx)
	if err != nil {
		return 0, fmt.Errorf("finished schedules: %w", err)
	}
	n := 0
	for _, uid := range users {
		stale, err := store.For(uid).FinishedSchedules(ctx, olderThan, KindSchedule)
		if err != nil {
			return n, fmt.Errorf("finished schedules: %w", err)
		}
		for _, st := range stale {
			if !supports(st.PluginID, st.Source) {
				continue
			}
			at := start.Add(time.Duration(n) * spacing)
			if err := q.EnqueueAt(ctx, KindSchedule, SchedulePayload{UserID: uid, ItemID: st.ItemID, PluginID: st.PluginID}, at); err != nil {
				return n, fmt.Errorf("finished schedules: %w", err)
			}
			n++
		}
	}
	return n, nil
}
