package library

import (
	"context"
	"testing"
)

func TestForKeepsTheUser(t *testing.T) {
	e := newEnv(t)
	root := New(e.db, e.reg)
	if got := root.For(7).UserID(); got != 7 {
		t.Fatalf("For(7).UserID() = %d", got)
	}
	err := root.For(7).InTransaction(context.Background(), func(tx *Library) error {
		if tx.UserID() != 7 {
			t.Fatalf("transaction view user = %d, want 7", tx.UserID())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestForZeroSeesNothing(t *testing.T) {
	e := newEnv(t)
	root := New(e.db, e.reg)
	for _, id := range []int64{0, -1} {
		if root.For(id) == nil {
			t.Fatalf("For(%d) is nil", id)
		}
	}
}
