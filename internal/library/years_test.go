package library

import (
	"context"
	"slices"
	"testing"
	"time"
)

// TestFinishedYears: the years with a completed run that has a finish date,
// newest first, of the kinds in scope only; a repeat keeps the year of the
// earlier completion, and dropped or undated runs do not count.
func TestFinishedYears(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	day := func(y int) *time.Time { d := time.Date(y, 3, 1, 0, 0, 0, 0, time.UTC); return &d }
	if _, err := e.lib.AddToList(ctx, "book", "book", bookData("1"), Entry{Status: Completed, FinishedOn: day(2025)}); err != nil {
		t.Fatal(err)
	}
	again, err := e.lib.AddToList(ctx, "book", "book", bookData("2"), Entry{Status: Completed, FinishedOn: day(2023)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.lib.StartRun(ctx, again, time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.lib.AddToList(ctx, "book", "book", bookData("3"), Entry{Status: Dropped, FinishedOn: day(2020)}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.lib.AddToList(ctx, "book", "book", bookData("4"), Entry{Status: Completed}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.lib.AddToList(ctx, "book2", "book", bookData("5"), Entry{Status: Completed, FinishedOn: day(2019)}); err != nil {
		t.Fatal(err)
	}

	got, err := e.lib.FinishedYears(ctx, []KindRef{{PluginID: "book", Kind: "book"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{2025, 2023}; !slices.Equal(got, want) {
		t.Fatalf("book years %v, want %v", got, want)
	}
	got, err = e.lib.FinishedYears(ctx, []KindRef{{PluginID: "book", Kind: "book"}, {PluginID: "book2", Kind: "book"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{2025, 2023, 2019}; !slices.Equal(got, want) {
		t.Fatalf("both years %v, want %v", got, want)
	}
	if got, err := e.lib.FinishedYears(ctx, nil); err != nil || got != nil {
		t.Fatalf("empty scope %v, %v", got, err)
	}
}
