package importer

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
)

// achImporter is a fake account importer that also has achievements.
type achImporter struct {
	*plugintest.FakeImporter
	list    []plugin.Achievement
	errs    []error // answered first, one per call
	calls   int
	account string
}

func (f *achImporter) Achievements(_ context.Context, account string, _ plugin.ParsedEntry) ([]plugin.Achievement, error) {
	f.calls++
	f.account = account
	if len(f.errs) > 0 {
		err := f.errs[0]
		f.errs = f.errs[1:]
		return nil, err
	}
	return f.list, nil
}

func achEnv(t *testing.T) (*genEnv, *achImporter) {
	t.Helper()
	f := &achImporter{}
	e := newGenEnvWith(t, false, false, func(bk *plugintest.Plugin) {
		bk.M.Importers[0].AccountLabel = "User"
		bk.M.Importers[0].AchievementSource = "books"
		bk.M.Importers[0].IdlePause = true
		f.FakeImporter = bk.Importers["books-csv"].(*plugintest.FakeImporter)
		bk.Importers["books-csv"] = f
	})
	return e, f
}

// unlocked is n achievements, the last of them unlocked at last.
func unlocked(n int, last time.Time) []plugin.Achievement {
	var out []plugin.Achievement
	for i := range n {
		when := last.Add(-time.Duration(n-1-i) * time.Hour)
		out = append(out, plugin.Achievement{Key: fmt.Sprint(i), Name: fmt.Sprint("A", i), Unlocked: true, UnlockedAt: &when})
	}
	return out
}

func achRow(pages float64, last *time.Time) plugin.ParsedEntry {
	row := activeRow("1", pages, last)
	row.HasAchievements = true
	return row
}

func wantEntry(t *testing.T, e *genEnv, st library.Status, finished string, pages float64) *library.Entry {
	t.Helper()
	_, en := e.item("book", "book", "isbn", "1")
	got := ""
	if en.FinishedOn != nil {
		got = en.FinishedOn.Format("2006-01-02")
	}
	if en.Status != st || got != finished || en.Progress["pages"] != pages {
		t.Fatalf("entry = %s finished %q pages %v, want %s %q %v", en.Status, got, en.Progress["pages"], st, finished, pages)
	}
	return en
}

var lastUnlock = time.Date(2025, 11, 30, 23, 30, 0, 0, time.UTC)

