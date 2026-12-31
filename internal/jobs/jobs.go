// Package jobs is a small persistent job queue backed by the jobs table, with
// a single worker that runs one job at a time.
package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/allister/allister/internal/library"
)

const (
	maxAttempts = 5
	maxPartials = 10
	timeLayout  = "2006-01-02T15:04:05Z"
)

// ErrRetryLater, wrapped in a handler's error, means the job is not finished
// and should run again after the backoff without counting as a failed attempt.
// Such reschedules are bounded by maxPartials.
var ErrRetryLater = errors.New("jobs: retry later")

// lastRunKey marks the context of a run after which the queue gives up on
// another ErrRetryLater (the maxPartials-th partial run).
type lastRunKey struct{}

// lastRun reports whether ErrRetryLater would no longer bring another run, so
// a handler can settle what kept failing.
func lastRun(ctx context.Context) bool {
	last, _ := ctx.Value(lastRunKey{}).(bool)
	return last
}

// ErrPermanent, wrapped in a handler's error, means the job can never
// succeed (for example a payload that contradicts the stored data): it fails
// at once instead of retrying.
var ErrPermanent = errors.New("jobs: permanent failure")

// ErrPaused, wrapped in a handler's error, means the job is deliberately on
// hold: it goes back to pending without counting an attempt or a partial and
// without a backoff, because something else (the plugin gate) holds it until
// it may run again. Unlike ErrRetryLater it is not bounded; a handler must
// only pause when something will hold the job until then.
var ErrPaused = errors.New("jobs: paused")

var errUnknownKind = errors.New("unknown job kind")

// Handler processes one job payload.
type Handler func(ctx context.Context, payload json.RawMessage) error

// Option configures a Queue.
type Option func(*Queue)

// WithPollInterval sets how often an idle worker polls for due jobs.
func WithPollInterval(d time.Duration) Option { return func(q *Queue) { q.poll = d } }

// WithMinInterval sets the minimum gap between starting two jobs.
func WithMinInterval(d time.Duration) Option { return func(q *Queue) { q.minInterval = d } }

// WithClock replaces time.Now (tests).
func WithClock(now func() time.Time) Option { return func(q *Queue) { q.now = now } }

// WithBackoff replaces the retry delay for the n-th attempt/partial (n >= 1).
func WithBackoff(f func(attempt int) time.Duration) Option {
	return func(q *Queue) { q.backoff = f }
}

// WithPluginGate makes the queue skip pending jobs whose JSON payload has a
// positive integer "user_id" and a non-empty "plugin_id" for which allow
// returns false: a plugin one user disabled pauses only that user's jobs.
// Such a job stays pending (no attempt counted, run_after unchanged) and is
// claimed on a later poll once allow returns true. Jobs without plugin_id
// or without a user are never blocked (the handler of a job without a user
// ends it). allow is called once per distinct pending (user, plugin) pair
// at every claim.
func WithPluginGate(allow func(userID int64, pluginID string) bool) Option {
	return func(q *Queue) { q.gate = allow }
}

// WithUserContext makes the queue run each handler with f(ctx, userID) when
// the job's JSON payload has a positive integer "user_id". Any other payload
// (no user, 0, not an integer, malformed JSON) runs with the queue's context
// unchanged, so nothing downstream can read a user from it: source
// credentials then fall back to the environment's (fail closed).
func WithUserContext(f func(ctx context.Context, userID int64) context.Context) Option {
	return func(q *Queue) { q.userCtx = f }
}

// Queue is a persistent job queue.
type Queue struct {
	gate        func(int64, string) bool
	userCtx     func(context.Context, int64) context.Context
	db          *sql.DB
	poll        time.Duration
	minInterval time.Duration
	now         func() time.Time
	backoff     func(int) time.Duration

	mu        sync.Mutex
	handlers  map[string]Handler
	lastStart time.Time
	failed    func(kind string, payload json.RawMessage, retried bool)
}

