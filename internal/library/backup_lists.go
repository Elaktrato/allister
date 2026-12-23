package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
)

// BackupList is one custom list of a backup: its name, order mode, creation
// stamp and entries in position order, identified like items everywhere in
// the backup (no numeric ids).
type BackupList struct {
	Name        string           `json:"name"`
	ManualOrder bool             `json:"manual_order"`
	CreatedAt   string           `json:"created_at,omitempty"` // RFC 3339 UTC
	Items       []BackupListItem `json:"items"`
}

// BackupListItem is one place of a backed-up list.
type BackupListItem struct {
	BackupPartRef
	Position int    `json:"position"`
	AddedAt  string `json:"added_at,omitempty"` // RFC 3339 UTC
}

// BackupLists calls fn for every custom list of the view's user (ordered by name key) with its
// entries in position order, streamed from one query.
func (l *Library) BackupLists(ctx context.Context, fn func(BackupList) error) error {
	rows, err := l.db.QueryContext(ctx, `SELECT c.id, c.name, c.manual_order, c.created_at,
		i.plugin_id, i.kind, i.source, i.source_id, li.position, li.added_at
		FROM lists c LEFT JOIN list_items li ON li.list_id = c.id LEFT JOIN items i ON i.id = li.item_id AND i.user_id = ?
		WHERE c.user_id = ?
		ORDER BY c.name_key, c.id, li.position`, l.userID, l.userID)
	if err != nil {
		return fmt.Errorf("backup lists: %w", err)
	}
	defer rows.Close()
	var cur *BackupList
	var curID int64
	for rows.Next() {
		var id int64
		var bl BackupList
		var pluginID, kind, source, sourceID, added sql.NullString
		var pos sql.NullInt64
		if err := rows.Scan(&id, &bl.Name, &bl.ManualOrder, &bl.CreatedAt, &pluginID, &kind, &source, &sourceID, &pos, &added); err != nil {
			return fmt.Errorf("backup lists: %w", err)
		}
		if cur == nil || id != curID {
			if cur != nil {
				if err := fn(*cur); err != nil {
					return err
				}
			}
			curID, bl.Items = id, []BackupListItem{}
			cur = &bl
		}
		if pluginID.Valid {
			cur.Items = append(cur.Items, BackupListItem{BackupPartRef: BackupPartRef{PluginID: pluginID.String, Kind: kind.String,
				Source: source.String, SourceID: sourceID.String}, Position: int(pos.Int64), AddedAt: added.String})
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("backup lists: %w", err)
	}
	if cur != nil {
		return fn(*cur)
	}
	return nil
}

// RestoreList merges one list of a backup in a single transaction. A list
// whose name exists (ignoring case) keeps its name, order mode and places;
// the backup's entries it lacks are added at its end. A missing list is
// created with the backup's name, order mode and creation stamp. Entries are
// taken in the backup's position order and resolved by identity; an entry
// whose item is missing or has no entry is left out (counted in leftOut),
// one listed twice or in the list already is passed over. added counts the
// places written. An invalid name or stamp is ErrInvalid (nothing written).
func (l *Library) RestoreList(ctx context.Context, bl BackupList) (added int, leftOut int, err error) {
	name, key, err := listName(bl.Name)
	if err != nil {
		return 0, 0, err
	}
	created, err := restoreStamp("list created_at", bl.CreatedAt)
	if err != nil {
		return 0, 0, err
	}
	places := slices.Clone(bl.Items)
	slices.SortStableFunc(places, func(a, b BackupListItem) int { return a.Position - b.Position })
	stamps := make([]string, len(places))
	for i, p := range places {
		if stamps[i], err = restoreStamp("list entry added_at", p.AddedAt); err != nil {
			return 0, 0, err
		}
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("restore list: %w", err)
	}
	defer tx.Rollback()
	var listID int64
	switch err := tx.QueryRowContext(ctx, `SELECT id FROM lists WHERE user_id = ? AND name_key = ?`, l.userID, key).Scan(&listID); {
	case errors.Is(err, sql.ErrNoRows):
		res, err := tx.ExecContext(ctx, `INSERT INTO lists(name, name_key, manual_order, created_at, updated_at, user_id)
			VALUES (?1, ?2, ?3, COALESCE(?4, `+nowSQL+`), COALESCE(?4, `+nowSQL+`), ?5)`, name, key, bl.ManualOrder, orNow(created), l.userID)
		if err != nil {
			return 0, 0, fmt.Errorf("restore list: %w", err)
		}
		if listID, err = res.LastInsertId(); err != nil {
			return 0, 0, fmt.Errorf("restore list: %w", err)
		}
	case err != nil:
		return 0, 0, fmt.Errorf("restore list: %w", err)
	}
	for i, p := range places {
		var itemID int64
		var in bool
		err := tx.QueryRowContext(ctx, `SELECT i.id, EXISTS (SELECT 1 FROM list_items x WHERE x.list_id = ? AND x.item_id = i.id)
			FROM items i JOIN `+tableEntries+` e ON e.item_id = i.id
			WHERE i.user_id = ? AND i.plugin_id = ? AND i.kind = ? AND i.source = ? AND i.source_id = ?`,
			listID, l.userID, p.PluginID, p.Kind, p.Source, p.SourceID).Scan(&itemID, &in)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			leftOut++
			continue
		case err != nil:
			return 0, 0, fmt.Errorf("restore list: %w", err)
		case in:
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO list_items(list_id, item_id, position, added_at)
			SELECT ?1, ?2, COALESCE((SELECT MAX(position) FROM list_items WHERE list_id = ?1), 0) + 1, COALESCE(?3, `+nowSQL+`)`,
			listID, itemID, orNow(stamps[i])); err != nil {
			return 0, 0, fmt.Errorf("restore list: %w", err)
		}
		added++
	}
	if added > 0 {
		if err := touchList(ctx, tx, l.userID, listID, ""); err != nil {
			return 0, 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("restore list: %w", err)
	}
	return added, leftOut, nil
}
