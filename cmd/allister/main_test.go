package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allister/allister/internal/appearance"
	"github.com/allister/allister/internal/auth"
	"github.com/allister/allister/internal/autobackup"
	"github.com/allister/allister/internal/backup"
	"github.com/allister/allister/internal/config"
	"github.com/allister/allister/internal/db"
	"github.com/allister/allister/internal/jobs"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/notify"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
	"github.com/allister/allister/internal/plugins/anime"
	"github.com/allister/allister/internal/plugins/book"
	"github.com/allister/allister/internal/plugins/game"
	"github.com/allister/allister/internal/plugins/manga"
	"github.com/allister/allister/internal/plugins/movie"
	"github.com/allister/allister/internal/plugins/tv"
	"github.com/allister/allister/internal/settings"
	"github.com/allister/allister/internal/web"
)

func TestServeDrainsInFlightRequestsOnShutdown(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		w.Write([]byte("done"))
	})}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- serveListener(ctx, srv, ln, 5*time.Second) }()

	body := make(chan string, 1)
	go func() {
		resp, err := http.Get("http://" + ln.Addr().String())
		if err != nil {
			body <- "error: " + err.Error()
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		body <- string(b)
	}()
	<-started
	cancel()
	select {
	case err := <-served:
		t.Fatalf("serve returned (%v) while a request was in flight", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("serve = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not return after the request finished")
	}
	if got := <-body; got != "done" {
		t.Fatalf("response %q", got)
	}
}

func TestServeReturnsListenError(t *testing.T) {
	srv := &http.Server{Addr: "256.0.0.1:bad"}
	if err := serve(context.Background(), srv, time.Second); err == nil {
		t.Fatal("expected listen error")
	}
}

// TestSyncJobsWiresAllInstalledPlugins: every installed plugin (enabled or
// not, with or without sources: a manual item may still hold a remote cover)
// gets the generic sync job carrying its own plugin id.
func TestSyncJobsWiresAllInstalledPlugins(t *testing.T) {
	reg := plugin.NewRegistry(plugin.OneStore(plugintest.NewMemEnabled()))
	noSources := plugintest.BookPlugin(plugintest.WithID("nosrc"), plugintest.WithDefaultEnabled(false))
	noSources.M.Sources, noSources.Sources = nil, nil
	noSources.M.Importers, noSources.Importers = nil, nil
	for _, p := range []plugin.Plugin{anime.New(anime.Options{}), plugintest.BookPlugin(), plugintest.TVPlugin(), noSources} {
		if err := reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	got := syncJobs(reg)
	if len(got) != 4 {
		t.Fatalf("sync jobs for %d plugins: %v", len(got), got)
	}
	for i, id := range []string{"anime", "book", "tv", "nosrc"} {
		job := got[id]
		if job == nil {
			t.Fatalf("no sync job for %s", id)
		}
		if kind, payload := job(3, int64(i+7)); kind != jobs.KindSyncItem || payload != (jobs.SyncPayload{UserID: 3, ItemID: int64(i + 7), PluginID: id}) {
			t.Fatalf("%s: got %q %+v", id, kind, payload)
		}
	}
}

// TestPluginGateIsPerUser: the queue's gate reads the job's user's own
// plugin switches (else the manifest default), so one user's switch never
// holds or runs another user's jobs. A plugin that is not installed is never
// allowed.
func TestPluginGateIsPerUser(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(`INSERT INTO users(id, created_at) VALUES (2, '2026-12-03T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st := settings.New(d)
	reg := plugin.NewRegistry(func(id int64) plugin.EnabledStore { return st.For(id) })
	off := plugintest.BookPlugin(plugintest.WithID("off"), plugintest.WithDefaultEnabled(false))
	for _, p := range []plugin.Plugin{plugintest.BookPlugin(), off} {
		if err := reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	gate := pluginGate(reg)
	check := func(stage string, want map[int64]map[string]bool) {
		t.Helper()
		for user, ids := range want {
			for id, w := range ids {
				if got := gate(user, id); got != w {
					t.Errorf("%s: gate(%d, %q) = %v, want %v", stage, user, id, got, w)
				}
			}
		}
	}
	check("defaults", map[int64]map[string]bool{
		0: {"book": false},
		1: {"book": true, "off": false, "nope": false},
		2: {"book": true, "off": false, "nope": false},
	})
	if err := st.For(1).SetEnabled(ctx, "book", false); err != nil {
		t.Fatal(err)
	}
	if err := st.For(2).SetEnabled(ctx, "off", true); err != nil {
		t.Fatal(err)
	}
	check("switched", map[int64]map[string]bool{
		1: {"book": false, "off": false},
		2: {"book": true, "off": true, "missing": false},
		3: {"book": true, "off": false},
	})
}

func TestRemoveRestoreTempsDeletesOnlyRestoreSpools(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"restore-123.zip", "restore-x.zip", "keep.txt"} {
		if err := os.WriteFile(filepath.Join(tmp, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removeRestoreTemps(dir)
	left, _ := os.ReadDir(tmp)
	if len(left) != 1 || left[0].Name() != "keep.txt" {
		t.Fatalf("left = %v", left)
	}
	removeRestoreTemps(filepath.Join(dir, "missing")) // no tmp dir: no-op
}

func TestRemoveRestoreTempsWithGlobCharactersInDataDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data[1]*")
	tmp := filepath.Join(dir, "tmp")
	if err := os.MkdirAll(filepath.Join(tmp, "restore-dir.zip"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"restore-1.zip", "restore-2.zip.part", "other.zip"} {
		if err := os.WriteFile(filepath.Join(tmp, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removeRestoreTemps(dir)
	var left []string
	ents, _ := os.ReadDir(tmp)
	for _, e := range ents {
		left = append(left, e.Name())
	}
	if len(left) != 3 || left[0] != "other.zip" || left[1] != "restore-2.zip.part" || left[2] != "restore-dir.zip" {
		t.Fatalf("left = %v", left)
	}
}

// TestResolveSourceKeyField: credentials resolve per named field (a single-key
// source uses the field "key"): a stored field beats the environment, an
// empty one falls back, an unknown one is empty, and a lookup failure is
// reported instead of silently falling back.
func TestResolveSourceKeyField(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("settings store unavailable")
	fallback := map[string]map[string]string{
		"igdb": {"client_id": "env-id", "client_secret": "env-secret"},
		"tmdb": {"key": "env-key"},
	}
	cases := []struct {
		name     string
		stored   func(context.Context, string, string) (string, error)
		sourceID string
		field    string
		want     string
		wantErr  error
	}{
		{
			name:     "stored field wins",
			stored:   func(context.Context, string, string) (string, error) { return "stored-id", nil },
			sourceID: "igdb",
			field:    "client_id",
			want:     "stored-id",
		},
		{
			name:     "empty stored field falls back to the environment",
			stored:   func(context.Context, string, string) (string, error) { return "", nil },
			sourceID: "igdb",
			field:    "client_secret",
			want:     "env-secret",
		},
		{
			name:     "a single key falls back to the environment",
			stored:   func(context.Context, string, string) (string, error) { return "", nil },
			sourceID: "tmdb",
			field:    "key",
			want:     "env-key",
		},
		{
			name:     "unknown field falls back to empty",
			stored:   func(context.Context, string, string) (string, error) { return "", nil },
			sourceID: "igdb",
			field:    "nope",
			want:     "",
		},
		{
			name:     "unknown source falls back to empty",
			stored:   func(context.Context, string, string) (string, error) { return "", nil },
			sourceID: "nope",
			field:    "key",
			want:     "",
		},
		{
			name:     "lookup error is returned instead of falling back",
			stored:   func(context.Context, string, string) (string, error) { return "", boom },
			sourceID: "igdb",
			field:    "client_id",
			wantErr:  boom,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := resolveSourceKeyField(ctx, c.stored, fallback, c.sourceID, c.field)
			if got != c.want || !errors.Is(err, c.wantErr) {
				t.Fatalf("resolveSourceKeyField = %q, %v; want %q, %v", got, err, c.want, c.wantErr)
			}
		})
	}
}

// TestGoogleBooksKeyFallback: a stored Google Books key wins over
// GOOGLE_BOOKS_API_KEY; the environment applies when nothing is stored.
func TestGoogleBooksKeyFallback(t *testing.T) {
	t.Setenv("GOOGLE_BOOKS_API_KEY", "env-key")
	fallback := sourceKeyFallback(config.Load())
	ctx := context.Background()
	stored := func(v string) func(context.Context, string, string) (string, error) {
		return func(context.Context, string, string) (string, error) { return v, nil }
	}
	if got, err := resolveSourceKeyField(ctx, stored("stored-key"), fallback, "googlebooks", "key"); err != nil || got != "stored-key" {
		t.Fatalf("stored: %q %v", got, err)
	}
	if got, err := resolveSourceKeyField(ctx, stored(""), fallback, "googlebooks", "key"); err != nil || got != "env-key" {
		t.Fatalf("env: %q %v", got, err)
	}
}

// TestMALClientIDFallback: a stored MyAnimeList Client ID wins over
// MAL_CLIENT_ID; the environment applies when nothing is stored.
func TestMALClientIDFallback(t *testing.T) {
	t.Setenv("MAL_CLIENT_ID", "env-id")
	fallback := sourceKeyFallback(config.Load())
	ctx := context.Background()
	stored := func(v string) func(context.Context, string, string) (string, error) {
		return func(context.Context, string, string) (string, error) { return v, nil }
	}
	if got, err := resolveSourceKeyField(ctx, stored("stored-id"), fallback, "anilist", "mal_client_id"); err != nil || got != "stored-id" {
		t.Fatalf("stored: %q %v", got, err)
	}
	if got, err := resolveSourceKeyField(ctx, stored(""), fallback, "anilist", "mal_client_id"); err != nil || got != "env-id" {
		t.Fatalf("env: %q %v", got, err)
	}
}

// Every shipped kind declares its own repeat labels instead of the core's
// neutral defaults.
func TestShippedKindsDeclareRepeat(t *testing.T) {
	for _, p := range []plugin.Plugin{
		anime.New(anime.Options{}), manga.New(manga.Options{}), book.New(book.Options{}),
		tv.New(tv.Options{}), movie.New(movie.Options{}), game.New(game.Options{}),
	} {
		m := p.Manifest()
		for _, k := range m.Kinds {
			if k.Repeat == nil || k.Repeat.Action == "" || k.Repeat.Marker == "" {
				t.Errorf("%s/%s: no repeat labels", m.ID, k.Key)
			}
		}
	}
}

func TestBackupWriterWritesTheUniversalBackup(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	st := settings.New(database).For(1)
	if err := st.SetTimeZone(ctx, "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	reg := plugin.NewRegistry(plugin.OneStore(st))
	if err := reg.Register(anime.New(anime.Options{})); err != nil {
		t.Fatal(err)
	}
	libStore := library.New(database, reg)
	app := appearance.NewService(st, appearance.NewFontStore(database, t.TempDir()).For(1))
	now := time.Date(2026, 11, 30, 3, 30, 0, 0, time.UTC)
	head := backupHead(t, backupWriter(reg, libStore, settings.New(database), 1, t.TempDir(), app), now)
	if len(head.Plugins) != 1 || head.Plugins[0].ID != "anime" || head.TimeZone != "Europe/Berlin" {
		t.Fatalf("backup head = %+v", head)
	}
}

// backupHead runs write and decodes the head of the backup it wrote.
func backupHead(t *testing.T, write func(context.Context, io.Writer, time.Time) error, now time.Time) backupHeadView {
	t.Helper()
	var buf bytes.Buffer
	if err := write(context.Background(), &buf, now); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	f, err := zr.Open("backup.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var head backupHeadView
	if err := json.NewDecoder(f).Decode(&head); err != nil {
		t.Fatal(err)
	}
	return head
}

type backupHeadView struct {
	Plugins  []backup.PluginVersion `json:"plugins"`
	TimeZone string                 `json:"time_zone"`
	Items    []json.RawMessage      `json:"items"`
}

// The automatic backup writer backs up its user: that user's items and
// General settings, never another user's.
func TestBackupWriterIsTheUsers(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Exec(`INSERT INTO users(id, created_at) VALUES (2, '2026-12-03T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	root := settings.New(database)
	if err := root.For(1).SetTimeZone(ctx, "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	if err := root.For(2).SetTimeZone(ctx, "Asia/Tokyo"); err != nil {
		t.Fatal(err)
	}
	reg := plugin.NewRegistry(plugin.OneStore(root.For(1)))
	if err := reg.Register(plugintest.BookPlugin()); err != nil {
		t.Fatal(err)
	}
	libStore := library.New(database, reg)
	d := plugin.ItemData{ItemSummary: plugin.ItemSummary{Source: "books", ID: "b1", Kind: "book", Titles: []plugin.Title{{Lang: "en", Text: "One's"}}}}
	if _, err := libStore.For(1).AddToList(ctx, "book", "book", d, library.Entry{Status: library.Active}); err != nil {
		t.Fatal(err)
	}
	app := appearance.NewService(root.For(2), appearance.NewFontStore(database, t.TempDir()).For(2))
	head := backupHead(t, backupWriter(reg, libStore, root, 2, t.TempDir(), app), time.Now())
	if head.TimeZone != "Asia/Tokyo" || len(head.Items) != 0 {
		t.Fatalf("user 2's backup: zone %q, %d items", head.TimeZone, len(head.Items))
	}
	if head := backupHead(t, backupWriter(reg, libStore, root, 1, t.TempDir(), app), time.Now()); len(head.Items) != 1 {
		t.Fatalf("user 1's backup has %d items", len(head.Items))
	}
}

// A sync that gave up goes into its payload user's digest.
func TestSyncGiveUpGoesToItsUsersDigest(t *testing.T) {
	var got [][2]int64
	digest := func(userID, itemID int64) { got = append(got, [2]int64{userID, itemID}) }
	payload := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	kind, p2 := jobs.SyncJobFor("book")(2, 20)
	digestGiveUp(digest, kind, payload(p2), true)
	_, p1 := jobs.SyncJobFor("book")(1, 10)
	digestGiveUp(digest, kind, payload(p1), true)
	digestGiveUp(digest, kind, payload(p1), false)                      // not given up after retries
	digestGiveUp(digest, kind, json.RawMessage(`{"item_id":30}`), true) // no user
	if want := [][2]int64{{2, 20}, {1, 10}}; !slices.Equal(got, want) {
		t.Fatalf("digest got %v, want %v", got, want)
	}
}

// TestResetAccessOnStart: ALLISTER_RESET_ACCESS reopens a locked instance on
// every start while it is set, logs it loudly, and reports itself as active.
func TestResetAccessOnStart(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	st := auth.NewStore(d, settings.New(d), func(id int64) auth.SettingsStore { return settings.New(d).For(id) }, time.Now)
	if err := st.EnablePassword(ctx, "a long password"); err != nil {
		t.Fatal(err)
	}
	tok, err := st.CreateSession(ctx, auth.OwnerID, "x")
	if err != nil {
		t.Fatal(err)
	}
	link, err := st.NewProfileLink(ctx, auth.OwnerID)
	if err != nil {
		t.Fatal(err)
	}
	var logged []string
	logf := func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	// unset: nothing changes
	active, err := applyAccessReset(ctx, "", st, logf)
	if err != nil || active {
		t.Fatalf("unset: %v %v", active, err)
	}
	if m, _ := st.Mode(ctx); m != auth.ModePassword || len(logged) != 0 {
		t.Fatalf("unset changed the mode %q or logged %v", m, logged)
	}
	if _, ok := st.ProfileByLink(ctx, link); !ok {
		t.Fatal("unset revoked the profile link")
	}
	if _, err := applyAccessReset(ctx, "maybe", st, logf); err == nil {
		t.Error("a bad value was accepted")
	}
	for _, v := range []string{"1", "true"} {
		logged = nil
		active, err = applyAccessReset(ctx, v, st, logf)
		if err != nil || !active {
			t.Fatalf("%s: %v %v", v, active, err)
		}
		if m, _ := st.Mode(ctx); m != auth.ModeOpen {
			t.Errorf("%s: mode %q", v, m)
		}
		if _, ok, _ := st.Session(ctx, tok); ok {
			t.Errorf("%s: session survived", v)
		}
		if st.Check(ctx, "a long password") {
			t.Errorf("%s: password survived", v)
		}
		if cal, err := st.CalendarToken(ctx, auth.OwnerID); err != nil || cal != "" {
			t.Errorf("%s: calendar token %q %v", v, cal, err)
		}
		if _, ok := st.ProfileByLink(ctx, link); ok {
			t.Errorf("%s: profile link survived", v)
		}
		if len(logged) == 0 || !strings.Contains(strings.Join(logged, "\n"), "ALLISTER_RESET_ACCESS") {
			t.Errorf("%s: not logged: %v", v, logged)
		}
	}
	if active, err := applyAccessReset(ctx, "0", st, logf); err != nil || active {
		t.Errorf("0: %v %v", active, err)
	}
}

// TestAccessDeps: the web layer gets the access store, the trusted proxies
// and whether the reset variable is active, so Settings > Security refuses to
// lock again while it is set.
func TestAccessDeps(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	st := auth.NewStore(d, settings.New(d), func(id int64) auth.SettingsStore { return settings.New(d).For(id) }, time.Now)
	trusted, err := trustedProxies("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	for _, reset := range []bool{true, false} {
		got := accessDeps(web.Deps{DataDir: "kept"}, st, trusted, reset)
		if got.Access != st || len(got.TrustedProxies) != 1 || got.AccessReset != reset || got.DataDir != "kept" {
			t.Errorf("reset %v: %+v", reset, got)
		}
	}
}

func TestTrustedProxiesConfig(t *testing.T) {
	if _, err := trustedProxies("10.0.0.0/8, 192.168.1.1"); err != nil {
		t.Error(err)
	}
	if _, err := trustedProxies("not-an-ip"); err == nil || !strings.Contains(err.Error(), "TRUSTED_PROXIES") {
		t.Errorf("bad value: %v", err)
	}
}

// TestCredentialIsTheContextUsers: a source credential is the stored key of
// the user in ctx, else the environment's; a context without a user reads
// no settings at all and gets only the environment value (fail closed), and
// a store failure for a user is returned, never replaced by the environment.
func TestCredentialIsTheContextUsers(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, id := range []int64{2, 3} {
		if _, err := d.Exec(`INSERT INTO users(id, created_at) VALUES (?, '2026-12-03T00:00:00Z')`, id); err != nil {
			t.Fatal(err)
		}
	}
	root := settings.New(d)
	ctx := context.Background()
	if err := root.For(1).SetSourceKey(ctx, "tmdb", "one"); err != nil {
		t.Fatal(err)
	}
	if err := root.For(2).SetSourceKey(ctx, "tmdb", "two"); err != nil {
		t.Fatal(err)
	}
	if err := root.For(2).SetSourceKeyField(ctx, "igdb", "client_secret", "two-secret"); err != nil {
		t.Fatal(err)
	}
	fallback := map[string]map[string]string{"tmdb": {"key": "env"}, "igdb": {"client_id": "env-id", "client_secret": "env-secret"}}
	cred := userCredential(root, fallback)
	for _, c := range []struct {
		name          string
		ctx           context.Context
		source, field string
		want          string
	}{
		{"user 1", auth.WithUser(ctx, 1), "tmdb", "key", "one"},
		{"user 2", auth.WithUser(ctx, 2), "tmdb", "key", "two"},
		{"user 3 (nothing stored)", auth.WithUser(ctx, 3), "tmdb", "key", "env"},
		{"no user", ctx, "tmdb", "key", "env"},
		{"user 0", auth.WithUser(ctx, 0), "tmdb", "key", "env"},
		{"user 2, own field", auth.WithUser(ctx, 2), "igdb", "client_secret", "two-secret"},
		{"user 2, field per field", auth.WithUser(ctx, 2), "igdb", "client_id", "env-id"},
		{"user 1, other user's field", auth.WithUser(ctx, 1), "igdb", "client_secret", "env-secret"},
	} {
		if got, err := cred(c.ctx, c.source, c.field); err != nil || got != c.want {
			t.Errorf("%s: %s/%s = %q, %v; want %q", c.name, c.source, c.field, got, err, c.want)
		}
	}
	d.Close() // every settings read fails from here
	if got, err := cred(auth.WithUser(ctx, 2), "tmdb", "key"); err == nil || got == "env" {
		t.Errorf("store failure for user 2 = %q, %v; want the error", got, err)
	}
	if got, err := cred(ctx, "tmdb", "key"); err != nil || got != "env" {
		t.Errorf("no user after the store broke = %q, %v; want env without a settings read", got, err)
	}
}

// TestJobUsesItsUsersKey: the queue as run wires it (newQueue) runs each
// job with its payload's user in ctx, so a source call of user 2's job uses
// user 2's stored key, user 1's job user 1's, and a job without a user only
// the environment's.
func TestJobUsesItsUsersKey(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(`INSERT INTO users(id, created_at) VALUES (2, '2026-12-03T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	root := settings.New(d)
	if err := root.For(1).SetSourceKey(ctx, "tmdb", "one"); err != nil {
		t.Fatal(err)
	}
	if err := root.For(2).SetSourceKey(ctx, "tmdb", "two"); err != nil {
		t.Fatal(err)
	}
	cred := userCredential(root, map[string]map[string]string{"tmdb": {"key": "env"}})
	reg := plugin.NewRegistry(func(id int64) plugin.EnabledStore { return root.For(id) })
	q := newQueue(d, reg, 0)
	var got []string
	q.Register("k", func(ctx context.Context, _ json.RawMessage) error {
		k, err := cred(ctx, "tmdb", "key")
		got = append(got, k)
		return err
	})
	for _, p := range []map[string]any{{"user_id": 2}, {"user_id": 1}, {}} {
		if err := q.Enqueue(ctx, "k", p); err != nil {
			t.Fatal(err)
		}
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { q.Run(runCtx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var pending int
		if err := d.QueryRow(`SELECT COUNT(*) FROM jobs WHERE state <> 'done'`).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		if pending == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if fmt.Sprint(got) != "[two one env]" {
		t.Fatalf("keys used %v, want [two one env]", got)
	}
}

// TestUserDeletedRemovesTheirFontFiles: after a user is deleted, the hook
// drops their cached appearance and removes the font files only they used;
// a file another user shares stays.
func TestUserDeletedRemovesTheirFontFiles(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Exec(`INSERT INTO users(id, created_at) VALUES (2, '2026-12-03T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	root := settings.New(database)
	dir := filepath.Join(t.TempDir(), "fonts")
	appearances := appearance.NewServices(func(id int64) appearance.Store { return root.For(id) }, appearance.NewFontStore(database, dir))
	font := func(magic string, n int) []byte {
		b := bytes.Repeat([]byte{0x5a}, n)
		copy(b, magic)
		return b
	}
	shared, own := font("wOF2", 100), font("OTTO", 200)
	if _, _, err := appearances.For(1).AddFont(ctx, "Shared", bytes.NewReader(shared)); err != nil {
		t.Fatal(err)
	}
	s2, _, err := appearances.For(2).AddFont(ctx, "Shared", bytes.NewReader(shared))
	if err != nil {
		t.Fatal(err)
	}
	o2, _, err := appearances.For(2).AddFont(ctx, "Own", bytes.NewReader(own))
	if err != nil {
		t.Fatal(err)
	}
	if err := appearances.For(2).SetPreset(ctx, "sand"); err != nil {
		t.Fatal(err)
	}
	cached := appearances.For(2)
	access := auth.NewStore(database, root, func(id int64) auth.SettingsStore { return root.For(id) }, time.Now)
	if err := access.DeleteUser(ctx, 2); err != nil {
		t.Fatal(err)
	}
	var logged []string
	userDeleted(appearances, nil, nil, "", func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) })(ctx, 2, "second")
	if _, err := os.Stat(filepath.Join(dir, o2.File)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("user 2's own font file kept: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, s2.File)); err != nil {
		t.Errorf("the shared font file went: %v", err)
	}
	fresh := appearances.For(2)
	if fresh == cached {
		t.Error("user 2's cached appearance was not dropped")
	}
	if res := fresh.Resolved(ctx); res.Preset == "sand" {
		t.Errorf("user 2's fresh appearance still reads %q", res.Preset)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "1") {
		t.Errorf("log %q, want the removed count", logged)
	}
}

// zipHead decodes the head of the backup file at path.
func zipHead(t *testing.T, path string) backupHeadView {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // G304: a test's temp file
	if err != nil {
		t.Fatal(err)
	}
	return backupHead(t, func(_ context.Context, w io.Writer, _ time.Time) error { _, err := w.Write(b); return err }, time.Now())
}

// backupsFixture is a database with the admin and user 2 "anna", one
// entry each, and the backup runners as main wires them over a temp
// BACKUP_DIR.
func backupsFixture(t *testing.T) (*autobackup.Runners, *auth.Store, *appearance.Services, string) {
	t.Helper()
	ctx := context.Background()
	database, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	if _, err := database.Exec(`INSERT INTO users(id, username, created_at) VALUES (2, 'anna', '2026-12-03T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	root := settings.New(database)
	reg := plugin.NewRegistry(func(id int64) plugin.EnabledStore { return root.For(id) })
	if err := reg.Register(plugintest.BookPlugin()); err != nil {
		t.Fatal(err)
	}
	libStore := library.New(database, reg)
	for uid, id := range map[int64]string{1: "b1", 2: "b2"} {
		d := plugin.ItemData{ItemSummary: plugin.ItemSummary{Source: "books", ID: id, Kind: "book", Titles: []plugin.Title{{Lang: "en", Text: id}}}}
		if _, err := libStore.For(uid).AddToList(ctx, "book", "book", d, library.Entry{Status: library.Active}); err != nil {
			t.Fatal(err)
		}
	}
	access := auth.NewStore(database, root, func(id int64) auth.SettingsStore { return root.For(id) }, time.Now)
	appearances := appearance.NewServices(func(id int64) appearance.Store { return root.For(id) }, appearance.NewFontStore(database, t.TempDir()))
	dir := filepath.Join(t.TempDir(), "backups")
	rs := newBackupRunners(dir, reg, libStore, root, access, t.TempDir(), appearances, func(int64, string, string) {}, func(int64) bool { return false })
	return rs, access, appearances, dir
}

// backupFiles lists the backup files directly in dir.
func backupFiles(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		if e.Type().IsRegular() && strings.HasPrefix(e.Name(), "allister-backup-") {
			out = append(out, e.Name())
		}
	}
	return out
}

// TestBackupFoldersPerUser: through main's wiring, user 2's automatic
// backup lands in BACKUP_DIR/<username> and holds only their library; the
// admin's stays in the root.
func TestBackupFoldersPerUser(t *testing.T) {
	ctx := context.Background()
	rs, _, _, dir := backupsFixture(t)
	runners := backupRunners{rs}
	for _, uid := range []int64{2, 1} {
		r, err := runners.For(ctx, uid)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.BackupNow(ctx); err != nil {
			t.Fatalf("user %d: %v", uid, err)
		}
	}
	anna, admin := backupFiles(t, filepath.Join(dir, "anna")), backupFiles(t, dir)
	if len(anna) != 1 || len(admin) != 1 {
		t.Fatalf("anna/ %v, root %v", anna, admin)
	}
	for _, c := range []struct {
		path, want string
	}{{filepath.Join(dir, "anna", anna[0]), "b2"}, {filepath.Join(dir, admin[0]), "b1"}} {
		head := zipHead(t, c.path)
		if len(head.Items) != 1 || !strings.Contains(string(head.Items[0]), `"`+c.want+`"`) {
			t.Fatalf("%s holds %d items: %s", c.path, len(head.Items), head.Items)
		}
	}
	name, err := rs.SafetyBackup(ctx, 2)
	if err != nil || !strings.HasSuffix(name, "-before-replace.zip") {
		t.Fatalf("user 2's safety backup %q (%v)", name, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "anna", name)); err != nil {
		t.Fatalf("user 2's safety backup is not in their folder: %v", err)
	}
}

// TestUserDeletedSetsAsideBackups: deleting a user stops their runner
// before the rows go (userDeleting), then sets their folder aside; a late
// For or backup of the deleted id makes no runner and no folder, so the
// set-aside folder is the only trace. The admin's backups are untouched.
func TestUserDeletedSetsAsideBackups(t *testing.T) {
	ctx := context.Background()
	rs, access, appearances, dir := backupsFixture(t)
	old, err := rs.For(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := old.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	r1, err := rs.For(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := r1.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	var logged []string
	logf := func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }
	userDeleting(rs)(ctx, 2)
	if err := old.BackupNow(ctx); !errors.Is(err, autobackup.ErrStopped) {
		t.Fatalf("the stopped runner's backup: %v", err)
	}
	if err := access.DeleteUser(ctx, 2); err != nil {
		t.Fatal(err)
	}
	userDeleted(appearances, rs, nil, dir, logf)(ctx, 2, "anna")
	if len(logged) != 0 {
		t.Fatalf("log %q", logged)
	}
	aside := filepath.Join(dir, ".deleted-2-anna")
	if files := backupFiles(t, aside); len(files) != 1 {
		t.Fatalf("set-aside folder holds %v", files)
	}
	if _, err := os.Stat(filepath.Join(dir, "anna")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("anna/ is still there: %v", err)
	}
	// nothing makes a runner for the deleted id any more
	if r, err := rs.For(ctx, 2); err == nil {
		t.Fatalf("For(2) after the deletion made a runner %p", r)
	}
	if _, err := rs.SafetyBackup(ctx, 2); err == nil {
		t.Fatal("a safety backup of the deleted user was written")
	}
	if _, err := (backupRunners{rs}).For(ctx, 2); err == nil {
		t.Fatal("the web adapter gave a runner of the deleted user")
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	if len(names) != 2 || !slices.Contains(names, ".deleted-2-anna") || len(backupFiles(t, dir)) != 1 {
		t.Fatalf("BACKUP_DIR holds %v", names)
	}
}

// sinkTarget and sinkConfig deliver every event to one recording target.
type sinkTarget struct {
	mu  sync.Mutex
	ids []int64
}

func (s *sinkTarget) Send(_ context.Context, e notify.Event, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ids = append(s.ids, e.UserID)
	return nil
}

type sinkConfig struct{ t *sinkTarget }

func (c sinkConfig) Target(context.Context, int64) (notify.Target, error) { return c.t, nil }
func (c sinkConfig) Enabled(context.Context, int64, string) bool          { return true }

func TestUserDeletedDropsTheirNotifications(t *testing.T) {
	sink := &sinkTarget{}
	n := notify.New(sinkConfig{sink}, nil, nil)
	n.Notify(notify.Event{UserID: 2, Type: notify.Sync, Title: "gone"})
	n.Notify(notify.Event{UserID: 3, Type: notify.Sync, Title: "kept"})
	userDeleted(&appearance.Services{}, nil, n, "", func(string, ...any) {})(context.Background(), 2, "anna")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { n.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		sink.mu.Lock()
		got := len(sink.ids)
		sink.mu.Unlock()
		if got > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	if len(sink.ids) != 1 || sink.ids[0] != 3 {
		t.Fatalf("delivered to users %v, want only 3", sink.ids)
	}
}

// TestPrivateTargetsConfig: ALLISTER_PRIVATE_TARGETS decides who may send
// notifications and backups to private addresses: by default only the admin
// (user 1), with "all" everyone; any other value stops the start.
func TestPrivateTargetsConfig(t *testing.T) {
	for v, wantOthers := range map[string]bool{"": true, "admin": true, "ADMIN": true, "all": false, " all ": false} {
		publicOnly, err := privateTargets(v)
		if err != nil {
			t.Fatalf("%q: %v", v, err)
		}
		if publicOnly(1) {
			t.Errorf("%q: the admin is limited to public targets", v)
		}
		if got := publicOnly(2); got != wantOthers {
			t.Errorf("%q: user 2 public-only = %v, want %v", v, got, wantOthers)
		}
		if publicOnly(0) != true {
			t.Errorf("%q: a request without a user is not limited", v)
		}
	}
	if _, err := privateTargets("everyone"); err == nil {
		t.Error("an unknown value was accepted")
	}
}
