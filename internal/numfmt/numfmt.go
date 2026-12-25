// Package numfmt formats numbers and lengths of time for people.
package numfmt

import (
	"math"
	"strconv"
	"strings"
)

// MinuteUnit is the field unit whose values are lengths of time.
const MinuteUnit = "min"

const (
	minutesPerHour = 60
	minutesPerDay  = 24 * minutesPerHour
	// maxMinutes bounds what is shown as a length; larger values are bad data.
	maxMinutes = 1 << 40
)

// Span formats seconds as days, hours and minutes, leaving out zero parts:
// "45m", "16h 57m", "1d 2h". Minutes are rounded down; a positive length
// under a minute is "<1m", and a value that is no length is "0m".
func Span(seconds float64) string { return span(seconds, true) }

// Hours is Span without days ("30h 5m"), for a length that stands next to a
// number of hours.
func Hours(seconds float64) string { return span(seconds, false) }

func span(seconds float64, days bool) string {
	if !(seconds > 0 && seconds <= maxMinutes*60) {
		return "0m"
	}
	mins := int64(seconds) / 60
	if mins == 0 {
		return "<1m"
	}
	var parts []string
	add := func(n int64, unit string) {
		if n > 0 {
			parts = append(parts, strconv.FormatInt(n, 10)+unit)
		}
	}
	if days {
		add(mins/minutesPerDay, "d")
		mins %= minutesPerDay
	}
	add(mins/minutesPerHour, "h")
	add(mins%minutesPerHour, "m")
	return strings.Join(parts, " ")
}

// Number formats a number without trailing zeros.
func Number(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// WithUnit formats a field's number with its unit ("37 eps"). Whole minutes
// become a length ("16h 57m"); a fraction of a minute is kept as it is, so
// two different values never look the same.
func WithUnit(v float64, unit string) string {
	switch {
	case unit == "":
		return Number(v)
	case unit == MinuteUnit && v >= 0 && v <= maxMinutes && v == math.Trunc(v):
		return Span(v * 60)
	}
	return Number(v) + " " + unit
}
