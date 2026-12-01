package library

import (
	"errors"
	"reflect"
	"testing"

	"github.com/allister/allister/internal/plugin"
)

// attnKind is a kind with a bounded primary track, a stored time, a year and
// units: every check has something to read.
func attnKind() plugin.KindDef {
	return plugin.KindDef{
		Key: "k", Label: "K",
		Fields: []plugin.FieldDef{
			{Key: "total", Label: "Total", Type: plugin.FieldNumber, Editable: true},
			{Key: "runtime", Label: "Runtime", Type: plugin.FieldNumber, Editable: true},
			{Key: "year", Label: "Year", Type: plugin.FieldNumber, Editable: true},
		},
		Progress: plugin.ProgressSpec{
			Eligible:   []plugin.ProgressDef{{Key: "unit", Type: plugin.Count, Label: "Unit", TotalField: "total"}},
			Defaults:   []string{"unit"},
			PrimaryKey: "unit",
		},
		Stats: &plugin.StatsDef{
			Time:  &plugin.StatsTimeDef{Label: "Time", CompletedField: "runtime"},
			Units: &plugin.StatsUnitsDef{Key: "unit", LabelPlural: "Units"},
		},
	}
}

type attnOpt func(*Row)

func attnRow(opts ...attnOpt) Row {
	r := Row{
		Item: Item{ID: 7, CoverPath: "c.jpg", ProgressKeys: []string{"unit"}, Fields: map[string]plugin.FieldValue{
			"total": {Num: fp(10)}, "runtime": {Num: fp(100)}, "year": {Num: fp(2000)},
		}},
		Entry: Entry{ItemID: 7, Status: Active, Progress: map[string]float64{"unit": 1}},
	}
	for _, o := range opts {
		o(&r)
	}
	return r
}

func withStatus(s Status) attnOpt { return func(r *Row) { r.Entry.Status = s } }
func withRating(n int) attnOpt    { return func(r *Row) { r.Entry.Rating = &n } }
func withUnit(v float64) attnOpt  { return func(r *Row) { r.Entry.Progress["unit"] = v } }
func withCover(c string) attnOpt  { return func(r *Row) { r.Item.CoverPath = c } }
func without(keys ...string) attnOpt {
	return func(r *Row) {
		for _, k := range keys {
			delete(r.Item.Fields, k)
		}
	}
}

func durationKind() plugin.KindDef {
	k := attnKind()
	k.Progress.Eligible = append(k.Progress.Eligible, plugin.ProgressDef{Key: "pos", Type: plugin.Duration, Label: "Position"})
	k.Stats = &plugin.StatsDef{Time: &plugin.StatsTimeDef{Label: "Time", DurationKey: "pos", CompletedField: "runtime"}}
	return k
}

func withDuration(v float64) attnOpt {
	return func(r *Row) {
		r.Item.ProgressKeys = []string{"unit", "pos"}
		r.Entry.Progress["pos"] = v
	}
}

func types(ps []Problem) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Type)
	}
	return out
}

