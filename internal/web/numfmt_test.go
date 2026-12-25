package web

import (
	"testing"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

// Lengths read as days, hours and minutes wherever they are shown.
func TestLengthsAreShownInHoursAndDays(t *testing.T) {
	fd := plugin.FieldDef{Key: "length", Type: plugin.FieldNumber, Unit: "min"}
	for in, want := range map[float64]string{45: "45m", 1017: "16h 57m", 1530: "1d 1h 30m"} {
		if got, _ := fieldText(fd, plugin.FieldValue{Num: &in}); got != want {
			t.Errorf("field %v = %q, want %q", in, got, want)
		}
		if got := lengthText(plugin.KindDef{}, plugin.LengthDef{Field: "length"}, in); got != want {
			t.Errorf("length %v = %q, want %q", in, got, want)
		}
	}
	// a goal is set in hours, so its progress stays in hours
	if got := goalProgressText(library.Goal{Metric: library.GoalHours, Target: 50}, 30.2); got != "30h 12m of 50h" {
		t.Errorf("goal = %q", got)
	}
	if got := formatETA(150 * time.Minute); got != "about 2h 30m" {
		t.Errorf("eta = %q", got)
	}
}
