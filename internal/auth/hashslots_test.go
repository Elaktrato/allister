package auth

import (
	"testing"
	"time"
)

// TestPasswordHashingWaitsForASlot: at most cap(hashSlots) password hashes
// run at once (threat model T6), so guesses from many addresses cannot take
// every CPU; a check waits while every slot is taken.
func TestPasswordHashingWaitsForASlot(t *testing.T) {
	enc, err := HashPassword("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if n := cap(hashSlots); n < 1 || n > 8 {
		t.Fatalf("%d hash slots", n)
	}
	for range cap(hashSlots) {
		hashSlots <- struct{}{}
	}
	done := make(chan bool)
	go func() { done <- CheckPassword(enc, "correct horse") }()
	select {
	case <-done:
		t.Fatal("a check ran while every slot was taken")
	case <-time.After(100 * time.Millisecond):
	}
	for range cap(hashSlots) {
		<-hashSlots
	}
	if !<-done {
		t.Fatal("the check failed after a slot was free")
	}
}
