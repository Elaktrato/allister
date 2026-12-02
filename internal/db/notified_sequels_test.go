package db

import "testing"

// TestNotifiedSequelsMigration: 00027 records the sequels already alerted,
// keyed by source identity (no item reference: the sequel is usually not in
// the library).
func TestNotifiedSequelsMigration(t *testing.T) {
	path := tempPath(t)
	old := openAt(t, path, 26)
	old.Close()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if tableCount(t, d, "notified_sequels") != 1 {
		t.Fatal("notified_sequels missing")
	}
	mustExec(t, d, `INSERT INTO notified_sequels(kind, source, source_id, notified_at) VALUES('k', 's', '1', 't')`)
	mustExec(t, d, `INSERT INTO notified_sequels(kind, source, source_id, notified_at) VALUES('k', 's', '2', 't')`)
	mustExec(t, d, `INSERT INTO notified_sequels(kind, source, source_id, notified_at) VALUES('j', 's', '1', 't')`)
	for _, bad := range []string{
		`INSERT INTO notified_sequels(kind, source, source_id, notified_at) VALUES('k', 's', '1', 't')`,
		`INSERT INTO notified_sequels(kind, source, source_id) VALUES('k', 's', '9')`,
	} {
		if _, err := d.Exec(bad); err == nil {
			t.Errorf("accepted: %s", bad)
		}
	}
}