// NewQueue returns a queue over db (which must have the migrations applied).
func NewQueue(db *sql.DB, opts ...Option) *Queue {
	q := &Queue{
		db:       db,
		poll:     time.Second,
		now:      time.Now,
		backoff:  defaultBackoff,
		handlers: map[string]Handler{},
	}
	for _, o := range opts {
		o(q)
	}
	return q
}

// defaultBackoff is 5s, 10s, 20s, ... capped at 15 minutes.
func defaultBackoff(attempt int) time.Duration {
	d := 5 * time.Second
	for i := 1; i < attempt && d < 15*time.Minute; i++ {
		d *= 2
	}
	return min(d, 15*time.Minute)
}

// Register sets the handler for a job kind.
func (q *Queue) Register(kind string, h Handler) {
	q.mu.Lock()
	q.handlers[kind] = h
	q.mu.Unlock()
}

// OnFailed sets f to hear of each job that failed for good: retried is
// true when it gave up after exhausting its attempts or its partial runs,
// false when it failed at once (ErrPermanent, an unknown kind). f runs in
// the worker after the job row is failed, so it must return quickly.
func (q *Queue) OnFailed(f func(kind string, payload json.RawMessage, retried bool)) {
	q.mu.Lock()
	q.failed = f
	q.mu.Unlock()
}

