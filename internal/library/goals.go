package library

// Yearly goals: a whole target number for one calendar year, scoped to one
// plugin or to everything (an empty PluginID), on one metric. Several goals
// with the same year, scope and metric are allowed. Only the goal is stored;
// its progress is computed on view (internal/stats). There is no foreign
// key: a goal of a disabled or removed plugin is kept but hidden from every
// read here until the plugin is enabled again.
//
// The metrics a scope offers follow the kinds' statistics data: finished
// entries and finished-from-the-backlog always; hours when a kind of the
// scope (any enabled kind for everything) declares a time measure; units
// only for a single plugin whose kinds declare one unit label.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/allister/allister/internal/plugin"
)

// The goal metrics.
const (
	GoalFinished = "finished"
	GoalHours    = "hours"
	GoalUnits    = "units"
	GoalBacklog  = "backlog"
)

// Goal limits.
const (
	MaxGoalLabelRunes = 80
	MaxGoalTarget     = 1_000_000
)

// ErrNoGoal: the goal does not exist or belongs to a plugin that is not
// enabled.
var ErrNoGoal = errors.New("library: no such goal")

// Goal is one yearly goal. PluginID is empty for everything; Label is
// optional.
type Goal struct {
	ID       int64
	Year     int
	PluginID string
	Metric   string
	Target   int
	Label    string
}

// goalKinds returns the kinds a scope covers: the enabled plugin's kinds, or
// every enabled plugin's for everything; ok is false for a plugin that is
// not installed or not enabled.
func (l *Library) goalKinds(pluginID string) ([]plugin.KindDef, bool) {
	if pluginID != "" {
		m, ok := l.reg.Manifest(pluginID)
		if !ok || !l.reg.For(l.userID).IsEnabled(pluginID) {
			return nil, false
		}
		return m.Kinds, true
	}
	var kinds []plugin.KindDef
	on := l.reg.For(l.userID)
	for _, m := range l.reg.Manifests() {
		if on.IsEnabled(m.ID) {
			kinds = append(kinds, m.Kinds...)
		}
	}
	return kinds, true
}

// unitLabel is the one unit label of the kinds that declare units, "" when
// none does or they differ.
func unitLabel(kinds []plugin.KindDef) string {
	label := ""
	for _, k := range kinds {
		if k.Stats == nil || k.Stats.Units == nil {
			continue
		}
		u := k.Stats.Units.LabelPlural
		if u == "" || (label != "" && u != label) {
			return ""
		}
		label = u
	}
	return label
}

// GoalMetrics lists the metrics a scope offers, in display order; nil for a
// plugin that is not installed or not enabled.
func (l *Library) GoalMetrics(pluginID string) []string {
	kinds, ok := l.goalKinds(pluginID)
	if !ok {
		return nil
	}
	out := []string{GoalFinished}
	if slices.ContainsFunc(kinds, func(k plugin.KindDef) bool { return k.Stats != nil && k.Stats.Time != nil }) {
		out = append(out, GoalHours)
	}
	if pluginID != "" && unitLabel(kinds) != "" {
		out = append(out, GoalUnits)
	}
	return append(out, GoalBacklog)
}

// GoalUnitLabel is the unit label of a plugin's units goal ("" when the
// plugin offers none).
func (l *Library) GoalUnitLabel(pluginID string) string {
	if pluginID == "" {
		return ""
	}
	kinds, ok := l.goalKinds(pluginID)
	if !ok {
		return ""
	}
	return unitLabel(kinds)
}

// GoalUnitSingular is the singular of a plugin's unit label: the label of
// the progress track its units count, "" when the plugin offers no units
// goal or its kinds' singulars differ.
func (l *Library) GoalUnitSingular(pluginID string) string {
	if l.GoalUnitLabel(pluginID) == "" {
		return ""
	}
	kinds, _ := l.goalKinds(pluginID)
	one := ""
	for _, k := range kinds {
		if k.Stats == nil || k.Stats.Units == nil {
			continue
		}
		i := slices.IndexFunc(k.Progress.Eligible, func(d plugin.ProgressDef) bool { return d.Key == k.Stats.Units.Key })
		if i < 0 {
			return ""
		}
		label := k.Progress.Eligible[i].Label
		if label == "" || (one != "" && label != one) {
			return ""
		}
		one = label
	}
	return one
}

