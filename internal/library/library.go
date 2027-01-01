// Package library persists the generic media library: items of any plugin
// kind with titles, typed fields, external ids, relations, genres and tags,
// plus the people and credits attached to them.
//
// The library validates data against the KindDef of the item's plugin, taken
// from the registry's validated manifest snapshot. It does NOT check whether a
// plugin is enabled; that is the web layer's job.
//
// Image convention: items.cover_path and people.image_path initially hold
// the remote URL (starting with "http") until the image has been downloaded
// and a local path replaces it via SetCoverPath / SetPersonImagePath.
//
// Dates are calendar days stored as YYYY-MM-DD text.
package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/allister/allister/internal/plugin"
)

// nowSQL is the SQL expression for the current UTC time stamp.
const nowSQL = `strftime('%Y-%m-%dT%H:%M:%SZ','now')`

// SQL table names of people and relations (they were people_g and
// relations_g until migration 00007 retired the legacy tables). Keep every
// use of them going through these constants.
const (
	tablePeople    = "people"
	tableRelations = "relations"
)

var (
	// ErrAlreadySaved: an item with the same (plugin, kind, source, source_id)
	// exists. SaveItem returns an *AlreadySavedError that matches it.
	ErrAlreadySaved = errors.New("library: item already saved")
	// ErrInvalid is wrapped by errors that describe invalid input; the error
	// text carries the human-readable reason.
	ErrInvalid = errors.New("invalid")
	// ErrEntryExists: CreateEntry found an entry for the item already.
	ErrEntryExists = errors.New("library: item already has an entry")
	// ErrNoEntry: the item (or person) does not exist.
	ErrNoEntry = errors.New("library: no such entry")
)

// AlreadySavedError reports the item that already holds the identity.
type AlreadySavedError struct{ ExistingID int64 }

func (e *AlreadySavedError) Error() string {
	return fmt.Sprintf("%s (id %d)", ErrAlreadySaved.Error(), e.ExistingID)
}

// Is makes errors.Is(err, ErrAlreadySaved) true.
func (e *AlreadySavedError) Is(target error) bool { return target == ErrAlreadySaved }

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Item is a stored item with all its parts. Credits are read separately
// (Credits, ItemPeople).
type Item struct {
	ID                                int64
	PluginID, Kind, Source, SourceID  string
	CoverPath, ExternalURL, SyncState string
	Titles                            []plugin.Title
	Fields                            map[string]plugin.FieldValue
	ExternalIDs                       map[string]string
	Relations                         []plugin.Relation
	ProgressKeys                      []string
	Genres                            []string
	Tags                              []plugin.Tag
	// BannerPath is the banner image: its remote URL until it is
	// downloaded, then the local file name (like CoverPath).
	BannerPath string
	// Trailer is the trailer link, nil when there is none. Its
	// ThumbnailURL is the remote thumbnail URL or, once downloaded, the
	// local file name.
	Trailer *plugin.Trailer
	// Links are the source's labelled links, in stored order.
	Links []plugin.Link
	// Groups are the unit counts of the item's groups, by number.
	Groups []plugin.GroupCount
}

// Person is a stored person (author, actor, character, ...), scoped to the
// plugin and source that named it.
type Person struct {
	ID                                                       int64
	PluginID, Source, SourceID, Name, ImagePath, ExternalURL string
}

// SavedCredit is a stored credit with its people resolved.
type SavedCredit struct {
	Role     string
	Detail   string
	Person   Person
	With     *Person
	WithRole string
	Seq      int
}

// Library is the persistence layer over *sql.DB.
type Library struct {
	db     *sql.DB
	reg    *plugin.Registry
	userID int64
}

// Store is the instance root of the library: it owns the database handle and
// the plugin registry and hands out the per-user views (For). Instance-wide
// work, which belongs to no single user, lives on it.
type Store struct {
	db  *sql.DB
	reg *plugin.Registry
}

