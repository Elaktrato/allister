package notify

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/settings"
)

// Release check schedule and limits.
const (
	// releaseFirst is the wait before the first check after start.
	releaseFirst = time.Minute
	// releaseEvery is the wait between checks.
	releaseEvery = 15 * time.Minute
	// releaseKeep is how long a notified release is remembered.
	releaseKeep = 90 * 24 * time.Hour
	// releaseLines caps the releases listed in one notification.
	releaseLines = 20
)

// ReleaseLibrary is what the release check reads and records
// (library.Library).
type ReleaseLibrary interface {
	ReleasedBetween(ctx context.Context, from, to time.Time) ([]library.ScheduledEntry, error)
	NotNotified(ctx context.Context, keys []library.ReleaseKey) ([]library.ReleaseKey, error)
	MarkNotified(ctx context.Context, keys []library.ReleaseKey, at time.Time) error
	PruneNotified(ctx context.Context, before time.Time) (int64, error)
	FlaggedItems(ctx context.Context, pluginID, kind, key string) (map[int64]bool, error)
}

// ReleaseSettings is where the release check reads its switch, floor,
// watermark and the title and hiding choices (settings.Store).
type ReleaseSettings interface {
	NotifyConfig(ctx context.Context) (settings.NotifyConfig, error)
	ReleaseWatermark(ctx context.Context) (time.Time, bool, error)
	SetReleaseWatermark(ctx context.Context, t time.Time) error
	TitleLang(ctx context.Context, id string) string
	HideAdult(ctx context.Context, id string) bool
}

// ReleasePlugins lists the installed plugins (plugin.Registry).
type ReleasePlugins interface {
	Manifests() []plugin.Manifest
	IsEnabled(id string) bool
}

// Sink takes the events a check finds (*Notifier).
type Sink interface{ Notify(Event) }

// ReleaseDeps wires a ReleaseChecker. Now, Wait and Logf may be nil.
type ReleaseDeps struct {
	Library  ReleaseLibrary
	Settings ReleaseSettings
	Plugins  ReleasePlugins
	Out      Sink
	Now      func() time.Time
	// Wait pauses Run for d; it fails when ctx ends.
	Wait func(ctx context.Context, d time.Duration) error
	Logf func(string, ...any)
}

// ReleaseChecker looks for releases of active entries that came out since
// the last check and sends them as one notification.
type ReleaseChecker struct{ d ReleaseDeps }

// NewReleaseChecker returns a checker over d.
func NewReleaseChecker(d ReleaseDeps) *ReleaseChecker {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Wait == nil {
		d.Wait = sleepCtx
	}
	if d.Logf == nil {
		d.Logf = func(string, ...any) {}
	}
	return &ReleaseChecker{d: d}
}

// Run checks one minute after start and then every 15 minutes until ctx
// ends. A failed check is logged; the next one covers its time again.
func (c *ReleaseChecker) Run(ctx context.Context) {
	wait := releaseFirst
	for {
		if c.d.Wait(ctx, wait) != nil {
			return
		}
		wait = releaseEvery
		if err := c.Check(ctx); err != nil && ctx.Err() == nil {
			c.d.Logf("release check: %v", err)
		}
	}
}

// Check covers the time from the watermark (the last check, never before
// the moment releases were switched on) to now. The first check ever
// starts from that moment, or only sets the watermark when releases were
// never switched on (or the stored watermark is unreadable). While
// releases are off or no target is set the watermark still advances, so an
// off period is never replayed. A release
// is notified once per (item, season, number); the watermark moves only
// when the check succeeded.
func (c *ReleaseChecker) Check(ctx context.Context) error {
	now := c.d.Now()
	cfg, err := c.d.Settings.NotifyConfig(ctx)
	if err != nil {
		return err
	}
	from, ok, err := c.d.Settings.ReleaseWatermark(ctx)
	switch {
	case err != nil:
		// a broken value starts over from now rather than blocking forever
		c.d.Logf("release check: %v (starting from now)", err)
		ok = false
	case !ok && !cfg.ReleaseSince.IsZero():
		// no check yet, but releases were switched on: count from then
		from, ok = cfg.ReleaseSince, true
	}
	if ok && cfg.Target != "" && cfg.Release {
		if cfg.ReleaseSince.After(from) {
			from = cfg.ReleaseSince
		}
		if now.After(from) {
			if err := c.send(ctx, from, now); err != nil {
				return err
			}
		}
	}
	if _, err := c.d.Library.PruneNotified(ctx, now.Add(-releaseKeep)); err != nil {
		return err
	}
	return c.d.Settings.SetReleaseWatermark(ctx, now)
}

