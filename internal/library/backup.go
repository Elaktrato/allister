package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/allister/allister/internal/covers"
	"github.com/allister/allister/internal/plugin"
)

// Backup records (format_version 8 of the universal backup; BackupEntryV1 is
// the entry of format 1). The JSON names are part of the backup format:
// change them only together with the format version. sync_state is
// deliberately not stored: a restore decides it.

// BackupItem is one item of a backup with all its parts and, when the item is
// in the list, its entry.
//
// Cover holds the base name of a local cover file (the archive carries it as
// covers/<name>); CoverURL holds a remote cover URL that was never
// downloaded. At most one of them is set. CoverMissing is set by the archive
// writer when the item referenced a local cover that could not be included
// (file missing or name not acceptable); Cover is then "". CoverSource is
// the remote URL a local cover was downloaded from (restored only with the
// cover file). Banner, Trailer and Links are format 5.
type BackupItem struct {
	PluginID     string                       `json:"plugin_id"`
	Kind         string                       `json:"kind"`
	Source       string                       `json:"source"`
	SourceID     string                       `json:"source_id"`
	Titles       []plugin.Title               `json:"titles"`
	Fields       map[string]plugin.FieldValue `json:"fields,omitempty"`
	Genres       []string                     `json:"genres,omitempty"`
	Tags         []plugin.Tag                 `json:"tags,omitempty"`
	ExternalIDs  map[string]string            `json:"external_ids,omitempty"`
	ExternalURL  string                       `json:"external_url,omitempty"`
	Relations    []plugin.Relation            `json:"relations,omitempty"`
	Credits      []BackupCredit               `json:"credits,omitempty"`
	Cover        string                       `json:"cover,omitempty"`
	CoverURL     string                       `json:"cover_url,omitempty"`
	CoverMissing bool                         `json:"cover_missing,omitempty"`
	CoverSource  string                       `json:"cover_source,omitempty"`
	// Banner is the banner image: a local file name (archived as
	// covers/<name>, like Cover) or its https URL while it was not
	// downloaded. BannerMissing works like CoverMissing.
	Banner        string         `json:"banner,omitempty"`
	BannerMissing bool           `json:"banner_missing,omitempty"`
	Trailer       *BackupTrailer `json:"trailer,omitempty"`
	Links         []plugin.Link  `json:"links,omitempty"`
	ProgressKeys  []string       `json:"progress_keys"`
	CreatedAt     string         `json:"created_at,omitempty"` // RFC 3339 UTC
	UpdatedAt     string         `json:"updated_at,omitempty"` // RFC 3339 UTC
	Entry         *BackupEntry   `json:"entry,omitempty"`
	// Achievements (format 8) are the item's achievements in the source's
	// order; AchievementsCompleted is how many there were when an import
	// last completed the entry for having all of them.
	Achievements          []plugin.Achievement `json:"achievements,omitempty"`
	AchievementsCompleted int                  `json:"achievements_completed,omitempty"`
	// Groups (format 9) are the unit counts of the item's groups.
	Groups []plugin.GroupCount `json:"groups,omitempty"`
}

// BackupTrailer is the trailer of a backed-up item (format 5): its https
// link and its thumbnail, a local file name (archived as covers/<name>) or
// an https URL. ThumbnailMissing works like BackupItem.CoverMissing.
type BackupTrailer struct {
	URL              string `json:"url"`
	Thumbnail        string `json:"thumbnail,omitempty"`
	ThumbnailMissing bool   `json:"thumbnail_missing,omitempty"`
}

// BackupCredit is a credit of a backed-up item.
type BackupCredit struct {
	Role     string        `json:"role"`
	Detail   string        `json:"detail,omitempty"`
	Person   BackupPerson  `json:"person"`
	With     *BackupPerson `json:"with,omitempty"`
	WithRole string        `json:"with_role,omitempty"`
}

