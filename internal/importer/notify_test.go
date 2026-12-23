package importer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/allister/allister/internal/plugin"
)

// notes records the runner's notifications as "title | message" (user 1)
// or "u<id> title | message" (any other user).
type notes struct {
	mu  sync.Mutex
	got []string
}

func (n *notes) notify(userID int64, title, message string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if userID != 1 {
		title = fmt.Sprintf("u%d %s", userID, title)
	}
	n.got = append(n.got, title+" | "+message)
}

func (n *notes) take() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := n.got
	n.got = nil
	return out
}

// notifyEnv is a genEnv whose runner notifies into the returned notes.
func notifyEnv(t *testing.T) (*genEnv, *notes) {
	t.Helper()
	e := newGenEnv(t)
	n := &notes{}
	e.im.d.Notify = n.notify
	return e, n
}

func TestImportFinishedNotifies(t *testing.T) {
	e, n := notifyEnv(t)
	e.bookImp.Result = plugin.ParseResult{Entries: []plugin.ParsedEntry{
		bookEntry("1", "One", plugin.Completed, 300),
		bookEntry("2", "Two", plugin.Completed, 300),
		{Kind: "comic", Title: "Other", ExternalIDs: map[string]string{"isbn": "3"}},
	}}
	id := e.submit("book", "books-csv")
	if got := n.take(); len(got) != 0 {
		t.Fatalf("submit notified %v", got)
	}
	if err := e.run("book", id); err != nil {
		t.Fatal(err)
	}
	want := "Import finished | Books: Imported 2, skipped 1, failed 0"
	if got := n.take(); fmt.Sprint(got) != "["+want+"]" {
		t.Fatalf("got %q, want %q", got, want)
	}
	// a finished import's job running again says nothing
	if err := e.run("book", id); err != nil {
		t.Fatal(err)
	}
	if got := n.take(); len(got) != 0 {
		t.Fatalf("re-run notified %v", got)
	}
}