func TestAttentionChecks(t *testing.T) {
	k := attnKind()
	noStats := attnKind()
	noStats.Stats = nil
	noYear := attnKind()
	noYear.Fields = noYear.Fields[:2]
	noPrimary := attnKind()
	noPrimary.Progress.PrimaryKey = ""
	timeOnly := attnKind()
	timeOnly.Stats = &plugin.StatsDef{Time: attnKind().Stats.Time}
	tests := []struct {
		name   string
		kind   plugin.KindDef
		row    Row
		want   []string
		fields []string // Fields of the first problem
	}{
		{"clean entry", k, attnRow(), nil, nil},
		{"completed unrated", k, attnRow(withStatus(Completed), withUnit(10)), []string{"rating"}, nil},
		{"completed rated", k, attnRow(withStatus(Completed), withUnit(10), withRating(8)), nil, nil},
		{"completed explicit zero is rated", k, attnRow(withStatus(Completed), withUnit(10), withRating(0)), nil, nil},
		{"active unrated is fine", k, attnRow(withUnit(10)), nil, nil},
		{"completed below the total", k, attnRow(withStatus(Completed), withRating(5), withUnit(4)), []string{"progress"}, nil},
		{"completed at the total", k, attnRow(withStatus(Completed), withRating(5), withUnit(10)), nil, nil},
		{"active below the total is fine", k, attnRow(withUnit(4)), nil, nil},
		{"completed, total unknown, no progress problem", k, attnRow(withStatus(Completed), withRating(5), without("total"), withUnit(4)), []string{"length"}, []string{"total"}},
		{"missing total of a completed entry", k, attnRow(withStatus(Completed), withRating(5), withUnit(10), without("total")), []string{"length"}, []string{"total"}},
		{"an active entry without a total is unbounded by design", k, attnRow(without("total")), nil, nil},
		{"missing time of a completed entry", k, attnRow(withStatus(Completed), withRating(5), withUnit(10), without("runtime")), []string{"length"}, []string{"runtime"}},
		{"time and total merge into one problem", k, attnRow(withStatus(Completed), withRating(5), withUnit(10), without("runtime", "total")), []string{"length"}, []string{"total", "runtime"}},
		{"an active entry without a time is counted like the statistics do", k, attnRow(without("runtime")), []string{"length"}, []string{"runtime"}},
		{"no stats: only the total is checked", noStats, attnRow(withStatus(Completed), withRating(5), withUnit(10), without("runtime", "total")), []string{"length"}, []string{"total"}},
		{"no stats, nothing missing", noStats, attnRow(without("runtime")), nil, nil},
		{"a bounded duration track gives a known time", durationKind(), attnRow(withDuration(60), without("runtime")), nil, nil},
		{"time without units", timeOnly, attnRow(withStatus(Completed), withRating(5), withUnit(10), without("runtime")), []string{"length"}, []string{"runtime"}},
		{"no primary track: no total check", noPrimary, attnRow(withStatus(Completed), withRating(5), without("total")), nil, nil},
		{"no cover", k, attnRow(withCover("")), []string{"cover"}, nil},
		{"remote cover counts", k, attnRow(withCover("https://img.example/c.jpg")), nil, nil},
		{"missing year", k, attnRow(without("year")), []string{"year"}, []string{"year"}},
		{"kind without a year field is never flagged", noYear, attnRow(without("year")), nil, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ps := AttentionChecks(tc.kind, tc.row)
			if got := types(ps); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("types = %v, want %v (%+v)", got, tc.want, ps)
			}
			for _, p := range ps {
				if p.ItemID != 7 {
					t.Fatalf("problem %+v has the wrong item", p)
				}
			}
			if tc.fields != nil && !reflect.DeepEqual(ps[0].Fields, tc.fields) {
				t.Fatalf("fields = %v, want %v", ps[0].Fields, tc.fields)
			}
		})
	}
}

