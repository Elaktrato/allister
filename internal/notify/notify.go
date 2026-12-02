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

// Event is one notification.
type Event struct {
	Type    string // one of the constants above
	Title   string
	Message string
}

// Target delivers one event; at is when the event happened.
type Target interface {
	Send(ctx context.Context, e Event, at time.Time) error
}

// Config is where the notifier reads its settings, at delivery time.
type Config interface {
	// Target returns the configured target, or nil when none is set.
	Target(ctx context.Context) (Target, error)
	// Enabled reports whether events of type typ are sent.
	Enabled(ctx context.Context, typ string) bool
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

	mu      sync.Mutex
	queue   []queued
	wake    chan struct{}
	lastAt  time.Time
	lastErr string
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
	return &Notifier{cfg: cfg, logf: logf, now: now, sleep: sleepCtx, wake: make(chan struct{}, 1)}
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
// target is set is decided at delivery.
func (n *Notifier) Notify(e Event) {
	if n == nil {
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

// deliver sends q if its type is on and a target is set, with up to three
// attempts. A final failure is logged and kept as the last delivery note.
func (n *Notifier) deliver(ctx context.Context, q queued) {
	if !n.cfg.Enabled(ctx, q.e.Type) {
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
		t, err = n.cfg.Target(ctx)
		if err != nil {
			break // a configuration problem does not heal by waiting
		}
		if t == nil {
			return
		}
		if err = send(ctx, t, q); err == nil {
			n.record("")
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
	n.record(err.Error())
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

// record keeps the result of the last delivery.
func (n *Notifier) record(errText string) {
	at := n.now()
	n.mu.Lock()
	n.lastAt, n.lastErr = at, errText
	n.mu.Unlock()
}

// LastDelivery returns when the last delivery ended (zero before the first)
// and its error, "" when it succeeded. Tests sent with SendTest do not count.
func (n *Notifier) LastDelivery() (time.Time, string) {
	if n == nil {
		return time.Time{}, ""
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.lastAt, n.lastErr
}

// SendTest sends one test message to the configured target at once,
// whatever the switches say, and returns the result.
func (n *Notifier) SendTest(ctx context.Context) error {
	if n == nil {
		return ErrNoTarget
	}
	t, err := n.cfg.Target(ctx)
	if err != nil {
		return err
	}
	if t == nil {
		return ErrNoTarget
	}
	e := Event{Type: Test, Title: "Allister test notification", Message: "Notifications from Allister arrive here."}
	return send(ctx, t, queued{e: e, at: n.now()})
}
