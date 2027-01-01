package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/allister/allister/internal/covers"
	"github.com/allister/allister/internal/plugin"
)

// RestoreOutcome is what RestoreItem did with one backup item.
type RestoreOutcome string

const (
	RestoreCreated       RestoreOutcome = "created"
	RestoreSkipped       RestoreOutcome = "skipped"
	RestoreFailed        RestoreOutcome = "failed"
	RestoreUnknownPlugin RestoreOutcome = "unknown_plugin"
)

// RestoreOptions customises RestoreItem.
type RestoreOptions struct {
	// ResolveCover stores the backup's local cover file name and returns the
	// name it was stored under ("" with a note when it cannot be restored,
	// for example missing from the archive or not an image). It is called
	// only for an item that passed validation and does not exist yet. An
	// error is fatal: RestoreItem returns it and writes nothing. When nil,
	// local covers are left empty with a note.
	ResolveCover func(ctx context.Context, name string) (stored, note string, err error)
	// ReleaseCover is called with a name ResolveCover returned when the
	// item was not written after all (skipped, failed or an error) and no
	// item or person references the stored file, so the caller can delete
	// it. It may be nil. Residual race (accepted for a single-user app): a concurrent
	// save or sync that stores byte-identical content between the
	// ImageReferenced check and the caller's delete can lose its file.
	ReleaseCover func(ctx context.Context, stored string)
	// AppliedUpgrades lists the progress upgrades the backup's database had
	// applied (its "progress_upgrades" member; nil for a backup without it,
	// which was written before any ran). Every upgrade of the item's kind
	// not listed here is applied to the restored item's keys.
	AppliedUpgrades []BackupProgressUpgrade
}

// RestoreResult reports one restored backup item. ItemID and SyncPending are
// set only for RestoreCreated; Reason only for RestoreFailed and
// RestoreUnknownPlugin. Notes lists what was restored differently from the
// backup (a cover left empty, a truncated change log).
type RestoreResult struct {
	Outcome     RestoreOutcome
	ItemID      int64
	PluginID    string
	SyncPending bool
	Reason      string
	Notes       []string
}

// restorePlan is a validated backup item ready to be written.
type restorePlan struct {
	p                    *prepared
	data                 plugin.ItemData
	credits              []plugin.Credit
	entry                *entryPlan
	createdAt, updatedAt string
	coverSource          string // kept when the cover file was stored
}

// entryPlan is a validated backup entry: its runs in number order, the
// change log oldest first (each event with the index of its run, -1 for an
// orphan) and the own tags. The stamps are in the stored form ("" is now).
type entryPlan struct {
	notes              string
	addedAt, updatedAt string
	runs               []runPlan
	events             []planEvent
	tags               []tagName
	truncated          bool // the backup kept only the newest events
}

type runPlan struct {
	run                  BackupRun
	createdAt, updatedAt string
	notes                []BackupUnitNote
}

type planEvent struct {
	run int
	ev  BackupEvent
}

// tagName is a validated own tag name with its key.
type tagName struct{ name, key string }