// New returns the library root that validates against the manifests in reg.
func New(db *sql.DB, reg *plugin.Registry) *Store { return &Store{db: db, reg: reg} }

// For returns the view of one user's library. It is never nil. A view for a
// userID that owns no rows (such as one <= 0) reads nothing and cannot
// change another user's rows; inserting for a userID that is not a user
// fails on the users foreign key.
func (s *Store) For(userID int64) *Library {
	return &Library{db: s.db, reg: s.reg, userID: userID}
}

// UserID returns the user whose library l is.
func (l *Library) UserID() int64 { return l.userID }

// errUnknownItem answers an id the view does not own where the operation
// reports invalid input. It reads like the "unknown item" ErrInvalid it
// replaces and also matches ErrNoEntry.
var errUnknownItem error = unknownItemError{}

type unknownItemError struct{}

func (unknownItemError) Error() string { return invalid("unknown item").Error() }

func (unknownItemError) Is(target error) bool { return target == ErrInvalid || target == ErrNoEntry }

// ownedItem returns ErrNoEntry unless item itemID belongs to user userID.
// Statements on an item's child tables run only for an id that passed it
// (or a join to the item's user) in the same transaction.
func ownedItem(ctx context.Context, q queryer, userID, itemID int64) error {
	var one int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM items WHERE id = ? AND user_id = ?`, itemID, userID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNoEntry
	}
	if err != nil {
		return fmt.Errorf("owned item: %w", err)
	}
	return nil
}

// ownedRun returns the item of run runID when that item belongs to user
// userID, else ErrNoRun (a stale or foreign run id).
func ownedRun(ctx context.Context, q queryer, userID, runID int64) (itemID int64, err error) {
	err = q.QueryRowContext(ctx, `SELECT r.item_id FROM `+tableRuns+` r JOIN items i ON i.id = r.item_id
		WHERE r.id = ? AND i.user_id = ?`, runID, userID).Scan(&itemID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNoRun
	}
	if err != nil {
		return 0, fmt.Errorf("owned run: %w", err)
	}
	return itemID, nil
}

// ownedPerson returns ErrNoEntry unless person personID belongs to user
// userID.
func ownedPerson(ctx context.Context, q queryer, userID, personID int64) error {
	var one int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM `+tablePeople+` WHERE id = ? AND user_id = ?`, personID, userID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNoEntry
	}
	if err != nil {
		return fmt.Errorf("owned person: %w", err)
	}
	return nil
}

// ownedRow runs query (a "SELECT 1 FROM <root> WHERE id = ? AND user_id = ?")
// and returns notFound when it finds no row.
func ownedRow(ctx context.Context, q queryer, what, query string, notFound error, id, userID int64) error {
	var one int
	err := q.QueryRowContext(ctx, query, id, userID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return notFound
	}
	if err != nil {
		return fmt.Errorf("owned %s: %w", what, err)
	}
	return nil
}

// ownedSeries returns ErrNoSeries unless series seriesID belongs to user
// userID. Statements on a series' child tables (parts, fields) run only for
// an id that passed it in the same transaction.
func ownedSeries(ctx context.Context, q queryer, userID, seriesID int64) error {
	return ownedRow(ctx, q, "series", `SELECT 1 FROM series WHERE id = ? AND user_id = ?`, ErrNoSeries, seriesID, userID)
}

// ownedList returns ErrNoList unless custom list listID belongs to user
// userID (list_items rows are keyed by an id that passed it).
func ownedList(ctx context.Context, q queryer, userID, listID int64) error {
	return ownedRow(ctx, q, "list", `SELECT 1 FROM lists WHERE id = ? AND user_id = ?`, ErrNoList, listID, userID)
}

// ownedTag returns ErrNoUserTag unless own tag tagID belongs to user userID.
func ownedTag(ctx context.Context, q queryer, userID, tagID int64) error {
	return ownedRow(ctx, q, "tag", `SELECT 1 FROM user_tags WHERE id = ? AND user_id = ?`, ErrNoUserTag, tagID, userID)
}