func TestAttentionUsesTheDisplayRun(t *testing.T) {
	e := newEnv(t)
	id, err := e.lib.AddToList(bg, "book", "book", bookWith("1", fp(100)), Entry{Status: Completed, Progress: map[string]float64{"pages": 100}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.lib.AddToList(bg, "book", "book", bookWith("2", fp(100)), Entry{Status: Completed, Rating: ip(7), Progress: map[string]float64{"pages": 100}}); err != nil {
		t.Fatal(err)
	}
	ps, err := e.lib.Attention(bg, "book")
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 1 || ps[0].ItemID != id || ps[0].Type != "rating" {
		t.Fatalf("problems = %+v", ps)
	}
	// an item without an entry is ignored, another plugin's rows too
	mustSave(t, e.lib, "book", "book", bookData("3"))
	if _, err := e.lib.AddToList(bg, "book2", "book", bookWith("4", fp(100)), Entry{Status: Completed}); err != nil {
		t.Fatal(err)
	}
	if ps, err = e.lib.Attention(bg, "book"); err != nil || len(ps) != 1 {
		t.Fatalf("problems = %+v, %v", ps, err)
	}
	// a new run (the display run) that is not completed clears the problem
	if _, err := e.lib.StartRun(bg, id, day(2025, 1, 1)); err != nil {
		t.Fatal(err)
	}
	if ps, err = e.lib.Attention(bg, "book"); err != nil || len(ps) != 0 {
		t.Fatalf("after a new run: %+v, %v", ps, err)
	}
}

func TestAttentionRowsAndRecheck(t *testing.T) {
	e := newEnv(t)
	id, err := e.lib.AddToList(bg, "book", "book", bookWith("1", fp(100)), Entry{Status: Completed, Progress: map[string]float64{"pages": 100}})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := e.lib.AttentionRows(bg, "book", "en")
	if err != nil || len(rows) != 1 || rows[0].Row.Item.ID != id || len(rows[0].Problems) != 1 {
		t.Fatalf("rows = %+v, %v", rows, err)
	}
	ps, row, err := e.lib.AttentionOf(bg, id, "en")
	if err != nil || row == nil || len(ps) != 1 || ps[0].Type != "rating" {
		t.Fatalf("AttentionOf = %+v, %v, %v", ps, row, err)
	}
	if ps, row, err = e.lib.AttentionOf(bg, 9999, "en"); err != nil || row != nil || ps != nil {
		t.Fatalf("unknown item: %+v, %v, %v", ps, row, err)
	}
}

func TestSetItemFieldsChangesOnlyThoseFields(t *testing.T) {
	e := newEnv(t)
	id := mustSave(t, e.lib, "book", "book", bookData("1"))
	before := mustItem(t, e.lib, id)
	if err := e.lib.SetItemFields(bg, id, map[string]plugin.FieldValue{"pages": {Num: fp(321)}}); err != nil {
		t.Fatal(err)
	}
	after := mustItem(t, e.lib, id)
	if *after.Fields["pages"].Num != 321 || after.Fields["author"].Text != "Frank Herbert" {
		t.Fatalf("fields = %+v", after.Fields)
	}
	if !reflect.DeepEqual(before.Titles, after.Titles) || !reflect.DeepEqual(before.Genres, after.Genres) || before.CoverPath != after.CoverPath {
		t.Fatalf("other parts changed: %+v -> %+v", before, after)
	}
	wantInvalid(t, e.lib.SetItemFields(bg, id, map[string]plugin.FieldValue{"nope": {Num: fp(1)}}), "")
	wantInvalid(t, e.lib.SetItemFields(bg, id, map[string]plugin.FieldValue{"pages": {Num: fp(-3)}}), "")
}

// TestStatsTimeBranches pins every branch of the moved statistics rule.
func TestStatsTimeBranches(t *testing.T) {
	mk := func(td plugin.StatsTimeDef, keys ...string) plugin.KindDef {
		k := attnKind()
		k.Progress.Eligible = []plugin.ProgressDef{
			{Key: "unit", Type: plugin.Count, Label: "Unit", TotalField: "total"},
			{Key: "pos", Type: plugin.Duration, Label: "Pos"},
		}
		k.Fields = append(k.Fields, plugin.FieldDef{Key: "per", Label: "Per", Type: plugin.FieldNumber, Editable: true})
		td.Label = "T"
		k.Stats = &plugin.StatsDef{Time: &td}
		return k
	}
	row := func(st Status, keys []string, prog map[string]float64, fields map[string]float64) Row {
		r := Row{Item: Item{ProgressKeys: keys, Fields: map[string]plugin.FieldValue{}}, Entry: Entry{Status: st, Progress: prog}}
		for k, v := range fields {
			r.Item.Fields[k] = plugin.FieldValue{Num: fp(v)}
		}
		return r
	}
	completedField := mk(plugin.StatsTimeDef{CompletedField: "runtime"})
	duration := mk(plugin.StatsTimeDef{DurationKey: "pos", CompletedField: "runtime"})
	units := mk(plugin.StatsTimeDef{UnitsKey: "unit", PerUnitField: "per"})
	tests := []struct {
		name  string
		k     plugin.KindDef
		r     Row
		secs  float64
		known bool
	}{
		{"completed field in minutes", completedField, row(Completed, nil, nil, map[string]float64{"runtime": 90}), 5400, true},
		{"completed field zero is unknown", completedField, row(Completed, nil, nil, map[string]float64{"runtime": 0}), 0, false},
		{"completed field missing is unknown", completedField, row(Completed, nil, nil, nil), 0, false},
		{"completed field ignored while active", completedField, row(Active, nil, nil, map[string]float64{"runtime": 90}), 0, false},
		{"duration track in seconds", duration, row(Active, []string{"pos"}, map[string]float64{"pos": 100}, nil), 100, true},
		{"duration capped by the completed field", duration, row(Active, []string{"pos"}, map[string]float64{"pos": 9000}, map[string]float64{"runtime": 1}), 60, true},
		{"duration under the cap", duration, row(Active, []string{"pos"}, map[string]float64{"pos": 30}, map[string]float64{"runtime": 1}), 30, true},
		{"active duration zero is a known zero", duration, row(Active, []string{"pos"}, map[string]float64{"pos": 0}, nil), 0, true},
		{"completed duration zero without a field is unknown", duration, row(Completed, []string{"pos"}, map[string]float64{"pos": 0}, nil), 0, false},
		{"completed duration positive", duration, row(Completed, []string{"pos"}, map[string]float64{"pos": 50}, nil), 50, true},
		{"inactive duration key", duration, row(Active, []string{"unit"}, map[string]float64{"pos": 50}, nil), 0, false},
		{"units times per-unit in minutes", units, row(Active, []string{"unit"}, map[string]float64{"unit": 3}, map[string]float64{"per": 2}), 360, true},
		{"units without a per-unit value are unknown", units, row(Active, []string{"unit"}, map[string]float64{"unit": 3}, nil), 0, false},
		{"units with a zero per-unit value are unknown", units, row(Active, []string{"unit"}, map[string]float64{"unit": 3}, map[string]float64{"per": 0}), 0, false},
		{"zero units while active is a known zero", units, row(Active, []string{"unit"}, map[string]float64{"unit": 0}, map[string]float64{"per": 2}), 0, true},
		{"zero units completed falls back to the total", units, row(Completed, []string{"unit"}, map[string]float64{"unit": 0}, map[string]float64{"per": 2, "total": 10}), 1200, true},
		{"zero units completed without a total is unknown", units, row(Completed, []string{"unit"}, map[string]float64{"unit": 0}, map[string]float64{"per": 2}), 0, false},
		{"inactive units key", units, row(Active, []string{"pos"}, map[string]float64{"unit": 3}, map[string]float64{"per": 2}), 0, false},
		{"no source at all", mk(plugin.StatsTimeDef{}), row(Completed, nil, nil, nil), 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			secs, known := StatsTime(tc.k, tc.r)
			if secs != tc.secs || known != tc.known {
				t.Fatalf("StatsTime = %v, %v; want %v, %v", secs, known, tc.secs, tc.known)
			}
		})
	}
}

func TestStatsTrackValueBranches(t *testing.T) {
	k := attnKind()
	r := func(st Status, keys []string, v float64, total *float64) Row {
		row := Row{Item: Item{ProgressKeys: keys, Fields: map[string]plugin.FieldValue{}}, Entry: Entry{Status: st, Progress: map[string]float64{"unit": v}}}
		if total != nil {
			row.Item.Fields["total"] = plugin.FieldValue{Num: total}
		}
		return row
	}
	tests := []struct {
		name  string
		row   Row
		key   string
		v     float64
		known bool
	}{
		{"inactive track", r(Active, []string{"x"}, 4, nil), "unit", 0, false},
		{"empty key", r(Active, []string{"unit"}, 4, nil), "", 0, false},
		{"active value", r(Active, []string{"unit"}, 4, fp(10)), "unit", 4, true},
		{"completed value kept", r(Completed, []string{"unit"}, 4, fp(10)), "unit", 4, true},
		{"completed zero takes the total", r(Completed, []string{"unit"}, 0, fp(10)), "unit", 10, true},
		{"completed zero without a total", r(Completed, []string{"unit"}, 0, nil), "unit", 0, true},
		{"completed zero with a zero total", r(Completed, []string{"unit"}, 0, fp(0)), "unit", 0, true},
		{"active zero stays zero", r(Active, []string{"unit"}, 0, fp(10)), "unit", 0, true},
		{"unknown track definition", r(Completed, []string{"zz"}, 0, fp(10)), "zz", 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			v, known := StatsTrackValue(k, tc.row, tc.key)
			if v != tc.v || known != tc.known {
				t.Fatalf("= %v, %v; want %v, %v", v, known, tc.v, tc.known)
			}
		})
	}
}

