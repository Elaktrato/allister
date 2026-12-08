package library

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
)

// newGoalEnv is the library env with two more plugins: "timed" (a time
// measure, no units) and "paged" (units, no time).
func newGoalEnv(t *testing.T) *env {
	t.Helper()
	timed := plugintest.BookPlugin(plugintest.WithID("timed"), plugintest.WithStats(plugin.StatsDef{
		Time: &plugin.StatsTimeDef{Label: "Time", CompletedField: "pages"}}))
	paged := plugintest.BookPlugin(plugintest.WithID("paged"), plugintest.WithStats(plugin.StatsDef{
		Units: &plugin.StatsUnitsDef{Key: "pages", LabelPlural: "Pages"}}))
	return newEnvWith(t, timed, paged)
}

func TestGoalsCRUD(t *testing.T) {
	e := newGoalEnv(t)
	ctx := context.Background()
	a, err := e.lib.SaveGoal(ctx, Goal{Year: 2026, Metric: GoalFinished, Target: 50, Label: "  Fifty  "})
	if err != nil {
		t.Fatal(err)
	}
	if a.ID == 0 || a.Label != "Fifty" || a.PluginID != "" {
		t.Fatalf("saved %+v", a)
	}
	b, err := e.lib.SaveGoal(ctx, Goal{Year: 2026, PluginID: "paged", Metric: GoalUnits, Target: 3000})
	if err != nil {
		t.Fatal(err)
	}
	// the same year, scope and metric again is allowed
	if _, err := e.lib.SaveGoal(ctx, Goal{Year: 2026, Metric: GoalFinished, Target: 50, Label: "Fifty"}); err != nil {
		t.Fatalf("duplicate goal refused: %v", err)
	}
	if _, err := e.lib.SaveGoal(ctx, Goal{Year: 2025, PluginID: "timed", Metric: GoalHours, Target: 100}); err != nil {
		t.Fatal(err)
	}
	got, err := e.lib.Goals(ctx, 2026)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0] != a || got[1] != b {
		t.Fatalf("goals 2026: %+v", got)
	}
	b.Target, b.Label, b.Year = 2000, "Pages", 2027
	if _, err := e.lib.SaveGoal(ctx, b); err != nil {
		t.Fatal(err)
	}
	one, err := e.lib.Goal(ctx, b.ID)
	if err != nil || one != b {
		t.Fatalf("goal %+v, %v; want %+v", one, err, b)
	}
	if err := e.lib.DeleteGoal(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.lib.Goal(ctx, a.ID); !errors.Is(err, ErrNoGoal) {
		t.Fatalf("deleted goal: %v", err)
	}
	if err := e.lib.DeleteGoal(ctx, a.ID); !errors.Is(err, ErrNoGoal) {
		t.Fatalf("delete again: %v", err)
	}
	if _, err := e.lib.SaveGoal(ctx, Goal{ID: 9999, Year: 2026, Metric: GoalFinished, Target: 1}); !errors.Is(err, ErrNoGoal) {
		t.Fatalf("update of an unknown goal: %v", err)
	}
	if got, _ := e.lib.Goals(ctx, 2026); len(got) != 1 {
		t.Fatalf("goals 2026 after edits: %+v", got)
	}
}

func TestSaveGoalValidation(t *testing.T) {
	e := newGoalEnv(t)
	ctx := context.Background()
	for name, g := range map[string]Goal{
		"target zero":             {Year: 2026, Metric: GoalFinished, Target: 0},
		"target too big":          {Year: 2026, Metric: GoalFinished, Target: MaxGoalTarget + 1},
		"year zero":               {Year: 0, Metric: GoalFinished, Target: 1},
		"year too big":            {Year: 10000, Metric: GoalFinished, Target: 1},
		"unknown metric":          {Year: 2026, Metric: "streak", Target: 1},
		"label control":           {Year: 2026, Metric: GoalFinished, Target: 1, Label: "a\x07b"},
		"label newline":           {Year: 2026, Metric: GoalFinished, Target: 1, Label: "a\nb"},
		"label too long":          {Year: 2026, Metric: GoalFinished, Target: 1, Label: strings.Repeat("x", MaxGoalLabelRunes+1)},
		"unknown plugin":          {Year: 2026, PluginID: "nope", Metric: GoalFinished, Target: 1},
		"units for everything":    {Year: 2026, Metric: GoalUnits, Target: 1},
		"units without units":     {Year: 2026, PluginID: "timed", Metric: GoalUnits, Target: 1},
		"hours without time":      {Year: 2026, PluginID: "paged", Metric: GoalHours, Target: 1},
		"hours of a plain plugin": {Year: 2026, PluginID: "book", Metric: GoalHours, Target: 1},
	} {
		if _, err := e.lib.SaveGoal(ctx, g); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: got %v, want ErrInvalid", name, err)
		}
	}
	if err := e.reg.For(1).SetEnabled(ctx, "paged", false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.lib.SaveGoal(ctx, Goal{Year: 2026, PluginID: "paged", Metric: GoalFinished, Target: 1}); !errors.Is(err, ErrInvalid) {
		t.Errorf("disabled plugin: %v", err)
	}
	for _, g := range []Goal{
		{Year: 2026, Metric: GoalHours, Target: 1},
		{Year: 2026, Metric: GoalBacklog, Target: 1},
		{Year: 2026, PluginID: "timed", Metric: GoalHours, Target: 1},
		{Year: 2026, PluginID: "book", Metric: GoalBacklog, Target: MaxGoalTarget},
		{Year: 2026, Metric: GoalFinished, Target: 1, Label: strings.Repeat("é", MaxGoalLabelRunes)},
	} {
		if _, err := e.lib.SaveGoal(ctx, g); err != nil {
			t.Errorf("%+v refused: %v", g, err)
		}
	}
}

