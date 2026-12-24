package web

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// A horizontal scroll wrapper must be positioned: otherwise an absolutely
// positioned descendant (the sr-only labels of the table) takes the page as
// its containing block, escapes the wrapper's clipping and widens the whole
// page on a phone (the table view measured 521px wide at 390px).
func TestScrollWrappersArePositioned(t *testing.T) {
	re := regexp.MustCompile(`<div class="([^"]*\boverflow-x-auto\b[^"]*)"`)
	err := fs.WalkDir(templateFS, "templates", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(templateFS, path)
		if err != nil {
			return err
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			if !strings.Contains(" "+m[1]+" ", " relative ") {
				t.Errorf("%s: scroll wrapper %q is not relative", path, m[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
