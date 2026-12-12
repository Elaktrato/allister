package web

import (
	"os"
	"strings"
	"testing"
)

// TestWidthClass: a bar's width is one of the 101 w-pct-N classes that
// tailwind.config.js safelists (a strict CSP forbids a style attribute),
// clamped to 0-100.
func TestWidthClass(t *testing.T) {
	for in, want := range map[int]string{-5: "w-pct-0", 0: "w-pct-0", 1: "w-pct-1", 37: "w-pct-37", 100: "w-pct-100", 250: "w-pct-100"} {
		if got := widthClass(in); got != want {
			t.Errorf("widthClass(%d) = %q, want %q", in, got, want)
		}
	}
	cfg, err := os.ReadFile("../../tailwind.config.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"safelist:", "Array.from({ length: 101 }", "`w-pct-${i}`", "`${i}%`"} {
		if !strings.Contains(string(cfg), want) {
			t.Errorf("tailwind.config.js lacks %s: the w-pct-N classes would not be generated", want)
		}
	}
}
