package library

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/allister/allister/internal/db"
)

// InTransaction runs fn with a Library whose every database access, its own
// transactions included, belongs to one transaction: it is committed when
// fn returns nil and rolled back otherwise (see db.InTransaction). Other
// users of l see the old state until the commit. fn must not use l itself
// for writes (they would wait for the transaction's write lock).
func (l *Library) InTransaction(ctx context.Context, fn func(tx *Library) error) error {
	return db.InTransaction(ctx, l.db, func(tx *sql.DB) error {
		return fn(&Library{db: tx, reg: l.reg, userID: l.userID})
	})
}

// wipeSQL empties the view user's library for a replace, children first
// (deleting items cascades to their fields, titles, terms, credits, entries,
// runs, progress, notes, events, list rows, series parts, aliases, dismissed
// pairs and dismissed problems; the statements name them anyway so nothing
// depends on the order of cascades). Each statement binds the user once and
// reaches a child table only through the user's own roots. Other users'
// rows, settings, fonts, jobs, imports, refresh runs and the instance-wide
// progress-upgrade record stay.
var wipeSQL = []string{
	`DELETE FROM list_items WHERE list_id IN (SELECT id FROM lists WHERE user_id = ?)`,
	`DELETE FROM lists WHERE user_id = ?`,
	`DELETE FROM series_parts WHERE series_id IN (SELECT id FROM series WHERE user_id = ?)`,
	`DELETE FROM series_fields WHERE series_id IN (SELECT id FROM series WHERE user_id = ?)`,
	`DELETE FROM series WHERE user_id = ?`,
	`DELETE FROM entry_user_tags WHERE tag_id IN (SELECT id FROM user_tags WHERE user_id = ?)`,
	`DELETE FROM user_tags WHERE user_id = ?`,
	`DELETE FROM item_aliases WHERE user_id = ?`,
	`DELETE FROM dismissed_duplicates WHERE item_a IN (SELECT id FROM items WHERE user_id = ?)`,
	`DELETE FROM dismissed_attention WHERE item_id IN (SELECT id FROM items WHERE user_id = ?)`,
	`DELETE FROM item_groups WHERE item_id IN (SELECT id FROM items WHERE user_id = ?)`,
	`DELETE FROM item_group_syncs WHERE item_id IN (SELECT id FROM items WHERE user_id = ?)`,
	`DELETE FROM achievements WHERE item_id IN (SELECT id FROM items WHERE user_id = ?)`,
	`DELETE FROM achievement_sets WHERE item_id IN (SELECT id FROM items WHERE user_id = ?)`,
	`DELETE FROM items WHERE user_id = ?`,
	`DELETE FROM people WHERE user_id = ?`,
	`DELETE FROM goals WHERE user_id = ?`,
}

// WipeForReplace deletes the view user's whole library in one transaction:
// items with everything stored for them (entries, runs, notes, own tags,
// events, credits), series, custom lists, aliases, dismissed duplicate
// pairs, dismissed problems, people and goals. Other users' rows, the
// instance-wide progress-upgrade record and every setting stay, and no file
// is deleted. It is the first step of a replace restore, run inside
// InTransaction so that a failing restore leaves the library as it was.
func (l *Library) WipeForReplace(ctx context.Context) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("wipe library: %w", err)
	}
	defer tx.Rollback()
	for _, q := range wipeSQL {
		if _, err := tx.ExecContext(ctx, q, l.userID); err != nil {
			return fmt.Errorf("wipe library: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("wipe library: %w", err)
	}
	return nil
}

// RecordRestoredUpgrades records every installed progress upgrade as
// applied. A replace restore calls it after the wipe and the restore: each
// restored item had the upgrades its backup did not list as applied run
// over it (RestoreItem), so none may run again at the next start
// (ApplyProgressUpgrades), which would undo an owner's switch back.
func (l *Library) RecordRestoredUpgrades(ctx context.Context) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("record progress upgrades: %w", err)
	}
	defer tx.Rollback()
	for _, m := range l.reg.Manifests() {
		for _, k := range m.Kinds {
			for _, u := range k.Progress.Upgrades {
				if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO progress_upgrades(plugin_id, kind, upgrade_id, items, applied_at) VALUES (?, ?, ?, 0, `+nowSQL+`)`,
					m.ID, k.Key, u.ID); err != nil {
					return fmt.Errorf("record progress upgrades: %w", err)
				}
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("record progress upgrades: %w", err)
	}
	return nil
}