func TestAttentionDismissal(t *testing.T) {
	e := newEnv(t)
	// completed, unrated, no cover: two problems
	id, err := e.lib.AddToList(bg, "book", "book", bookWith("1", fp(100)), Entry{Status: Completed, Progress: map[string]float64{"pages": 100}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE items SET cover_path = '' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	probs := func() []string {
		ps, err := e.lib.Attention(bg, "book")
		if err != nil {
			t.Fatal(err)
		}
		return types(ps)
	}
	all := probs()
	if !reflect.DeepEqual(all, []string{"rating", "cover"}) {
		t.Fatalf("fixture problems = %v", all)
	}
	if err := e.lib.DismissAttention(bg, id, "rating"); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.DismissAttention(bg, id, "rating"); err != nil { // a second one is a no-op
		t.Fatal(err)
	}
	got := probs()
	if !reflect.DeepEqual(got, all[1:]) {
		t.Fatalf("after dismissing rating: %v, want %v (the other types of the item stay)", got, all[1:])
	}
	rows, err := e.lib.AttentionRows(bg, "book", "en")
	if err != nil || len(rows) != 1 || !reflect.DeepEqual(types(rows[0].Problems), all[1:]) {
		t.Fatalf("page rows = %+v, %v", rows, err)
	}
	hidden, err := e.lib.AttentionHidden(bg, "book", "en")
	if err != nil || len(hidden) != 1 || hidden[0].Row.Item.ID != id || !reflect.DeepEqual(types(hidden[0].Problems), []string{"rating"}) {
		t.Fatalf("hidden = %+v, %v", hidden, err)
	}
	// a dismissal does not reset when the data changes
	if err := e.lib.UpdateEntry(bg, Entry{ItemID: id, Status: Active}, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.UpdateEntry(bg, Entry{ItemID: id, Status: Completed, Progress: map[string]float64{"pages": 100}}, nil); err != nil {
		t.Fatal(err)
	}
	if got := probs(); !reflect.DeepEqual(got, all[1:]) {
		t.Fatalf("after the entry changed: %v", got)
	}
	// the re-check of one item stays unfiltered (it reports what is true)
	if ps, _, err := e.lib.AttentionOf(bg, id, "en"); err != nil || !reflect.DeepEqual(types(ps), all) {
		t.Fatalf("AttentionOf = %v, %v", types(ps), err)
	}
	// Show again
	if err := e.lib.UndismissAttention(bg, id, "rating"); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.UndismissAttention(bg, id, "rating"); err != nil { // already shown: a no-op
		t.Fatal(err)
	}
	if got := probs(); !reflect.DeepEqual(got, all) {
		t.Fatalf("after Show again: %v, want %v", got, all)
	}
	if hidden, err := e.lib.AttentionHidden(bg, "book", "en"); err != nil || len(hidden) != 0 {
		t.Fatalf("hidden after Show again = %+v, %v", hidden, err)
	}
	// refusals
	for _, c := range []struct {
		id  int64
		typ string
	}{{id, "colour"}, {id, ""}, {9999, "rating"}} {
		if err := e.lib.DismissAttention(bg, c.id, c.typ); !errors.Is(err, ErrInvalid) {
			t.Errorf("Dismiss(%d, %q) = %v, want ErrInvalid", c.id, c.typ, err)
		}
	}
	// another plugin's page does not see it
	if hidden, err := e.lib.AttentionHidden(bg, "tv", "en"); err != nil || len(hidden) != 0 {
		t.Fatalf("other plugin: %+v, %v", hidden, err)
	}
}

// A dismissal whose problem is gone is not listed under Show hidden.
func TestAttentionHiddenListsOnlyCurrentProblems(t *testing.T) {
	e := newEnv(t)
	id, err := e.lib.AddToList(bg, "book", "book", bookWith("1", fp(100)), Entry{Status: Completed, Progress: map[string]float64{"pages": 100}})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.lib.DismissAttention(bg, id, "rating"); err != nil {
		t.Fatal(err)
	}
	r := 8
	run := e.db.QueryRow(`SELECT id FROM entry_runs WHERE item_id = ?`, id)
	var runID int64
	if err := run.Scan(&runID); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.UpdateRun(bg, runID, RunUpdate{Status: Completed, Rating: &r}); err != nil {
		t.Fatal(err)
	}
	if hidden, err := e.lib.AttentionHidden(bg, "book", "en"); err != nil || len(hidden) != 0 {
		t.Fatalf("hidden = %+v, %v", hidden, err)
	}
}
