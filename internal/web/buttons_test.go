package web

import (
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	// an opening tag whose attributes may hold template actions
	buttonTag    = regexp.MustCompile(`<(?:button|a|summary)\b(?:\{\{.*?\}\}|"(?:\{\{.*?\}\}|[^"])*"|[^>"])*>`)
	buttonClass  = regexp.MustCompile(`\sclass="((?:\{\{.*?\}\}|[^"])*)"`)
	buttonAction = regexp.MustCompile(`\{\{.*?\}\}`)
	// the size of a button belongs to btn, btn-sm and btn-icon
	buttonSizing = regexp.MustCompile(`^(?:[a-z-]+:)*(?:p[xytrbl]?-[\d.[].*|(?:min-)?h-.+|text-(?:xs|sm|base|lg|xl)|rounded|rounded-md)$`)
)

// buttonViolation says what is wrong with the size classes of one opening
// tag, "" when nothing is: a button takes its size from exactly one shared
// class, and so does a link filled with the accent colour. Buttons that look
// like plain text links (no padding of their own) are not concerned.
func buttonViolation(tag string) string {
	m := buttonClass.FindStringSubmatch(tag)
	if m == nil {
		return ""
	}
	classes := strings.Fields(buttonAction.ReplaceAllString(m[1], " "))
	if slices.Contains(classes, "sr-only") {
		return ""
	}
	shared, sizing := 0, []string{}
	for _, c := range classes {
		if c == "btn" || c == "btn-sm" || c == "btn-icon" {
			shared++
		} else if buttonSizing.MatchString(c) {
			sizing = append(sizing, c)
		}
	}
	isButton := strings.HasPrefix(tag, "<button") || slices.Contains(classes, "bg-indigo-600")
	switch {
	case shared > 1:
		return "more than one of btn, btn-sm and btn-icon"
	case shared == 1 && len(sizing) > 0:
		return "sets its own size next to the shared one: " + strings.Join(sizing, " ")
	case shared == 0 && isButton && len(sizing) > 0:
		return "sets its own size, use btn, btn-sm or btn-icon: " + strings.Join(sizing, " ")
	}
	return ""
}

// TestButtonsUseTheSharedSizes: buttons take their size from input.css, so
// they line up on every page and screen width.
func TestButtonsUseTheSharedSizes(t *testing.T) {
	// "mark watched" sits on a one-line release inside a calendar day,
	// where 36 px do not fit
	const calendarCheck = `title="Mark watched"`
	found := 0
	err := fs.WalkDir(templateFS, "templates", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := templateFS.ReadFile(path)
		if err != nil {
			return err
		}
		for _, tag := range buttonTag.FindAllString(string(b), -1) {
			// the menu's log out button is a menu row like the links around it
			if strings.Contains(tag, calendarCheck) || path == "templates/nav.html" {
				continue
			}
			if strings.Contains(tag, `class="btn`) {
				found++
			}
			if v := buttonViolation(tag); v != "" {
				t.Errorf("%s: %s\n%s", path, v, tag)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found < 100 {
		t.Fatalf("only %d buttons found: the pattern is broken", found)
	}
	for tag, ok := range map[string]bool{
		`<button class="btn w-full bg-indigo-600">`:                                         true,
		`<button class="text-red-300 hover:underline">`:                                     true,
		`<a class="rounded bg-slate-800 px-2">`:                                             true,
		`<button class="rounded px-3 py-1">`:                                                false,
		`<button class="btn-icon min-h-11">`:                                                false,
		`<button class="btn sm:px-2">`:                                                      false,
		`<button class="btn btn-sm">`:                                                       false,
		`<a href="{{if eq .A "x"}}/{{end}}" class="bg-indigo-600 {{if .B}}p-2{{end}} h-9">`: false,
	} {
		if got := buttonViolation(tag) == ""; got != ok {
			t.Errorf("%s: accepted %v, want %v", tag, got, ok)
		}
	}
}