// kindDef returns the validated KindDef of an installed plugin's kind.
func (l *Library) kindDef(pluginID, kind string) (plugin.KindDef, error) {
	m, ok := l.reg.Manifest(pluginID)
	if !ok {
		return plugin.KindDef{}, invalid("unknown plugin %q", pluginID)
	}
	k, ok := m.Kind(kind)
	if !ok {
		return plugin.KindDef{}, invalid("plugin %q has no kind %q", pluginID, kind)
	}
	return k, nil
}

// setOne runs an UPDATE of one item/person row and maps "no row" to ErrNoEntry.
func (l *Library) setOne(ctx context.Context, what, query string, args ...any) error {
	res, err := l.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if n == 0 {
		return ErrNoEntry
	}
	return nil
}

// SetCoverPath replaces the item's cover (remote URL or local path).
func (l *Library) SetCoverPath(ctx context.Context, itemID int64, path string) error {
	if err := checkImageRef("cover", path); err != nil {
		return err
	}
	return l.setOne(ctx, "set cover path", `UPDATE items SET cover_path = ?, cover_source = '', updated_at = `+nowSQL+` WHERE id = ? AND user_id = ?`, path, itemID, l.userID)
}

// SetSyncState sets the item's sync state.
func (l *Library) SetSyncState(ctx context.Context, itemID int64, state string) error {
	if err := checkSyncState(state); err != nil {
		return err
	}
	return l.setOne(ctx, "set sync state", `UPDATE items SET sync_state = ?, updated_at = `+nowSQL+` WHERE id = ? AND user_id = ?`, state, itemID, l.userID)
}

// SetPersonImagePath replaces the person's image (remote URL or local path).
func (l *Library) SetPersonImagePath(ctx context.Context, personID int64, path string) error {
	if err := checkImageRef("person image", path); err != nil {
		return err
	}
	if err := ownedPerson(ctx, l.db, l.userID, personID); err != nil {
		return err
	}
	return l.setOne(ctx, "set person image", `UPDATE `+tablePeople+` SET image_path = ? WHERE id = ? AND user_id = ?`, path, personID, l.userID)
}

// UserIDs returns the id of every user, ascending. Instance-wide work that
// runs per user (such as a later per-user sweep or job) iterates over it.
func (s *Store) UserIDs(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM users ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("user ids: %w", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("user ids: %w", err)
		}
		ids = append(ids, id)
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("user ids: %w", err)
	}
	return ids, nil
}

// ImageReferenced reports whether any item cover, banner or trailer
// thumbnail, series cover or person image of ANY user holds the stored value
// name (for example a downloaded file's base name). Image files are stored by
// content hash in one folder shared by all users, so two users' identical
// covers are one file: callers check this before deleting a file. The empty
// name is never referenced.
func (s *Store) ImageReferenced(ctx context.Context, name string) (bool, error) {
	if name == "" {
		return false, nil
	}
	var ok bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM items WHERE cover_path = ?1 OR banner_path = ?1 OR trailer_thumb = ?1)
		OR EXISTS(SELECT 1 FROM series WHERE cover_path = ?1)
		OR EXISTS(SELECT 1 FROM `+tablePeople+` WHERE image_path = ?1)`, name).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("image referenced: %w", err)
	}
	return ok, nil
}

// ImageReferenced is the root's ImageReferenced: whether any user still
// references the image file name. It is deliberately not limited to the
// view's user, because the files are shared across users; it reveals
// nothing but that yes/no about a content-hash name.
func (l *Library) ImageReferenced(ctx context.Context, name string) (bool, error) {
	return (&Store{db: l.db, reg: l.reg}).ImageReferenced(ctx, name)
}

// ItemsToSync returns the ids of the view user's items of the plugin whose sync state is
// pending or partial, in ascending id order.
func (l *Library) ItemsToSync(ctx context.Context, pluginID string) ([]int64, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT id FROM items WHERE user_id = ? AND plugin_id = ? AND sync_state IN ('pending','partial') ORDER BY id`, l.userID, pluginID)
	if err != nil {
		return nil, fmt.Errorf("items to sync: %w", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("items to sync: %w", err)
		}
		ids = append(ids, id)
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("items to sync: %w", err)
	}
	return ids, nil
}

