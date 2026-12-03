package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/allister/allister/internal/plugin"
)

// A bulk "Update from source" run of one plugin: every sourced item of the
// plugin that has a list entry is asked once (one job per item, kind
// RefreshJobKind, payload {"run_id", "item_id", "plugin_id"}), and each job
// records its outcome here. The run lives in source_refresh_runs and the
// jobs table, so it survives a restart.

// RefreshJobKind is the job kind of one item of a refresh run (package
// jobs registers its handler under this kind). The jobs table belongs to
// package jobs and is only read here.
const RefreshJobKind = "refresh_item"

// Outcomes of one item of a refresh run (RecordRefresh).
const (
	RefreshUpdated   = "updated"
	RefreshUnchanged = "unchanged"
	RefreshFailed    = "failed"
)

// RefreshStoppedCredential is the stop reason of a run whose source has no
// usable credential.
const RefreshStoppedCredential = "credential"

// refreshGrace is how long a run without any pending or running job may
// still be enqueuing its jobs: an older one was interrupted (a crash during
// the start) or its done jobs were pruned, and reconcileRefreshRuns
// finishes it.
const refreshGrace = 5 * time.Minute

// maxFailedTitles bounds the failed titles a run keeps.
const maxFailedTitles = 50

// maxFailedTitleRunes bounds one kept failed title.
const maxFailedTitleRunes = 200

// ErrRefreshRunning: the plugin already has an unfinished refresh run.
var ErrRefreshRunning = errors.New("library: an update from source is already running")

// ErrNoRefreshRun: the refresh run does not exist.
var ErrNoRefreshRun = errors.New("library: no such update from source")

// RefreshRun is one bulk "Update from source" run of a plugin. FinishedAt
// is nil while it runs; Stopped names why it stopped asking the source
// (RefreshStoppedCredential), "" otherwise. FailedTitles holds at most 50
// titles of the failed items, in the order they failed.
type RefreshRun struct {
	ID                                int64
	PluginID                          string
	StartedAt                         time.Time
	FinishedAt                        *time.Time
	Total, Updated, Unchanged, Failed int
	FailedTitles                      []string
	Stopped                           string
}

// Done is the number of items the run has recorded.
func (r RefreshRun) Done() int { return r.Updated + r.Unchanged + r.Failed }

// refreshCandidatesSQL selects the items a run of user ? and plugin ? asks:
// sourced (not manual) items with a list entry, in id order.
const refreshCandidatesSQL = `FROM items i JOIN ` + tableEntries + ` e ON e.item_id = i.id
	WHERE i.user_id = ? AND i.plugin_id = ? AND i.source <> 'manual' AND i.source_id <> ''`

// RefreshCandidates is the number of items a refresh run of the plugin
// would ask now.
func (l *Library) RefreshCandidates(ctx context.Context, pluginID string) (int, error) {
	var n int
	if err := l.db.QueryRowContext(ctx, `SELECT COUNT(*) `+refreshCandidatesSQL, l.userID, pluginID).Scan(&n); err != nil {
		return 0, fmt.Errorf("refresh candidates: %w", err)
	}
	return n, nil
}

// RefreshTarget is one item a refresh run asks: its id, kind and source
// (the caller paces the run's jobs to the source's request rate).
type RefreshTarget struct {
	ID           int64
	Kind, Source string
}