// RestoreItem MERGES one backup item into the library: it never overwrites
// or deletes anything. The item is validated with the same rules as SaveItem
// (titles, fields, terms, external ids, relations, cover, banner, trailer,
// links), SaveCredits and
// entries (notes; per run status, rating, review, dates, progress of every
// stored key, see restoreRun; run numbers 1..n; unit notes as SetUnitNote
// but not bounded by the total; own tags as SetEntryTags),
// plus caps on titles, external ids and events and RFC 3339 time stamps.
// Manual items additionally need their required fields (as ValidateItem),
// and every credited person needs a name.
//
// Outcomes: a plugin that is not installed is RestoreUnknownPlugin (nothing
// written); invalid data is RestoreFailed with the reason (nothing written);
// an item whose (plugin, kind, source, source id) exists is RestoreSkipped
// and left untouched (no entry is added either); otherwise the item with all
// its parts, its credits (existing people are linked unchanged, missing
// ones created), its entry with every run (numbers, progress values, unit
// notes, change log), its own tags (an existing tag keeps its spelling) and
// its time stamps is written in ONE transaction, the display run recomputed,
// and the result is RestoreCreated. Its sync
// state is "done" for manual items without a remote cover and "pending"
// otherwise (SyncPending), so the normal sync refetches credits' photos,
// downloads remote covers and fills gaps; a remote banner or trailer
// thumbnail also makes a manual item pending. A local banner or trailer
// thumbnail is stored through ResolveCover like the cover (left empty with
// a note when it cannot be; the trailer link stays). A text value of a
// field the kind now declares as a list is restored as a one-element list.
// When the item is not written after its images were stored, ReleaseCover
// gets each unreferenced file.
// The plugin need not be enabled. Progress upgrades of the kind that the
// backup did not record as applied (RestoreOptions.AppliedUpgrades) switch
// the item's keys first, as ApplyProgressUpgrades would have.
//
// The returned error is reserved for failures that are not about the item
// (database errors, a ResolveCover error, context cancellation).
func (l *Library) RestoreItem(ctx context.Context, bi BackupItem, opts RestoreOptions) (RestoreResult, error) {
	res := RestoreResult{PluginID: bi.PluginID}
	if _, ok := l.reg.Manifest(bi.PluginID); !ok {
		res.Outcome, res.Reason = RestoreUnknownPlugin, "the plugin is not installed"
		return res, nil
	}
	if def, err := l.kindDef(bi.PluginID, bi.Kind); err == nil { // an unknown kind fails in planRestore
		bi.ProgressKeys = restoredKeys(def, bi.PluginID, bi.ProgressKeys, opts.AppliedUpgrades)
	}
	plan, err := l.planRestore(bi)
	if err != nil {
		return failedRestore(res, err)
	}
	var existing int64
	err = l.db.QueryRowContext(ctx, `SELECT id FROM items WHERE user_id = ? AND plugin_id = ? AND kind = ? AND source = ? AND source_id = ?`,
		l.userID, bi.PluginID, bi.Kind, plan.p.source, plan.p.sourceID).Scan(&existing)
	if err == nil {
		res.Outcome = RestoreSkipped
		return res, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return res, fmt.Errorf("restore item: %w", err)
	}
	// the local image files (cover, banner, trailer thumbnail) are stored
	// before the write and handed back when the item is not written
	var stored []string
	written := false
	defer func() {
		if !written {
			for _, name := range stored {
				l.releaseCover(ctx, opts, name)
			}
		}
	}()
	type image struct {
		what, name string
		set        func(string)
	}
	images := []image{
		{"cover", bi.Cover, func(s string) {
			// the origin of a downloaded cover, kept only with that file
			if s != "" {
				plan.data.CoverURL, plan.coverSource = s, bi.CoverSource
			}
		}},
		{"banner", localImage(plan.p.banner), func(s string) { plan.p.banner = s }},
	}
	if plan.p.trailer != nil {
		images = append(images, image{"trailer thumbnail", localImage(plan.p.trailer.ThumbnailURL), func(s string) { plan.p.trailer.ThumbnailURL = s }})
	}
	for _, img := range images {
		if img.name == "" {
			continue
		}
		name, note, err := resolveImage(ctx, opts, img.what, img.name)
		if err != nil {
			return res, err
		}
		if name != "" && !slices.Contains(stored, name) {
			stored = append(stored, name)
		}
		if note != "" {
			res.Notes = append(res.Notes, note)
		}
		img.set(name)
	}
	// manual items have nothing to sync, except remote images to download
	syncState := "pending"
	if plan.p.source == manualSource && !covers.IsRemote(plan.data.CoverURL) && !covers.IsRemote(plan.p.banner) &&
		(plan.p.trailer == nil || !covers.IsRemote(plan.p.trailer.ThumbnailURL)) {
		syncState = "done"
	}
	id, err := l.writeRestore(ctx, bi, plan, syncState)
	written = err == nil
	var dup *AlreadySavedError
	switch {
	case errors.As(err, &dup):
		res.Outcome, res.Notes = RestoreSkipped, nil
		return res, nil
	case errors.Is(err, ErrInvalid):
		return failedRestore(res, err)
	case err != nil:
		return res, err
	}
	res.Outcome, res.ItemID, res.SyncPending = RestoreCreated, id, syncState == "pending"
	// the writer keeps only the newest part of the log; say so rather than
	// silently restoring a gap
	if plan.entry != nil && plan.entry.truncated {
		res.Notes = append(res.Notes, "the change log of this entry was truncated in the backup (newest 5,000 events restored); older events are not in the archive")
	}
	return res, nil
}