// NeedsSyncItem is an item that still needs a background sync, with its
// owning plugin (the sync job carries the plugin id for the queue's gate).
type NeedsSyncItem struct {
	ItemID   int64
	PluginID string
}

// NeedsSync returns the view user's items of every plugin whose sync state is pending or
// partial and that have no live (pending or running) job of jobKind, in
// ascending id order. Jobs match by the integer "item_id" of their JSON
// payload; failed and done jobs are not live, rows whose payload is not
// JSON never match. The jobs table belongs to package jobs and is only read.
func (l *Library) NeedsSync(ctx context.Context, jobKind string) ([]NeedsSyncItem, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT i.id, i.plugin_id FROM items i
		WHERE i.user_id = ? AND i.sync_state IN ('pending','partial')
		AND NOT EXISTS (SELECT 1 FROM jobs j
			WHERE j.kind = ? AND j.state IN ('pending','running')
			AND CASE WHEN json_valid(j.payload_json) THEN json_extract(j.payload_json, '$.item_id') END = i.id)
		ORDER BY i.id`, l.userID, jobKind)
	if err != nil {
		return nil, fmt.Errorf("needs sync: %w", err)
	}
	var out []NeedsSyncItem
	for rows.Next() {
		var it NeedsSyncItem
		if err := rows.Scan(&it.ItemID, &it.PluginID); err != nil {
			rows.Close()
			return nil, fmt.Errorf("needs sync: %w", err)
		}
		out = append(out, it)
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("needs sync: %w", err)
	}
	return out, nil
}

// DeleteItem removes the item and, by cascade, everything attached to it.
// People rows (and image files) stay. A series the item belonged to is
// renumbered, or deleted when the item was its last part and it holds no own data, in the same
// transaction. It returns ErrNoEntry for an unknown id (or another user's).
func (l *Library) DeleteItem(ctx context.Context, id int64) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("delete item: %w", err)
	}
	defer tx.Rollback()
	if err := ownedItem(ctx, tx, l.userID, id); err != nil {
		return err
	}
	if err := deleteItemTx(ctx, tx, l.userID, id); err != nil {
		return err
	}
	return tx.Commit()
}

// deleteItemTx is DeleteItem of user userID's item inside a transaction.
func deleteItemTx(ctx context.Context, tx *sql.Tx, userID, id int64) error {
	seriesID, err := deleteItemRow(ctx, tx, userID, id)
	if err != nil {
		return err
	}
	if seriesID.Valid {
		if _, err := renumberSeries(ctx, tx, userID, seriesID.Int64); err != nil {
			return fmt.Errorf("delete item: %w", err)
		}
	}
	return nil
}

// deleteItemRow deletes the item and returns the series it belonged to (not
// valid when none) without renumbering that series, for callers that delete
// the whole series anyway. The caller has verified that item id is user
// userID's (ownedItem, or a part of an owned series) in tx, so reading its
// series_parts row first is safe; the DELETE is scoped again regardless and
// another user's item is ErrNoEntry.
func deleteItemRow(ctx context.Context, tx *sql.Tx, userID, id int64) (sql.NullInt64, error) {
	var seriesID sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT series_id FROM series_parts WHERE item_id = ?`, id).Scan(&seriesID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return seriesID, fmt.Errorf("delete item: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM items WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return seriesID, fmt.Errorf("delete item: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return seriesID, fmt.Errorf("delete item: %w", err)
	}
	if n == 0 {
		return seriesID, ErrNoEntry
	}
	return seriesID, nil
}