// BackupPerson is a credited person. ImageURL is only a REMOTE photo URL:
// downloaded photos are not part of a backup (the sync after a restore
// fetches them again).
type BackupPerson struct {
	SourceID string `json:"source_id"`
	Name     string `json:"name"`
	URL      string `json:"url,omitempty"`
	ImageURL string `json:"image_url,omitempty"`
}

// BackupEntry is the list entry of a backed-up item (format 2): its notes,
// every run in number order (1..n), its own tags (names ordered by key) and
// its stamps. The display run is not stored: a restore recomputes it.
// OrphanEvents are the changes whose run was deleted (they still feed the
// activity history); events of the runs are in the runs. Together the entry
// carries the newest maxBackupEvents changes; the run (or the orphans) whose
// older changes stayed behind is marked EventsTruncated.
type BackupEntry struct {
	Notes                 string        `json:"notes"`
	Runs                  []BackupRun   `json:"runs"`
	UserTags              []string      `json:"user_tags,omitempty"`
	OrphanEvents          []BackupEvent `json:"orphan_events,omitempty"`
	OrphanEventsTruncated bool          `json:"orphan_events_truncated,omitempty"`
	AddedAt               string        `json:"added_at,omitempty"`   // RFC 3339 UTC
	UpdatedAt             string        `json:"updated_at,omitempty"` // RFC 3339 UTC
}

// BackupRun is one run of a backed-up entry. Rating is null when unrated;
// the dates are YYYY-MM-DD or null; Progress holds EVERY stored value of the
// run, also those of keys that are not active. Events holds the run's
// changes, newest first.
type BackupRun struct {
	Number          int                `json:"number"`
	Status          Status             `json:"status"`
	Rating          *int               `json:"rating"`
	Review          string             `json:"review"`
	StartedOn       *string            `json:"started_on"`
	FinishedOn      *string            `json:"finished_on"`
	Progress        map[string]float64 `json:"progress"`
	UnitNotes       []BackupUnitNote   `json:"unit_notes,omitempty"`
	Events          []BackupEvent      `json:"events,omitempty"`
	EventsTruncated bool               `json:"events_truncated,omitempty"`
	CreatedAt       string             `json:"created_at,omitempty"` // RFC 3339 UTC
	UpdatedAt       string             `json:"updated_at,omitempty"` // RFC 3339 UTC
}

// BackupUnitNote is the note on one unit of a run's progress track.
type BackupUnitNote struct {
	ProgressKey string `json:"progress_key"`
	Unit        int    `json:"unit"`
	Body        string `json:"body"`
	CreatedAt   string `json:"created_at,omitempty"` // RFC 3339 UTC
	UpdatedAt   string `json:"updated_at,omitempty"` // RFC 3339 UTC
}

// BackupEntryV1 is the list entry of a format-1 backup: one state with a
// comment, all stored progress values and the change log (newest first).
// Upgrade turns it into the format-2 entry a restore writes.
type BackupEntryV1 struct {
	Status          Status             `json:"status"`
	Rating          *int               `json:"rating"`
	Comment         string             `json:"comment"`
	StartedOn       *string            `json:"started_on"`
	FinishedOn      *string            `json:"finished_on"`
	Progress        map[string]float64 `json:"progress"`
	UpdatedAt       string             `json:"updated_at,omitempty"` // RFC 3339 UTC
	Events          []BackupEvent      `json:"events,omitempty"`
	EventsTruncated bool               `json:"events_truncated,omitempty"`
}

// Upgrade returns the format-2 entry of a format-1 entry: its state, progress
// and change log become run 1, the comment the entry's notes, and its stamp
// the entry's and the run's stamps (as a format-1 restore wrote them).
func (e BackupEntryV1) Upgrade() BackupEntry {
	return BackupEntry{Notes: e.Comment, AddedAt: e.UpdatedAt, UpdatedAt: e.UpdatedAt, Runs: []BackupRun{{
		Number: 1, Status: e.Status, Rating: e.Rating, StartedOn: e.StartedOn, FinishedOn: e.FinishedOn, Progress: e.Progress,
		Events: e.Events, EventsTruncated: e.EventsTruncated, CreatedAt: e.UpdatedAt, UpdatedAt: e.UpdatedAt}}}
}

