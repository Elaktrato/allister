package library

// Achievements: what an import source reports an item to have, and which of
// them the user has unlocked and when. They are read-only copies of the
// source's data, replaced as a whole on each import, and belong to the item
// (its owner is the item's). See migration 00037.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/allister/allister/internal/plugin"
)

// Achievement limits.
const (
	maxAchievements         = 20000
	maxAchievementTextRunes = 1000
)

// AchievementCount is how many of an item's achievements are unlocked; the
// zero value means the item has none.
type AchievementCount struct{ Unlocked, Total int }

// AchievementUnlock is one achievement unlocked at a known time.
type AchievementUnlock struct {
	ItemID int64
	Name   string
	At     time.Time
}

// checkAchievements applies the text rules and limits to a list.
func checkAchievements(list []plugin.Achievement) error {
	if len(list) > maxAchievements {
		return invalid("more than %d achievements", maxAchievements)
	}
	seen := make(map[string]bool, len(list))
	for _, a := range list {
		if a.Key == "" || a.Name == "" {
			return invalid("an achievement needs a key and a name")
		}
		if seen[a.Key] {
			return invalid("achievement %q appears twice", plugin.TruncateRunes(a.Key, 40))
		}
		seen[a.Key] = true
		for _, s := range []string{a.Key, a.Name, a.Description} {
			if utf8.RuneCountInString(s) > maxAchievementTextRunes {
				return invalid("an achievement text is longer than %d characters", maxAchievementTextRunes)
			}
			if err := cleanText("achievement", s, singleLine); err != nil {
				return err
			}
		}
		if a.UnlockedAt != nil {
			if !a.Unlocked {
				return invalid("a locked achievement has an unlock time")
			}
			if y := a.UnlockedAt.UTC().Year(); y < 1 || y > 9999 {
				return invalid("achievement unlock times must be in the years 1 to 9999")
			}
		}
	}
	return nil
}

// insertAchievements writes list as the achievements of an item that has none.
func insertAchievements(ctx context.Context, tx *sql.Tx, itemID int64, list []plugin.Achievement) error {
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO achievements(item_id, key, seq, name, description, unlocked, unlocked_at) VALUES (?,?,?,?,?,?,?)`)
	if err != nil {
		return fmt.Errorf("save achievements: %w", err)
	}
	defer stmt.Close()
	for i, a := range list {
		var at any
		if a.UnlockedAt != nil {
			at = a.UnlockedAt.UTC().Format(stampLayout)
		}
		if _, err := stmt.ExecContext(ctx, itemID, a.Key, i, a.Name, a.Description, a.Unlocked, at); err != nil {
			return fmt.Errorf("save achievements: %w", err)
		}
	}
	return nil
}

// SaveAchievements replaces the item's achievements with list. The entry and
// its time stamps stay as they are. An unknown item is ErrNoEntry.
func (l *Library) SaveAchievements(ctx context.Context, itemID int64, list []plugin.Achievement) error {
	if err := checkAchievements(list); err != nil {
		return err
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("save achievements: %w", err)
	}
	defer tx.Rollback()
	if err := ownedItem(ctx, tx, l.userID, itemID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM achievements WHERE item_id = ?`, itemID); err != nil {
		return fmt.Errorf("save achievements: %w", err)
	}
	if err := insertAchievements(ctx, tx, itemID, list); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("save achievements: %w", err)
	}
	return nil
}

// Achievements returns the item's achievements in the source's order.
func (l *Library) Achievements(ctx context.Context, itemID int64) ([]plugin.Achievement, error) {
	var out []plugin.Achievement
	err := l.scanRows(ctx, `SELECT a.key, a.name, a.description, a.unlocked, a.unlocked_at FROM achievements a
		JOIN items i ON i.id = a.item_id WHERE i.user_id = ? AND a.item_id = ? ORDER BY a.seq`, []any{l.userID, itemID},
		func(rows *sql.Rows) error {
			a, err := scanAchievement(rows)
			out = append(out, a)
			return err
		})
	if err != nil {
		return nil, fmt.Errorf("achievements: %w", err)
	}
	return out, nil
}

// scanAchievement reads the columns key, name, description, unlocked and
// unlocked_at, after those of lead.
func scanAchievement(rows *sql.Rows, lead ...any) (plugin.Achievement, error) {
	var a plugin.Achievement
	var at sql.NullString
	if err := rows.Scan(append(lead, &a.Key, &a.Name, &a.Description, &a.Unlocked, &at)...); err != nil {
		return a, err
	}
	if at.Valid {
		t, err := time.Parse(time.RFC3339, at.String)
		if err != nil {
			return a, fmt.Errorf("stored unlock time %q: %w", at.String, err)
		}
		a.UnlockedAt = &t
	}
	return a, nil
}

