package backup

import (
	"bytes"
	"strings"
	"testing"

	"github.com/allister/allister/internal/library"
)

const goalRowsQuery = `SELECT year || '|' || COALESCE(plugin_id, '') || '|' || metric || '|' || target || '|' || label FROM goals ORDER BY id`

func (e *env) hiddenGoal() {
	e.t.Helper()
	if _, err := e.db.Exec(`INSERT INTO goals(year, plugin_id, metric, target, label, created_at) VALUES (2025, 'gone', 'hours', 40, 'old', 't')`); err != nil {
		e.t.Fatal(err)
	}
}

func TestBackupRoundTripKeepsGoalsIncludingHiddenOnes(t *testing.T) {
	a := newEnv(t)
	a.book("1", "", &library.Entry{Status: library.Planned})
	for _, g := range []library.Goal{
		{Year: 2026, Metric: library.GoalFinished, Target: 30, Label: "Everything"},
		{Year: 2026, PluginID: "book", Metric: library.GoalBacklog, Target: 5},
	} {
		if _, err := a.lib.SaveGoal(bg, g); err != nil {
			t.Fatal(err)
		}
	}
	a.hiddenGoal() // plugin not installed: stored, hidden, still backed up
	data := a.archive()
	_, files := open(t, data)
	body := string(files["backup.json"])
	if !strings.Contains(body, `"format_version":6`) || strings.Index(body, `"goals":[`) < strings.Index(body, `"dismissed_duplicates":[`) {
		t.Fatalf("goals missing or out of order: %s", body)
	}

	b := newEnv(t)
	rep := mustRestore(t, b, data)
	if rep.Goals != 3 || rep.GoalsSkipped != 0 {
		t.Fatalf("report = %+v", rep)
	}
	want := []string{"2026||finished|30|Everything", "2026|book|backlog|5|", "2025|gone|hours|40|old"}
	if got := b.tableRows(goalRowsQuery); strings.Join(got, ";") != strings.Join(want, ";") {
		t.Fatalf("goals = %v", got)
	}
	if got, err := b.lib.Goals(bg, 2025); err != nil || len(got) != 0 {
		t.Fatalf("hidden goal visible: %v, %v", got, err)
	}

	// restoring twice adds nothing
	rep = mustRestore(t, b, data)
	if rep.Goals != 0 || rep.GoalsSkipped != 3 {
		t.Fatalf("second report = %+v", rep)
	}
	if got := b.tableRows(goalRowsQuery); len(got) != 3 {
		t.Fatalf("goals after second restore = %v", got)
	}
}

func TestRestoreGoalsMergeAndValidate(t *testing.T) {
	b := newEnv(t)
	if _, err := b.lib.SaveGoal(bg, library.Goal{Year: 2026, Metric: library.GoalFinished, Target: 10, Label: "x"}); err != nil {
		t.Fatal(err)
	}
	body := header("6") + `],"goals":[` +
		`{"year":2026,"plugin_id":"","metric":"finished","target":10,"label":"x"},` + // present: skipped
		`{"year":2026,"metric":"finished","target":10,"label":"y"},` + // other label: added
		`{"year":2026,"plugin_id":"book","metric":"finished","target":10,"label":"x"},` + // other scope: added
		`{"year":2026,"metric":"nope","target":10},` + // not valid
		`{"year":0,"metric":"finished","target":10},` + // not valid
		`{"year":2026,"metric":"finished","target":0},` + // not valid
		`42]}`
	rep := mustRestore(t, b, zipOf(t, entry{name: "backup.json", body: []byte(body)}))
	if rep.Goals != 2 || rep.GoalsSkipped != 1 || len(rep.Notes) != 4 {
		t.Fatalf("report = %+v", rep)
	}
	if got := b.tableRows(goalRowsQuery); len(got) != 3 {
		t.Fatalf("goals = %v", got)
	}
	// goals refer to nothing, but like the other members they follow the header
	e := newEnv(t)
	_, err := e.restore(zipOf(t, entry{name: "backup.json", body: []byte(`{"format":"allister.backup","format_version":6,"goals":[]}`)}), Limits{}, nil)
	if err == nil {
		t.Fatal("goals before items accepted")
	}
}

func TestReplaceRestoreReplacesGoals(t *testing.T) {
	src := newEnv(t)
	src.book("1", "", &library.Entry{Status: library.Planned})
	if _, err := src.lib.SaveGoal(bg, library.Goal{Year: 2026, Metric: library.GoalFinished, Target: 7}); err != nil {
		t.Fatal(err)
	}
	data := src.archive()

	dst := newEnv(t)
	if _, err := dst.lib.SaveGoal(bg, library.Goal{Year: 2024, Metric: library.GoalBacklog, Target: 3}); err != nil {
		t.Fatal(err)
	}
	dst.hiddenGoal()
	if _, err := Restore(bg, bytes.NewReader(data), int64(len(data)), Options{Library: dst.lib, CoversDir: dst.covers, Replace: true}); err != nil {
		t.Fatal(err)
	}
	if got := dst.tableRows(goalRowsQuery); len(got) != 1 || got[0] != "2026||finished|7|" {
		t.Fatalf("goals after replace = %v", got)
	}
}