// StartRefreshRun starts a refresh run of the plugin over its sourced,
// non-manual items with a list entry and returns the run and those items
// (in id order); the caller enqueues one job per item. A run without items
// is finished at once. ErrRefreshRunning while the view's user has an
// unfinished run of the plugin (after reconciling runs whose jobs are gone);
// other users' runs do not count.
func (l *Library) StartRefreshRun(ctx context.Context, pluginID string) (RefreshRun, []RefreshTarget, error) {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return RefreshRun{}, nil, fmt.Errorf("start refresh: %w", err)
	}
	defer tx.Rollback()
	if err := reconcileRefreshRuns(ctx, tx, l.userID); err != nil {
		return RefreshRun{}, nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT i.id, i.kind, i.source `+refreshCandidatesSQL+` ORDER BY i.id`, l.userID, pluginID)
	if err != nil {
		return RefreshRun{}, nil, fmt.Errorf("start refresh: %w", err)
	}
	var ids []RefreshTarget
	for rows.Next() {
		var t RefreshTarget
		if err := rows.Scan(&t.ID, &t.Kind, &t.Source); err != nil {
			rows.Close()
			return RefreshRun{}, nil, fmt.Errorf("start refresh: %w", err)
		}
		ids = append(ids, t)
	}
	if err := closeRows(rows); err != nil {
		return RefreshRun{}, nil, fmt.Errorf("start refresh: %w", err)
	}
	// one statement: the check for an unfinished run and the insert cannot
	// interleave with another start
	finished := "NULL"
	if len(ids) == 0 {
		finished = nowSQL
	}
	var id int64
	err = tx.QueryRowContext(ctx, `INSERT INTO source_refresh_runs(user_id, plugin_id, started_at, finished_at, total)
		SELECT ?, ?, `+nowSQL+`, `+finished+`, ?
		WHERE NOT EXISTS (SELECT 1 FROM source_refresh_runs WHERE user_id = ? AND plugin_id = ? AND finished_at IS NULL)
		RETURNING id`, l.userID, pluginID, len(ids), l.userID, pluginID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return RefreshRun{}, nil, ErrRefreshRunning
	}
	if err != nil {
		return RefreshRun{}, nil, fmt.Errorf("start refresh: %w", err)
	}
	run, err := refreshRun(ctx, tx, l.userID, `id = ?`, id)
	if err != nil {
		return RefreshRun{}, nil, err
	}
	if err := tx.Commit(); err != nil {
		return RefreshRun{}, nil, fmt.Errorf("start refresh: %w", err)
	}
	return *run, ids, nil
}

// RecordRefresh counts one item of the run with outcome RefreshUpdated,
// RefreshUnchanged or RefreshFailed (title is kept for a failed item, up to
// 50 titles), and finishes the run when every item is counted. The count
// and the finish check are one transaction of increments, so concurrent
// workers never lose a count. A finished run (counted out, or stopped by
// StopRefreshRun) is left as it is. ErrInvalid for another outcome,
// ErrNoRefreshRun for an unknown run or another user's.
func (l *Library) RecordRefresh(ctx context.Context, runID int64, outcome, title string) error {
	var (
		stmt string
		args []any
	)
	switch outcome {
	case RefreshUpdated:
		stmt = `UPDATE source_refresh_runs SET updated = updated + 1 WHERE user_id = ? AND id = ? AND finished_at IS NULL`
	case RefreshUnchanged:
		stmt = `UPDATE source_refresh_runs SET unchanged = unchanged + 1 WHERE user_id = ? AND id = ? AND finished_at IS NULL`
	case RefreshFailed:
		stmt = `UPDATE source_refresh_runs SET failed = failed + 1,
			failed_titles = CASE WHEN ? <> '' AND json_array_length(failed_titles) < ?
				THEN json_insert(failed_titles, '$[#]', ?) ELSE failed_titles END
			WHERE user_id = ? AND id = ? AND finished_at IS NULL`
		t := plugin.SingleLine(title, maxFailedTitleRunes)
		args = []any{t, maxFailedTitles, t}
	default:
		return fmt.Errorf("%w: unknown refresh outcome %q", ErrInvalid, outcome)
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("record refresh: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, stmt, append(args, l.userID, runID)...)
	if err != nil {
		return fmt.Errorf("record refresh: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("record refresh: %w", err)
	} else if n == 0 {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM source_refresh_runs WHERE user_id = ? AND id = ?)`, l.userID, runID).Scan(&exists); err != nil {
			return fmt.Errorf("record refresh: %w", err)
		}
		if !exists {
			return ErrNoRefreshRun
		}
		return nil // finished already: nothing to count
	}
	if _, err := tx.ExecContext(ctx, `UPDATE source_refresh_runs SET finished_at = `+nowSQL+`
		WHERE user_id = ? AND id = ? AND finished_at IS NULL AND updated + unchanged + failed >= total`, l.userID, runID); err != nil {
		return fmt.Errorf("record refresh: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("record refresh: %w", err)
	}
	return nil
}

