package library

import (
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
		{"missing total", k, attnRow(without("total")), []string{"length"}, []string{"total"}},
		{"missing time of a completed entry", k, attnRow(withStatus(Completed), withRating(5), withUnit(10), without("runtime")), []string{"length"}, []string{"runtime"}},
		{"time and total merge into one problem", k, attnRow(withStatus(Completed), withRating(5), withUnit(10), without("runtime", "total")), []string{"length"}, []string{"total", "runtime"}},
		{"an active entry without a time is counted like the statistics do", k, attnRow(without("runtime")), []string{"length"}, []string{"runtime"}},
		{"no stats: only the total is checked", noStats, attnRow(without("runtime", "total")), []string{"length"}, []string{"total"}},
		{"no stats, nothing missing", noStats, attnRow(without("runtime")), nil, nil},
		{"a bounded duration track gives a known time", durationKind(), attnRow(withDuration(60), without("runtime")), nil, nil},
		{"time without units", timeOnly, attnRow(withStatus(Completed), withRating(5), withUnit(10), without("runtime")), []string{"length"}, []string{"runtime"}},
		{"no primary track: no total check", noPrimary, attnRow(without("total")), nil, nil},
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
