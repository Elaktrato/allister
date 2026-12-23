package library

import (
	"context"
	"fmt"

	"github.com/allister/allister/internal/plugin"
)

// BackupAlias is a merged-away identity of a backup: the identity of the item
// that kept it (Item) and the identity it stands for (Alias).
type BackupAlias struct {
	Item  BackupPartRef `json:"item"`
	Alias BackupPartRef `json:"alias"`
}

// BackupDismissedPair is a pair of items the duplicate finder must not offer
// again, both by identity.
type BackupDismissedPair struct {
	A           BackupPartRef `json:"a"`
	B           BackupPartRef `json:"b"`
	DismissedAt string        `json:"dismissed_at"` // RFC 3339 UTC
}

// What RestoreAlias and RestoreDismissedPair did with a row.
type RestoreMerge int

// The outcomes of RestoreAlias and RestoreDismissedPair.
const (
	MergeAdded   RestoreMerge = iota // written
	MergeSkipped                     // present already
	MergeLeftOut                     // its items are not in the library
)

// BackupAliases calls fn for every alias of the view's user (ordered by its identity) with the
// identity of the item it belongs to.
func (l *Library) BackupAliases(ctx context.Context, fn func(BackupAlias) error) error {
	rows, err := l.db.QueryContext(ctx, `SELECT i.plugin_id, i.kind, i.source, i.source_id, a.plugin_id, a.kind, a.source, a.source_id
		FROM item_aliases a JOIN items i ON i.id = a.item_id WHERE a.user_id = ? AND i.user_id = ?
		ORDER BY a.plugin_id, a.kind, a.source, a.source_id`, l.userID, l.userID)
	if err != nil {
		return fmt.Errorf("backup aliases: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var ba BackupAlias
		if err := rows.Scan(&ba.Item.PluginID, &ba.Item.Kind, &ba.Item.Source, &ba.Item.SourceID,
			&ba.Alias.PluginID, &ba.Alias.Kind, &ba.Alias.Source, &ba.Alias.SourceID); err != nil {
			return fmt.Errorf("backup aliases: %w", err)
		}
		if err := fn(ba); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("backup aliases: %w", err)
	}
	return nil
}

// BackupDismissedPairs calls fn for every dismissed duplicate pair of the
// view's user (ordered
// by item ids) with both identities.
func (l *Library) BackupDismissedPairs(ctx context.Context, fn func(BackupDismissedPair) error) error {
	rows, err := l.db.QueryContext(ctx, `SELECT x.plugin_id, x.kind, x.source, x.source_id, y.plugin_id, y.kind, y.source, y.source_id, d.dismissed_at
		FROM dismissed_duplicates d JOIN items x ON x.id = d.item_a JOIN items y ON y.id = d.item_b
		WHERE x.user_id = ? AND y.user_id = ? ORDER BY d.item_a, d.item_b`, l.userID, l.userID)
	if err != nil {
		return fmt.Errorf("backup dismissed duplicates: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var bp BackupDismissedPair
		if err := rows.Scan(&bp.A.PluginID, &bp.A.Kind, &bp.A.Source, &bp.A.SourceID,
			&bp.B.PluginID, &bp.B.Kind, &bp.B.Source, &bp.B.SourceID, &bp.DismissedAt); err != nil {
			return fmt.Errorf("backup dismissed duplicates: %w", err)
		}
		if err := fn(bp); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("backup dismissed duplicates: %w", err)
	}
	return nil
}

// checkRef validates an identity that is written to the database: every
// part set, single-line text.
func checkRef(path string, r BackupPartRef) error {
	for _, v := range []struct{ name, s string }{{"plugin", r.PluginID}, {"kind", r.Kind}, {"source", r.Source}, {"source id", r.SourceID}} {
		if v.s == "" {
			return invalid("%s has no %s", path, v.name)
		}
		if err := cleanText(path+" "+v.name, v.s, singleLine); err != nil {
			return err
		}
	}
	return nil
}

// RestoreAlias merges one alias of a backup. Its survivor is resolved by
// identity (an item, or the item that identity is an alias of); a missing
// survivor leaves it out. An alias identity that is an item or an alias
// already is skipped. The alias must be of the survivor's plugin and kind,
// and a manual identity is never an alias (ErrInvalid otherwise).
func (l *Library) RestoreAlias(ctx context.Context, ba BackupAlias) (RestoreMerge, error) {
	if err := checkRef("alias", ba.Alias); err != nil {
		return 0, err
	}
	if err := checkRef("alias item", ba.Item); err != nil {
		return 0, err
	}
	if ba.Alias.PluginID != ba.Item.PluginID || ba.Alias.Kind != ba.Item.Kind {
		return 0, invalid("an alias must be of its item's plugin and kind")
	}
	if ba.Alias.Source == manualSource {
		return 0, invalid("a manual identity is not an alias")
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("restore alias: %w", err)
	}
	defer tx.Rollback()
	a := ba.Alias
	taken, err := identityOwner(ctx, tx, l.userID, a.PluginID, a.Kind, a.Source, a.SourceID)
	if err != nil {
		return 0, fmt.Errorf("restore alias: %w", err)
	}
	if taken != 0 {
		return MergeSkipped, nil
	}
	owner, err := identityOwner(ctx, tx, l.userID, ba.Item.PluginID, ba.Item.Kind, ba.Item.Source, ba.Item.SourceID)
	if err != nil {
		return 0, fmt.Errorf("restore alias: %w", err)
	}
	if owner == 0 {
		return MergeLeftOut, nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO item_aliases(user_id, item_id, plugin_id, kind, source, source_id) VALUES (?,?,?,?,?,?)`,
		l.userID, owner, a.PluginID, a.Kind, a.Source, a.SourceID); err != nil {
		return 0, fmt.Errorf("restore alias: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("restore alias: %w", err)
	}
	return MergeAdded, nil
}

// RestoreDismissedPair merges one dismissed duplicate pair of a backup. Both
// items are resolved by identity (an item, or the item that identity is an
// alias of); a pair with a missing item, or whose identities resolve to one
// item, is left out, and one present already is skipped. An invalid identity
// or stamp is ErrInvalid.
func (l *Library) RestoreDismissedPair(ctx context.Context, bp BackupDismissedPair) (RestoreMerge, error) {
	if err := checkRef("dismissed pair", bp.A); err != nil {
		return 0, err
	}
	if err := checkRef("dismissed pair", bp.B); err != nil {
		return 0, err
	}
	stamp, err := restoreStamp("dismissed_at", bp.DismissedAt)
	if err != nil {
		return 0, err
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("restore dismissed pair: %w", err)
	}
	defer tx.Rollback()
	var ids [2]int64
	for i, r := range []BackupPartRef{bp.A, bp.B} {
		if ids[i], err = identityOwner(ctx, tx, l.userID, r.PluginID, r.Kind, r.Source, r.SourceID); err != nil {
			return 0, fmt.Errorf("restore dismissed pair: %w", err)
		}
	}
	a, b := min(ids[0], ids[1]), max(ids[0], ids[1])
	if a == 0 || a == b {
		return MergeLeftOut, nil
	}
	res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO dismissed_duplicates(item_a, item_b, dismissed_at)
		VALUES (?1, ?2, COALESCE(?3, `+nowSQL+`))`, a, b, orNow(stamp))
	if err != nil {
		return 0, fmt.Errorf("restore dismissed pair: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("restore dismissed pair: %w", err)
	}
	if n == 0 {
		return MergeSkipped, nil
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("restore dismissed pair: %w", err)
	}
	return MergeAdded, nil
}

// BackupAttentionDismissal is a needs-attention problem the owner marked
// "It's fine": the item by identity, the problem type and when.
type BackupAttentionDismissal struct {
	Item        BackupPartRef `json:"item"`
	Problem     string        `json:"problem"`
	DismissedAt string        `json:"dismissed_at"` // RFC 3339 UTC
}

// BackupAttentionDismissals calls fn for every dismissed problem of the
// view's user (ordered by
// item id and type) with the item's identity.
func (l *Library) BackupAttentionDismissals(ctx context.Context, fn func(BackupAttentionDismissal) error) error {
	rows, err := l.db.QueryContext(ctx, `SELECT i.plugin_id, i.kind, i.source, i.source_id, d.problem, d.dismissed_at
		FROM dismissed_attention d JOIN items i ON i.id = d.item_id WHERE i.user_id = ? ORDER BY d.item_id, d.problem`, l.userID)
	if err != nil {
		return fmt.Errorf("backup dismissed attention: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var bd BackupAttentionDismissal
		if err := rows.Scan(&bd.Item.PluginID, &bd.Item.Kind, &bd.Item.Source, &bd.Item.SourceID, &bd.Problem, &bd.DismissedAt); err != nil {
			return fmt.Errorf("backup dismissed attention: %w", err)
		}
		if err := fn(bd); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("backup dismissed attention: %w", err)
	}
	return nil
}

// RestoreAttentionDismissal merges one dismissed problem of a backup. The
// item is resolved by identity (an item, or the item that identity is an
// alias of); a missing item leaves the row out, a pair present already is
// skipped (its stored stamp stays). An invalid identity, problem type or
// stamp is ErrInvalid.
func (l *Library) RestoreAttentionDismissal(ctx context.Context, bd BackupAttentionDismissal) (RestoreMerge, error) {
	if err := checkRef("dismissed problem", bd.Item); err != nil {
		return 0, err
	}
	if !validProblem(bd.Problem) {
		return 0, invalid("dismissed problem has an unknown type %q", plugin.TruncateRunes(bd.Problem, 40))
	}
	stamp, err := restoreStamp("dismissed_at", bd.DismissedAt)
	if err != nil {
		return 0, err
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("restore dismissed problem: %w", err)
	}
	defer tx.Rollback()
	r := bd.Item
	id, err := identityOwner(ctx, tx, l.userID, r.PluginID, r.Kind, r.Source, r.SourceID)
	if err != nil {
		return 0, fmt.Errorf("restore dismissed problem: %w", err)
	}
	if id == 0 {
		return MergeLeftOut, nil
	}
	res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO dismissed_attention(item_id, problem, dismissed_at)
		VALUES (?1, ?2, COALESCE(?3, `+nowSQL+`))`, id, bd.Problem, orNow(stamp))
	if err != nil {
		return 0, fmt.Errorf("restore dismissed problem: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("restore dismissed problem: %w", err)
	}
	if n == 0 {
		return MergeSkipped, nil
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("restore dismissed problem: %w", err)
	}
	return MergeAdded, nil
}