// Active returns the number of pending and running jobs of kind (jobs
// paused by the plugin gate count: they are still to be done).
func (q *Queue) Active(ctx context.Context, kind string) (int, error) {
	var n int
	err := q.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE kind = ? AND state IN ('pending','running')`, kind).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count %s jobs: %w", kind, err)
	}
	return n, nil
}

// ActivePayloads returns the payloads of the pending and running jobs of
// kind, jobs dated into the future and jobs paused by the plugin gate
// included (as Active counts them).
func (q *Queue) ActivePayloads(ctx context.Context, kind string) ([]json.RawMessage, error) {
	rows, err := q.db.QueryContext(ctx, `SELECT payload_json FROM jobs WHERE kind = ? AND state IN ('pending','running') ORDER BY id`, kind)
	if err != nil {
		return nil, fmt.Errorf("list %s jobs: %w", kind, err)
	}
	defer rows.Close()
	var out []json.RawMessage
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("list %s jobs: %w", kind, err)
		}
		out = append(out, json.RawMessage(p))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list %s jobs: %w", kind, err)
	}
	return out, nil
}

// Enqueue stores a pending job; payload is JSON-encoded.
func (q *Queue) Enqueue(ctx context.Context, kind string, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("enqueue %s: %w", kind, err)
	}
	_, err = q.db.ExecContext(ctx, `INSERT INTO jobs(kind, payload_json, run_after) VALUES (?,?,?)`,
		kind, string(b), q.stamp(q.now()))
	if err != nil {
		return fmt.Errorf("enqueue %s: %w", kind, err)
	}
	return nil
}

// EnqueueAt stores a job that may run no earlier than at (a self-rescheduling
// job's next round, for example).
func (q *Queue) EnqueueAt(ctx context.Context, kind string, payload any, at time.Time) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("enqueue %s: %w", kind, err)
	}
	_, err = q.db.ExecContext(ctx, `INSERT INTO jobs(kind, payload_json, run_after) VALUES (?,?,?)`,
		kind, string(b), q.stamp(at))
	if err != nil {
		return fmt.Errorf("enqueue %s: %w", kind, err)
	}
	return nil
}

func (q *Queue) stamp(t time.Time) string { return t.UTC().Format(timeLayout) }

// Run processes jobs until ctx is cancelled. Jobs left in state running by a
// crash are reset to pending first.
func (q *Queue) Run(ctx context.Context) {
	if err := q.Recover(ctx); err != nil {
		log.Printf("jobs: %v", err)
	}
	for ctx.Err() == nil {
		ran, err := q.runOnce(ctx)
		if err != nil && ctx.Err() == nil {
			log.Printf("jobs: %v", err)
		}
		if ran {
			continue
		}
		select {
		case <-ctx.Done():
		case <-time.After(q.poll):
		}
	}
}

// Recover resets jobs left in state running by a crash to pending. Run does
// this itself; call it earlier (before SweepSync) when startup work needs the
// reset to have happened. It is idempotent.
// donePruneDays is how long a done job row is kept before Recover prunes
// it (failed rows keep their last_error for debugging and stay).
const donePruneDays = 30

// Recover resets jobs left in state running by a crash to pending and
// prunes done jobs older than donePruneDays.
func (q *Queue) Recover(ctx context.Context) error {
	if _, err := q.db.ExecContext(ctx, `UPDATE jobs SET state='pending' WHERE state='running'`); err != nil {
		return fmt.Errorf("reset running jobs: %w", err)
	}
	if _, err := q.db.ExecContext(ctx, `DELETE FROM jobs WHERE state='done' AND finished_at < ?`,
		q.stamp(q.now().Add(-donePruneDays*24*time.Hour))); err != nil {
		return fmt.Errorf("prune done jobs: %w", err)
	}
	return nil
}

// runOnce claims and runs one due job. It reports false when nothing was run
// (no due job, or the minimum interval since the last start has not passed).
func (q *Queue) runOnce(ctx context.Context) (bool, error) {
	if ctx.Err() != nil {
		return false, nil
	}
	q.mu.Lock()
	now := q.now()
	if q.minInterval > 0 && !q.lastStart.IsZero() && now.Sub(q.lastStart) < q.minInterval {
		q.mu.Unlock()
		return false, nil
	}
	q.mu.Unlock()

	disabled, err := q.disabledPlugins(ctx)
	if err != nil {
		return false, err
	}
	var (
		id                 int64
		kind, payload      string
		attempts, partials int
	)
	// One atomic statement. The disabled (user, plugin) pairs are bound
	// parameters compared as row values; a job without plugin_id or user
	// (NULL, empty or 0) never matches a pair, so it is never excluded.
	args := []any{q.stamp(now)}
	gateSQL := ""
	if len(disabled) > 0 {
		gateSQL = ` AND (COALESCE(` + userIDSQL + `, 0), COALESCE(` + pluginIDSQL + `, '')) NOT IN (VALUES (?,?)` +
			strings.Repeat(",(?,?)", len(disabled)-1) + `)`
		for _, p := range disabled {
			args = append(args, p.userID, p.pluginID)
		}
	}
	err = q.db.QueryRowContext(ctx, `UPDATE jobs SET state='running' WHERE id = (
		SELECT id FROM jobs WHERE state='pending' AND run_after <= ?`+gateSQL+` ORDER BY run_after, id LIMIT 1)
		RETURNING id, kind, payload_json, attempts, partials`, args...).
		Scan(&id, &kind, &payload, &attempts, &partials)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim job: %w", err)
	}
	q.mu.Lock()
	q.lastStart = now
	h := q.handlers[kind]
	q.mu.Unlock()

	if h == nil {
		herr := fmt.Errorf("%w %q", errUnknownKind, kind)
		end, err := q.finish(id, kind, attempts, partials, herr, false)
		q.report(end, kind, payload)
		return true, err
	}
	hctx := q.handlerContext(ctx, payload)
	if partials+1 >= maxPartials {
		hctx = context.WithValue(hctx, lastRunKey{}, true)
	}
	herr := q.call(hctx, h, json.RawMessage(payload))
	end, err := q.finish(id, kind, attempts, partials, herr, ctx.Err() != nil)
	q.report(end, kind, payload)
	return true, err
}

// report hands a job that failed for good to the OnFailed hook.
func (q *Queue) report(end ending, kind, payload string) {
	if end == notFailed {
		return
	}
	q.mu.Lock()
	f := q.failed
	q.mu.Unlock()
	if f != nil {
		f(kind, json.RawMessage(payload), end == gaveUp)
	}
}

// ending is how finish left a job: still alive (or done), failed at once,
// or given up after its retries.
type ending int

const (
	notFailed ending = iota
	failedAtOnce
	gaveUp
)

// pluginIDSQL is a job row's plugin_id, NULL when the payload is not valid
// JSON: json_extract raises an error on malformed JSON, and one such row
// must not stop the queue (it is claimed and fails on its own).
const pluginIDSQL = `CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.plugin_id') END`

// userIDSQL is a job row's user_id, like pluginIDSQL.
const userIDSQL = `CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.user_id') END`

// gatePair is a (user, plugin) pair the gate refuses.
type gatePair struct {
	userID   int64
	pluginID string
}

// disabledPlugins returns the (user, plugin) pairs of pending jobs that the
// gate refuses. Only pairs with a positive integer user and a non-empty
// plugin are asked about. A pair whose first job is enqueued between this
// read and the claim can be claimed once; the gate is a pause for the
// common case, not a barrier.
func (q *Queue) disabledPlugins(ctx context.Context) ([]gatePair, error) {
	if q.gate == nil {
		return nil, nil
	}
	rows, err := q.db.QueryContext(ctx, `SELECT DISTINCT `+userIDSQL+`, `+pluginIDSQL+` FROM jobs
		WHERE state='pending' AND `+pluginIDSQL+` IS NOT NULL AND `+pluginIDSQL+` <> ''`)
	if err != nil {
		return nil, fmt.Errorf("read plugin ids: %w", err)
	}
	var pairs []gatePair
	for rows.Next() {
		var u, p any
		if err := rows.Scan(&u, &p); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read plugin ids: %w", err)
		}
		uid, ok := u.(int64)
		id, isText := p.(string)
		if ok && uid > 0 && isText {
			pairs = append(pairs, gatePair{uid, id})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read plugin ids: %w", err)
	}
	var disabled []gatePair
	for _, p := range pairs {
		if !q.gate(p.userID, p.pluginID) {
			disabled = append(disabled, p)
		}
	}
	return disabled, nil
}

// handlerContext is ctx carrying the payload's user when WithUserContext is
// set and the payload names a positive user_id; otherwise ctx unchanged.
func (q *Queue) handlerContext(ctx context.Context, payload string) context.Context {
	if q.userCtx == nil {
		return ctx
	}
	var p struct {
		UserID int64 `json:"user_id"`
	}
	if json.Unmarshal([]byte(payload), &p) != nil || p.UserID <= 0 {
		return ctx
	}
	return q.userCtx(ctx, p.UserID)
}

func (q *Queue) call(ctx context.Context, h Handler, payload json.RawMessage) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("handler panic: %v", r)
		}
	}()
	return h(ctx, payload)
}

