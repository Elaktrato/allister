package library

import (
	"context"
	"database/sql"
	"slices"
)

// execer is the part of *sql.Tx the series helpers need.
type execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// orderedMembers is a table of members numbered densely by position within
// an owner: the parts of a series, the places of a custom list. A non-empty
// block names a column that splits the owner's members into blocks numbered
// separately (a series' main and spin-off parts each run 1..n). All names are
// constants of this package, never input.
type orderedMembers struct{ table, owner, block string }

var (
	seriesMembers = orderedMembers{table: "series_parts", owner: "series_id", block: "spin_off"}
	listMembers   = orderedMembers{table: "list_items", owner: "list_id"}
)

// renumber rewrites the owner's positions densely (1..n within each block,
// keeping the order) and returns the member item ids in block, then
// position order, with the block of each.
func (o orderedMembers) renumber(ctx context.Context, tx execer, ownerID int64) ([]int64, error) {
	items, _, err := o.renumberBlocks(ctx, tx, ownerID)
	return items, err
}

func (o orderedMembers) renumberBlocks(ctx context.Context, tx execer, ownerID int64) ([]int64, []int64, error) {
	b, order := "0", "position, item_id"
	if o.block != "" {
		b, order = o.block, o.block+", position, item_id"
	}

	rows, err := tx.QueryContext(ctx, `SELECT item_id, `+b+` FROM `+o.table+` WHERE `+o.owner+` = ? ORDER BY `+order, ownerID)
	if err != nil {
		return nil, nil, err
	}
	var items, blocks []int64
	var positions []int
	next := map[int64]int{}
	for rows.Next() {
		var id, block int64
		if err := rows.Scan(&id, &block); err != nil {
			rows.Close()
			return nil, nil, err
		}
		next[block]++
		items = append(items, id)
		blocks = append(blocks, block)
		positions = append(positions, next[block])
	}
	if err := closeRows(rows); err != nil {
		return nil, nil, err
	}
	for i, id := range items {

		if _, err := tx.ExecContext(ctx, `UPDATE `+o.table+` SET position = ? WHERE `+o.owner+` = ? AND item_id = ? AND position <> ?`, positions[i], ownerID, id, positions[i]); err != nil {
			return nil, nil, err
		}
	}
	return items, blocks, nil
}

// move moves the item one place up (delta -1) or down (+1) within its block
// of the owner's members, densely renumbered first. Moving past either end
// of the block does nothing (moved is false); found is false when the item
// is not a member.
func (o orderedMembers) move(ctx context.Context, tx execer, ownerID, itemID int64, delta int) (found, moved bool, err error) {
	items, blocks, err := o.renumberBlocks(ctx, tx, ownerID)
	if err != nil {
		return false, false, err
	}
	i := slices.Index(items, itemID)
	if i < 0 {
		return false, false, nil
	}
	j := i + delta
	if j < 0 || j >= len(items) || blocks[j] != blocks[i] {
		return true, false, nil
	}
	// positions are dense per block: the item's position is its index in
	// the block plus one
	first := slices.Index(blocks, blocks[i])
	for _, p := range [][2]int{{i, j}, {j, i}} {

		if _, err := tx.ExecContext(ctx, `UPDATE `+o.table+` SET position = ? WHERE `+o.owner+` = ? AND item_id = ?`, p[1]-first+1, ownerID, items[p[0]]); err != nil {
			return true, false, err
		}
	}
	return true, true, nil
}