func TestImportFailedNotifiesReason(t *testing.T) {
	e, n := notifyEnv(t)
	e.bookImp.Result = plugin.ParseResult{Entries: []plugin.ParsedEntry{bookEntry("1", "One", plugin.Planned, 0)}}
	id := e.submit("book", "books-csv")
	e.bookPlugin.Sources = map[string]plugin.Source{}
	if err := e.run("book", id); err != nil {
		t.Fatal(err)
	}
	want := "Import failed | Books: Stopped: the importer's source is no longer provided by its plugin"
	if got := n.take(); fmt.Sprint(got) != "["+want+"]" {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// An import whose job the queue gave up on is failed by reconcile, which
// notifies once.
func TestStalledImportNotifiesOnce(t *testing.T) {
	e, n := notifyEnv(t)
	e.bookImp.Result = plugin.ParseResult{Entries: []plugin.ParsedEntry{bookEntry("1", "One", plugin.Planned, 0)}}
	e.submit("book", "books-csv")
	if _, err := e.dbh.Exec(`UPDATE jobs SET state='failed', last_error='source down' WHERE kind=?`, KindRun); err != nil {
		t.Fatal(err)
	}
	if err := e.im.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := "Import failed | Books: Stopped: source down"
	if got := n.take(); fmt.Sprint(got) != "["+want+"]" {
		t.Fatalf("got %q, want %q", got, want)
	}
	e.report() // reconciles again
	if got := n.take(); len(got) != 0 {
		t.Fatalf("notified twice: %v", got)
	}
}

// A submit reconciles in its transaction: the stalled import's
// notification is sent once the transaction commits.
func TestSubmitReconcileNotifies(t *testing.T) {
	e, n := notifyEnv(t)
	e.bookImp.Result = plugin.ParseResult{Entries: []plugin.ParsedEntry{bookEntry("1", "One", plugin.Planned, 0)}}
	e.submit("book", "books-csv")
	if _, err := e.dbh.Exec(`UPDATE jobs SET state='failed', last_error='source down' WHERE kind=?`, KindRun); err != nil {
		t.Fatal(err)
	}
	e.submit("book", "books-csv")
	want := "Import failed | Books: Stopped: source down"
	if got := n.take(); fmt.Sprint(got) != "["+want+"]" {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestCancelledOrPausedImportDoesNotNotify(t *testing.T) {
	e, n := notifyEnv(t)
	e.bookImp.Result = plugin.ParseResult{Entries: []plugin.ParsedEntry{bookEntry("1", "One", plugin.Planned, 0)}}
	id := e.submit("book", "books-csv")
	if err := e.reg.For(1).SetEnabled(context.Background(), "book", false); err != nil {
		t.Fatal(err)
	}
	if err := e.run("book", id); err == nil {
		t.Fatal("a disabled plugin's import did not pause")
	}
	if err := e.im.Cancel(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if err := e.run("book", id); err != nil {
		t.Fatal(err)
	}
	e.report()
	if got := n.take(); len(got) != 0 {
		t.Fatalf("notified %v", got)
	}
}

func TestEnqueueFailureNotifies(t *testing.T) {
	e, n := notifyEnv(t)
	e.bookImp.Result = plugin.ParseResult{Entries: []plugin.ParsedEntry{bookEntry("1", "One", plugin.Planned, 0)}}
	e.q.err = errors.New("queue full")
	if _, err := e.im.Submit(context.Background(), 1, "book", "books-csv", "f.csv", strings.NewReader("x")); err == nil {
		t.Fatal("submit did not fail")
	}
	want := "Import failed | Books: Stopped: could not queue the job: queue full"
	if got := n.take(); fmt.Sprint(got) != "["+want+"]" {
		t.Fatalf("got %q, want %q", got, want)
	}
	if r := e.report(); r.State != "failed" || r.Note != "Stopped: could not queue the job: queue full" {
		t.Fatalf("report: %+v", r)
	}
}

// An import that imported, updated and failed nothing (every row skipped)
// finishes quietly.
func TestImportWithNothingDoneIsQuiet(t *testing.T) {
	e, n := notifyEnv(t)
	e.bookImp.Result = plugin.ParseResult{Entries: []plugin.ParsedEntry{bookEntry("1", "One", plugin.Planned, 0)}}
	id := e.submit("book", "books-csv")
	if err := e.run("book", id); err != nil {
		t.Fatal(err)
	}
	n.take()
	// the same row again: already in the list, skipped
	id = e.submit("book", "books-csv")
	if err := e.run("book", id); err != nil {
		t.Fatal(err)
	}
	if r := e.report(); r.State != "done" || r.Skipped != 1 {
		t.Fatalf("report: %+v", r)
	}
	if got := n.take(); len(got) != 0 {
		t.Fatalf("notified %q", got)
	}
}

// SubmitFailed reports a scheduled round that could not start; one whose
// account had nothing to import stays quiet.
func TestSubmitFailedNotifies(t *testing.T) {
	e, n := notifyEnv(t)
	e.im.SubmitFailed(1, "book", &NoRowsError{What: "books"})
	e.im.SubmitFailed(1, "book", fmt.Errorf("round: %w", &ActiveError{ID: 1}))
	e.im.SubmitFailed(1, "book", fmt.Errorf("import: %w", plugin.ErrUnavailable))
	e.im.SubmitFailed(1, "book", &BadFileError{Reason: "no such user"})
	got := n.take()
	if len(got) != 2 || !strings.HasPrefix(got[0], "Import failed | Books: import: ") ||
		got[1] != "Import failed | Books: no such user" {
		t.Fatalf("got %q", got)
	}
}

// A scheduled round whose job cannot be queued is notified once, by the
// submit; SubmitFailed stays quiet for that error.
func TestSubmitEnqueueFailureNotifiesOnce(t *testing.T) {
	e, n := notifyEnv(t)
	e.bookImp.AccountRows = []plugin.ParsedEntry{bookEntry("1", "One", plugin.Planned, 0)}
	e.q.err = errors.New("queue down")
	_, err := e.im.SubmitAccount(context.Background(), 1, "book", "books-csv", "me", "")
	if err == nil {
		t.Fatal("expected an error")
	}
	e.im.SubmitFailed(1, "book", err)
	if got := n.take(); len(got) != 1 {
		t.Fatalf("notifications = %q, want exactly one", got)
	}
}

func TestNoNotifyHookIsFine(t *testing.T) {
	e := newGenEnv(t)
	e.bookImp.Result = plugin.ParseResult{Entries: []plugin.ParsedEntry{bookEntry("1", "One", plugin.Planned, 0)}}
	id := e.submit("book", "books-csv")
	if err := e.run("book", id); err != nil {
		t.Fatal(err)
	}
	e.im.SubmitFailed(1, "book", errors.New("x"))
}