// finish records the outcome. The job row is updated even when the worker's
// context is already cancelled. Unknown kinds and ErrPermanent fail at
// once; when shutdown interrupted a handler the job goes back to pending
// without counting an attempt; ErrPaused also goes back to pending without
// counting anything or waiting (the plugin gate holds the job). end says
// whether the job failed for good, and how.
func (q *Queue) finish(id int64, kind string, attempts, partials int, herr error, interrupted bool) (end ending, err error) {
	ctx := context.Background()
	now := q.now()
	fin := q.stamp(now)
	switch {
	case herr == nil:
		_, err = q.db.ExecContext(ctx, `UPDATE jobs SET state='done', last_error='', finished_at=? WHERE id=?`, fin, id)
	case errors.Is(herr, errUnknownKind), errors.Is(herr, ErrPermanent):
		end = failedAtOnce
		_, err = q.db.ExecContext(ctx, `UPDATE jobs SET state='failed', last_error=?, finished_at=? WHERE id=?`, herr.Error(), fin, id)
	case interrupted:
		// interrupted by shutdown: run again after restart, no attempt used
		_, err = q.db.ExecContext(ctx, `UPDATE jobs SET state='pending', last_error=? WHERE id=?`, herr.Error(), id)
	case errors.Is(herr, ErrPaused):
		// a deliberate pause: run again as soon as whatever paused it (the
		// plugin gate) lets the job go, with no attempt, partial or backoff
		_, err = q.db.ExecContext(ctx, `UPDATE jobs SET state='pending', last_error=? WHERE id=?`, herr.Error(), id)
	case errors.Is(herr, ErrRetryLater):
		partials++
		if partials >= maxPartials {
			end = gaveUp
			_, err = q.db.ExecContext(ctx, `UPDATE jobs SET state='failed', partials=?, last_error=?, finished_at=? WHERE id=?`,
				partials, fmt.Sprintf("gave up after %d partial runs: %v", partials, herr), fin, id)
		} else {
			_, err = q.db.ExecContext(ctx, `UPDATE jobs SET state='pending', partials=?, run_after=?, last_error=? WHERE id=?`,
				partials, q.stamp(now.Add(q.backoff(partials))), herr.Error(), id)
		}
	default:
		attempts++
		if attempts >= maxAttempts {
			end = gaveUp
			_, err = q.db.ExecContext(ctx, `UPDATE jobs SET state='failed', attempts=?, last_error=?, finished_at=? WHERE id=?`,
				attempts, herr.Error(), fin, id)
		} else {
			_, err = q.db.ExecContext(ctx, `UPDATE jobs SET state='pending', attempts=?, run_after=?, last_error=? WHERE id=?`,
				attempts, q.stamp(now.Add(q.backoff(attempts))), herr.Error(), id)
		}
	}
	if err != nil {
		return notFailed, fmt.Errorf("finish job %d (%s): %w", id, kind, err)
	}
	return end, nil
}

