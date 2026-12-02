package anilist

import (
	"testing"
	"time"
)

func TestRelationFieldsStartedOnYearRange(t *testing.T) {
	y := func(n int) *int { return &n }
	day := func(year int) *time.Time { d := time.Date(year, 3, 4, 0, 0, 0, 0, time.UTC); return &d }
	for _, year := range []int{1899, 2101, 9999} {
		got := RelationFields(nil, Relation{StartYear: y(year), StartDate: day(year)})
		if _, ok := got["started_on"]; ok {
			t.Errorf("year %d: started_on kept: %v", year, got)
		}
		if _, ok := got["year"]; ok {
			t.Errorf("year %d: year kept: %v", year, got)
		}
	}
	got := RelationFields(nil, Relation{StartYear: y(2027), StartDate: day(2027)})
	if got["started_on"].Date == nil || got["year"].Num == nil {
		t.Errorf("in range dropped: %v", got)
	}
}
