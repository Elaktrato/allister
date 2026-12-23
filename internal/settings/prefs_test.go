package settings

import (
	"bytes"
	"context"
	"log"
	"path/filepath"
	"strings"
	"testing"

	"github.com/allister/allister/internal/db"
)

// TestImportOptionsRoundTrip: an importer's mode, account and schedule are
// stored per plugin and importer, under plugin.<id>.import.<importer>.*,
// and never leak to another importer or plugin.
func TestImportOptionsRoundTrip(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	if s.ImportMode(ctx, "manga", "anilist-user") != "" || s.ImportAccount(ctx, "manga", "anilist-user") != "" ||
		s.ImportSchedule(ctx, "manga", "anilist-user") != "" {
		t.Fatal("unset import options are not empty")
	}
	for _, err := range []error{
		s.SetImportMode(ctx, "manga", "anilist-user", "newer"),
		s.SetImportAccount(ctx, "manga", "anilist-user", "someone"),
		s.SetImportSchedule(ctx, "manga", "anilist-user", "weekly"),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := s.ImportMode(ctx, "manga", "anilist-user"); got != "newer" {
		t.Errorf("mode = %q", got)
	}
	if got := s.ImportAccount(ctx, "manga", "anilist-user"); got != "someone" {
		t.Errorf("account = %q", got)
	}
	if got := s.ImportSchedule(ctx, "manga", "anilist-user"); got != "weekly" {
		t.Errorf("schedule = %q", got)
	}
	if v, ok, _ := s.Get(ctx, "plugin.manga.import.anilist-user.account"); !ok || v != "someone" {
		t.Errorf("stored under %q: %q %v", "plugin.manga.import.anilist-user.account", v, ok)
	}
	if s.ImportMode(ctx, "anime", "anilist-user") != "" || s.ImportAccount(ctx, "manga", "mal-xml") != "" {
		t.Error("an import option leaked to another plugin or importer")
	}
}

// TestHomeListOptions: the home view is "cards" unless "table" or "cards"
// is stored; the home status is whatever was stored, "" for none.
func TestHomeListOptions(t *testing.T) {
	s, exec := newStore(t)
	ctx := context.Background()
	if got := s.HomeView(ctx, "anime"); got != "cards" {
		t.Errorf("unset view = %q", got)
	}
	if got := s.HomeStatuses(ctx, "anime"); got != "" {
		t.Errorf("unset statuses = %q", got)
	}
	if err := s.SetHomeView(ctx, "anime", "table"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetHomeStatuses(ctx, "anime", "active"); err != nil {
		t.Fatal(err)
	}
	if got := s.HomeView(ctx, "anime"); got != "table" {
		t.Errorf("view = %q", got)
	}
	if got := s.HomeStatuses(ctx, "anime"); got != "active" {
		t.Errorf("statuses = %q", got)
	}
	if s.HomeView(ctx, "book") != "cards" || s.HomeStatuses(ctx, "book") != "" {
		t.Error("home options leaked to another plugin")
	}
	exec(`UPDATE settings SET value = 'grid' WHERE key = 'u.1.plugin.anime.home.view'`)
	if got := s.HomeView(ctx, "anime"); got != "cards" {
		t.Errorf("unknown stored view = %q, want cards", got)
	}
}

func TestStoredListPaging(t *testing.T) {
	s, exec := newStore(t)
	ctx := context.Background()
	if got, err := s.StoredListPaging(ctx); got != "" || err != nil {
		t.Errorf("unset = %q %v", got, err)
	}
	if err := s.SetListPaging(ctx, ListPagingPages); err != nil {
		t.Fatal(err)
	}
	if got, err := s.StoredListPaging(ctx); got != ListPagingPages || err != nil {
		t.Errorf("stored = %q %v", got, err)
	}
	if err := s.SetListPaging(ctx, "endless"); err == nil {
		t.Error("an unknown paging was stored")
	}
	exec(`UPDATE settings SET value = 'endless' WHERE key = 'u.1.` + KeyListPaging + `'`)
	if got, err := s.StoredListPaging(ctx); got != "" || err != nil {
		t.Errorf("stored non-mode = %q %v, want empty", got, err)
	}
	if got := s.ListPaging(ctx); got != ListPagingScroll {
		t.Errorf("ListPaging with a non-mode stored = %q", got)
	}
}

// TestPreferenceReadsFallBackOnErrors: with the database gone, every
// preference read logs and answers its default instead of failing the page.
func TestPreferenceReadsFallBackOnErrors(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	s := New(d).For(1)
	d.Close()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	ctx := context.Background()
	if s.ImportMode(ctx, "a", "i") != "" || s.ImportAccount(ctx, "a", "i") != "" || s.ImportSchedule(ctx, "a", "i") != "" {
		t.Error("import options on a closed database are not empty")
	}
	if s.HomeView(ctx, "a") != "cards" || s.HomeStatuses(ctx, "a") != "" {
		t.Error("home options on a closed database are not the defaults")
	}
	if got := s.ListPaging(ctx); got != ListPagingScroll {
		t.Errorf("ListPaging = %q", got)
	}
	if _, err := s.StoredListPaging(ctx); err == nil {
		t.Error("StoredListPaging hid the error")
	}
	for _, want := range []string{"import mode a/i", "import account a/i", "import schedule a/i", "home.view", "home.statuses"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("log does not mention %q:\n%s", want, buf.String())
		}
	}
}