// localImage is name when it is a local file name, "" for a remote URL.
func localImage(name string) string {
	if covers.IsRemote(name) {
		return ""
	}
	return name
}

// resolveImage stores the backup's local image file name through
// opts.ResolveCover and returns the stored name, or "" with a note saying
// what was restored without it.
func resolveImage(ctx context.Context, opts RestoreOptions, what, name string) (string, string, error) {
	if opts.ResolveCover == nil {
		return "", "the " + what + " file is not part of the backup: restored without a " + what, nil
	}
	stored, note, err := opts.ResolveCover(ctx, name)
	if err != nil {
		return "", "", err
	}
	if stored != "" && checkImageRef(what, stored) == nil {
		return stored, "", nil
	}
	if note != "" {
		note += ": restored without a " + what
	}
	return "", note, nil
}

// releaseCover hands a stored cover back to the caller when nothing
// references it (the item that would have used it was not written).
func (l *Library) releaseCover(ctx context.Context, opts RestoreOptions, stored string) {
	if opts.ReleaseCover == nil {
		return
	}
	// the request context may be the reason the write failed
	if ref, err := l.ImageReferenced(context.WithoutCancel(ctx), stored); err == nil && !ref {
		opts.ReleaseCover(ctx, stored)
	}
}

func failedRestore(res RestoreResult, err error) (RestoreResult, error) {
	if !errors.Is(err, ErrInvalid) {
		return res, err
	}
	res.Outcome, res.Reason = RestoreFailed, strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": ")
	return res, nil
}

// planRestore validates everything of bi without touching the database.
func (l *Library) planRestore(bi BackupItem) (*restorePlan, error) {
	if len(bi.Titles) > maxRestoreTitles {
		return nil, invalid("more than %d titles", maxRestoreTitles)
	}
	if len(bi.ExternalIDs) > maxRestoreExtIDs {
		return nil, invalid("more than %d external ids", maxRestoreExtIDs)
	}
	switch {
	case bi.Cover != "" && bi.CoverURL != "":
		return nil, invalid("an item has both a cover file and a cover URL")
	case bi.Cover != "" && !ValidFileName(bi.Cover):
		return nil, invalid("cover %q is not a plain file name", plugin.TruncateRunes(bi.Cover, 80))
	case bi.CoverURL != "":
		if err := checkHTTPURL("cover url", bi.CoverURL); err != nil {
			return nil, err
		}
		if !covers.IsRemote(bi.CoverURL) {
			return nil, invalid("cover url must be an http(s) URL")
		}
	}
	if err := checkHTTPURL("cover source", bi.CoverSource); err != nil {
		return nil, err
	}
	// a local banner or thumbnail is a plain file name; a remote one must
	// be https (checked with the item)
	if s := localImage(bi.Banner); s != "" && !ValidFileName(s) {
		return nil, invalid("banner %q is not a plain file name", plugin.TruncateRunes(s, 80))
	}
	var tr *plugin.Trailer
	if bi.Trailer != nil {
		if s := localImage(bi.Trailer.Thumbnail); s != "" && !ValidFileName(s) {
			return nil, invalid("trailer thumbnail %q is not a plain file name", plugin.TruncateRunes(s, 80))
		}
		tr = &plugin.Trailer{URL: bi.Trailer.URL, ThumbnailURL: bi.Trailer.Thumbnail}
	}
	// a text value of a field the kind now declares as a list (an older
	// backup) restores as a one-element list
	fields := maps.Clone(bi.Fields)
	l.listCompat(bi.PluginID, bi.Kind, fields)
	d := plugin.ItemData{
		ItemSummary: plugin.ItemSummary{Source: bi.Source, ID: bi.SourceID, Kind: bi.Kind, Titles: bi.Titles, Fields: fields, CoverURL: bi.CoverURL},
		ExternalURL: bi.ExternalURL, ExternalIDs: bi.ExternalIDs, Relations: bi.Relations, Genres: bi.Genres, Tags: bi.Tags,
		BannerURL: bi.Banner, Trailer: tr, Links: bi.Links, Groups: bi.Groups,
	}
	p, err := l.prepare(bi.PluginID, bi.Kind, d, bi.ProgressKeys)
	if err != nil {
		return nil, err
	}
	// the manual rules (ValidateItem): a manual item needs its required
	// fields; sourced items may lack them, as in a normal save
	if p.source == manualSource {
		if miss := requiredMissing(p.def, p.fields); len(miss) > 0 {
			return nil, invalid("required field(s) missing: %s", strings.Join(miss, ", "))
		}
	}
	plan := &restorePlan{p: p, data: d}
	if plan.createdAt, err = restoreStamp("created_at", bi.CreatedAt); err != nil {
		return nil, err
	}
	if plan.updatedAt, err = restoreStamp("updated_at", bi.UpdatedAt); err != nil {
		return nil, err
	}
	for _, c := range bi.Credits {
		// every person needs a name: a new one is created from it, and the
		// transaction must not fail on it after the cover was stored
		if strings.TrimSpace(c.Person.Name) == "" {
			return nil, invalid("credited person %q needs a name", plugin.TruncateRunes(c.Person.SourceID, 40))
		}
		if c.With != nil && strings.TrimSpace(c.With.Name) == "" {
			return nil, invalid("credit counterpart person %q needs a name", plugin.TruncateRunes(c.With.SourceID, 40))
		}
		pc := plugin.Credit{Role: c.Role, Detail: c.Detail, WithRole: c.WithRole, Person: personRef(c.Person)}
		if err := checkRemoteImage("credit person image", c.Person.ImageURL); err != nil {
			return nil, err
		}
		if c.With != nil {
			w := personRef(*c.With)
			pc.With = &w
			if err := checkRemoteImage("credit counterpart person image", c.With.ImageURL); err != nil {
				return nil, err
			}
		}
		plan.credits = append(plan.credits, pc)
	}
	if err := checkCredits(plan.credits); err != nil {
		return nil, err
	}
	if err := checkAchievements(bi.Achievements); err != nil {
		return nil, err
	}
	if bi.AchievementsCompleted < 0 || bi.AchievementsCompleted > maxAchievements {
		return nil, invalid("achievements_completed must be 0 to %d", maxAchievements)
	}
	if bi.Entry != nil {
		if plan.entry, err = l.restoreEntry(p, d, *bi.Entry); err != nil {
			return nil, err
		}
	}
	return plan, nil
}

