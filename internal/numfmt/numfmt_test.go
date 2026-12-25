package numfmt

import (
	"math"
	"testing"
)

func TestSpan(t *testing.T) {
	for in, want := range map[float64]string{
		-5: "0m", 0: "0m", 30: "<1m", 60: "1m", 119: "1m", 3599: "59m", 3600: "1h", 5400: "1h 30m",
		86399: "23h 59m", 86400: "1d", 86460: "1d 1m", 90000: "1d 1h", 95460: "1d 2h 31m",
		400 * 86400: "400d", math.Inf(1): "0m", math.Inf(-1): "0m", 1e300: "0m",
	} {
		if got := Span(in); got != want {
			t.Errorf("Span(%v) = %q, want %q", in, got, want)
		}
	}
	if got := Span(math.NaN()); got != "0m" {
		t.Errorf("NaN = %q", got)
	}
}

func TestHours(t *testing.T) {
	for in, want := range map[float64]string{0: "0m", 30: "<1m", 4500: "1h 15m", 30 * 3600: "30h", 108060: "30h 1m"} {
		if got := Hours(in); got != want {
			t.Errorf("Hours(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestWithUnit(t *testing.T) {
	for _, c := range []struct {
		v    float64
		unit string
		want string
	}{
		{37, "eps", "37 eps"}, {2020, "", "2020"}, {2.5, "", "2.5"},
		{24, "min", "24m"}, {1017, "min", "16h 57m"}, {1500, "min", "1d 1h"}, {0, "min", "0m"},
		{23.5, "min", "23.5 min"}, {-3, "min", "-3 min"}, {1e300, "min", Number(1e300) + " min"},
	} {
		if got := WithUnit(c.v, c.unit); got != c.want {
			t.Errorf("WithUnit(%v, %q) = %q, want %q", c.v, c.unit, got, c.want)
		}
	}
}
