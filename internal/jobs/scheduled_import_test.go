package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/allister/allister/internal/settings"
)

type fakeImports struct {
	calls []struct{ plugin, importer, account, mode string }
	users []int64
	err   error
}

func (f *fakeImports) SubmitAccount(ctx context.Context, userID int64, pluginID, importerID, account, mode string) (int64, error) {
	f.calls = append(f.calls, struct{ plugin, importer, account, mode string }{pluginID, importerID, account, mode})
	f.users = append(f.users, userID)
	return 1, f.err
}

type fakeScheduleQueue struct {
	next []struct {
		kind string
		at   time.Time
	}
}

func (f *fakeScheduleQueue) EnqueueAt(ctx context.Context, kind string, payload any, at time.Time) error {
	f.next = append(f.next, struct {
		kind string
		at   time.Time
	}{kind, at})
	return nil
}

// TestScheduledImportRunsAndReschedules: the job imports the stored account
// with the stored mode and schedules the next round; off or empty accounts
// end the chain.
func TestScheduledImportRunsAndReschedules(t *testing.T) {
	d := openDB(t)
	root := settings.New(d)
	st := root.For(1)
	ctx := context.Background()
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	imports, q := &fakeImports{}, &fakeScheduleQueue{}
	h := ScheduledImport(ScheduledImportDeps{Imports: imports, Settings: root, Queue: q, Now: func() time.Time { return now },
		Logf: func(string, ...any) {}})
	payload, _ := json.Marshal(ScheduledImportPayload{UserID: 1, PluginID: "anime", ImporterID: "anilist-user"})

	// nothing stored yet: no run, no next round
	if err := h(ctx, payload); err != nil || len(imports.calls) != 0 || len(q.next) != 0 {
		t.Fatalf("%v %d %d", err, len(imports.calls), len(q.next))
	}
	if err := st.SetImportAccount(ctx, "anime", "anilist-user", "someone"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetImportMode(ctx, "anime", "anilist-user", "newer"); err != nil {
		t.Fatal(err)
	}
	// an account without a schedule does not run either
	if err := h(ctx, payload); err != nil || len(imports.calls) != 0 {
		t.Fatalf("%v %d", err, len(imports.calls))
	}
	if err := st.SetImportSchedule(ctx, "anime", "anilist-user", "daily"); err != nil {
		t.Fatal(err)
	}
	if err := h(ctx, payload); err != nil {
		t.Fatal(err)
	}
	if len(imports.calls) != 1 || imports.calls[0].account != "someone" || imports.calls[0].mode != "newer" ||
		imports.calls[0].plugin != "anime" || imports.calls[0].importer != "anilist-user" {
		t.Fatalf("%+v", imports.calls)
	}
	if len(q.next) != 1 || q.next[0].kind != KindScheduledImport || !q.next[0].at.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("%+v", q.next)
	}
	// weekly
	if err := st.SetImportSchedule(ctx, "anime", "anilist-user", "weekly"); err != nil {
		t.Fatal(err)
	}
	_ = h(ctx, payload)
	if len(q.next) != 2 || !q.next[1].at.Equal(now.Add(7*24*time.Hour)) {
		t.Fatalf("%+v", q.next)
	}
	// a failing round still schedules the next one
	imports.err = errors.New("another import is still active")
	if err := h(ctx, payload); err != nil {
		t.Fatal(err)
	}
	if len(q.next) != 3 {
		t.Fatalf("no next round after a failed one: %+v", q.next)
	}
	// off ends the chain
	if err := st.SetImportSchedule(ctx, "anime", "anilist-user", "off"); err != nil {
		t.Fatal(err)
	}
	before := len(imports.calls)
	if err := h(ctx, payload); err != nil || len(imports.calls) != before || len(q.next) != 3 {
		t.Fatalf("%v %d %d", err, len(imports.calls), len(q.next))
	}
}

// TestScheduledImportReportsFailedRounds: a round that cannot start goes to
// the Failed hook with its plugin; a round that starts does not.
func TestScheduledImportReportsFailedRounds(t *testing.T) {
	d := openDB(t)
	root := settings.New(d)
	st := root.For(1)
	ctx := context.Background()
	imports := &fakeImports{}
	var failed []string
	h := ScheduledImport(ScheduledImportDeps{Imports: imports, Settings: root, Queue: &fakeScheduleQueue{},
		Logf: func(string, ...any) {}, Failed: func(userID int64, pluginID string, err error) {
			failed = append(failed, fmt.Sprintf("u%d %s: %s", userID, pluginID, err.Error()))
		}})
	payload, _ := json.Marshal(ScheduledImportPayload{UserID: 1, PluginID: "p", ImporterID: "acc"})
	for _, set := range []func() error{
		func() error { return st.SetImportAccount(ctx, "p", "acc", "someone") },
		func() error { return st.SetImportSchedule(ctx, "p", "acc", "daily") },
	} {
		if err := set(); err != nil {
			t.Fatal(err)
		}
	}
	if err := h(ctx, payload); err != nil || len(failed) != 0 {
		t.Fatalf("%v %v", err, failed)
	}
	imports.err = errors.New("source down")
	if err := h(ctx, payload); err != nil || len(failed) != 1 || failed[0] != "u1 p: source down" {
		t.Fatalf("%v %v", err, failed)
	}
}

// TestScheduledImportSubmitsForPayloadUser: a round imports into the
// payload's user with that user's stored account, and a failed round is
// reported for that user.
func TestScheduledImportSubmitsForPayloadUser(t *testing.T) {
	d := openDB(t)
	if _, err := d.Exec(`INSERT INTO users(id, created_at) VALUES (2, '2026-12-03T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	root := settings.New(d)
	st := root.For(2)
	ctx := context.Background()
	for _, set := range []func() error{
		func() error { return st.SetImportAccount(ctx, "p", "acc", "two") },
		func() error { return st.SetImportSchedule(ctx, "p", "acc", "daily") },
	} {
		if err := set(); err != nil {
			t.Fatal(err)
		}
	}
	imports := &fakeImports{err: errors.New("source down")}
	var failed []int64
	h := ScheduledImport(ScheduledImportDeps{Imports: imports, Settings: root, Queue: &fakeScheduleQueue{},
		Logf: func(string, ...any) {}, Failed: func(userID int64, _ string, _ error) { failed = append(failed, userID) }})
	payload, _ := json.Marshal(ScheduledImportPayload{UserID: 2, PluginID: "p", ImporterID: "acc"})
	if err := h(ctx, payload); err != nil {
		t.Fatal(err)
	}
	if len(imports.users) != 1 || imports.users[0] != 2 || imports.calls[0].account != "two" {
		t.Fatalf("submitted %v %+v", imports.users, imports.calls)
	}
	if len(failed) != 1 || failed[0] != 2 {
		t.Fatalf("failed reported for %v", failed)
	}
}
