package web

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allister/allister/internal/appearance"
	"github.com/allister/allister/internal/auth"
	"github.com/allister/allister/internal/db"
	"github.com/allister/allister/internal/importer"
	"github.com/allister/allister/internal/jobs"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugins/anilist"
	"github.com/allister/allister/internal/settings"
)

type animeProvider struct {
	mu                   sync.Mutex
	anime                anilist.Media
	cast                 []anilist.CastMember
	animeErr, castErr    error
	animeCalls, castCall int
}

func (f *animeProvider) Name() anilist.Source { return anilist.AniList }
func (f *animeProvider) Search(ctx context.Context, typ, q string) ([]anilist.SearchResult, error) {
	return nil, nil
}
func (f *animeProvider) Media(ctx context.Context, typ, id string) (anilist.Media, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.animeCalls++
	return f.anime, f.animeErr
}
func (f *animeProvider) Cast(ctx context.Context, id string) ([]anilist.CastMember, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.castCall++
	return f.cast, f.castErr
}

type enqueued struct {
	Kind    string
	Payload any
}

type fakeJobs struct {
	mu  sync.Mutex
	got []enqueued
	// at is each job's run_after as given to EnqueueAt (zero for Enqueue),
	// in the order of got.
	at   []time.Time
	fail error
}

func (f *fakeJobs) Enqueue(ctx context.Context, kind string, payload any) error {
	return f.EnqueueAt(ctx, kind, payload, time.Time{})
}

func (f *fakeJobs) EnqueueAt(ctx context.Context, kind string, payload any, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, enqueued{kind, payload})
	f.at = append(f.at, at)
	return f.fail
}

type env struct {
	h    http.Handler
	fp   *animeProvider
	jobs *fakeJobs
	set  *settings.User
	now  *time.Time
	// covers is the temp covers dir configured as Deps.CoversDir.
	covers string
	// d is the database, for tests that must seed values the store refuses.
	d *sql.DB
	// srv is the server behind h (route tables, registry).
	srv *server
	// reg is the plugin registry given to the server.
	reg *plugin.Registry
	// lib is user 1's view of the server's library (for seeding items of
	// any plugin); libStore and setStore are the roots the server gets.
	lib      *library.Library
	libStore *library.Store
	setStore *settings.Store
	// acc is the access store (password lock, sessions).
	acc *auth.Store
}

func newEnv(t *testing.T) *env {
	t.Helper()
	return newEnvWith(t, nil)
}

// enabledStores gives each user's plugin switches (plugin.NewRegistry).
type enabledStores = func(userID int64) plugin.EnabledStore

// userStores keeps each user's plugin switches in their own settings, as
// cmd/allister does.
func userStores(st *settings.Store) enabledStores {
	return func(id int64) plugin.EnabledStore { return st.For(id) }
}

// stores is userStores over the env's settings.
func (e *env) stores() enabledStores { return userStores(e.setStore) }

