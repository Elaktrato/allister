package web

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
)

// achievementsEnv is the review fixture whose books have achievements.
func achievementsEnv(t *testing.T) *fixtureEnv {
	t.Helper()
	e := newFixtureEnv(t, func(book, _ *plugintest.Plugin) {
		k := &book.M.Kinds[0]
		k.Sections = append(k.Sections, plugin.SectionDef{Type: plugin.SectionAchievements, Label: "Achievements"})
		k.Columns = append(k.Columns, plugin.ColumnDef{Key: plugin.ColumnAchievements, Default: true})
	})
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	e.now = &now
	if err := e.set.SetTimeZone(context.Background(), "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	return e
}

func unlockedAt(key, when string) plugin.Achievement {
	at, err := time.Parse(time.RFC3339, when)
	if err != nil {
		panic(err)
	}
	return plugin.Achievement{Key: key, Name: key, Description: "Do " + key, Unlocked: true, UnlockedAt: &at}
}

func (e *env) achievementBook(t *testing.T, id, title string, st library.Status, list ...plugin.Achievement) {
	t.Helper()
	item := e.addFixture(t, "book", "book", bookItem(id, title), library.Entry{Status: st})
	if err := e.lib.SaveAchievements(context.Background(), item, list); err != nil {
		t.Fatal(err)
	}
}

func TestItemPageShowsAchievements(t *testing.T) {
	e := achievementsEnv(t)
	e.achievementBook(t, "1", "Half", library.Active, unlockedAt("Early <b>", "2026-01-31T23:30:00Z"),
		plugin.Achievement{Key: "o", Name: "Still open"}, unlockedAt("Late", "2026-03-01T12:00:00Z"))
	e.achievementBook(t, "2", "None", library.Active)
	b := e.get("/book/books/1").Body.String()
	// the day is that of the user's zone, the newest unlock comes first
	mustContain(t, b, ">Achievements<", "Early &lt;b&gt;", "2026-02-01", "2026-03-01", "Still open")
	if strings.Index(b, "Late") > strings.Index(b, "Early &lt;b") {
		t.Error("unlocked achievements are not newest first")
	}
	mustNotContain(t, e.get("/book/books/2").Body.String(), ">Achievements<")

	mustContain(t, e.get("/book?view=table").Body.String(), "2 / 3")
	mustContain(t, e.get("/book?view=cards").Body.String(), "<span data-achievements>2 / 3</span>")
}

func TestReviewAchievementsCard(t *testing.T) {
	e := achievementsEnv(t)
	// 2025-12-31 23:30 UTC is already 2026 in Berlin
	e.achievementBook(t, "1", "Perfect", library.Active, unlockedAt("a", "2025-12-31T23:30:00Z"), unlockedAt("b", "2026-03-01T12:00:00Z"))
	e.achievementBook(t, "2", "Partly", library.Active, unlockedAt("c", "2026-03-02T12:00:00Z"), plugin.Achievement{Key: "o", Name: "o"})
	row := reviewSection(t, e.get("/review/2026").Body.String(), `data-review="book/book"`)
	cards := reviewCards(row)
	if !slices.Contains(cards, "achievements") || slices.Contains(cards, "total") {
		t.Fatalf("cards = %v", cards)
	}
	if n, done := dataText(t, row, "data-achievements"), dataText(t, row, "data-completed"); n != "3" || done != "1" {
		t.Fatalf("%s unlocked, %s completed", n, done)
	}
	mustContain(t, row, "unlocked in 2 books", "Most in March (2)", "Perfect", "Latest: c, 2 Mar")
	if rec := e.get("/review/2026/share/book.svg"); rec.Code != 200 || !strings.Contains(rec.Body.String(), "achievements") {
		t.Fatalf("share card: %d", rec.Code)
	}
}
