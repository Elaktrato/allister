package web

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

func TestDefaultSourcePrefersLookups(t *testing.T) {
	m := plugin.Manifest{Sources: []plugin.SourceInfo{{ID: "a"}, {ID: "b", SupportsLookup: true}, {ID: "c", SupportsLookup: true}}}
	if got := defaultSource(m); got.ID != "b" {
		t.Errorf("defaultSource = %q, want the first with lookups", got.ID)
	}
	m.Sources[1].SupportsLookup, m.Sources[2].SupportsLookup = false, false
	if got := defaultSource(m); got.ID != "a" {
		t.Errorf("defaultSource without lookups = %q, want the first", got.ID)
	}
}

// TestEmptyRegistryWithoutSettings: a server without a registry or a
// settings store has no plugin and answers every switch with its default.
func TestEmptyRegistryWithoutSettings(t *testing.T) {
	reg := emptyRegistry(Deps{})
	if len(reg.Manifests()) != 0 {
		t.Errorf("empty registry has %d plugins", len(reg.Manifests()))
	}
	var d defaultEnabled
	ctx := context.Background()
	for _, def := range []bool{true, false} {
		if got, err := d.IsEnabled(ctx, "x", def); got != def || err != nil {
			t.Errorf("IsEnabled(def %v) = %v %v", def, got, err)
		}
	}
	if err := d.SetEnabled(ctx, "x", true); err != nil {
		t.Errorf("SetEnabled = %v", err)
	}
	if got, _ := d.IsEnabled(ctx, "x", false); got {
		t.Error("defaultEnabled kept a switch")
	}
}

func TestAttentionStillText(t *testing.T) {
	for typ, want := range map[string]string{
		library.ProblemRating: "not rated", library.ProblemProgress: "short of the total",
		library.ProblemCover: "without a cover", "other": "missing",
	} {
		if got := attentionStillText(typ); got != want {
			t.Errorf("attentionStillText(%q) = %q, want %q", typ, got, want)
		}
	}
}

func TestBoundsText(t *testing.T) {
	lo, hi := 2, 9
	f := strconv.Itoa
	for _, tc := range []struct {
		lo, hi *int
		want   string
	}{
		{&lo, &hi, "2 to 9"}, {&lo, nil, "2 or more"}, {nil, &hi, "9 or less"}, {nil, nil, ""},
	} {
		if got := boundsText(tc.lo, tc.hi, f); got != tc.want {
			t.Errorf("boundsText = %q, want %q", got, tc.want)
		}
	}
}

func TestShareFit(t *testing.T) {
	if got := shareFit("Short", 20, false, 1000); got != "Short" {
		t.Errorf("fitting text changed: %q", got)
	}
	long := strings.Repeat("Wide words ", 20)
	got := shareFit(long, 20, true, 300)
	if !strings.HasSuffix(got, "…") || shareTextWidth(got, 20, true) > 300 || utf8.RuneCountInString(got) >= utf8.RuneCountInString(long) {
		t.Errorf("shareFit = %q (width %d)", got, shareTextWidth(got, 20, true))
	}
	if strings.Contains(got, " …") {
		t.Errorf("space left before the ellipsis: %q", got)
	}
	// nothing fits: one rune and the ellipsis stay
	if got := shareFit("Abc", 200, true, 1); utf8.RuneCountInString(got) != 2 {
		t.Errorf("shareFit into nothing = %q", got)
	}
}
