package auth

import (
	"net/netip"
	"slices"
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
	swept  time.Time
}

const (
	maxKeys       = 10000
	sweepInterval = time.Minute
)

// key normalises an address for counting: IPv6 clients share one counter per
// /64 (one customer typically holds a whole /64); anything else is used as is.
func key(addr string) string {
	if a, err := netip.ParseAddr(addr); err == nil {
		a = a.WithZone("").Unmap()
		if a.Is6() {
			return netip.PrefixFrom(a, 64).Masked().String()
		}
		return a.String()
	}
	return addr
}

// NewThrottle builds a throttle; now is injectable for tests.
func NewThrottle(limit int, window time.Duration, now func() time.Time) *Throttle {
	if limit < 1 {
		limit = 1
	}
	if now == nil {
		now = time.Now
	}
	return &Throttle{max: limit, window: window, now: now, fails: map[string][]time.Time{}, swept: now()}
}

// sweep removes expired entries of all addresses, at most once a minute.
// Callers hold the lock.
func (t *Throttle) sweep() {
	if t.now().Sub(t.swept) < sweepInterval {
		return
	}
	t.swept = t.now()
	for k := range t.fails {
		t.prune(k)
	}
}

// evictOldest removes the entry whose last failure is oldest. Callers hold the lock.
func (t *Throttle) evictOldest() {
	var oldest string
	var at time.Time
	for k, l := range t.fails {
		if last := l[len(l)-1]; oldest == "" || last.Before(at) {
			oldest, at = k, last
		}
	}
	delete(t.fails, oldest)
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
	addr = key(addr)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sweep()
	list := t.prune(addr)
	if len(list) < t.max {
		return 0
	}
	return list[len(list)-t.max].Add(t.window).Sub(t.now())
}

// Attempt checks and records an attempt under one lock: when addr has to
// wait it returns the wait and records nothing; otherwise it counts the
// attempt as a failure and returns 0. A caller whose attempt then succeeds
// calls Reset. Counting before the (slow) password check means parallel
// guesses cannot exceed the limit.
func (t *Throttle) Attempt(addr string) time.Duration {
	wait, _ := t.AttemptAt(addr)
	return wait
}

// AttemptAt is Attempt that also returns the timestamp it recorded (zero
// when it waited and recorded nothing), for ForgiveAt.
func (t *Throttle) AttemptAt(addr string) (wait time.Duration, at time.Time) {
	addr = key(addr)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sweep()
	list := t.prune(addr)
	if len(list) >= t.max {
		return list[len(list)-t.max].Add(t.window).Sub(t.now()), time.Time{}
	}
	return 0, t.record(addr, list)
}

// Fail records a failed attempt.
func (t *Throttle) Fail(addr string) {
	addr = key(addr)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sweep()
	t.record(addr, t.prune(addr))
}

// record appends a failure now to list (addr's pruned failures) and returns
// its timestamp. Callers hold the lock.
func (t *Throttle) record(addr string, list []time.Time) time.Time {
	if list == nil && len(t.fails) >= maxKeys {
		t.evictOldest()
	}
	at := t.now()
	list = append(list, at)
	if len(list) > t.max {
		list = list[len(list)-t.max:]
	}
	t.fails[addr] = list
	return at
}

// ForgiveAt removes the attempt AttemptAt recorded at at for addr
// (normalised as Attempt does): a caller whose attempt succeeded but proves
// too little to Reset (one account's password among several) takes back
// exactly its own attempt, never another request's. No-op when it is not
// there any more (pruned, or addr was Reset).
func (t *Throttle) ForgiveAt(addr string, at time.Time) {
	addr = key(addr)
	t.mu.Lock()
	defer t.mu.Unlock()
	list := t.fails[addr]
	i := slices.IndexFunc(list, func(x time.Time) bool { return x.Equal(at) })
	if i < 0 {
		return
	}
	list = slices.Delete(list, i, i+1)
	if len(list) == 0 {
		delete(t.fails, addr)
		return
	}
	t.fails[addr] = list
}

// Reset forgets the failures of addr (after a successful login).
func (t *Throttle) Reset(addr string) {
	addr = key(addr)
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.fails, addr)
}
