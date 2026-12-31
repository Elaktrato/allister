package db

import "testing"

// TestIGDBCoverSizeMigration: 00038 points stored links to IGDB's original
// uploads at the display size and changes no other cover.
func TestIGDBCoverSizeMigration(t *testing.T) {
	const (
		original = "https://images.igdb.com/igdb/image/upload/t_original/co1voc.jpg"
		display  = "https://images.igdb.com/igdb/image/upload/t_cover_big_2x/co1voc.jpg"
		small    = "https://images.igdb.com/igdb/image/upload/t_cover_big/co1voc.jpg"
		other    = "https://example.com/igdb/image/upload/t_original/co1voc.jpg"
	)
	path := tempPath(t)
	old := openAt(t, path, 37)
	covers := map[int]string{1: original, 2: small, 3: other, 4: "abc.jpg", 5: ""}
	for id, cover := range covers {
		mustExec(t, old, `INSERT INTO items(id, user_id, plugin_id, kind, source, source_id, cover_path, sync_state) VALUES(?, 1, 'game', 'game', 'manual', ?, ?, 'partial')`, id, id, cover)
	}
	old.Close()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	covers[1] = display
	for id, want := range covers {
		var got, state string
		if err := d.QueryRow(`SELECT cover_path, sync_state FROM items WHERE id = ?`, id).Scan(&got, &state); err != nil {
			t.Fatal(err)
		}
		if got != want || state != "partial" {
			t.Errorf("item %d: cover %q state %q, want %q partial", id, got, state, want)
		}
	}
}