func personRef(p BackupPerson) plugin.PersonRef {
	return plugin.PersonRef{ID: p.SourceID, Name: p.Name, URL: p.URL, ImageURL: p.ImageURL}
}

// checkRemoteImage accepts "" or an http(s) URL (never a local file name:
// a backup does not carry person photos).
func checkRemoteImage(path, s string) error {
	if s == "" {
		return nil
	}
	if err := checkHTTPURL(path, s); err != nil {
		return err
	}
	if !covers.IsRemote(s) {
		return invalid("%s must be empty or an http(s) URL", path)
	}
	return nil
}

// restoreStamp checks an RFC 3339 time stamp and returns it in the stored
// form (UTC, seconds); "" stays "" (the database then uses now).
func restoreStamp(path, s string) (string, error) {
	if s == "" {
		return "", nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil || t.UTC().Year() < 1 || t.UTC().Year() > 9999 {
		return "", invalid("%s %q is not an RFC 3339 time", path, plugin.TruncateRunes(s, 40))
	}
	return t.UTC().Format(stampLayout), nil
}

// restoreDay parses a YYYY-MM-DD calendar day (nil stays nil).
func restoreDay(path string, s *string) (*time.Time, error) {
	if s == nil {
		return nil, nil
	}
	t, err := time.Parse(dateLayout, *s)
	if err != nil || t.Format(dateLayout) != *s {
		return nil, invalid("%s %q is not a YYYY-MM-DD date", path, plugin.TruncateRunes(*s, 40))
	}
	return &t, nil
}

// restoreEntry validates a backup entry against the prepared item and plans
// its write.
func (l *Library) restoreEntry(p *prepared, d plugin.ItemData, be BackupEntry) (*entryPlan, error) {
	item := &Item{ProgressKeys: p.progress, Fields: d.Fields}
	if err := l.ValidateEntry(p.def, item, Entry{Status: Planned, Notes: be.Notes}); err != nil {
		return nil, err
	}
	plan := &entryPlan{notes: be.Notes}
	var err error
	if plan.addedAt, err = restoreStamp("entry added_at", be.AddedAt); err != nil {
		return nil, err
	}
	if plan.updatedAt, err = restoreStamp("entry updated_at", be.UpdatedAt); err != nil {
		return nil, err
	}
	if len(be.Runs) == 0 {
		return nil, invalid("an entry needs at least one run")
	}
	runs := slices.Clone(be.Runs)
	slices.SortStableFunc(runs, func(a, b BackupRun) int { return a.Number - b.Number })
	for i, r := range runs {
		if r.Number != i+1 {
			return nil, invalid("run numbers must be 1 to %d without gaps or repeats", len(runs))
		}
	}
	total := len(be.OrphanEvents)
	for _, r := range runs {
		total += len(r.Events)
	}
	if total > maxBackupEvents {
		return nil, invalid("entry has more than %d events", maxBackupEvents)
	}
	plan.truncated = be.OrphanEventsTruncated
	orphans, err := restoreEvents(p, be.OrphanEvents)
	if err != nil {
		return nil, err
	}
	// the log oldest first: orphans (their runs were deleted, so they are
	// older as a rule), then the runs in order, then by time (stable)
	for i := len(orphans) - 1; i >= 0; i-- {
		plan.events = append(plan.events, planEvent{run: -1, ev: orphans[i]})
	}
	display := displayRunIndex(runs)
	for i, r := range runs {
		rp, err := l.restoreRun(p, item, r, i == display)
		if err != nil {
			return nil, err
		}
		plan.runs = append(plan.runs, rp)
		plan.truncated = plan.truncated || r.EventsTruncated
		evs, err := restoreEvents(p, r.Events)
		if err != nil {
			return nil, err
		}
		for j := len(evs) - 1; j >= 0; j-- {
			plan.events = append(plan.events, planEvent{run: i, ev: evs[j]})
		}
	}
	slices.SortStableFunc(plan.events, func(a, b planEvent) int { return strings.Compare(a.ev.OccurredAt, b.ev.OccurredAt) })
	for _, raw := range be.UserTags {
		name, key, err := userTagName(raw)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(plan.tags, func(t tagName) bool { return t.key == key }) {
			continue
		}
		if len(plan.tags) == maxEntryTags {
			return nil, invalid("more than %d tags", maxEntryTags)
		}
		plan.tags = append(plan.tags, tagName{name, key})
	}
	return plan, nil
}

// displayRunIndex applies refreshDisplayRun's rule to runs (in number
// order): the latest run, except that a dropped repeat gives way to the
// latest completed run.
func displayRunIndex(runs []BackupRun) int {
	last := len(runs) - 1
	if runs[last].Number > 1 && runs[last].Status == Dropped {
		for i := last - 1; i >= 0; i-- {
			if runs[i].Status == Completed {
				return i
			}
		}
	}
	return last
}

// restoreRun validates one run: its state like ValidateEntry, and its stored
// progress values, which must be eligible progress of the kind. The display
// run's values are checked against the item's totals (the active keys like
// ValidateEntry); the other runs are stored as written, so their values are
// bounded only by the largest value the library takes (a total can be
// lowered after a run was finished). The status of a past run is not
// checked either: the app can store any. Unit notes are checked like
// SetUnitNote except for the total (see checkUnitNote), then the stamps.
func (l *Library) restoreRun(p *prepared, item *Item, r BackupRun, display bool) (runPlan, error) {
	at := fmt.Sprintf("run %d ", r.Number)
	started, err := restoreDay(at+"started_on", r.StartedOn)
	if err != nil {
		return runPlan{}, err
	}
	finished, err := restoreDay(at+"finished_on", r.FinishedOn)
	if err != nil {
		return runPlan{}, err
	}
	active := map[string]float64{}
	keys := make([]string, 0, len(r.Progress))
	for k := range r.Progress {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if display && slices.Contains(p.progress, k) {
			active[k] = r.Progress[k]
			continue
		}
		def, ok := p.def.Progress.Track(k)
		if !ok {
			return runPlan{}, invalid("progress %q is not a progress of kind %q", plugin.TruncateRunes(k, 40), p.def.Key)
		}
		total, bounded := progressBound(def, item)
		if !display {
			total, bounded = 0, false
		}
		if err := checkProgressValue(def, r.Progress[k], total, bounded); err != nil {
			return runPlan{}, err
		}
	}
	if err := l.ValidateEntry(p.def, item, Entry{Status: r.Status, Rating: r.Rating, Review: r.Review,
		StartedOn: started, FinishedOn: finished, Progress: active}); err != nil {
		return runPlan{}, err
	}
	rp := runPlan{run: r}
	if rp.run.Progress == nil {
		rp.run.Progress = map[string]float64{}
	}
	if rp.createdAt, err = restoreStamp(at+"created_at", r.CreatedAt); err != nil {
		return runPlan{}, err
	}
	if rp.updatedAt, err = restoreStamp(at+"updated_at", r.UpdatedAt); err != nil {
		return runPlan{}, err
	}
	seen := map[string]bool{}
	for _, n := range r.UnitNotes {
		if err := checkUnitNote(p.def, n); err != nil {
			return runPlan{}, err
		}
		id := fmt.Sprintf("%s %d", n.ProgressKey, n.Unit)
		if seen[id] {
			return runPlan{}, invalid("the unit note on %s %d appears twice", plugin.TruncateRunes(n.ProgressKey, 40), n.Unit)
		}
		seen[id] = true
		if n.CreatedAt, err = restoreStamp("unit note created_at", n.CreatedAt); err != nil {
			return runPlan{}, err
		}
		if n.UpdatedAt, err = restoreStamp("unit note updated_at", n.UpdatedAt); err != nil {
			return runPlan{}, err
		}
		rp.notes = append(rp.notes, n)
	}
	return rp, nil
}

// checkUnitNote applies SetUnitNote's rules to a backed-up unit note, except
// the item's total: a note is stored as written even when the total was
// lowered after it (a conversion clamps progress, never notes), so the unit
// is bounded only by the largest value the library takes. A blank note
// (SetUnitNote deletes it) is refused.
func checkUnitNote(kind plugin.KindDef, n BackupUnitNote) error {
	def, ok := kind.Progress.Track(n.ProgressKey)
	if !ok {
		return invalid("unit note progress %q is not a progress of kind %q", plugin.TruncateRunes(n.ProgressKey, 40), kind.Key)
	}
	if def.Type != plugin.Count && def.Type != plugin.Pages {
		return invalid("notes can only be added to count or pages progress, not %q", n.ProgressKey)
	}
	if n.Unit < 1 {
		return invalid("the unit must be at least 1")
	}
	if float64(n.Unit) > maxProgressValue {
		return invalid("the unit %d is too large", n.Unit)
	}
	if strings.TrimSpace(n.Body) == "" {
		return invalid("a unit note is empty")
	}
	if utf8.RuneCountInString(n.Body) > MaxUnitNoteRunes {
		return invalid("the note is longer than %d characters", MaxUnitNoteRunes)
	}
	return cleanText("note", n.Body, multiLine)
}

// restoreEvents validates a backed-up change log against the prepared item:
// at most maxBackupEvents, a known type, origin and progress key (only a
// progress event carries one), an RFC 3339 time and finite numbers. It
// returns the events with their time stamps in the stored form. The order is
// kept as backed up (newest first), restoreEntry reverses it.
func restoreEvents(p *prepared, events []BackupEvent) ([]BackupEvent, error) {
	if len(events) > maxBackupEvents {
		return nil, invalid("entry has more than %d events", maxBackupEvents)
	}
	out := make([]BackupEvent, 0, len(events))
	for _, ev := range events {
		switch ev.Type {
		case eventProgress:
			if ev.ProgressKey == "" {
				return nil, invalid("a progress event needs a progress key")
			}
			if _, ok := p.def.Progress.Track(ev.ProgressKey); !ok {
				return nil, invalid("event progress %q is not a progress of kind %q", plugin.TruncateRunes(ev.ProgressKey, 40), p.def.Key)
			}
		case eventStatus, eventRating:
			if ev.ProgressKey != "" {
				return nil, invalid("a %s event must not carry a progress key", ev.Type)
			}
		default:
			return nil, invalid("event type %q must be one of progress, status, rating", plugin.TruncateRunes(ev.Type, 40))
		}
		if !validOrigin(EventOrigin(ev.Origin)) {
			return nil, invalid("event origin %q must be one of manual, import, restore, bulk", plugin.TruncateRunes(ev.Origin, 40))
		}
		stamp, err := restoreStamp("event occurred_at", ev.OccurredAt)
		if err != nil {
			return nil, err
		}
		if stamp == "" {
			return nil, invalid("event occurred_at is missing")
		}
		for _, n := range []*float64{ev.OldNum, ev.NewNum} {
			if n != nil && (math.IsNaN(*n) || math.IsInf(*n, 0)) {
				return nil, invalid("event numbers must be finite")
			}
		}
		ev.OccurredAt = stamp
		out = append(out, ev)
	}
	return out, nil
}

// writeRestore writes the planned item in one transaction.
func (l *Library) writeRestore(ctx context.Context, bi BackupItem, plan *restorePlan, syncState string) (int64, error) {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("restore item: %w", err)
	}
	defer tx.Rollback()
	id, err := insertItem(ctx, tx, l.userID, bi.PluginID, bi.Kind, plan.data, syncState, plan.p)
	if err != nil {
		return 0, err
	}
	if plan.createdAt != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE items SET created_at = ? WHERE id = ? AND user_id = ?`, plan.createdAt, id, l.userID); err != nil {
			return 0, fmt.Errorf("restore item: %w", err)
		}
	}
	if plan.updatedAt != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE items SET updated_at = ? WHERE id = ? AND user_id = ?`, plan.updatedAt, id, l.userID); err != nil {
			return 0, fmt.Errorf("restore item: %w", err)
		}
	}
	if plan.coverSource != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE items SET cover_source = ? WHERE id = ? AND user_id = ?`, plan.coverSource, id, l.userID); err != nil {
			return 0, fmt.Errorf("restore item: %w", err)
		}
	}
	if err := restoreCredits(ctx, tx, l.userID, id, bi.PluginID, plan.p.source, plan.credits); err != nil {
		return 0, err
	}
	if err := insertAchievements(ctx, tx, id, bi.Achievements); err != nil {
		return 0, err
	}
	if bi.AchievementsCompleted > 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO achievement_sets(item_id, completed_total) VALUES (?, ?)`, id, bi.AchievementsCompleted); err != nil {
			return 0, fmt.Errorf("restore achievements: %w", err)
		}
	}
	if plan.entry != nil {
		if err := writeRestoredEntry(ctx, tx, l.userID, id, plan.entry); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("restore item: %w", err)
	}
	return id, nil
}

