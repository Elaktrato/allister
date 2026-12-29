package library

import (
	"maps"
	"testing"
	"time"

	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
)

func TestCompletedProgress(t *testing.T) {
	k := plugin.KindDef{
		Progress: plugin.ProgressSpec{Eligible: []plugin.ProgressDef{
			{Key: "unit", Type: plugin.Count, TotalField: "total"},
			{Key: "group", Type: plugin.Count},
			{Key: "percent", Type: plugin.Percent},
			{Key: "pos", Type: plugin.Duration},
			{Key: "other", Type: plugin.Duration},
		}},
		Stats: &plugin.StatsDef{Time: &plugin.StatsTimeDef{DurationKey: "pos", CompletedField: "runtime"}},
	}
	noField := k
	noField.Stats = &plugin.StatsDef{Time: &plugin.StatsTimeDef{DurationKey: "pos"}}
	noStats := k
	noStats.Stats = nil
	all := []string{"unit", "group", "percent", "pos", "other"}
	for _, tc := range []struct {
		name   string
		kind   plugin.KindDef
		keys   []string
		fields map[string]float64
		want   map[string]float64
	}{
		{"every known total", k, all, map[string]float64{"total": 12, "runtime": 90}, map[string]float64{"unit": 12, "percent": 100, "pos": 5400}},
		{"only active tracks", k, []string{"pos"}, map[string]float64{"total": 12, "runtime": 90}, map[string]float64{"pos": 5400}},
		{"unknown totals", k, all, nil, map[string]float64{"percent": 100}},
		{"zero totals are unknown", k, all, map[string]float64{"total": 0, "runtime": 0}, map[string]float64{"percent": 100}},
		{"whole numbers only", k, all, map[string]float64{"total": 12.5, "runtime": 1.51}, map[string]float64{"unit": 12, "percent": 100, "pos": 90}},
		{"a duration without a completed field", noField, all, map[string]float64{"runtime": 90}, map[string]float64{"percent": 100}},
		{"a kind without statistics", noStats, all, map[string]float64{"runtime": 90}, map[string]float64{"percent": 100}},
	} {
		it := &Item{ProgressKeys: tc.keys, Fields: map[string]plugin.FieldValue{}}
		for key, v := range tc.fields {
			it.Fields[key] = plugin.FieldValue{Num: fp(v)}
		}
		if got := CompletedProgress(tc.kind, it); !maps.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Bulk "completed" fills a duration from the kind's completed length too.
func TestBulkSetStatusCompletedFillsDuration(t *testing.T) {
	timed := plugintest.TVPlugin(plugintest.WithID("timed"))
	k := &timed.M.Kinds[0]
	k.Fields = append(k.Fields, plugin.FieldDef{Key: "runtime", Label: "Runtime", Type: plugin.FieldNumber, Editable: true})
	k.Stats = &plugin.StatsDef{Time: &plugin.StatsTimeDef{Label: "Time", DurationKey: "position", CompletedField: "runtime"}}
	e := newEnvWith(t, timed)
	d := plugin.ItemData{ItemSummary: plugin.ItemSummary{Source: "tvdata", ID: "d", Kind: "show", Titles: []plugin.Title{{Lang: "en", Text: "Long"}},
		Fields: map[string]plugin.FieldValue{"episodes": {Num: fp(3)}, "runtime": {Num: fp(1017)}}}}
	id, err := e.lib.AddToList(bg, "timed", "show", d, Entry{Status: Active}, WithProgressKeys([]string{"episode", "position"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.lib.BulkSetStatus(bg, []int64{id}, Completed, time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if en := mustEntry(t, e.lib, id); en.Progress["position"] != 61020 || en.Progress["episode"] != 3 {
		t.Fatalf("progress = %v", en.Progress)
	}
}
