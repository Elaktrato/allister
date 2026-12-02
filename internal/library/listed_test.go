package library

import "testing"

func TestListedSourceIDs(t *testing.T) {
	e := newEnv(t)
	addBook(t, e.lib, "a", nil, Entry{Status: Active})
	mustSave(t, e.lib, "book", "book", bookData("b")) // saved, no entry: not in the list
	merged := addBook(t, e.lib, "c", nil, Entry{Status: Planned})
	if _, err := e.db.Exec(`INSERT INTO item_aliases(item_id, plugin_id, kind, source, source_id) VALUES (?, 'book', 'book', 'books', 'old')`, merged); err != nil {
		t.Fatal(err)
	}
	got, err := e.lib.ListedSourceIDs(bg, "book", "book", "books", []string{"a", "b", "old", "zzz"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !got["a"] || !got["old"] {
		t.Fatalf("got %v, want a and old", got)
	}
	if got, err := e.lib.ListedSourceIDs(bg, "book", "book", "other", []string{"a"}); err != nil || len(got) != 0 {
		t.Fatalf("other source: %v %v", got, err)
	}
	if got, err := e.lib.ListedSourceIDs(bg, "book", "book", "books", nil); err != nil || len(got) != 0 {
		t.Fatalf("no ids: %v %v", got, err)
	}
}
