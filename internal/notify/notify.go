// Package notify pushes short messages about background events (new
// releases, finished imports, failed syncs and backups) to one delivery
// target: a Gotify server, an ntfy topic or a webhook. Callers never wait:
// events go into a small bounded queue per user that a goroutine of that user
// delivers, with a few retries, and drops when the target stays unreachable.
package notify

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"
)

// Event types; each has its own on/off switch, except Test.
const (
	Release = "release" // new releases of followed items
	Import  = "import"  // an import finished or failed
	Sync    = "sync"    // background jobs that gave up
	Backup  = "backup"  // a backup run or upload failed
	Sequel  = "sequel"  // a sequel of a finished entry that is not in the library
	Test    = "test"    // the settings page's test button
)

// Event is one notification for one user: it goes to that user's target
// only, and an event without a user (UserID <= 0) is dropped.
type Event struct {
	UserID  int64
	Type    string // one of the constants above
	Title   string
	Message string
}

// Target delivers one event; at is when the event happened.
type Target interface {
	Send(ctx context.Context, e Event, at time.Time) error
}

// Config is where the notifier reads each user's settings, at delivery
// time.
type Config interface {
	// Target returns user userID's configured target, or nil when none is
	// set.
	Target(ctx context.Context, userID int64) (Target, error)
	// Enabled reports whether user userID's events of type typ are sent.
	Enabled(ctx context.Context, userID int64, typ string) bool
}

// ErrNoTarget is SendTest's answer when no target is configured.
var ErrNoTarget = errors.New("no notification target is set")

const (
	// queueSize bounds the events waiting for delivery; beyond it the
	// oldest is dropped.
	queueSize = 100
	// sendTimeout bounds one delivery attempt.
	sendTimeout = 30 * time.Second
)

// retryWaits are the pauses between the delivery attempts: three attempts
// over about ten minutes.
var retryWaits = []time.Duration{2 * time.Minute, 8 * time.Minute}

// queued is an event with the time Notify was called.
type queued struct {
	e  Event
	at time.Time
}

// Notifier queues events per user and delivers each user's events in order
// in a goroutine of that user's own, so one user's slow or failing target
// never delays another's. A nil *Notifier ignores events, so callers need
// no checks.
type Notifier struct {
	cfg   Config
	logf  func(string, ...any)
	now   func() time.Time
	sleep func(context.Context, time.Duration) error

	mu      sync.Mutex
	queues  map[int64][]queued // per user, oldest first
	workers map[int64]*worker  // the delivery goroutine of each user that has one
	ctx     context.Context    // Run's context while Run is live, else nil
	wg      sync.WaitGroup     // the live workers
	last    map[int64]delivery // per user
}

// worker is one user's delivery goroutine; cancel stops it (Forget).
type worker struct {
	ctx    context.Context
	cancel context.CancelFunc
}

// delivery is how a user's last delivery ended.
type delivery struct {
	at  time.Time
	err string
}

// New returns a notifier reading its settings from cfg. logf receives drop
// and failure lines (never a secret: targets scrub their errors); now is the
// clock.
func New(cfg Config, logf func(string, ...any), now func() time.Time) *Notifier {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if now == nil {
		now = time.Now
	}
	return &Notifier{cfg: cfg, logf: logf, now: now, sleep: sleepCtx,
		queues: map[int64][]queued{}, workers: map[int64]*worker{}, last: map[int64]delivery{}}
}

// sleepCtx waits d or until ctx ends.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Notify queues e and returns at once. When e's user's queue is full that
// user's oldest event is dropped with a log line. Whether e's type is
// switched on and a target is set is decided at delivery, from e's user's
// settings; an event without a user is dropped at once (logged), never sent
// to anyone.
func (n *Notifier) Notify(e Event) {
	if n == nil {
		return
	}
	if e.UserID <= 0 {
		n.logf("notify: dropped %s notification %q without a user", e.Type, e.Title)
		return
	}
	q := queued{e: e, at: n.now()}
	n.mu.Lock()
	var dropped *queued
	uq := n.queues[e.UserID]
	if len(uq) >= queueSize {
		old := uq[0]
		dropped = &old
		uq = append(uq[:0], uq[1:]...)
	}
	n.queues[e.UserID] = append(uq, q)
	n.startWorkerLocked(e.UserID)
	n.mu.Unlock()
	if dropped != nil {
		n.logf("notify: queue full, dropped %s notification %q", dropped.e.Type, dropped.e.Title)
	}
}

// startWorkerLocked starts user id's delivery goroutine when Run is live and
// none runs. n.mu is held, so a worker that has just seen its queue empty
// (and cleared its entry under the same lock) is never mistaken for a live
// one.
func (n *Notifier) startWorkerLocked(id int64) {
	if n.ctx == nil || n.workers[id] != nil {
		return
	}
	ctx, cancel := context.WithCancel(n.ctx)
	w := &worker{ctx: ctx, cancel: cancel}
	n.workers[id] = w
	n.wg.Add(1)
	go n.work(id, w)
}