// send notifies the releases with from < airs_at <= to that were never
// notified, recording them first.
func (c *ReleaseChecker) send(ctx context.Context, from, to time.Time) error {
	rows, err := c.d.Library.ReleasedBetween(ctx, from, to)
	if err != nil || len(rows) == 0 {
		return err
	}
	byID := map[string]plugin.Manifest{}
	for _, m := range c.d.Plugins.Manifests() {
		if c.d.Plugins.IsEnabled(m.ID) {
			byID[m.ID] = m
		}
	}
	langs := map[string]string{}          // title language per plugin
	hidden := map[string]map[int64]bool{} // hidden items per plugin and kind
	lines := map[library.ReleaseKey]string{}
	var keys []library.ReleaseKey
	for _, row := range rows {
		m, ok := byID[row.PluginID]
		if !ok || !schedules(m, row.Source) {
			continue
		}
		k, ok := kindOf(m, row.Kind)
		if !ok {
			continue
		}
		hk := m.ID + "\x00" + k.Key
		h, seen := hidden[hk]
		if !seen {
			if k.AdultField != "" && c.d.Settings.HideAdult(ctx, m.ID) {
				if h, err = c.d.Library.FlaggedItems(ctx, m.ID, k.Key, k.AdultField); err != nil {
					return err
				}
			}
			hidden[hk] = h
		}
		if h[row.ItemID] {
			continue
		}
		lang, seen := langs[m.ID]
		if !seen {
			if lang = c.d.Settings.TitleLang(ctx, m.ID); lang == "" {
				lang = defaultTitleLang(m)
			}
			langs[m.ID] = lang
		}
		key := library.ReleaseKey{ItemID: row.ItemID, Season: row.Season, Number: row.Number}
		if _, dup := lines[key]; dup {
			continue
		}
		title := library.ResolveTitle(row.Titles, lang, k.TitleFallback)
		if title == "" {
			title = "(untitled)"
		}
		lines[key] = title + ": " + releaseText(k, row.Season, row.Number) + " is out"
		keys = append(keys, key)
	}
	fresh, err := c.d.Library.NotNotified(ctx, keys)
	if err != nil || len(fresh) == 0 {
		return err
	}
	// recorded before it is queued: a release is never sent twice, and one
	// whose delivery fails is not sent again
	if err := c.d.Library.MarkNotified(ctx, fresh, to); err != nil {
		return err
	}
	c.d.Out.Notify(releaseEvent(fresh, lines))
	return nil
}

// releaseEvent is one notification listing the releases of keys, in order.
func releaseEvent(keys []library.ReleaseKey, lines map[library.ReleaseKey]string) Event {
	if len(keys) == 1 {
		return Event{Type: Release, Title: "New release", Message: lines[keys[0]]}
	}
	var b strings.Builder
	for i, k := range keys {
		if i == releaseLines {
			fmt.Fprintf(&b, "\nand %d more", len(keys)-releaseLines)
			break
		}
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(lines[k])
	}
	return Event{Type: Release, Title: fmt.Sprintf("%d new releases", len(keys)), Message: b.String()}
}

// releaseText names one release with the kind's primary progress label (the
// plugin's word), with the season when the release carries one.
func releaseText(k plugin.KindDef, season, number int) string {
	label := "release"
	for _, d := range k.Progress.Eligible {
		if d.Key == k.Progress.PrimaryKey && d.Label != "" {
			label = lowerFirst(d.Label)
		}
	}
	if season > 0 {
		return fmt.Sprintf("season %d, %s %d", season, label, number)
	}
	return fmt.Sprintf("%s %d", label, number)
}

// lowerFirst lower-cases the first letter of s unless the second is upper
// case too (an acronym stays as it is).
func lowerFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	if next, _ := utf8.DecodeRuneInString(s[n:]); unicode.IsUpper(next) {
		return s
	}
	return string(unicode.ToLower(r)) + s[n:]
}

// schedules reports whether m's source declares the schedule capability.
func schedules(m plugin.Manifest, source string) bool {
	for _, si := range m.Sources {
		if si.ID == source {
			return si.SupportsSchedule
		}
	}
	return false
}

// kindOf finds kind key of m.
func kindOf(m plugin.Manifest, key string) (plugin.KindDef, bool) {
	for _, k := range m.Kinds {
		if k.Key == key {
			return k, true
		}
	}
	return plugin.KindDef{}, false
}

// defaultTitleLang is m's first declared title language, the pages' choice
// before the user picks one.
func defaultTitleLang(m plugin.Manifest) string {
	for _, k := range m.Kinds {
		if len(k.TitleLanguages) > 0 {
			return k.TitleLanguages[0]
		}
	}
	return ""
}
