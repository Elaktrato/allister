package db

import "testing"

// TestDismissedAttentionMigration: 00026 adds the dismissals of needs-attention
// problems: one row per item and problem type, gone with the item.
func TestDismissedAttentionMigration(t *testing.T) {
	path := tempPath(t)
	old := openAt(t, path, 25)
	old.Close()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if tableCount(t, d, "dismissed_attention") != 1 {
		t.Fatal("dismissed_attention missing")
	}
	mustExec(t, d, `INSERT INTO items(id, plugin_id, kind, source, source_id, progress_keys) VALUES(1, 'p', 'k', 's', '1', '["count"]')`)
	mustExec(t, d, `INSERT INTO dismissed_attention(item_id, problem, dismissed_at) VALUES(1, 'rating', 't')`)
	mustExec(t, d, `INSERT INTO dismissed_attention(item_id, problem, dismissed_at) VALUES(1, 'cover', 't')`)
	for _, bad := range []string{
		`INSERT INTO dismissed_attention(item_id, problem, dismissed_at) VALUES(1, 'rating', 't')`,
		`INSERT INTO dismissed_attention(item_id, problem, dismissed_at) VALUES(1, 'other', 't')`,
		`INSERT INTO dismissed_attention(item_id, problem, dismissed_at) VALUES(99, 'year', 't')`,
	} {
		if _, err := d.Exec(bad); err == nil {
			t.Errorf("accepted: %s", bad)
		}
	}
	mustExec(t, d, `DELETE FROM items WHERE id = 1`)
	if n := rowCount(t, d, `SELECT COUNT(*) FROM dismissed_attention`); n != 0 {
		t.Fatalf("%d dismissals left after the item was deleted", n)
	}
}
