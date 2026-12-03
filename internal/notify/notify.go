// Package notify pushes short messages about background events (new
// releases, finished imports, failed syncs and backups) to one delivery
// target: a Gotify server, an ntfy topic or a webhook. Callers never wait:
// events go into a small bounded queue that one goroutine delivers, with a
// few retries, and drops when the target stays unreachable.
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

// Notifier queues events and delivers them in Run's goroutine. A nil
// *Notifier ignores events, so callers need no checks.
type Notifier struct {
	cfg   Config
	logf  func(string, ...any)
	now   func() time.Time
	sleep func(context.Context, time.Duration) error

	mu    sync.Mutex
	queue []queued
	wake  chan struct{}
	last  map[int64]delivery // per user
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
	return &Notifier{cfg: cfg, logf: logf, now: now, sleep: sleepCtx, wake: make(chan struct{}, 1), last: map[int64]delivery{}}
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

// Notify queues e and returns at once. When the queue is full the oldest
// event is dropped with a log line. Whether e's type is switched on and a
// target is set is decided at delivery, from e's user's settings; an event
// without a user is dropped at once (logged), never sent to anyone.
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
	if len(n.queue) >= queueSize {
		old := n.queue[0]
		dropped = &old
		n.queue = append(n.queue[:0], n.queue[1:]...)
	}
	n.queue = append(n.queue, q)
	n.mu.Unlock()
	if dropped != nil {
		n.logf("notify: queue full, dropped %s notification %q", dropped.e.Type, dropped.e.Title)
	}
	select {
	case n.wake <- struct{}{}:
	default:
	}
}

// pending returns the number of queued events.
func (n *Notifier) pending() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.queue)
}

// next takes the oldest queued event.
func (n *Notifier) next() (queued, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.queue) == 0 {
		return queued{}, false
	}
	q := n.queue[0]
	n.queue[0] = queued{}
	n.queue = n.queue[1:]
	return q, true
}

// Run delivers queued events one at a time until ctx ends.
func (n *Notifier) Run(ctx context.Context) {
	for {
		for {
			if ctx.Err() != nil {
				return
			}
			q, ok := n.next()
			if !ok {
				break
			}
			n.deliver(ctx, q)
		}
		select {
		case <-ctx.Done():
			return
		case <-n.wake:
		}
	}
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
			n.record(q.e.UserID, "")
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
	n.record(q.e.UserID, err.Error())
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
func (n *Notifier) record(userID int64, errText string) {
	at := n.now()
	n.mu.Lock()
	n.last[userID] = delivery{at: at, err: errText}
	n.mu.Unlock()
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
