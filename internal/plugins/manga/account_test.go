package manga

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugins/anilist"
)

// fakeProvider answers the account list and search from fixed data; every
// other Provider method panics through the nil embedded interface.
type fakeProvider struct {
	anilist.Provider
	entries  []anilist.AccountEntry
	results  []anilist.SearchResult
	err      error
	gotType  string
	gotQuery string
}

func (f *fakeProvider) MediaList(_ context.Context, typ, user string) ([]anilist.AccountEntry, error) {
	f.gotType, f.gotQuery = typ, user
	return f.entries, f.err
}

func (f *fakeProvider) Search(_ context.Context, typ, q string) ([]anilist.SearchResult, error) {
	f.gotType, f.gotQuery = typ, q
	return f.results, f.err
}

// noListProvider is a Provider that cannot list accounts.
type noListProvider struct{ anilist.Provider }

func entry(id int, status string, score float64, progress int, romaji, english, native string) anilist.AccountEntry {
	var e anilist.AccountEntry
	e.Media.ID, e.Status, e.Score, e.Progress = id, status, score, progress
	e.Media.Title.Romaji, e.Media.Title.English, e.Media.Title.Native = romaji, english, native
	return e
}

func TestAccountImporterMapsEntries(t *testing.T) {
	cur := entry(1, "CURRENT", 7.6, 12, "Romaji", "English", "Native")
	cur.Media.Cover.Large = "https://img.example/c.jpg"
	cur.UpdatedAt = 1762700000
	f := &fakeProvider{entries: []anilist.AccountEntry{
		cur,
		entry(2, "REPEATING", 0, -3, "", "Eng only", ""),
		entry(3, "PLANNING", 0.2, 0, "", "", "Native only"),
		entry(4, "COMPLETED", 12, 99, "", "", ""),
		entry(5, "PAUSED", 0, 0, "P", "", ""),
		entry(6, "DROPPED", 0, 0, "D", "", ""),
		entry(7, "WISHLIST", 0, 0, "Odd\nTitle", "", ""),
	}}
	res, err := accountImporter{c: f}.ImportAccount(context.Background(), "  someone ")
	if err != nil {
		t.Fatal(err)
	}
	if f.gotType != anilist.TypeManga || f.gotQuery != "someone" {
		t.Errorf("asked for %q of %q", f.gotType, f.gotQuery)
	}
	if len(res.Entries) != 6 || len(res.Skipped) != 1 {
		t.Fatalf("entries %d skipped %d", len(res.Entries), len(res.Skipped))
	}
	e := res.Entries[0]
	if e.Kind != KindManga || e.Title != "Romaji" || e.ExternalIDs["anilist"] != "1" || e.Status != plugin.Active ||
		e.Progress["chapter"] != 12 || e.Rating == nil || *e.Rating != 8 || e.CoverURL != "https://img.example/c.jpg" {
		t.Errorf("first row = %+v", e)
	}
	if e.UpdatedAt == nil || !e.UpdatedAt.Equal(time.Unix(1762700000, 0).UTC()) {
		t.Errorf("updated at = %v", e.UpdatedAt)
	}
	// REPEATING reads as active, a negative progress is 0, no score is unrated
	if e := res.Entries[1]; e.Status != plugin.Active || e.Title != "Eng only" || e.Progress["chapter"] != 0 ||
		e.Rating != nil || e.UpdatedAt != nil || e.CoverURL != "" {
		t.Errorf("second row = %+v", e)
	}
	// a score below 1 rounds up to 1; above 10 is capped
	if e := res.Entries[2]; e.Status != plugin.Planned || e.Title != "Native only" || e.Rating == nil || *e.Rating != 1 {
		t.Errorf("third row = %+v", e)
	}
	if e := res.Entries[3]; e.Status != plugin.Completed || e.Title != "AniList #4" || e.Rating == nil || *e.Rating != 10 {
		t.Errorf("fourth row = %+v", e)
	}
	if res.Entries[4].Status != plugin.Paused || res.Entries[5].Status != plugin.Dropped {
		t.Errorf("paused/dropped = %v %v", res.Entries[4].Status, res.Entries[5].Status)
	}
	sk := res.Skipped[0]
	if sk.Line != 7 || sk.Title != "Odd Title" || !strings.Contains(sk.Reason, "WISHLIST") {
		t.Errorf("skipped = %+v", sk)
	}
}