// AchievementsCompleted is the number of achievements the item had when an
// import last completed its entry for having all of them, 0 when none did.
func (l *Library) AchievementsCompleted(ctx context.Context, itemID int64) (int, error) {
	var n int
	err := l.db.QueryRowContext(ctx, `SELECT s.completed_total FROM achievement_sets s
		JOIN items i ON i.id = s.item_id WHERE i.user_id = ? AND s.item_id = ?`, l.userID, itemID).Scan(&n)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("achievements completed: %w", err)
	}
	return n, nil
}

// SetAchievementsCompleted records that an import has completed the item's
// entry with all of its total achievements.
func (l *Library) SetAchievementsCompleted(ctx context.Context, itemID int64, total int) error {
	if err := ownedItem(ctx, l.db, l.userID, itemID); err != nil {
		return err
	}
	if _, err := l.db.ExecContext(ctx, `INSERT INTO achievement_sets(item_id, completed_total) VALUES (?, ?)
		ON CONFLICT(item_id) DO UPDATE SET completed_total = excluded.completed_total`, itemID, total); err != nil {
		return fmt.Errorf("achievements completed: %w", err)
	}
	return nil
}

// loadAchievementCounts fills the rows' Achievements.
func (l *Library) loadAchievementCounts(ctx context.Context, rows []Row) error {
	if len(rows) == 0 {
		return nil
	}
	ids := make([]any, len(rows))
	byItem := make(map[int64]*Row, len(rows))
	for i := range rows {
		ids[i] = rows[i].Item.ID
		byItem[rows[i].Item.ID] = &rows[i]
	}
	err := l.scanRows(ctx, `SELECT item_id, SUM(unlocked), COUNT(*) FROM achievements
		WHERE item_id IN (`+placeholders(len(ids))+`) GROUP BY item_id`, ids, func(q *sql.Rows) error {
		var id int64
		var c AchievementCount
		if err := q.Scan(&id, &c.Unlocked, &c.Total); err != nil {
			return err
		}
		byItem[id].Achievements = c
		return nil
	})
	if err != nil {
		return fmt.Errorf("achievement counts: %w", err)
	}
	return nil
}

// AchievementUnlocks returns the achievements of the kind's listed items that
// were unlocked from from (inclusive) to to (exclusive), oldest first, and
// the items whose last missing achievement was unlocked then (every one is
// unlocked, the latest in that time).
func (l *Library) AchievementUnlocks(ctx context.Context, k KindRef, from, to time.Time) (unlocks []AchievementUnlock, completed []int64, err error) {
	lo, hi := from.UTC().Format(stampLayout), to.UTC().Format(stampLayout)
	err = l.scanRows(ctx, `SELECT a.item_id, a.name, a.unlocked_at FROM achievements a
		JOIN items i ON i.id = a.item_id JOIN `+tableEntries+` e ON e.item_id = i.id
		WHERE i.user_id = ? AND i.plugin_id = ? AND i.kind = ? AND a.unlocked_at >= ? AND a.unlocked_at < ?
		ORDER BY a.unlocked_at, a.item_id, a.seq`, []any{l.userID, k.PluginID, k.Kind, lo, hi}, func(rows *sql.Rows) error {
		var u AchievementUnlock
		var at string
		if err := rows.Scan(&u.ItemID, &u.Name, &at); err != nil {
			return err
		}
		var err error
		if u.At, err = time.Parse(time.RFC3339, at); err != nil {
			return fmt.Errorf("stored unlock time %q: %w", at, err)
		}
		unlocks = append(unlocks, u)
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("achievement unlocks: %w", err)
	}
	err = l.scanRows(ctx, `SELECT a.item_id FROM achievements a
		JOIN items i ON i.id = a.item_id JOIN `+tableEntries+` e ON e.item_id = i.id
		WHERE i.user_id = ? AND i.plugin_id = ? AND i.kind = ?
		GROUP BY a.item_id HAVING MIN(a.unlocked) = 1 AND MAX(a.unlocked_at) >= ? AND MAX(a.unlocked_at) < ?
		ORDER BY MAX(a.unlocked_at), a.item_id`, []any{l.userID, k.PluginID, k.Kind, lo, hi}, func(rows *sql.Rows) error {
		var id int64
		err := rows.Scan(&id)
		completed = append(completed, id)
		return err
	})
	if err != nil {
		return nil, nil, fmt.Errorf("completed achievements: %w", err)
	}
	return unlocks, completed, nil
}