// StopRefreshRun records why the run stopped asking the source (the first
// reason stays) and finishes it at once: the items not counted yet count
// as failed. Its remaining jobs find the run finished and return without
// asking the source or counting (RecordRefresh leaves a finished run
// alone). A run that is finished already keeps its finish time and counts
// and only takes the reason. Another user's run is left alone.
func (l *Library) StopRefreshRun(ctx context.Context, runID int64, reason string) error {
	if _, err := l.db.ExecContext(ctx, `UPDATE source_refresh_runs SET stopped = ?,
		finished_at = COALESCE(finished_at, `+nowSQL+`), failed = MAX(failed, total - updated - unchanged)
		WHERE user_id = ? AND id = ? AND stopped = ''`,
		plugin.SingleLine(reason, 40), l.userID, runID); err != nil {
		return fmt.Errorf("stop refresh: %w", err)
	}
	return nil
}

// RefreshRunByID returns the run, nil when there is none or it is another
// user's.
func (l *Library) RefreshRunByID(ctx context.Context, runID int64) (*RefreshRun, error) {
	return refreshRun(ctx, l.db, l.userID, `id = ?`, runID)
}

// LatestRefreshRun returns the plugin's newest refresh run, nil when it has
// none. It first finishes runs whose jobs are gone (see
// reconcileRefreshRuns).
func (l *Library) LatestRefreshRun(ctx context.Context, pluginID string) (*RefreshRun, error) {
	if err := reconcileRefreshRuns(ctx, l.db, l.userID); err != nil {
		return nil, err
	}
	return refreshRun(ctx, l.db, l.userID, `plugin_id = ? ORDER BY id DESC LIMIT 1`, pluginID)
}

// refreshJobRunSQL is a job row's run_id (NULL for a payload that is not
// JSON).
const refreshJobRunSQL = `CASE WHEN json_valid(j.payload_json) THEN json_extract(j.payload_json, '$.run_id') END`

// reconcileRefreshRuns finishes unfinished runs that no job will ever
// count again: no job of the run is pending or running, and either every
// item's job was enqueued (the queue gave up on some, or they are gone),
// the run was stopped, or it started more than refreshGrace ago (its start
// was interrupted while enqueuing, or its done jobs were pruned). Their
// uncounted items count as failed. Only user userID's runs are looked at.
func reconcileRefreshRuns(ctx context.Context, x execer, userID int64) error {
	_, err := x.ExecContext(ctx, `UPDATE source_refresh_runs SET finished_at = `+nowSQL+`,
		failed = MAX(failed, total - updated - unchanged)
		WHERE user_id = ? AND finished_at IS NULL
		AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.kind = ? AND j.state IN ('pending','running')
			AND `+refreshJobRunSQL+` = source_refresh_runs.id)
		AND (stopped <> '' OR started_at < strftime('%Y-%m-%dT%H:%M:%SZ', 'now', ?)
			OR (SELECT COUNT(*) FROM jobs j WHERE j.kind = ?
			AND `+refreshJobRunSQL+` = source_refresh_runs.id) >= total)`,
		userID, RefreshJobKind, fmt.Sprintf("-%d seconds", int(refreshGrace/time.Second)), RefreshJobKind)
	if err != nil {
		return fmt.Errorf("reconcile refresh runs: %w", err)
	}
	return nil
}

// refreshRun reads the run of user userID matching where (with args).
func refreshRun(ctx context.Context, q queryer, userID int64, where string, args ...any) (*RefreshRun, error) {
	var (
		r               RefreshRun
		started, titles string
		finished        sql.NullString
	)
	err := q.QueryRowContext(ctx, `SELECT id, plugin_id, started_at, finished_at, total, updated, unchanged, failed,
		failed_titles, stopped FROM source_refresh_runs WHERE user_id = ? AND `+where, append([]any{userID}, args...)...).
		Scan(&r.ID, &r.PluginID, &started, &finished, &r.Total, &r.Updated, &r.Unchanged, &r.Failed, &titles, &r.Stopped)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("refresh run: %w", err)
	}
	if r.StartedAt, err = time.Parse(time.RFC3339, started); err != nil {
		return nil, fmt.Errorf("refresh run %d: %w", r.ID, err)
	}
	if finished.Valid {
		t, err := time.Parse(time.RFC3339, finished.String)
		if err != nil {
			return nil, fmt.Errorf("refresh run %d: %w", r.ID, err)
		}
		r.FinishedAt = &t
	}
	if err := json.Unmarshal([]byte(titles), &r.FailedTitles); err != nil {
		return nil, fmt.Errorf("refresh run %d: failed titles: %w", r.ID, err)
	}
	return &r, nil
}