func TestAccountImporterRefusesBadInput(t *testing.T) {
	f := &fakeProvider{}
	for _, name := range []string{"", "   ", "two words", "tab\there", strings.Repeat("a", 65)} {
		if _, err := (accountImporter{c: f}).ImportAccount(context.Background(), name); !errors.Is(err, plugin.ErrBadInput) {
			t.Errorf("%q: err = %v, want ErrBadInput", name, err)
		}
	}
	if f.gotQuery != "" {
		t.Errorf("bad input reached the provider: %q", f.gotQuery)
	}
	if _, err := (accountImporter{c: f}).Parse(context.Background(), strings.NewReader("x")); !errors.Is(err, plugin.ErrBadInput) {
		t.Errorf("Parse err = %v, want ErrBadInput", err)
	}
	if _, err := (accountImporter{c: noListProvider{}}).ImportAccount(context.Background(), "someone"); !errors.Is(err, plugin.ErrUnavailable) {
		t.Errorf("provider without lists: %v", err)
	}
}

func TestAccountImporterMapsProviderErrors(t *testing.T) {
	f := &fakeProvider{err: anilist.ErrNotFound}
	if _, err := (accountImporter{c: f}).ImportAccount(context.Background(), "nobody"); !errors.Is(err, plugin.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

func TestMapErr(t *testing.T) {
	if mapErr(nil) != nil {
		t.Error("mapErr(nil) != nil")
	}
	for _, tc := range []struct {
		in   error
		want error
	}{
		{context.Canceled, context.Canceled},
		{context.DeadlineExceeded, context.DeadlineExceeded},
		{anilist.ErrBadResponse, plugin.ErrBadResponse},
		{anilist.ErrNotFound, plugin.ErrNotFound},
		{anilist.ErrRateLimited, plugin.ErrRateLimited},
		{anilist.ErrUnavailable, plugin.ErrUnavailable},
		{errors.New("other"), plugin.ErrUnavailable},
	} {
		got := mapErr(tc.in)
		if !errors.Is(got, tc.want) || !errors.Is(got, tc.in) {
			t.Errorf("mapErr(%v) = %v, want %v keeping the cause", tc.in, got, tc.want)
		}
	}
	if got := mapErr(context.Canceled); got != context.Canceled {
		t.Errorf("context error wrapped: %v", got)
	}
}

func TestSearchMapsResults(t *testing.T) {
	f := &fakeProvider{results: []anilist.SearchResult{
		{Source: anilist.AniList, ID: "30013", Titles: []anilist.Title{{Lang: "en", Text: "One"}}, CoverURL: "https://img.example/1.jpg"},
		{Source: anilist.AniList, ID: "2"},
	}}
	s := &source{c: f}
	got, err := s.Search(context.Background(), KindManga, "one")
	if err != nil {
		t.Fatal(err)
	}
	if f.gotType != anilist.TypeManga || f.gotQuery != "one" {
		t.Errorf("asked for %q %q", f.gotType, f.gotQuery)
	}
	if len(got) != 2 || got[0].ID != "30013" || got[0].Kind != KindManga || got[0].CoverURL != "https://img.example/1.jpg" {
		t.Errorf("results = %+v", got)
	}
	if _, err := s.Search(context.Background(), "novel", "one"); !errors.Is(err, plugin.ErrNotFound) {
		t.Errorf("unknown kind: %v", err)
	}
	f.err = anilist.ErrRateLimited
	if _, err := s.Search(context.Background(), KindManga, "one"); !errors.Is(err, plugin.ErrRateLimited) {
		t.Errorf("rate limited: %v", err)
	}
}
