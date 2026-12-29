package library

import (
	"context"
	"fmt"
	"strings"
)

// FinishedYears lists the calendar years, newest first, in which a run of an
// entry of the scope's kinds was completed with a finish date (a repeat run
// counts in its own year, like the statistics) or an achievement was unlocked
// (by its UTC day). An empty scope has none.
func (l *Library) FinishedYears(ctx context.Context, scope []KindRef) ([]int, error) {
	if len(scope) == 0 {
		return nil, nil
	}
	parts := make([]string, 0, len(scope))
	args := make([]any, 0, 2+4*len(scope))
	args = append(args, l.userID)
	for _, k := range scope {
		parts = append(parts, "(i.plugin_id = ? AND i.kind = ?)")
		args = append(args, k.PluginID, k.Kind)
	}
	kinds := strings.Join(parts, " OR ")
	args = append(args, args...) // both halves of the union
	//nolint:gosec // G202: constant SQL and placeholders; values are bound
	rows, err := l.db.QueryContext(ctx, `SELECT DISTINCT CAST(substr(r.finished_on, 1, 4) AS INTEGER) AS y FROM `+tableRuns+` r
		JOIN items i ON i.id = r.item_id AND i.user_id = ?
		WHERE r.status = 'completed' AND r.finished_on IS NOT NULL AND (`+kinds+`)
		UNION SELECT CAST(substr(a.unlocked_at, 1, 4) AS INTEGER) FROM achievements a
		JOIN items i ON i.id = a.item_id AND i.user_id = ? JOIN `+tableEntries+` e ON e.item_id = i.id
		WHERE a.unlocked_at IS NOT NULL AND (`+kinds+`)
		ORDER BY y DESC`, args...)
	if err != nil {
		return nil, fmt.Errorf("finished years: %w", err)
	}
	var out []int
	for rows.Next() {
		var y int
		if err := rows.Scan(&y); err != nil {
			rows.Close()
			return nil, fmt.Errorf("finished years: %w", err)
		}
		out = append(out, y)
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("finished years: %w", err)
	}
	return out, nil
}
