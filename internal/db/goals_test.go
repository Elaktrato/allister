package db

import "testing"

// TestGoalsMigration: 00025 adds the goals table (no foreign key: a goal of a
// removed plugin is kept) with its checks on metric, target, year and scope.
func TestGoalsMigration(t *testing.T) {
	path := tempPath(t)
	old := openAt(t, path, 24)
	old.Close()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if tableCount(t, d, "goals") != 1 {
		t.Fatal("goals missing")
	}
	mustExec(t, d, `INSERT INTO goals(year, plugin_id, metric, target, label, created_at) VALUES(2026, NULL, 'finished', 1, '', 't')`)
	mustExec(t, d, `INSERT INTO goals(year, plugin_id, metric, target, label, created_at) VALUES(2026, 'gone', 'units', 30, 'x', 't')`)
	for _, bad := range []string{
		`INSERT INTO goals(year, plugin_id, metric, target, label, created_at) VALUES(2026, NULL, 'streak', 1, '', 't')`,
		`INSERT INTO goals(year, plugin_id, metric, target, label, created_at) VALUES(2026, NULL, 'finished', 0, '', 't')`,
		`INSERT INTO goals(year, plugin_id, metric, target, label, created_at) VALUES(0, NULL, 'finished', 1, '', 't')`,
		`INSERT INTO goals(year, plugin_id, metric, target, label, created_at) VALUES(2026, '', 'finished', 1, '', 't')`,
	} {
		if _, err := d.Exec(bad); err == nil {
			t.Errorf("accepted: %s", bad)
		}
	}
}