func TestGoalMetrics(t *testing.T) {
	e := newGoalEnv(t)
	for scope, want := range map[string][]string{
		"":      {GoalFinished, GoalHours, GoalBacklog},
		"timed": {GoalFinished, GoalHours, GoalBacklog},
		"paged": {GoalFinished, GoalUnits, GoalBacklog},
		"book":  {GoalFinished, GoalBacklog},
		"nope":  nil,
	} {
		if got := e.lib.GoalMetrics(scope); !slices.Equal(got, want) {
			t.Errorf("%q: %v, want %v", scope, got, want)
		}
	}
	if got := e.lib.GoalUnitLabel("paged"); got != "Pages" {
		t.Errorf("unit label %q", got)
	}
	if got := e.lib.GoalUnitLabel("timed"); got != "" {
		t.Errorf("unit label of timed %q", got)
	}
	// the singular is the label of the progress track the units count
	if got := e.lib.GoalUnitSingular("paged"); got != "Page" {
		t.Errorf("singular unit label %q", got)
	}
	if got := e.lib.GoalUnitSingular("timed"); got != "" {
		t.Errorf("singular unit label of timed %q", got)
	}
	if got := e.lib.GoalUnitSingular(""); got != "" {
		t.Errorf("singular unit label of everything %q", got)
	}
	// without any kind measuring time, everything has no hours
	if err := e.reg.For(1).SetEnabled(context.Background(), "timed", false); err != nil {
		t.Fatal(err)
	}
	if got := e.lib.GoalMetrics(""); slices.Contains(got, GoalHours) {
		t.Errorf("everything without time: %v", got)
	}
}

func TestGoalHiddenForDisabledPlugin(t *testing.T) {
	e := newGoalEnv(t)
	ctx := context.Background()
	g, err := e.lib.SaveGoal(ctx, Goal{Year: 2026, PluginID: "paged", Metric: GoalUnits, Target: 10})
	if err != nil {
		t.Fatal(err)
	}
	all, err := e.lib.SaveGoal(ctx, Goal{Year: 2026, Metric: GoalFinished, Target: 10})
	if err != nil {
		t.Fatal(err)
	}
	// a goal of a plugin that is not installed (no foreign key) is kept, hidden
	if _, err := e.db.Exec(`INSERT INTO goals(year, plugin_id, metric, target, label, created_at) VALUES (2026, 'gone', 'finished', 5, '', 't')`); err != nil {
		t.Fatal(err)
	}
	if err := e.reg.For(1).SetEnabled(ctx, "paged", false); err != nil {
		t.Fatal(err)
	}
	got, err := e.lib.Goals(ctx, 2026)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != all {
		t.Fatalf("visible goals with paged disabled: %+v", got)
	}
	if _, err := e.lib.Goal(ctx, g.ID); !errors.Is(err, ErrNoGoal) {
		t.Fatalf("hidden goal by id: %v", err)
	}
	if err := e.lib.DeleteGoal(ctx, g.ID); !errors.Is(err, ErrNoGoal) {
		t.Fatalf("hidden goal deleted: %v", err)
	}
	var n int
	if err := e.db.QueryRow(`SELECT count(*) FROM goals`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("stored goals %d, %v", n, err)
	}
	if err := e.reg.For(1).SetEnabled(ctx, "paged", true); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.lib.Goals(ctx, 2026); len(got) != 2 || got[0] != g {
		t.Fatalf("goal back with the plugin: %+v", got)
	}
}

func TestStatsRowsCarryAddedAt(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	id, err := e.lib.AddToList(ctx, "book", "book", bookData("1"), Entry{Status: Planned})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE entries SET added_at = '2025-12-31T23:30:00Z' WHERE item_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	rows, err := e.lib.StatsRows(ctx, Query{PluginID: "book", Kind: "book"}, "en")
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2025, 12, 31, 23, 30, 0, 0, time.UTC)
	if len(rows) != 1 || !rows[0].AddedAt.Equal(want) {
		t.Fatalf("rows %+v", rows)
	}
}

// Entries older than migration 00019 got added_at copied from updated_at, so
// the item's creation time is used when it is earlier.
func TestStatsRowsAddedAtUsesEarlierItemCreation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	id, err := e.lib.AddToList(ctx, "book", "book", bookData("1"), Entry{Status: Planned})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE entries SET added_at = '2026-03-01T10:00:00Z' WHERE item_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE items SET created_at = '2025-05-01T08:00:00Z' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	rows, err := e.lib.StatsRows(ctx, Query{PluginID: "book", Kind: "book"}, "en")
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2025, 5, 1, 8, 0, 0, 0, time.UTC)
	if len(rows) != 1 || !rows[0].AddedAt.Equal(want) {
		t.Fatalf("added %v, want %v", rows[0].AddedAt, want)
	}
}
