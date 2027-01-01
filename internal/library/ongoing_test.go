package library

import (
	"errors"
	"testing"

	"github.com/allister/allister/internal/plugin"
)

func ongoingKind() plugin.KindDef {
	return plugin.KindDef{
		Ongoing: &plugin.OngoingDef{Field: "state", Values: []string{"running"}},
		Progress: plugin.ProgressSpec{PrimaryKey: "ep", Eligible: []plugin.ProgressDef{
			{Key: "ep", Type: plugin.Count, TotalField: "eps"}, {Key: "vol", Type: plugin.Count, TotalField: "vols"}}},
	}
}

func TestCaughtUp(t *testing.T) {
	both, vol := []string{"ep", "vol"}, []string{"vol"}
	for _, c := range []struct {
		name      string
		state     string
		eps, vols float64 // 0: unknown
		keys      []string
		progress  map[string]float64
		want      bool
	}{
		{"at the total", "running", 1, 0, both, map[string]float64{"ep": 1}, true},
		{"another track behind", "running", 1, 2, both, map[string]float64{"ep": 1}, true},
		{"below the total", "running", 2, 0, both, map[string]float64{"ep": 1}, false},
		{"ended", "ended", 1, 0, both, map[string]float64{"ep": 1}, false},
		{"state unknown", "", 1, 0, both, map[string]float64{"ep": 1}, false},
		{"total unknown", "running", 0, 1, both, map[string]float64{"ep": 1, "vol": 1}, false},
		{"primary inactive, other at its total", "running", 9, 2, vol, map[string]float64{"vol": 2}, true},
		{"primary inactive, other below", "running", 9, 2, vol, map[string]float64{"vol": 1}, false},
	} {
		it := &Item{ProgressKeys: c.keys, Fields: map[string]plugin.FieldValue{"state": {Text: c.state}}}
		if c.eps > 0 {
			it.Fields["eps"] = plugin.FieldValue{Num: &c.eps}
		}
		if c.vols > 0 {
			it.Fields["vols"] = plugin.FieldValue{Num: &c.vols}
		}
		if got := CaughtUp(ongoingKind(), it, Entry{Progress: c.progress}); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	k := ongoingKind()
	k.Ongoing = nil
	one := 1.0
	it := &Item{ProgressKeys: both, Fields: map[string]plugin.FieldValue{"state": {Text: "running"}, "eps": {Num: &one}}}
	if CaughtUp(k, it, Entry{Progress: map[string]float64{"ep": 1}}) {
		t.Error("a kind without Ongoing is never caught up")
	}
}

func TestRaiseTotalsUnknownItem(t *testing.T) {
	if _, err := newEnvWith(t, seasonsPlugin()).lib.RaiseTotals(bg, 999, plugin.ItemData{}); !errors.Is(err, ErrNoEntry) {
		t.Fatalf("err = %v, want ErrNoEntry", err)
	}
}