// validGoal checks and normalises g (the label is trimmed).
func (l *Library) validGoal(g Goal) (Goal, error) {
	if g.Year < 1 || g.Year > 9999 {
		return g, invalid("year %d must be between 1 and 9999", g.Year)
	}
	if g.Target < 1 || g.Target > MaxGoalTarget {
		return g, invalid("target %d must be a whole number from 1 to %d", g.Target, MaxGoalTarget)
	}
	g.Label = strings.TrimSpace(g.Label)
	if err := cleanText("goal label", g.Label, singleLine); err != nil {
		return g, err
	}
	if utf8.RuneCountInString(g.Label) > MaxGoalLabelRunes {
		return g, invalid("goal label is longer than %d characters", MaxGoalLabelRunes)
	}
	if !slices.Contains([]string{GoalFinished, GoalHours, GoalUnits, GoalBacklog}, g.Metric) {
		return g, invalid("goal metric %q must be one of finished, hours, units, backlog", g.Metric)
	}
	metrics := l.GoalMetrics(g.PluginID)
	if metrics == nil {
		return g, invalid("plugin %q is not enabled", g.PluginID)
	}
	if !slices.Contains(metrics, g.Metric) {
		return g, invalid("goal metric %q is not available for this scope", g.Metric)
	}
	return g, nil
}

// nullPlugin is the stored scope: NULL for everything.
func nullPlugin(id string) sql.NullString { return sql.NullString{String: id, Valid: id != ""} }

// SaveGoal creates g (ID 0) or replaces the stored goal with g's ID, and
// returns the stored goal. ErrInvalid for a bad goal (see the package rules),
// ErrNoGoal for an unknown or hidden ID.
func (l *Library) SaveGoal(ctx context.Context, g Goal) (Goal, error) {
	g, err := l.validGoal(g)
	if err != nil {
		return g, err
	}
	if g.ID == 0 {
		res, err := l.db.ExecContext(ctx, `INSERT INTO goals(user_id, year, plugin_id, metric, target, label, created_at) VALUES (?, ?, ?, ?, ?, ?, `+nowSQL+`)`,
			l.userID, g.Year, nullPlugin(g.PluginID), g.Metric, g.Target, g.Label)
		if err != nil {
			return g, fmt.Errorf("save goal: %w", err)
		}
		if g.ID, err = res.LastInsertId(); err != nil {
			return g, fmt.Errorf("save goal: %w", err)
		}
		return g, nil
	}
	if _, err := l.Goal(ctx, g.ID); err != nil {
		return g, err
	}
	if _, err := l.db.ExecContext(ctx, `UPDATE goals SET year = ?, plugin_id = ?, metric = ?, target = ?, label = ? WHERE id = ? AND user_id = ?`,
		g.Year, nullPlugin(g.PluginID), g.Metric, g.Target, g.Label, g.ID, l.userID); err != nil {
		return g, fmt.Errorf("save goal: %w", err)
	}
	return g, nil
}

// goals loads the view user's visible goals matching where (with args),
// oldest first.
func (l *Library) goals(ctx context.Context, where string, args ...any) ([]Goal, error) {
	vis, visArgs := l.visiblePlugins("plugin_id")
	//nolint:gosec // G202: constant SQL and placeholders; values are bound
	rows, err := l.db.QueryContext(ctx, `SELECT id, year, plugin_id, metric, target, label FROM goals
		WHERE user_id = ? AND (plugin_id IS NULL OR `+vis+`) AND `+where+` ORDER BY id`, append(l.userArgs(visArgs...), args...)...)
	if err != nil {
		return nil, fmt.Errorf("goals: %w", err)
	}
	var out []Goal
	for rows.Next() {
		var g Goal
		var p sql.NullString
		if err := rows.Scan(&g.ID, &g.Year, &p, &g.Metric, &g.Target, &g.Label); err != nil {
			rows.Close()
			return nil, fmt.Errorf("goals: %w", err)
		}
		g.PluginID = p.String
		out = append(out, g)
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("goals: %w", err)
	}
	return out, nil
}

// Goals returns the visible goals of the year (everything, or an enabled
// plugin's), oldest first.
func (l *Library) Goals(ctx context.Context, year int) ([]Goal, error) {
	return l.goals(ctx, `year = ?`, year)
}

