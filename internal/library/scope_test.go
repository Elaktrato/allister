package library

import (
	"context"
	"errors"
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

func TestSaveItemTwoUsers(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.db.Exec(`INSERT INTO users(id, created_at) VALUES (2, 't')`); err != nil {
		t.Fatal(err)
	}
	one, err := e.lib.SaveItem(ctx, "book", "book", bookData("dune"))
	if err != nil {
		t.Fatal(err)
	}
	two, err := New(e.db, e.reg).For(2).SaveItem(ctx, "book", "book", bookData("dune"))
	if err != nil {
		t.Fatalf("user 2 saving user 1's identity: %v", err)
	}
	if two == one {
		t.Fatalf("user 2 got user 1's item %d", one)
	}
	for id, want := range map[int64]int64{one: 1, two: 2} {
		var got int64
		if err := e.db.QueryRow(`SELECT user_id FROM items WHERE id = ?`, id).Scan(&got); err != nil || got != want {
			t.Errorf("item %d: user_id = %d (%v), want %d", id, got, err, want)
		}
	}
	// the same identity again for user 1 is still refused
	if _, err := e.lib.SaveItem(ctx, "book", "book", bookData("dune")); !errors.Is(err, ErrAlreadySaved) {
		t.Fatalf("second save for user 1: %v", err)
	}
}
