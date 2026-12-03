package library

import (
	"fmt"
	"maps"
	"testing"
)

// TestEntryCounts: the admin's counts are per user, with numbers only; a
// user without entries (and an item without an entry) counts nothing.
func TestEntryCounts(t *testing.T) {
	e := newEnv(t)
	for _, id := range []int64{2, 3} {
		if _, err := e.db.Exec(`INSERT INTO users(id, created_at) VALUES (?, 't')`, id); err != nil {
			t.Fatal(err)
		}
	}
	root := New(e.db, e.reg)
	add := func(user int64, n int, entry bool) {
		for i := range n {
			id := mustSave(t, root.For(user), "book", "book", bookData(fmt.Sprintf("u%d-%d-%v", user, i, entry)))
			if entry {
				if err := root.For(user).CreateEntry(bg, Entry{ItemID: id, Status: Planned}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	add(1, 3, true)
	add(1, 2, false)
	add(2, 1, true)
	add(3, 2, false)
	got, err := root.EntryCounts(bg)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[int64]int{1: 3, 2: 1}; !maps.Equal(got, want) {
		t.Fatalf("EntryCounts = %v, want %v", got, want)
	}
}