// Goal returns one visible goal, ErrNoGoal for an unknown or hidden id.
func (l *Library) Goal(ctx context.Context, id int64) (Goal, error) {
	out, err := l.goals(ctx, `id = ?`, id)
	if err != nil {
		return Goal{}, err
	}
	if len(out) == 0 {
		return Goal{}, ErrNoGoal
	}
	return out[0], nil
}

// DeleteGoal deletes one visible goal, ErrNoGoal for an unknown or hidden id.
func (l *Library) DeleteGoal(ctx context.Context, id int64) error {
	if _, err := l.Goal(ctx, id); err != nil {
		return err
	}
	if _, err := l.db.ExecContext(ctx, `DELETE FROM goals WHERE id = ? AND user_id = ?`, id, l.userID); err != nil {
		return fmt.Errorf("delete goal: %w", err)
	}
	return nil
}

// BackupGoal is one yearly goal of a backup (format 6). PluginID is empty
// for everything.
type BackupGoal struct {
	Year     int    `json:"year"`
	PluginID string `json:"plugin_id"`
	Metric   string `json:"metric"`
	Target   int    `json:"target"`
	Label    string `json:"label"`
}

// BackupGoals calls fn for every goal of the view's user, oldest first, including those
// of plugins that are disabled or not installed (Goals hides them).
func (l *Library) BackupGoals(ctx context.Context, fn func(BackupGoal) error) error {
	rows, err := l.db.QueryContext(ctx, `SELECT year, plugin_id, metric, target, label FROM goals WHERE user_id = ? ORDER BY id`, l.userID)
	if err != nil {
		return fmt.Errorf("backup goals: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var bg BackupGoal
		var p sql.NullString
		if err := rows.Scan(&bg.Year, &p, &bg.Metric, &bg.Target, &bg.Label); err != nil {
			return fmt.Errorf("backup goals: %w", err)
		}
		bg.PluginID = p.String
		if err := fn(bg); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("backup goals: %w", err)
	}
	return nil
}

// RestoreGoal merges one goal of a backup: MergeSkipped when a goal with the
// same year, scope, metric, target and label exists already (hidden ones
// count), MergeAdded otherwise. The goal of a plugin that is not installed
// is stored too (it stays hidden). The values are checked like SaveGoal's,
// except that the plugin and the metric's availability are not (ErrInvalid
// for a bad row).
func (l *Library) RestoreGoal(ctx context.Context, bg BackupGoal) (RestoreMerge, error) {
	g := Goal{Year: bg.Year, PluginID: bg.PluginID, Metric: bg.Metric, Target: bg.Target, Label: strings.TrimSpace(bg.Label)}
	if g.Year < 1 || g.Year > 9999 {
		return 0, invalid("goal year %d must be between 1 and 9999", g.Year)
	}
	if g.Target < 1 || g.Target > MaxGoalTarget {
		return 0, invalid("goal target %d must be a whole number from 1 to %d", g.Target, MaxGoalTarget)
	}
	if !slices.Contains([]string{GoalFinished, GoalHours, GoalUnits, GoalBacklog}, g.Metric) {
		return 0, invalid("goal metric %q must be one of finished, hours, units, backlog", g.Metric)
	}
	if err := cleanText("goal label", g.Label, singleLine); err != nil {
		return 0, err
	}
	if utf8.RuneCountInString(g.Label) > MaxGoalLabelRunes {
		return 0, invalid("goal label is longer than %d characters", MaxGoalLabelRunes)
	}
	if g.PluginID != "" {
		if err := cleanText("goal plugin", g.PluginID, singleLine); err != nil {
			return 0, err
		}
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("restore goal: %w", err)
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM goals WHERE user_id = ? AND year = ? AND plugin_id IS ? AND metric = ? AND target = ? AND label = ?`,
		l.userID, g.Year, nullPlugin(g.PluginID), g.Metric, g.Target, g.Label).Scan(&n); err != nil {
		return 0, fmt.Errorf("restore goal: %w", err)
	}
	if n > 0 {
		return MergeSkipped, nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO goals(user_id, year, plugin_id, metric, target, label, created_at) VALUES (?, ?, ?, ?, ?, ?, `+nowSQL+`)`,
		l.userID, g.Year, nullPlugin(g.PluginID), g.Metric, g.Target, g.Label); err != nil {
		return 0, fmt.Errorf("restore goal: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("restore goal: %w", err)
	}
	return MergeAdded, nil
}