// BackupEvent is one change of an entry's log, as stored: OccurredAt is an RFC
// 3339 UTC time, Type is progress, status or rating, OldNum/NewNum carry the
// progress values or the rating (rating null is "unrated"), OldText/NewText
// the statuses, and Origin says who made the change.
type BackupEvent struct {
	OccurredAt  string   `json:"occurred_at"`
	Type        string   `json:"type"`
	ProgressKey string   `json:"progress_key,omitempty"`
	OldNum      *float64 `json:"old_num,omitempty"`
	NewNum      *float64 `json:"new_num,omitempty"`
	OldText     string   `json:"old_text,omitempty"`
	NewText     string   `json:"new_text,omitempty"`
	Origin      string   `json:"origin,omitempty"`
}

// fileNameRE is the shape of a local image file name in a backup.
var fileNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ValidFileName reports whether s is acceptable as a local image file name
// in a backup: 1 to 128 ASCII letters, digits, '.', '_' or '-', starting with
// a letter or digit, without "..". It never contains a path separator.
func ValidFileName(s string) bool {
	return fileNameRE.MatchString(s) && !strings.Contains(s, "..")
}

const (
	maxRestoreTitles = 200
	maxRestoreExtIDs = 100
	stampLayout      = "2006-01-02T15:04:05Z"
	// maxBackupEvents caps the change log an entry carries in a backup: the
	// newest events are kept, older ones stay in the database behind
	// EventsTruncated. Restore accepts no more than this per entry, so every
	// backup the writer produces can be restored.
	maxBackupEvents = 5000
)

// BackupItems calls fn for every stored item, in ascending id order,
// regardless of whether its plugin is enabled or even installed (the backup
// selects by data). Items are read in batches of batch ids (default 200 when
// batch <= 0) with one IN (...) query per child table and bound parameters;
// only one batch is held in memory. An error from fn stops the iteration and
// is returned.
//
// Consistency: every transaction of this library is a write lock (the
// database opens transactions IMMEDIATE), so a long read transaction would
// block every edit for the whole download. Instead each batch is read with
// its own queries over an id range (id > last id of the previous batch).
// Each item is internally consistent as far as one batch's queries see it;
// edits made while a backup runs may or may not be included, and an item
// edited between two child queries of its batch can mix old and new parts.
// That is accepted for a single-user application.
func (l *Library) BackupItems(ctx context.Context, batch int, fn func(BackupItem) error) error {
	if batch <= 0 {
		batch = 200
	}
	var last int64
	for {
		items, ids, err := l.backupBatch(ctx, last, batch)
		if err != nil {
			return err
		}
		if len(items) == 0 {
			return nil
		}
		for i := range items {
			if err := fn(items[i]); err != nil {
				return err
			}
		}
		last = ids[len(ids)-1]
		if len(items) < batch {
			return nil
		}
	}
}