// Forget drops user userID's waiting events and stops their delivery
// goroutine (a send or retry wait of theirs in progress is cancelled), for a
// deleted user. A send already in flight may still arrive.
func (n *Notifier) Forget(userID int64) {
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.queues, userID)
	delete(n.last, userID)
	if w := n.workers[userID]; w != nil {
		w.cancel()
		delete(n.workers, userID)
	}
}

// pending returns the number of queued events.
func (n *Notifier) pending() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	c := 0
	for _, q := range n.queues {
		c += len(q)
	}
	return c
}

// next takes user id's oldest queued event for worker w. When the queue is
// empty, or w was replaced or stopped by Forget or shutdown, it clears w's
// entry in the same step and reports false, so an event arriving afterwards
// starts a new worker.
func (n *Notifier) next(id int64, w *worker) (queued, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.workers[id] != w {
		return queued{}, false
	}
	uq := n.queues[id]
	if len(uq) == 0 || w.ctx.Err() != nil {
		delete(n.workers, id)
		if len(uq) == 0 {
			delete(n.queues, id)
		}
		return queued{}, false
	}
	q := uq[0]
	uq[0] = queued{}
	n.queues[id] = uq[1:]
	return q, true
}

// work delivers user id's events in order until none is left.
func (n *Notifier) work(id int64, w *worker) {
	defer n.wg.Done()
	defer w.cancel()
	for {
		q, ok := n.next(id, w)
		if !ok {
			return
		}
		n.deliver(w.ctx, q)
	}
}

// Run delivers queued events, each user's in a goroutine of their own, until
// ctx ends, and returns after every worker has exited.
func (n *Notifier) Run(ctx context.Context) {
	n.mu.Lock()
	n.ctx = ctx
	for id, q := range n.queues {
		if len(q) > 0 {
			n.startWorkerLocked(id)
		}
	}
	n.mu.Unlock()
	<-ctx.Done()
	n.mu.Lock()
	n.ctx = nil // no new worker from here on, so wg.Wait never races an Add
	n.mu.Unlock()
	n.wg.Wait()
}

// deliver sends q to its user's target if the user switched its type on
// and set a target, with up to three attempts. A final failure is logged and
// kept as the user's last delivery note.
func (n *Notifier) deliver(ctx context.Context, q queued) {
	if !n.cfg.Enabled(ctx, q.e.UserID, q.e.Type) {
		return
	}
	var err error
	for attempt := range len(retryWaits) + 1 {
		if attempt > 0 {
			if n.sleep(ctx, retryWaits[attempt-1]) != nil {
				return // shutting down
			}
		}
		var t Target
		t, err = n.cfg.Target(ctx, q.e.UserID)
		if err != nil {
			break // a configuration problem does not heal by waiting
		}
		if t == nil {
			return
		}
		if err = send(ctx, t, q); err == nil {
			n.record(ctx, q.e.UserID, "")
			return
		}
		if ctx.Err() != nil {
			return
		}
		if permanent(err) {
			break
		}
	}
	n.logf("notify: dropped %s notification %q: %v", q.e.Type, q.e.Title, err)
	n.record(ctx, q.e.UserID, err.Error())
}

// permanent reports an answer that waiting will not change: a client error
// other than request timeout and too many requests.
func permanent(err error) bool {
	var se *StatusError
	if !errors.As(err, &se) {
		return false
	}
	return se.Code >= 400 && se.Code < 500 && se.Code != http.StatusRequestTimeout && se.Code != http.StatusTooManyRequests
}

// send makes one bounded delivery attempt.
func send(ctx context.Context, t Target, q queued) error {
	c, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	return t.Send(c, q.e, q.at)
}

// record keeps the result of user userID's last delivery.
// A delivery cancelled by Forget leaves no note.
func (n *Notifier) record(ctx context.Context, userID int64, errText string) {
	at := n.now()
	n.mu.Lock()
	defer n.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	n.last[userID] = delivery{at: at, err: errText}
}

// LastDelivery returns when user userID's last delivery ended (zero before
// the first) and its error, "" when it succeeded. Tests sent with SendTest
// do not count. It is held in memory only.
func (n *Notifier) LastDelivery(userID int64) (time.Time, string) {
	if n == nil {
		return time.Time{}, ""
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	d := n.last[userID]
	return d.at, d.err
}

// SendTest sends one test message to user userID's configured target at
// once, whatever the switches say, and returns the result. Without a user
// it is ErrNoTarget.
func (n *Notifier) SendTest(ctx context.Context, userID int64) error {
	if n == nil || userID <= 0 {
		return ErrNoTarget
	}
	t, err := n.cfg.Target(ctx, userID)
	if err != nil {
		return err
	}
	if t == nil {
		return ErrNoTarget
	}
	e := Event{UserID: userID, Type: Test, Title: "Allister test notification", Message: "Notifications from Allister arrive here."}
	return send(ctx, t, queued{e: e, at: n.now()})
}
