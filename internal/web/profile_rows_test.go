package web

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/allister/allister/internal/covers"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
)

// everythingRow is a row with every field set, a hidden one included.
func everythingRow() (plugin.Manifest, library.Row) {
	m := plugintest.TVPlugin().M
	r := 3
	start, fin := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC), time.Date(2024, 3, 4, 0, 0, 0, 0, time.UTC)
	return m, library.Row{
		Item: library.Item{
			ID: 77, PluginID: "tv", Kind: "show", Source: "tvdata", SourceID: "s1", CoverPath: "abc.jpg", ExternalURL: "https://tv.example/show/s1",
			Titles:       []plugin.Title{{Lang: "en", Text: "Shown Title"}},
			Fields:       map[string]plugin.FieldValue{"type": {Text: "FIELDMARK"}, "episodes": {Num: num(12)}},
			ExternalIDs:  map[string]string{"tvdata": "s1"},
			ProgressKeys: []string{"episode"},
			Genres:       []string{"GENREMARK"}, Tags: []plugin.Tag{{Name: "TAGMARK"}},
			BannerPath: "banner.jpg", Links: []plugin.Link{{Label: "LINKMARK", URL: "https://x.example"}},
		},
		Entry: library.Entry{ItemID: 77, Status: library.Active, Rating: &r, Notes: "NOTEMARK", Review: "REVIEWMARK",
			StartedOn: &start, FinishedOn: &fin, Progress: map[string]float64{"episode": 5}, UpdatedAt: time.Now(),
			RunID: 9, RunNumber: 2, Repeats: 3},
		Title:    "Shown Title",
		Flags:    library.RowFlags{Unmatched: true, PartialSync: true},
		UserTags: []string{"USERTAGMARK"},
		PastRuns: []library.Run{{}},
	}
}

func TestProfileRowIsAnAllowList(t *testing.T) {
	m, row := everythingRow()
	v := profileRow(m, row, covers.Src)
	allowed := map[string]bool{"Title": true, "Cover": true, "Status": true, "StatusKey": true, "Cells": true, "Progress": true,
		"ShowLabels": true, "BarPct": true, "Score": true, "ScoreAttr": true, "Rated": true, "Started": true, "Finished": true,
		"RepeatMarker": true, "Repeats": true, "RepeatsTitle": true}
	rv := reflect.ValueOf(v)
	for i := 0; i < rv.NumField(); i++ {
		name := rv.Type().Field(i).Name
		if !allowed[name] && !rv.Field(i).IsZero() {
			t.Errorf("rowView.%s is set on a profile row: %v", name, rv.Field(i).Interface())
		}
	}
	if v.Title != "Shown Title" || v.Cover != "/covers/abc.jpg" || v.Status != "Watching" || v.StatusKey != "active" ||
		v.Score != "3" || !v.Rated || v.Started != "2024-01-02" || v.Finished != "2024-03-04" || v.Repeats != 3 {
		t.Fatalf("visible fields wrong: %+v", v)
	}
	if len(v.Progress) != 1 || v.Progress[0].Value != "5 / 12" {
		t.Fatalf("progress: %+v", v.Progress)
	}
	var cores []string
	for _, c := range v.Cells {
		cores = append(cores, c.Core)
		for _, bad := range []string{"FIELDMARK", "USERTAGMARK", "GENREMARK", "TAGMARK"} {
			if strings.Contains(c.Text, bad) {
				t.Errorf("cell %q leaks %s", c.Core, bad)
			}
		}
	}
	if want := []string{"status", "progress", "rating", "started", "finished"}; !reflect.DeepEqual(cores, want) {
		t.Fatalf("cells %v, want %v", cores, want)
	}
	if got := profileRow(m, library.Row{Item: row.Item, Entry: library.Entry{Status: library.Planned}}, covers.Src); got.Title != "(untitled)" || got.Rated || got.Score != "–" || got.ScoreAttr != "none" {
		t.Fatalf("empty row: %+v", got)
	}
}

// renderRow renders the named list template of v with the real template set.
func renderRow(t *testing.T, name string, v rowView) string {
	t.Helper()
	pages := parsePages()
	tmpl := pages["list"]
	var b bytes.Buffer
	if err := tmpl.ExecuteTemplate(&b, name, v); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestRowControlsFollowTheirURLs(t *testing.T) {
	m, row := everythingRow()
	v := profileRow(m, row, covers.Src)
	v.CanIncrement = true // the URL, not the flag, decides
	for _, name := range []string{"list_row", "list_card"} {
		b := renderRow(t, name, v)
		mustContain(t, b, "Shown Title", "Watching")
		if name == "list_row" {
			mustContain(t, b, `<time datetime="2024-01-02">`, `<time datetime="2024-03-04">`)
		}
		mustNotContain(t, b, "<form", "hx-", `href="`, "data-bulk", ">edit<", ">delete<", "+1", "NOTEMARK", "USERTAGMARK")
	}
	// a series badge without a link
	v.Series, v.SeriesPos = "Saga", 2
	for _, name := range []string{"list_row", "list_card"} {
		b := renderRow(t, name, v)
		mustContain(t, b, "2 · Saga")
		mustNotContain(t, b, `href="`)
	}
	// every control comes back with its URL
	v.Href, v.SeriesHref, v.IncrementURL, v.EditURL, v.RemoveURL, v.NoteURL = "/i", "/s", "/inc", "/edit", "/rm", "/note"
	for _, name := range []string{"list_row", "list_card"} {
		b := renderRow(t, name, v)
		mustContain(t, b, `href="/i"`, `href="/s"`, `action="/inc"`, `href="/edit"`)
		if name == "list_row" {
			mustContain(t, b, `action="/rm"`, `href="/note"`)
		} else { // a card leaves the +1 answer's note link out
			mustNotContain(t, b, `href="/note"`)
		}
	}
}
