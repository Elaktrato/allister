package importer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/allister/allister/internal/jobs"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
)

// addUser inserts user id and returns that user's library view.
func addUser(t *testing.T, e *genEnv, id int64) *library.Library {
	t.Helper()
	if _, err := e.dbh.Exec(`INSERT INTO users(id, created_at) VALUES (?, '2026-12-03T00:00:00Z')`, id); err != nil {
		t.Fatal(err)
	}
	return e.store.For(id)
}

func (e *genEnv) submitAs(userID int64) int64 {
	e.t.Helper()
	id, err := e.im.Submit(context.Background(), userID, "book", "books-csv", "file.csv", strings.NewReader("x"))
	if err != nil {
		e.t.Fatalf("submit as %d: %v", userID, err)
	}
	return id
}

func (e *genEnv) runAs(userID int64, id int64) error {
	payload, _ := json.Marshal(Payload{UserID: userID, ImportID: id, PluginID: "book"})
	return e.im.Handler()(context.Background(), payload)
}

func (e *genEnv) importState(id int64) string {
	e.t.Helper()
	var s string
	if err := e.dbh.QueryRow(`SELECT state FROM imports WHERE id=?`, id).Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

// TestImportsArePerUser: one active import per user; a user reads,
// resumes and cancels only their own imports, and a report of another
// user's import (with its rows) is not found.
func TestImportsArePerUser(t *testing.T) {
	e := newGenEnv(t)
	addUser(t, e, 2)
	ctx := context.Background()
	e.bookImp.Result = plugin.ParseResult{Entries: []plugin.ParsedEntry{bookEntry("1", "One", plugin.Active, 10)}}
	id1 := e.submitAs(1)
	id2, err := e.im.Submit(ctx, 2, "book", "books-csv", "two.csv", strings.NewReader("x"))
	if err != nil {
		t.Fatalf("user 2 blocked by user 1's import: %v", err)
	}
	if j := e.q.ofKind(KindRun); len(j) != 2 || j[1].Payload.(Payload) != (Payload{UserID: 2, ImportID: id2, PluginID: "book"}) {
		t.Fatalf("jobs: %+v", e.q.jobs)
	}
	var owner int64
	if err := e.dbh.QueryRow(`SELECT user_id FROM imports WHERE id=?`, id2).Scan(&owner); err != nil || owner != 2 {
		t.Fatalf("import %d owner %d %v", id2, owner, err)
	}
	// each user is still limited to one active import
	for uid, want := range map[int64]int64{1: id1, 2: id2} {
		var active *ActiveError
		if _, err := e.im.Submit(ctx, uid, "book", "books-csv", "again.csv", strings.NewReader("x")); !errors.As(err, &active) || active.ID != want {
			t.Errorf("user %d second submit: %v", uid, err)
		}
	}
	for uid, want := range map[int64]int64{1: id1, 2: id2} {
		if r, err := e.im.Latest(ctx, uid); err != nil || r == nil || r.ID != want {
			t.Errorf("latest of %d: %+v %v", uid, r, err)
		}
	}
	if r, err := e.im.Report(ctx, 2, id1); r != nil || err != nil {
		t.Errorf("user 2 reads user 1's import: %+v %v", r, err)
	}
	if r, err := e.im.Report(ctx, 1, id2); r != nil || err != nil {
		t.Errorf("user 1 reads user 2's import: %+v %v", r, err)
	}
	// user 2 cancels only their own
	if err := e.im.Cancel(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if e.importState(id2) != stateCancelled || e.importState(id1) != statePending {
		t.Fatalf("after user 2's cancel: %s %s", e.importState(id1), e.importState(id2))
	}
	// user 1 cannot resume user 2's cancelled import: theirs is still active
	if _, err := e.im.Resume(ctx, 1); !errors.Is(err, ErrActive) {
		t.Fatalf("user 1 resume: %v", err)
	}
	if err := e.im.Cancel(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if got, err := e.im.Resume(ctx, 1); err != nil || got != id1 {
		t.Fatalf("user 1 resumes %d %v, want %d", got, err, id1)
	}
	if e.importState(id2) != stateCancelled {
		t.Fatalf("user 1's resume touched user 2's import: %s", e.importState(id2))
	}
	if got, err := e.im.Resume(ctx, 2); err != nil || got != id2 {
		t.Fatalf("user 2 resumes %d %v, want %d", got, err, id2)
	}
	// both run side by side, each into its own library
	if err := e.runAs(2, id2); err != nil {
		t.Fatal(err)
	}
	if e.importState(id2) != stateDone || e.importState(id1) != statePending {
		t.Fatalf("after user 2's run: %s %s", e.importState(id1), e.importState(id2))
	}
	if it, _ := e.lib.ItemByExternalID(ctx, "book", "book", "isbn", "1"); it != nil {
		t.Fatalf("user 2's import saved into user 1: %+v", it)
	}
	if err := e.runAs(1, id1); err != nil {
		t.Fatal(err)
	}
	e.item("book", "book", "isbn", "1")
}

// TestImportSavesIntoItsOwner: a row whose item user 1 already has becomes
// a new item of user 2, and user 1's item and entry stay as they were.
func TestImportSavesIntoItsOwner(t *testing.T) {
	e := newGenEnv(t)
	u2 := addUser(t, e, 2)
	ctx := context.Background()
	d := book("1", 0)
	d.ExternalIDs = map[string]string{"isbn": "1"}
	pre, err := e.lib.AddToList(ctx, "book", "book", d, library.Entry{Status: library.Completed}, library.WithSyncState("done"))
	if err != nil {
		t.Fatal(err)
	}
	e.bookImp.Result = plugin.ParseResult{Entries: []plugin.ParsedEntry{bookEntry("1", "One", plugin.Active, 10)}}
	id := e.submitAs(2)
	if err := e.runAs(2, id); err != nil {
		t.Fatal(err)
	}
	it, err := u2.ItemByExternalID(ctx, "book", "book", "isbn", "1")
	if err != nil || it == nil || it.ID == pre {
		t.Fatalf("user 2's item: %+v %v (user 1's is %d)", it, err, pre)
	}
	if en, err := u2.Entry(ctx, it.ID); err != nil || en == nil || en.Status != library.Active || en.Progress["pages"] != 10 {
		t.Fatalf("user 2's entry: %+v %v", en, err)
	}
	if en, err := e.lib.Entry(ctx, pre); err != nil || en == nil || en.Status != library.Completed {
		t.Fatalf("user 1's entry changed: %+v %v", en, err)
	}
	rep, err := e.im.Report(ctx, 2, id)
	if err != nil || rep == nil || rep.Imported != 1 || rep.Skipped != 0 {
		t.Fatalf("report: %+v %v", rep, err)
	}
	syncs := e.q.ofKind(jobs.KindSyncItem)
	if len(syncs) != 1 || syncs[0].Payload.(jobs.SyncPayload) != (jobs.SyncPayload{UserID: 2, ItemID: it.ID, PluginID: "book"}) {
		t.Fatalf("sync jobs: %+v", syncs)
	}
}

// TestImportJobOwnerMismatchIsPermanent: a job whose payload names another
// user than the import's owner ends permanently and saves nothing.
func TestImportJobOwnerMismatchIsPermanent(t *testing.T) {
	e := newGenEnv(t)
	u2 := addUser(t, e, 2)
	ctx := context.Background()
	e.bookImp.Result = plugin.ParseResult{Entries: []plugin.ParsedEntry{bookEntry("1", "One", plugin.Active, 10)}}
	id := e.submitAs(2)
	if err := e.runAs(1, id); !errors.Is(err, jobs.ErrPermanent) {
		t.Fatalf("run as user 1: %v", err)
	}
	for _, lib := range []*library.Library{e.lib, u2} {
		if it, _ := lib.ItemByExternalID(ctx, "book", "book", "isbn", "1"); it != nil {
			t.Fatalf("saved %+v", it)
		}
	}
	if len(e.bookSrc.Looked()) != 0 {
		t.Fatalf("the source was asked: %v", e.bookSrc.Looked())
	}
	if rep, _ := e.im.Report(ctx, 2, id); rep == nil || rep.State != statePending || rep.Remaining != 1 {
		t.Fatalf("import changed: %+v", rep)
	}
	// an import that is gone has nothing left to do
	if err := e.runAs(1, id+100); err != nil {
		t.Fatalf("gone import: %v", err)
	}
}

// TestReconcileAcrossUsers: stalled imports of every user are failed with
// the usual note, and each failure is told to its own user.
func TestReconcileAcrossUsers(t *testing.T) {
	e, n := notifyEnv(t)
	addUser(t, e, 2)
	ctx := context.Background()
	e.bookImp.Result = plugin.ParseResult{Entries: []plugin.ParsedEntry{bookEntry("1", "One", plugin.Active, 10)}}
	id1, id2 := e.submitAs(1), e.submitAs(2)
	if _, err := e.dbh.Exec(`DELETE FROM jobs`); err != nil {
		t.Fatal(err)
	}
	if err := e.im.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	for uid, id := range map[int64]int64{1: id1, 2: id2} {
		rep, err := e.im.Report(ctx, uid, id)
		if err != nil || rep == nil || rep.State != stateFailed || rep.Note != "Stopped: the import job is no longer queued" {
			t.Errorf("user %d: %+v %v", uid, rep, err)
		}
	}
	got := fmt.Sprint(n.take())
	if want := "[Import failed | Books: Stopped: the import job is no longer queued u2 Import failed | Books: Stopped: the import job is no longer queued]"; got != want {
		t.Fatalf("notified %s, want %s", got, want)
	}
}

// TestSubmitFailedTellsItsUser: a scheduled round that could not start is
// told to the user whose round it was.
func TestSubmitFailedTellsItsUser(t *testing.T) {
	e, n := notifyEnv(t)
	e.im.SubmitFailed(2, "book", errors.New("source down"))
	if got := fmt.Sprint(n.take()); got != "[u2 Import failed | Books: source down]" {
		t.Fatalf("notified %s", got)
	}
}

// stores keeps user 1's plugin switches in e.enabled and every other
// user's in a store of their own.
func (e *genEnv) stores() func(int64) plugin.EnabledStore {
	var mu sync.Mutex
	others := map[int64]*plugintest.MemEnabled{}
	return func(id int64) plugin.EnabledStore {
		if id == 1 {
			return e.enabled
		}
		mu.Lock()
		defer mu.Unlock()
		if others[id] == nil {
			others[id] = plugintest.NewMemEnabled()
		}
		return others[id]
	}
}

// TestImportFollowsItsUsersSwitch: a plugin user 1 switched off refuses
// user 1's imports and pauses their running one; user 2's runs to done.
func TestImportFollowsItsUsersSwitch(t *testing.T) {
	e := newGenEnv(t)
	addUser(t, e, 2)
	ctx := context.Background()
	if err := e.reg.For(1).SetEnabled(ctx, "book", false); err != nil {
		t.Fatal(err)
	}
	e.bookImp.Result = plugin.ParseResult{Entries: []plugin.ParsedEntry{bookEntry("1", "One", plugin.Active, 10)}}
	if _, err := e.im.Submit(ctx, 1, "book", "books-csv", "one.csv", strings.NewReader("x")); !errors.Is(err, ErrUnknownImporter) {
		t.Fatalf("user 1's submit with the plugin off: %v", err)
	}
	id2, err := e.im.Submit(ctx, 2, "book", "books-csv", "two.csv", strings.NewReader("x"))
	if err != nil {
		t.Fatalf("user 2's submit: %v", err)
	}
	payload, _ := json.Marshal(Payload{UserID: 2, ImportID: id2, PluginID: "book"})
	if err := e.im.Handler()(ctx, payload); err != nil {
		t.Fatalf("user 2's import: %v", err)
	}
	if s := e.importState(id2); s != stateDone {
		t.Fatalf("user 2's import is %q", s)
	}
}