// orNow is the SQL value of a stored stamp: NULL for "" (the column then
// takes now through COALESCE).
func orNow(stamp string) any {
	if stamp == "" {
		return nil
	}
	return stamp
}

// writeRestoredEntry writes a planned entry of item itemID: the entry row,
// its runs with their numbers, progress values and unit notes, the change
// log oldest first, the own tags, then the display run.
func writeRestoredEntry(ctx context.Context, tx *sql.Tx, userID, itemID int64, e *entryPlan) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO `+tableEntries+`(item_id, notes, added_at, updated_at)
		VALUES (?, ?, COALESCE(?, `+nowSQL+`), COALESCE(?, `+nowSQL+`))`, itemID, e.notes, orNow(e.addedAt), orNow(e.updatedAt)); err != nil {
		return fmt.Errorf("restore entry: %w", err)
	}
	runIDs := make([]int64, len(e.runs))
	for i, rp := range e.runs {
		r := rp.run
		var rating, started, finished any
		if r.Rating != nil {
			rating = *r.Rating
		}
		if r.StartedOn != nil {
			started = *r.StartedOn
		}
		if r.FinishedOn != nil {
			finished = *r.FinishedOn
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO `+tableRuns+`(item_id, number, status, rating, review, started_on, finished_on, created_at, updated_at)
			VALUES (?,?,?,?,?,?,?,COALESCE(?, `+nowSQL+`),COALESCE(?, `+nowSQL+`))`,
			itemID, r.Number, string(r.Status), rating, r.Review, started, finished, orNow(rp.createdAt), orNow(rp.updatedAt))
		if err != nil {
			return fmt.Errorf("restore run: %w", err)
		}
		if runIDs[i], err = res.LastInsertId(); err != nil {
			return fmt.Errorf("restore run: %w", err)
		}
		keys := make([]string, 0, len(r.Progress))
		for k := range r.Progress {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			if _, err := tx.ExecContext(ctx, `INSERT INTO `+tableRunProgress+`(run_id, key, value) VALUES (?,?,?)`, runIDs[i], k, r.Progress[k]); err != nil {
				return fmt.Errorf("restore run progress: %w", err)
			}
		}
		for _, n := range rp.notes {
			if _, err := tx.ExecContext(ctx, `INSERT INTO `+tableUnitNotes+`(run_id, progress_key, unit, body, created_at, updated_at)
				VALUES (?,?,?,?,COALESCE(?, `+nowSQL+`),COALESCE(?, `+nowSQL+`))`,
				runIDs[i], n.ProgressKey, n.Unit, n.Body, orNow(n.CreatedAt), orNow(n.UpdatedAt)); err != nil {
				return fmt.Errorf("restore unit note: %w", err)
			}
		}
	}
	for _, pe := range e.events {
		var runID any
		if pe.run >= 0 {
			runID = runIDs[pe.run]
		}
		if err := restoreEvent(ctx, tx, itemID, runID, pe.ev); err != nil {
			return err
		}
	}
	for _, t := range e.tags {
		if _, err := tx.ExecContext(ctx, `INSERT INTO user_tags(user_id, name, name_key, created_at) VALUES (?, ?, ?, `+nowSQL+`)
			ON CONFLICT(user_id, name_key) DO NOTHING`, userID, t.name, t.key); err != nil {
			return fmt.Errorf("restore tags: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO entry_user_tags(item_id, tag_id)
			SELECT ?, id FROM user_tags WHERE user_id = ? AND name_key = ?`, itemID, userID, t.key); err != nil {
			return fmt.Errorf("restore tags: %w", err)
		}
	}
	return refreshDisplayRun(ctx, tx, itemID)
}

// restoreEvent appends one backed-up event of run runID (nil: its run was
// deleted) with its stored time stamp and origin, so the restored log keeps
// the history of the backup.
func restoreEvent(ctx context.Context, tx *sql.Tx, itemID int64, runID any, ev BackupEvent) error {
	var oldV, newV any
	if ev.OldNum != nil {
		oldV = *ev.OldNum
	}
	if ev.NewNum != nil {
		newV = *ev.NewNum
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO `+tableEntryEvents+`(item_id, run_id, occurred_at, event_type, progress_key, old_num, new_num, old_text, new_text, origin)
		VALUES (?,?,?,?,?,?,?,?,?,?)`,
		itemID, runID, ev.OccurredAt, ev.Type, ev.ProgressKey, oldV, newV, ev.OldText, ev.NewText, ev.Origin); err != nil {
		return fmt.Errorf("restore event: %w", err)
	}
	return nil
}

// restoreCredits writes the credits of a restored item. Unlike SaveCredits
// it never changes an existing person: a person with the same (plugin,
// source, source id) is linked as it is (name, URL and image stay; the
// normal sync refreshes sourced people), a missing one is created from the
// backup's data.
func restoreCredits(ctx context.Context, tx *sql.Tx, userID, itemID int64, pluginID, source string, credits []plugin.Credit) error {
	for i, c := range credits {
		pid, err := restorePerson(ctx, tx, userID, pluginID, source, c.Person)
		if err != nil {
			return err
		}
		var with any
		if c.With != nil {
			id, err := restorePerson(ctx, tx, userID, pluginID, source, *c.With)
			if err != nil {
				return err
			}
			with = id
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO credits(item_id, seq, role, detail, person_id, counterpart_person_id, counterpart_role)
			VALUES (?,?,?,?,?,?,?)`, itemID, i, c.Role, c.Detail, pid, with, c.WithRole); err != nil {
			return fmt.Errorf("restore credits: %w", err)
		}
	}
	return nil
}

func restorePerson(ctx context.Context, tx *sql.Tx, userID int64, pluginID, source string, p plugin.PersonRef) (int64, error) {
	sid := strings.TrimSpace(p.ID)
	if _, err := tx.ExecContext(ctx, `INSERT INTO `+tablePeople+`(user_id, plugin_id, source, source_id, name, image_path, external_url)
		VALUES (?,?,?,?,?,?,?) ON CONFLICT(user_id, plugin_id, source, source_id) DO NOTHING`,
		userID, pluginID, source, sid, strings.TrimSpace(p.Name), p.ImageURL, p.URL); err != nil {
		return 0, fmt.Errorf("restore person: %w", err)
	}
	var id int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM `+tablePeople+` WHERE user_id = ? AND plugin_id = ? AND source = ? AND source_id = ?`,
		userID, pluginID, source, sid).Scan(&id); err != nil {
		return 0, fmt.Errorf("restore person: %w", err)
	}
	return id, nil
}
