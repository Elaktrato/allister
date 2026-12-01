package web

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
)

// TestCoreRoutesAreReservedPluginIDs: every literal first path segment of a
// core route that could be a plugin id is refused as one, because the
// plugin's own pages (/{plugin}, /{plugin}/{...}) would collide with it.
func TestCoreRoutesAreReservedPluginIDs(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	route := regexp.MustCompile(`\bmux\.Handle(?:Func)?\("(?:[A-Z]+ )?/([a-z][a-z0-9-]*)(?:[/"])`)
	slug := regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	seen := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range route.FindAllStringSubmatch(string(src), -1) {
			seen[m[1]] = true
		}
	}
	for _, want := range []string{"review", "stats", "goals", "settings"} {
		if !seen[want] {
			t.Fatalf("route scan missed %q: %v", want, seen)
		}
	}
	for seg := range seen {
		if !slug.MatchString(seg) {
			continue
		}
		m := plugintest.BookPlugin().M
		m.ID = seg
		if err := plugin.Validate(m); err == nil || !strings.Contains(err.Error(), `"`+seg+`" is reserved`) {
			t.Errorf("core route /%s: plugin id %q not reserved (%v)", seg, seg, err)
		}
	}
}