// TestAchievementsCompleteNewEntry: a new entry with every achievement is
// completed on the day of the last unlock in the user's zone; one that lacks
// some keeps the row's status.
func TestAchievementsCompleteNewEntry(t *testing.T) {
	e, f := achEnv(t)
	if err := e.settings.SetTimeZone(context.Background(), "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	f.list = unlocked(3, lastUnlock)
	importRows(t, e, ModeNewer, achRow(10, daysAgo(1)))
	wantEntry(t, e, library.Completed, "2025-12-01", 10)
	it, _ := e.item("book", "book", "isbn", "1")
	got, err := e.lib.Achievements(context.Background(), it.ID)
	if err != nil || len(got) != 3 || !got[2].UnlockedAt.Equal(lastUnlock) {
		t.Fatalf("stored = %+v, %v", got, err)
	}
	if f.account != "someone" {
		t.Errorf("asked for account %q", f.account)
	}

	e, f = achEnv(t)
	f.list = append(unlocked(2, lastUnlock), plugin.Achievement{Key: "open", Name: "Open"})
	importRows(t, e, ModeNewer, achRow(10, daysAgo(1)))
	wantEntry(t, e, library.Active, "", 10)
}

// TestAchievementsCompleteExistingEntryAndKeepIt is the person's case: an
// entry in progress moves to completed with its last achievement, also
// without a newer row, and more progress later never moves it back.
func TestAchievementsCompleteExistingEntryAndKeepIt(t *testing.T) {
	for _, mode := range []string{ModeNewer, ModeAlways} {
		for _, idleDays := range []int{0, 30} {
			t.Run(fmt.Sprint(mode, idleDays), func(t *testing.T) {
				e, f := achEnv(t)
				if err := e.settings.SetIdleDays(context.Background(), "book", idleDays); err != nil {
					t.Fatal(err)
				}
				f.list = append(unlocked(2, lastUnlock), plugin.Achievement{Key: "2", Name: "A2"})
				importRows(t, e, mode, achRow(10, daysAgo(2)))
				wantEntry(t, e, library.Active, "", 10)

				f.list = unlocked(3, lastUnlock)
				importRows(t, e, mode, achRow(10, daysAgo(2))) // the row is not newer
				wantEntry(t, e, library.Completed, "2025-11-30", 10)

				it, _ := e.item("book", "book", "isbn", "1")
				backdate(t, e, it.ID)
				importRows(t, e, mode, achRow(50, daysAgo(0))) // more progress
				wantEntry(t, e, library.Completed, "2025-11-30", 50)

				// new achievements do not reopen it either
				f.list = append(unlocked(3, lastUnlock), plugin.Achievement{Key: "3", Name: "A3"})
				backdate(t, e, it.ID)
				importRows(t, e, mode, achRow(60, daysAgo(0)))
				wantEntry(t, e, library.Completed, "2025-11-30", 60)
			})
		}
	}
}

// TestAchievementsRespectReopenedEntry: an entry the user reopens stays open
// until there are more achievements and all of them are unlocked.
func TestAchievementsRespectReopenedEntry(t *testing.T) {
	e, f := achEnv(t)
	f.list = unlocked(3, lastUnlock)
	importRows(t, e, ModeNewer, achRow(10, daysAgo(1)))
	wantEntry(t, e, library.Completed, "2025-11-30", 10)
	setStatus(t, e, "1", library.Active)
	importRows(t, e, ModeNewer, achRow(20, daysAgo(0)))
	if st := statusOf(t, e, "1"); st != library.Active {
		t.Fatalf("reopened entry = %s", st)
	}
	f.list = unlocked(4, lastUnlock)
	importRows(t, e, ModeNewer, achRow(20, daysAgo(0)))
	if st := statusOf(t, e, "1"); st != library.Completed {
		t.Fatalf("after more achievements = %s", st)
	}
}

func TestAchievementsSkipModeStoresOnly(t *testing.T) {
	e, f := achEnv(t)
	importRows(t, e, ModeNewer, achRow(10, daysAgo(1)))
	f.list = unlocked(3, lastUnlock)
	importRows(t, e, ModeSkip, achRow(20, daysAgo(0)))
	wantEntry(t, e, library.Active, "", 10)
	it, _ := e.item("book", "book", "isbn", "1")
	if got, err := e.lib.Achievements(context.Background(), it.ID); err != nil || len(got) != 3 {
		t.Fatalf("stored = %v, %v", got, err)
	}
	// a later import that may update completes it
	importRows(t, e, ModeNewer, achRow(10, daysAgo(1)))
	if st := statusOf(t, e, "1"); st != library.Completed {
		t.Fatalf("status = %s", st)
	}
}

func TestAchievementsLeaveRepeatRunAlone(t *testing.T) {
	e, f := achEnv(t)
	importRows(t, e, ModeNewer, achRow(10, daysAgo(3)))
	id := setStatus(t, e, "1", library.Completed)
	start := time.Date(2025, 12, 20, 0, 0, 0, 0, time.UTC)
	if _, err := e.lib.StartRun(context.Background(), id, start); err != nil {
		t.Fatal(err)
	}
	f.list = unlocked(3, lastUnlock)
	importRows(t, e, ModeNewer, achRow(10, daysAgo(3)))
	if st := statusOf(t, e, "1"); st != library.Active {
		t.Fatalf("repeat run = %s", st)
	}
}

// TestAchievementsFailureIsANote: the row is imported all the same, the
// stored achievements stay, and only a rate limit is tried again.
func TestAchievementsFailureIsANote(t *testing.T) {
	e, f := achEnv(t)
	f.errs = []error{fmt.Errorf("%w: profile is private", plugin.ErrBadInput)}
	f.AccountRows = []plugin.ParsedEntry{achRow(10, daysAgo(1))}
	id := e.submitAccount("books-csv", "someone", ModeNewer)
	if err := e.run("book", id); err != nil {
		t.Fatal(err)
	}
	wantEntry(t, e, library.Active, "", 10)
	if m := e.message(id, 1); !strings.Contains(m, "achievements not imported: profile is private") || f.calls != 1 {
		t.Fatalf("message %q after %d calls", m, f.calls)
	}

	f.calls, f.errs, f.list = 0, []error{plugin.ErrRateLimited}, unlocked(1, lastUnlock)
	importRows(t, e, ModeNewer, achRow(10, daysAgo(1)))
	if f.calls != 2 || statusOf(t, e, "1") != library.Completed {
		t.Fatalf("%d calls, status %s", f.calls, statusOf(t, e, "1"))
	}

	f.errs = []error{plugin.ErrUnavailable}
	importRows(t, e, ModeNewer, achRow(10, daysAgo(1)))
	it, _ := e.item("book", "book", "isbn", "1")
	if got, err := e.lib.Achievements(context.Background(), it.ID); err != nil || len(got) != 1 {
		t.Fatalf("a failure dropped the stored achievements: %v, %v", got, err)
	}
}

func TestAchievementsOnlyForRowsThatHaveThem(t *testing.T) {
	e, f := achEnv(t)
	importRows(t, e, ModeNewer, activeRow("1", 10, daysAgo(1)))
	if f.calls != 0 {
		t.Fatalf("%d calls", f.calls)
	}
	plain := activeRow("2", 10, daysAgo(1))
	f.AccountRows = []plugin.ParsedEntry{achRow(10, daysAgo(1)), plain}
	e.submitAccount("books-csv", "someone", ModeNewer)
	// 5 requests a minute: two rows and one achievement request, 12 s each
	if r := e.report(); r.ETA != 36*time.Second {
		t.Fatalf("eta = %v", r.ETA)
	}
}
