package book

import (
	"context"
	"strings"
	"testing"

	"github.com/allister/allister/internal/plugin"
)

// yamtrackBookCSV is a synthetic Yamtrack general export: an Open Library
// edition, an Open Library work, a Hardcover book, a manual book, a manga row,
// a duplicate of the first book, an unknown status and an id-less, title-less
// row.
const yamtrackBookCSV = `media_id,source,media_type,title,image,season_number,episode_number,score,status,notes,start_date,end_date,progress
OL2M,openlibrary,book,Dune,https://covers.openlibrary.org/b/id/1-L.jpg,,,9.0,Completed,loved it,2026-01-01 00:00:00+00:00,2026-02-01 00:00:00+00:00,544
OL7W,openlibrary,book,Emma,,,,,In progress,,2026-03-01 00:00:00+00:00,,120
428,hardcover,book,Piranesi,,,,8.0,Planning,,,,0
1,manual,book,Home Notes,,,,,Paused,,,,
1,mal,manga,Some Manga,,,,7.0,Completed,,,,5
OL2M,openlibrary,book,Dune,,,,9.0,Completed,,,,544
OL9M,openlibrary,book,Odd,,,,,Sometimes,,,,
,openlibrary,book,,,,,,Completed,,,,
`

func TestYamtrackBookImporterRows(t *testing.T) {
	res, err := yamtrackBookImporter{}.Parse(context.Background(), strings.NewReader(yamtrackBookCSV))
	if err != nil {
		t.Fatal(err)
	}
	if res.Ignored != 1 {
		t.Errorf("ignored = %d, want 1 (the manga row)", res.Ignored)
	}
	if len(res.Entries) != 4 {
		t.Fatalf("entries = %+v", res.Entries)
	}
	dune := res.Entries[0]
	if dune.Kind != KindBook || dune.Title != "Dune" || dune.ExternalIDs["olid"] != "OL2M" || len(dune.ExternalIDs) != 1 ||
		dune.Status != plugin.Completed || dune.Rating == nil || *dune.Rating != 9 ||
		dune.Progress["pages"] != 544 || dune.StartedOn == nil || dune.FinishedOn == nil ||
		dune.Comment != "loved it" || dune.CoverURL != "https://covers.openlibrary.org/b/id/1-L.jpg" || len(dune.Notes) != 0 {
		t.Errorf("dune = %+v", dune)
	}
	emma := res.Entries[1]
	if emma.ExternalIDs["olid"] != "OL7W" || emma.Status != plugin.Active || emma.Progress["pages"] != 120 || emma.Rating != nil {
		t.Errorf("emma = %+v", emma)
	}
	pira := res.Entries[2]
	if pira.Title != "Piranesi" || pira.ExternalIDs != nil || pira.Status != plugin.Planned || pira.Progress != nil ||
		len(pira.Notes) != 1 || !strings.Contains(pira.Notes[0], "hardcover") {
		t.Errorf("piranesi = %+v", pira)
	}
	home := res.Entries[3]
	if home.Title != "Home Notes" || home.ExternalIDs != nil || home.Status != plugin.Paused || len(home.Notes) != 0 {
		t.Errorf("manual = %+v", home)
	}
	if len(res.Skipped) != 3 {
		t.Fatalf("skipped = %+v", res.Skipped)
	}
	for i, want := range []string{"duplicate", "unknown status", "no title"} {
		if !strings.Contains(res.Skipped[i].Reason, want) {
			t.Errorf("skip %d = %+v, want %q", i, res.Skipped[i], want)
		}
	}
}

func TestYamtrackBookImporterRejectsAnInvalidOpenLibraryID(t *testing.T) {
	csv := "media_id,source,media_type,title,status\nnot an id,openlibrary,book,Odd,Completed\n"
	res, err := yamtrackBookImporter{}.Parse(context.Background(), strings.NewReader(csv))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Entries) != 1 || res.Entries[0].ExternalIDs != nil || len(res.Entries[0].Notes) != 1 ||
		!strings.Contains(res.Entries[0].Notes[0], "not valid") {
		t.Fatalf("res = %+v", res)
	}
}

func TestYamtrackBookImporterBadFile(t *testing.T) {
	if _, err := (yamtrackBookImporter{}).Parse(context.Background(), strings.NewReader("")); err == nil {
		t.Fatal("an empty file was accepted")
	}
}

func TestOpenLibraryLookupByEditionAndWorkID(t *testing.T) {
	routes := map[string]string{
		"/books/OL2M.json":          `{"title":"Dune","number_of_pages":544,"isbn_13":["9780441013593"],"publishers":["Ace"],"covers":[123],"works":[{"key":"/works/OL1W"}]}`,
		"/works/OL1W.json":          `{"title":"Dune","first_publish_date":"1965","authors":[]}`,
		"/works/OL1W/editions.json": `{"entries":[{"title":"Dune","number_of_pages":600,"publishers":["Other"]}]}`,
	}
	s := olSource(t, routes)
	d, err := s.Lookup(context.Background(), KindBook, "olid", "OL2M")
	if err != nil {
		t.Fatal(err)
	}
	if d.ID != "OL1W" || d.Fields["pages"].Num == nil || *d.Fields["pages"].Num != 544 || d.Fields["publisher"].Text != "Ace" {
		t.Fatalf("edition lookup = %+v", d)
	}
	d, err = s.Lookup(context.Background(), KindBook, "olid", "OL1W")
	if err != nil || d.ID != "OL1W" {
		t.Fatalf("work lookup = %+v %v", d, err)
	}
	for _, bad := range []string{"OL1A", "x", "OL../M", ""} {
		if _, err := s.Lookup(context.Background(), KindBook, "olid", bad); err == nil {
			t.Errorf("lookup %q: no error", bad)
		}
	}
}