// newEnvWith is newEnv with a custom plugin registry (built over the env's
// settings store). A nil mk gets the default registry holding the real anime plugin.
func newEnvWith(t *testing.T, mk func(es enabledStores) *plugin.Registry) *env {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	e := &env{fp: sampleAnimeProvider(), jobs: &fakeJobs{}, setStore: settings.New(d),
		covers: filepath.Join(t.TempDir(), "covers"), d: d}
	e.set = e.setStore.For(1)
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	e.now = &now
	if mk != nil {
		e.reg = mk(e.stores())
	} else {
		e.reg = animeRegistry(t, e.stores(), e.fp)
	}
	e.libStore = library.New(d, e.reg)
	e.lib = e.libStore.For(1)
	fonts := appearance.NewFontStore(d, filepath.Join(filepath.Dir(e.covers), "fonts"))
	e.acc = auth.NewStore(d, settings.New(d), func(id int64) auth.SettingsStore { return settings.New(d).For(id) }, func() time.Time { return *e.now })
	trusted, err := auth.ParseTrustedProxies("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	imports := importer.New(importer.Deps{DB: d, Library: library.New(d, e.reg), Registry: e.reg, Queue: e.jobs, SyncJobs: testSyncJobs()})
	e.srv, e.h = newServer(Deps{
		Imports:  imports,
		Settings: e.setStore, Jobs: e.jobs, SyncJobs: testSyncJobs(), CoverJobs: testCoverJobs(), SeriesCoverJob: jobs.SeriesCoverJob, ScheduleJobs: testScheduleJobs(), RefreshJobs: jobs.RefreshJobFor, CoversDir: e.covers, DataDir: filepath.Dir(e.covers),
		ScheduleImport: func(userID int64, pluginID, importerID string) (string, any) {
			return "scheduled_import", map[string]any{"user_id": userID, "plugin_id": pluginID, "importer_id": importerID}
		},
		Registry: e.reg, Library: e.libStore, Appearance: appearance.NewServices(func(id int64) appearance.Store { return e.setStore.For(id) }, fonts),
		EntryCounts: e.libStore.EntryCounts,
		Access:      e.acc, Throttle: auth.NewThrottle(5, 15*time.Minute, func() time.Time { return *e.now }), TrustedProxies: trusted,
	}, func() time.Time { return *e.now })
	return e
}

// testSyncJobs is the anime entry of the production wiring of Deps.SyncJobs
// (cmd/allister wires the same generic job for every installed plugin). The
// fixture plugins get none here, so their tests can assert that nothing was
// enqueued.
func testSyncJobs() map[string]func(int64, int64) (string, any) {
	return map[string]func(int64, int64) (string, any){"anime": jobs.SyncJobFor("anime")}
}

// testCoverJobs wires the cover-only job of the fixture tv plugin.
func testCoverJobs() map[string]func(int64, int64) (string, any) {
	return map[string]func(int64, int64) (string, any){"tv": jobs.CoverJobFor("tv")}
}

func testScheduleJobs() map[string]func(int64, int64) (string, any) {
	return map[string]func(int64, int64) (string, any){"tv": jobs.ScheduleJobFor("tv")}
}

func sampleAnimeProvider() *animeProvider {
	start := time.Date(2006, 10, 4, 0, 0, 0, 0, time.UTC)
	end := time.Date(2007, 6, 27, 0, 0, 0, 0, time.UTC)
	return &animeProvider{
		anime: anilist.Media{
			SearchResult: anilist.SearchResult{
				Source: anilist.AniList, ID: "1535",
				Titles: []anilist.Title{{Lang: "ja", Text: "デスノート"}, {Lang: "ja-latn", Text: "Death Note"}, {Lang: "en", Text: "Death Note EN"}, {Lang: "de", Text: "Todesnotiz"}},
				Type:   "TV", Episodes: ip(37), Year: ip(2006), Studio: "Madhouse",
				Synopsis: "Line one.\nLine two.", CoverURL: "https://img.example/c.jpg",
			},
			StartDate: &start, EndDate: &end, SourceMaterial: "MANGA", ExternalURL: "https://anilist.co/anime/1535",
			Relations: []anilist.Relation{
				{Kind: "sequel", Source: anilist.AniList, ID: "2000", Titles: []anilist.Title{{Lang: "en", Text: "Sequel Title"}}, Type: "TV"},
				{Kind: "source", Source: anilist.AniList, ID: "30021", Titles: []anilist.Title{{Lang: "en", Text: "Manga Title"}}, Type: "MANGA", MediaType: "MANGA"},
			},
			Recommendations: []anilist.Recommendation{
				{Source: anilist.AniList, ID: "3000", Titles: []anilist.Title{{Lang: "en", Text: "Rec Title"}}, CoverURL: "https://img.example/r.jpg"},
			},
		},
		cast: []anilist.CastMember{{
			Character: anilist.Person{Source: anilist.AniList, ID: "c1", Name: "Light Yagami", ImageURL: "https://img.example/l.jpg", URL: "https://anilist.co/character/c1"},
			Actor:     &anilist.Person{Source: anilist.AniList, ID: "a1", Name: "Mamoru Miyano", ImageURL: "https://img.example/m.jpg", URL: "https://anilist.co/staff/a1"},
			Role:      "MAIN",
		}},
	}
}

func (e *env) do(method, target string, form url.Values, htmx bool) *httptest.ResponseRecorder {
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func (e *env) get(target string) *httptest.ResponseRecorder { return e.do("GET", target, nil, false) }
func (e *env) post(form url.Values, htmx bool) *httptest.ResponseRecorder {
	return e.do("POST", "/anime/anilist/1535/add", form, htmx)
}

func okForm() url.Values {
	return url.Values{"status": {"watching"}, "rating": {"8"}, "progress": {"3"}, "started_on": {"2024-01-02"}, "finished_on": {""}, "comment": {"nice"}}
}

func mustContain(t *testing.T, body string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(body, s) {
			t.Errorf("body missing %q", s)
		}
	}
}

func mustNotContain(t *testing.T, body string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if strings.Contains(body, s) {
			t.Errorf("body unexpectedly contains %q", s)
		}
	}
}

func (e *env) saved(t *testing.T) int64 {
	t.Helper()
	id, err := saveAnime(context.Background(), e.lib, e.fp.anime)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestCacheBoundedAndExpires(t *testing.T) {
	now := time.Unix(1000, 0)
	c := newDetailCache(func() time.Time { return now }, 3, time.Minute)
	for _, id := range []string{"1", "2", "3", "4"} {
		c.put("anilist/"+id, cachedDetail{})
		now = now.Add(time.Second)
	}
	if _, ok := c.get("anilist/1"); ok {
		t.Fatal("oldest not evicted")
	}
	if _, ok := c.get("anilist/4"); !ok {
		t.Fatal("missing")
	}
	now = now.Add(time.Minute)
	if _, ok := c.get("anilist/4"); ok {
		t.Fatal("not expired")
	}
}