// backupBatch reads up to n of the view user's items with id > after and
// all their parts (the child queries are keyed by those owned ids).
func (l *Library) backupBatch(ctx context.Context, after int64, n int) ([]BackupItem, []int64, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT id, plugin_id, kind, source, source_id, cover_path, cover_source, external_url, progress_keys, created_at, updated_at,
		banner_path, trailer_url, trailer_thumb
		FROM items WHERE user_id = ? AND id > ? ORDER BY id LIMIT ?`, l.userID, after, n)
	if err != nil {
		return nil, nil, fmt.Errorf("backup items: %w", err)
	}
	var items []BackupItem
	var ids []int64
	for rows.Next() {
		var id int64
		var bi BackupItem
		var cover, pk string
		var tr BackupTrailer
		if err := rows.Scan(&id, &bi.PluginID, &bi.Kind, &bi.Source, &bi.SourceID, &cover, &bi.CoverSource, &bi.ExternalURL, &pk, &bi.CreatedAt, &bi.UpdatedAt,
			&bi.Banner, &tr.URL, &tr.Thumbnail); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("backup items: %w", err)
		}
		if err := decodeKeys(pk, &bi.ProgressKeys); err != nil {
			rows.Close()
			return nil, nil, err
		}
		if bi.ProgressKeys == nil {
			bi.ProgressKeys = []string{}
		}
		if covers.IsRemote(cover) {
			bi.CoverURL, bi.CoverSource = cover, ""
		} else {
			bi.Cover = cover
		}
		if tr.URL != "" {
			bi.Trailer = &tr
		}
		items = append(items, bi)
		ids = append(ids, id)
	}
	if err := closeRows(rows); err != nil {
		return nil, nil, fmt.Errorf("backup items: %w", err)
	}
	if len(items) == 0 {
		return nil, nil, nil
	}
	if err := l.backupParts(ctx, ids, items); err != nil {
		return nil, nil, err
	}
	return items, ids, nil
}

// eachRow runs query over the batch's ids (bound as IN (...) parameters) and
// calls scan for every row with the index of its item in the batch. extra
// are bound after the ids (for placeholders that follow the IN list).
func (l *Library) eachRow(ctx context.Context, query string, ids []int64, scan func(rows *sql.Rows) (int64, error), add func(i int) error, extra ...any) error {
	args := make([]any, len(ids), len(ids)+len(extra))
	pos := make(map[int64]int, len(ids))
	for i, id := range ids {
		args[i] = id
		pos[id] = i
	}
	args = append(args, extra...)
	rows, err := l.db.QueryContext(ctx, strings.Replace(query, "(?)", "("+placeholders(len(ids))+")", 1), args...)
	if err != nil {
		return fmt.Errorf("backup items: %w", err)
	}
	for rows.Next() {
		id, err := scan(rows)
		if err != nil {
			rows.Close()
			return fmt.Errorf("backup items: %w", err)
		}
		if i, ok := pos[id]; ok {
			if err := add(i); err != nil {
				rows.Close()
				return fmt.Errorf("backup items: %w", err)
			}
		}
	}
	if err := closeRows(rows); err != nil {
		return fmt.Errorf("backup items: %w", err)
	}
	return nil
}

// backupParts fills the child parts of a batch: one query per table.
func (l *Library) backupParts(ctx context.Context, ids []int64, items []BackupItem) error {
	var id int64
	var a, b string
	if err := l.eachRow(ctx, `SELECT item_id, lang, text FROM item_titles WHERE item_id IN (?) ORDER BY item_id, rowid`, ids,
		func(r *sql.Rows) (int64, error) { return id, r.Scan(&id, &a, &b) },
		func(i int) error {
			items[i].Titles = append(items[i].Titles, plugin.Title{Lang: a, Text: b})
			return nil
		}); err != nil {
		return err
	}

	accs := make([]*fieldAcc, len(items))
	var key, vtype string
	var text, date sql.NullString
	var num sql.NullFloat64
	if err := l.eachRow(ctx, `SELECT item_id, key, vtype, text, num, date FROM item_fields WHERE item_id IN (?) ORDER BY item_id, key, seq`, ids,
		func(r *sql.Rows) (int64, error) { return id, r.Scan(&id, &key, &vtype, &text, &num, &date) },
		func(i int) error {
			if accs[i] == nil {
				accs[i] = newFieldAcc()
			}
			var tp, dp *string
			var np *float64
			if text.Valid {
				s := text.String
				tp = &s
			}
			if date.Valid {
				s := date.String
				dp = &s
			}
			if num.Valid {
				f := num.Float64
				np = &f
			}
			return accs[i].add(key, vtype, tp, np, dp)
		}); err != nil {
		return err
	}
	for i, acc := range accs {
		if acc != nil && len(acc.vals) > 0 {
			items[i].Fields = acc.vals
			l.listCompat(items[i].PluginID, items[i].Kind, items[i].Fields)
		}
	}

	if err := l.eachRow(ctx, `SELECT item_id, label, url FROM item_links WHERE item_id IN (?) ORDER BY item_id, seq`, ids,
		func(r *sql.Rows) (int64, error) { return id, r.Scan(&id, &a, &b) },
		func(i int) error {
			items[i].Links = append(items[i].Links, plugin.Link{Label: a, URL: b})
			return nil
		}); err != nil {
		return err
	}

	var g plugin.GroupCount
	if err := l.eachRow(ctx, `SELECT item_id, number, units FROM item_groups WHERE item_id IN (?) ORDER BY item_id, number`, ids,
		func(r *sql.Rows) (int64, error) { return id, r.Scan(&id, &g.Number, &g.Units) },
		func(i int) error { items[i].Groups = append(items[i].Groups, g); return nil }); err != nil {
		return err
	}

	var ach plugin.Achievement
	if err := l.eachRow(ctx, `SELECT item_id, key, name, description, unlocked, unlocked_at FROM achievements WHERE item_id IN (?) ORDER BY item_id, seq`, ids,
		func(r *sql.Rows) (_ int64, err error) {
			ach, err = scanAchievement(r, &id)
			return id, err
		},
		func(i int) error {
			items[i].Achievements = append(items[i].Achievements, ach)
			return nil
		}); err != nil {
		return err
	}
	var completed int
	if err := l.eachRow(ctx, `SELECT item_id, completed_total FROM achievement_sets WHERE item_id IN (?)`, ids,
		func(r *sql.Rows) (int64, error) { return id, r.Scan(&id, &completed) },
		func(i int) error { items[i].AchievementsCompleted = completed; return nil }); err != nil {
		return err
	}

	if err := l.eachRow(ctx, `SELECT item_id, type, value FROM external_ids WHERE item_id IN (?) ORDER BY item_id, type`, ids,
		func(r *sql.Rows) (int64, error) { return id, r.Scan(&id, &a, &b) },
		func(i int) error {
			if items[i].ExternalIDs == nil {
				items[i].ExternalIDs = map[string]string{}
			}
			items[i].ExternalIDs[a] = b
			return nil
		}); err != nil {
		return err
	}

	var rel plugin.Relation
	var tj, fj string
	if err := l.eachRow(ctx, `SELECT item_id, kind, source, source_id, kind_item, cover_url, url, titles_json, fields_json
		FROM `+tableRelations+` WHERE item_id IN (?) ORDER BY item_id, seq`, ids,
		func(r *sql.Rows) (int64, error) {
			rel = plugin.Relation{}
			return id, r.Scan(&id, &rel.Kind, &rel.Item.Source, &rel.Item.ID, &rel.Item.Kind, &rel.Item.CoverURL, &rel.Item.URL, &tj, &fj)
		},
		func(i int) error {
			if err := json.Unmarshal([]byte(tj), &rel.Item.Titles); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(fj), &rel.Item.Fields); err != nil {
				return err
			}
			if len(rel.Item.Titles) == 0 {
				rel.Item.Titles = nil
			}
			if len(rel.Item.Fields) == 0 {
				rel.Item.Fields = nil
			}
			items[i].Relations = append(items[i].Relations, rel)
			return nil
		}); err != nil {
		return err
	}

	var termKind, term string
	var rank sql.NullInt64
	var spoiler int
	if err := l.eachRow(ctx, `SELECT item_id, kind, term, rank, spoiler FROM item_terms WHERE item_id IN (?) ORDER BY item_id, kind, seq`, ids,
		func(r *sql.Rows) (int64, error) { return id, r.Scan(&id, &termKind, &term, &rank, &spoiler) },
		func(i int) error {
			if termKind == "genre" {
				items[i].Genres = append(items[i].Genres, term)
				return nil
			}
			t := plugin.Tag{Name: term, Spoiler: spoiler != 0}
			if rank.Valid {
				r := int(rank.Int64)
				t.Rank = &r
			}
			items[i].Tags = append(items[i].Tags, t)
			return nil
		}); err != nil {
		return err
	}

	var c BackupCredit
	var pimg string
	var wsid, wname, wurl, wimg sql.NullString
	if err := l.eachRow(ctx, `SELECT c.item_id, c.role, c.detail, c.counterpart_role,
		p.source_id, p.name, p.external_url, p.image_path, w.source_id, w.name, w.external_url, w.image_path
		FROM credits c JOIN `+tablePeople+` p ON p.id = c.person_id
		LEFT JOIN `+tablePeople+` w ON w.id = c.counterpart_person_id
		WHERE c.item_id IN (?) AND p.user_id = ? AND (w.id IS NULL OR w.user_id = ?) ORDER BY c.item_id, c.seq`, ids,
		func(r *sql.Rows) (int64, error) {
			c = BackupCredit{}
			return id, r.Scan(&id, &c.Role, &c.Detail, &c.WithRole, &c.Person.SourceID, &c.Person.Name, &c.Person.URL, &pimg,
				&wsid, &wname, &wurl, &wimg)
		},
		func(i int) error {
			if covers.IsRemote(pimg) {
				c.Person.ImageURL = pimg
			}
			if wsid.Valid {
				c.With = &BackupPerson{SourceID: wsid.String, Name: wname.String, URL: wurl.String}
				if covers.IsRemote(wimg.String) {
					c.With.ImageURL = wimg.String
				}
			}
			items[i].Credits = append(items[i].Credits, c)
			return nil
		}, l.userID, l.userID); err != nil {
		return err
	}

	return l.backupEntries(ctx, ids, items)
}

// backupEntries fills the entries of a batch: the entry rows, their runs with
// every stored progress value and unit note, their own tags and the change
// log. Rows of an item without an entry (its entry was removed) have no
// place in a backup.
func (l *Library) backupEntries(ctx context.Context, ids []int64, items []BackupItem) error {
	var id int64
	var notes, added, updated string
	if err := l.eachRow(ctx, `SELECT item_id, notes, added_at, updated_at FROM `+tableEntries+` WHERE item_id IN (?)`, ids,
		func(r *sql.Rows) (int64, error) { return id, r.Scan(&id, &notes, &added, &updated) },
		func(i int) error {
			items[i].Entry = &BackupEntry{Notes: notes, AddedAt: added, UpdatedAt: updated, Runs: []BackupRun{}}
			return nil
		}); err != nil {
		return err
	}

	// where each run sits: its item's index in the batch and its index in
	// the entry's runs
	type place struct{ item, run int }
	runs := map[int64]place{}
	var runID int64
	var br BackupRun
	var status string
	var rating sql.NullInt64
	var started, finished sql.NullString
	if err := l.eachRow(ctx, `SELECT item_id, id, number, status, rating, review, started_on, finished_on, created_at, updated_at
		FROM `+tableRuns+` WHERE item_id IN (?) ORDER BY item_id, number`, ids,
		func(r *sql.Rows) (int64, error) {
			br = BackupRun{}
			return id, r.Scan(&id, &runID, &br.Number, &status, &rating, &br.Review, &started, &finished, &br.CreatedAt, &br.UpdatedAt)
		},
		func(i int) error {
			e := items[i].Entry
			if e == nil {
				return nil
			}
			br.Status, br.Progress = Status(status), map[string]float64{}
			if rating.Valid {
				v := int(rating.Int64)
				br.Rating = &v
			}
			if started.Valid && started.String != "" {
				v := started.String
				br.StartedOn = &v
			}
			if finished.Valid && finished.String != "" {
				v := finished.String
				br.FinishedOn = &v
			}
			runs[runID] = place{i, len(e.Runs)}
			e.Runs = append(e.Runs, br)
			return nil
		}); err != nil {
		return err
	}
	run := func(runID int64) *BackupRun {
		p, ok := runs[runID]
		if !ok {
			return nil
		}
		return &items[p.item].Entry.Runs[p.run]
	}

	// every stored value of every run, active or not
	var pkey string
	var pval float64
	if err := l.eachRow(ctx, `SELECT r.item_id, p.run_id, p.key, p.value FROM `+tableRunProgress+` p
		JOIN `+tableRuns+` r ON r.id = p.run_id WHERE r.item_id IN (?)`, ids,
		func(r *sql.Rows) (int64, error) { return id, r.Scan(&id, &runID, &pkey, &pval) },
		func(int) error {
			if r := run(runID); r != nil {
				r.Progress[pkey] = pval
			}
			return nil
		}); err != nil {
		return err
	}

	var un BackupUnitNote
	if err := l.eachRow(ctx, `SELECT r.item_id, n.run_id, n.progress_key, n.unit, n.body, n.created_at, n.updated_at FROM `+tableUnitNotes+` n
		JOIN `+tableRuns+` r ON r.id = n.run_id WHERE r.item_id IN (?) ORDER BY r.item_id, r.number, n.progress_key, n.unit`, ids,
		func(r *sql.Rows) (int64, error) {
			un = BackupUnitNote{}
			return id, r.Scan(&id, &runID, &un.ProgressKey, &un.Unit, &un.Body, &un.CreatedAt, &un.UpdatedAt)
		},
		func(int) error {
			if r := run(runID); r != nil {
				r.UnitNotes = append(r.UnitNotes, un)
			}
			return nil
		}); err != nil {
		return err
	}

	var tag string
	if err := l.eachRow(ctx, `SELECT x.item_id, u.name FROM entry_user_tags x JOIN user_tags u ON u.id = x.tag_id
		WHERE x.item_id IN (?) AND u.user_id = ? ORDER BY x.item_id, u.name_key`, ids,
		func(r *sql.Rows) (int64, error) { return id, r.Scan(&id, &tag) },
		func(i int) error {
			if e := items[i].Entry; e != nil {
				e.UserTags = append(e.UserTags, tag)
			}
			return nil
		}, l.userID); err != nil {
		return err
	}

	// The change log is read newest first; an entry keeps maxBackupEvents of
	// them, each in its run (or among the orphans when its run was deleted),
	// and marks where older ones stayed behind.
	kept := make([]int, len(items))
	var evRun sql.NullInt64
	var occurred, evType, evKey, evOrigin string
	var oldNum, newNum sql.NullFloat64
	var oldText, newText string
	return l.eachRow(ctx, `SELECT item_id, run_id, occurred_at, event_type, progress_key, old_num, new_num, old_text, new_text, origin
		FROM `+tableEntryEvents+` WHERE item_id IN (?) ORDER BY item_id, id DESC`, ids,
		func(r *sql.Rows) (int64, error) {
			return id, r.Scan(&id, &evRun, &occurred, &evType, &evKey, &oldNum, &newNum, &oldText, &newText, &evOrigin)
		},
		func(i int) error {
			e := items[i].Entry
			if e == nil {
				return nil
			}
			var r *BackupRun
			if evRun.Valid {
				r = run(evRun.Int64)
			}
			if kept[i] >= maxBackupEvents {
				if r != nil {
					r.EventsTruncated = true
				} else {
					e.OrphanEventsTruncated = true
				}
				return nil
			}
			kept[i]++
			ev := BackupEvent{OccurredAt: occurred, Type: evType, ProgressKey: evKey, OldText: oldText, NewText: newText, Origin: evOrigin}
			if oldNum.Valid {
				v := oldNum.Float64
				ev.OldNum = &v
			}
			if newNum.Valid {
				v := newNum.Float64
				ev.NewNum = &v
			}
			if r != nil {
				r.Events = append(r.Events, ev)
			} else {
				e.OrphanEvents = append(e.OrphanEvents, ev)
			}
			return nil
		})
}
