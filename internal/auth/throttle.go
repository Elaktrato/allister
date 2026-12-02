package auth

import (
	"sync"
	"time"
)

// Throttle limits failed logins per client address, in memory: after max
// failures within window the address must wait until the oldest of them has
// left the window.
type Throttle struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	now    func() time.Time
	fails  map[string][]time.Time
}

// NewThrottle builds a throttle; now is injectable for tests.
func NewThrottle(max int, window time.Duration, now func() time.Time) *Throttle {
	if now == nil {
		now = time.Now
	}
	return &Throttle{max: max, window: window, now: now, fails: map[string][]time.Time{}}
}

// prune drops failures older than the window. Callers hold the lock.
func (t *Throttle) prune(addr string) []time.Time {
	cut := t.now().Add(-t.window)
	list := t.fails[addr]
	i := 0
	for i < len(list) && !list[i].After(cut) {
		i++
	}
	list = list[i:]
	if len(list) == 0 {
		delete(t.fails, addr)
		return nil
	}
	t.fails[addr] = list
	return list
}

// Wait returns how long addr must wait before trying again; 0 means it may.
func (t *Throttle) Wait(addr string) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	list := t.prune(addr)
	if len(list) < t.max {
		return 0
	}
	return list[0].Add(t.window).Sub(t.now())
}

// Fail records a failed attempt.
func (t *Throttle) Fail(addr string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	list := t.prune(addr)
	t.fails[addr] = append(list, t.now())
}

// Reset forgets the failures of addr (after a successful login).
func (t *Throttle) Reset(addr string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.fails, addr)
}
