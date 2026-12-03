package auth

import (
	"testing"
	"time"
)

// TestThrottleForgive: Forgive removes exactly the most recent recorded
// attempt of a key (normalised like Attempt, IPv6 per /64) and is a no-op
// without one; a wait lifts once the count is below the limit (the
// throttle keeps at most the limit's number of attempts per key).
func TestThrottleForgive(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	th := NewThrottle(3, time.Hour, func() time.Time { return now })
	th.Forgive("192.0.2.1") // nothing recorded: no-op
	for i := 0; i < 3; i++ {
		if w := th.Attempt("192.0.2.1"); w != 0 {
			t.Fatalf("attempt %d waits %v", i, w)
		}
		now = now.Add(time.Minute)
	}
	if th.Wait("192.0.2.1") == 0 {
		t.Fatal("not waiting at the limit")
	}
	th.Forgive("192.0.2.1")
	if th.Wait("192.0.2.1") != 0 {
		t.Fatal("still waiting below the limit")
	}
	if n := len(th.fails[key("192.0.2.1")]); n != 2 {
		t.Fatalf("%d attempts left, want 2", n)
	}
	// the most recent one went: the oldest still expires first
	if got := th.fails[key("192.0.2.1")]; !got[0].Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) || !got[1].Equal(got[0].Add(time.Minute)) {
		t.Fatalf("kept %v", got)
	}
	// keys are normalised: another address of the same /64
	th6 := NewThrottle(5, time.Hour, func() time.Time { return now })
	th6.Fail("2001:db8:1:2::1")
	th6.Forgive("2001:db8:1:2::ff")
	if len(th6.fails) != 0 {
		t.Fatalf("IPv6 /64 not forgiven: %v", th6.fails)
	}
	// others are untouched
	th.Forgive("192.0.2.2")
	if n := len(th.fails[key("192.0.2.1")]); n != 2 {
		t.Fatalf("another key's Forgive changed this one: %d", n)
	}
}
