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
	"testing"
	"time"

	"github.com/allister/allister/internal/appearance"
	"github.com/allister/allister/internal/auth"
	"github.com/allister/allister/internal/backup"
	"github.com/allister/allister/internal/config"
	"github.com/allister/allister/internal/db"
	"github.com/allister/allister/internal/jobs"
	"github.com/allister/allister/internal/library"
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
	reg := plugin.NewRegistry(plugintest.NewMemEnabled())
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

// TestPluginGateFollowsOwner: until phase 3 the queue's gate reads the
// owner's plugin switches for every user (the web and the registry do the
// same), so a default-off plugin the owner enabled runs every user's jobs; a
// user's own stored switch changes nothing. A plugin that is not installed
// is never allowed.
func TestPluginGateFollowsOwner(t *testing.T) {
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
	reg := plugin.NewRegistry(st.For(auth.OwnerID))
	off := plugintest.BookPlugin(plugintest.WithID("off"), plugintest.WithDefaultEnabled(false))
	for _, p := range []plugin.Plugin{plugintest.BookPlugin(), off} {
		if err := reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	gate := pluginGate(reg, st)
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
		1: {"book": true, "off": false, "nope": false},
		2: {"book": true, "off": false, "nope": false},
	})
	// the owner enables the default-off plugin: every user's jobs run
	if err := st.For(auth.OwnerID).SetEnabled(ctx, "off", true); err != nil {
		t.Fatal(err)
	}
	// user 2's own stored switches are ignored
	if err := st.For(2).SetEnabled(ctx, "off", false); err != nil {
		t.Fatal(err)
	}
	if err := st.For(2).SetEnabled(ctx, "book", false); err != nil {
		t.Fatal(err)
	}
	check("owner enabled off", map[int64]map[string]bool{
		1: {"book": true, "off": true},
		2: {"book": true, "off": true},
		3: {"off": true},
	})
	// the owner disables both: nobody's jobs run
	for _, id := range []string{"off", "book"} {
		if err := st.For(auth.OwnerID).SetEnabled(ctx, id, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.For(2).SetEnabled(ctx, "off", true); err != nil {
		t.Fatal(err)
	}
	check("owner disabled", map[int64]map[string]bool{
		1: {"book": false, "off": false},
		2: {"book": false, "off": false},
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
	reg := plugin.NewRegistry(st)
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
	reg := plugin.NewRegistry(root.For(1))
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