// SyncGiveUpItem returns the user and the item of a job that gave up when
// it is one of the background syncs of an item (sync_item, sync_schedule,
// refresh_item); false for other kinds, an unreadable payload or a payload
// without a user.
func SyncGiveUpItem(kind string, payload json.RawMessage) (userID, itemID int64, ok bool) {
	switch kind {
	case KindSyncItem, KindSchedule, KindRefreshItem:
	default:
		return 0, 0, false
	}
	var p struct {
		UserID int64 `json:"user_id"`
		ItemID int64 `json:"item_id"`
	}
	if json.Unmarshal(payload, &p) != nil || p.ItemID <= 0 || p.UserID <= 0 {
		return 0, 0, false
	}
	return p.UserID, p.ItemID, true
}

// errNoUser ends a per-user job whose payload names no user: it fails at
// once instead of falling back to any user.
var errNoUser = fmt.Errorf("job without user: %w", ErrPermanent)

// checkUser returns errNoUser, wrapped with what, unless userID is a user id.
func checkUser(what string, userID int64) error {
	if userID <= 0 {
		return fmt.Errorf("%s: %w", what, errNoUser)
	}
	return nil
}

// errUserGone ends a job whose user was deleted while it ran: nothing it
// does can succeed any more, and nothing of it may be written back.
var errUserGone = fmt.Errorf("the job's user was deleted: %w", ErrPermanent)

// endIfUserGone wraps a per-user handler: when it fails (with any error that
// is not already permanent) and the payload's user no longer exists, the
// error becomes permanent, so the job is never retried. A failed lookup
// keeps the handler's error as it is.
func endIfUserGone(users *library.Store, h Handler) Handler {
	return func(ctx context.Context, raw json.RawMessage) error {
		err := h(ctx, raw)
		if err == nil || errors.Is(err, ErrPermanent) || users == nil {
			return err
		}
		var p struct {
			UserID int64 `json:"user_id"`
		}
		if json.Unmarshal(raw, &p) != nil || p.UserID <= 0 {
			return err
		}
		if ok, uerr := users.UserExists(context.WithoutCancel(ctx), p.UserID); uerr == nil && !ok {
			return fmt.Errorf("%w: %w", err, errUserGone)
		}
		return err
	}
}
