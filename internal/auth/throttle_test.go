package auth

import (
	"testing"
	"time"
)

// TestThrottleForgive: ForgiveAt removes exactly the recorded attempt of a
// key (normalised like Attempt, IPv6 per /64) and is a no-op without one; a
// wait lifts once the count is below the limit.
func TestThrottleForgive(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	th := NewThrottle(3, time.Hour, func() time.Time { return now })
	th.ForgiveAt("192.0.2.1", now) // nothing recorded: no-op
	var ats []time.Time
	for i := 0; i < 3; i++ {
		w, at := th.AttemptAt("192.0.2.1")
		if w != 0 {
			t.Fatalf("attempt %d waits %v", i, w)
		}
		ats = append(ats, at)
		now = now.Add(time.Minute)
	}
	if th.Wait("192.0.2.1") == 0 {
		t.Fatal("not waiting at the limit")
	}
	th.ForgiveAt("192.0.2.1", ats[2])
	if th.Wait("192.0.2.1") != 0 {
		t.Fatal("still waiting below the limit")
	}
	if got := th.fails[key("192.0.2.1")]; len(got) != 2 || !got[0].Equal(ats[0]) || !got[1].Equal(ats[1]) {
		t.Fatalf("kept %v", got)
	}
	// others are untouched
	th.ForgiveAt("192.0.2.2", ats[0])
	if n := len(th.fails[key("192.0.2.1")]); n != 2 {
		t.Fatalf("another key's ForgiveAt changed this one: %d", n)
	}
}

// TestForgiveAtRemovesOwnAttempt: ForgiveAt removes the attempt AttemptAt
// recorded, not whichever is most recent, so concurrent requests of one
// address cannot take each other's counts back; a pruned stamp is a no-op.
func TestForgiveAtRemovesOwnAttempt(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	th := NewThrottle(5, time.Hour, func() time.Time { return now })
	wait, at0 := th.AttemptAt("192.0.2.1")
	if wait != 0 || !at0.Equal(now) {
		t.Fatalf("first attempt: wait %v at %v", wait, at0)
	}
	now = now.Add(time.Minute)
	_, at1 := th.AttemptAt("192.0.2.1")
	th.ForgiveAt("192.0.2.1", at0)
	if got := th.fails[key("192.0.2.1")]; len(got) != 1 || !got[0].Equal(at1) {
		t.Fatalf("kept %v, want only %v", got, at1)
	}
	// a stamp that is no longer there changes nothing
	th.ForgiveAt("192.0.2.1", at0)
	th.ForgiveAt("192.0.2.9", at1)
	if got := th.fails[key("192.0.2.1")]; len(got) != 1 {
		t.Fatalf("no-op forgive changed %v", got)
	}
	// a waiting attempt records nothing and returns the zero time
	small := NewThrottle(1, time.Hour, func() time.Time { return now })
	small.AttemptAt("192.0.2.2")
	if w, at := small.AttemptAt("192.0.2.2"); w == 0 || !at.IsZero() {
		t.Fatalf("waiting attempt: %v %v", w, at)
	}
	// IPv6 keys are normalised
	th6 := NewThrottle(5, time.Hour, func() time.Time { return now })
	_, at6 := th6.AttemptAt("2001:db8:1:2::1")
	th6.ForgiveAt("2001:db8:1:2::ff", at6)
	if len(th6.fails) != 0 {
		t.Fatalf("IPv6 /64 not forgiven: %v", th6.fails)
	}
}
