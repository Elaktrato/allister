package tv

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugins/tmdb"
)

func TestTMDBSearchMapsFields(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search/tv" {
			http.NotFound(w, r)
			return
		}
		gotQuery = r.URL.Query().Get("query")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[
			{"id":1,"name":"Dark","type":"Scripted","first_air_date":"2017-12-01","status":"Ended","poster_path":"/p.jpg"},
			{"id":2,"name":"Bare"}]}`))
	}))
	t.Cleanup(srv.Close)
	s := &tmdbSource{c: tmdb.New(srv.URL, keyFunc("key"), srv.Client())}
	res, err := s.Search(context.Background(), KindShow, "  dark ")
	if err != nil {
		t.Fatal(err)
	}
	if gotQuery != "dark" || len(res) != 2 {
		t.Fatalf("query %q, results %+v", gotQuery, res)
	}
	f := res[0].Fields
	if res[0].ID != "1" || f["type"].Text != "series" || f["air_status"].Text != "ended" || f["year"].Num == nil || *f["year"].Num != 2017 {
		t.Errorf("first = %+v", res[0])
	}
	for _, k := range []string{"type", "air_status", "year"} {
		if _, ok := res[1].Fields[k]; ok {
			t.Errorf("bare result has %s: %+v", k, res[1].Fields)
		}
	}
	gotQuery = "untouched"
	if res, err := s.Search(context.Background(), KindShow, "   "); err != nil || len(res) != 0 || res == nil || gotQuery != "untouched" {
		t.Errorf("empty query: %v %v (asked %q)", res, err, gotQuery)
	}
}

func TestTMDBUnknownKind(t *testing.T) {
	s := &tmdbSource{}
	ctx := context.Background()
	if _, err := s.Search(ctx, "film", "x"); !errors.Is(err, plugin.ErrNotFound) {
		t.Errorf("Search: %v", err)
	}
	if _, err := s.Details(ctx, "film", "1"); !errors.Is(err, plugin.ErrNotFound) {
		t.Errorf("Details: %v", err)
	}
	if _, err := s.People(ctx, "film", "1"); !errors.Is(err, plugin.ErrNotFound) {
		t.Errorf("People: %v", err)
	}
	if _, err := s.Recommendations(ctx, "film", "1"); !errors.Is(err, plugin.ErrNotFound) {
		t.Errorf("Recommendations: %v", err)
	}
	if _, err := s.Lookup(ctx, "film", "imdb", "tt1"); !errors.Is(err, plugin.ErrNotFound) {
		t.Errorf("Lookup: %v", err)
	}
}

func TestTMDBAirStatus(t *testing.T) {
	for in, want := range map[string]string{
		"Returning Series": "running", "Ended": "ended", "Canceled": "ended",
		"In Production": "upcoming", "Planned": "upcoming", "Pilot": "upcoming", "": "other", "Rumored": "other",
	} {
		if got := tmdbAirStatus(in); got != want {
			t.Errorf("tmdbAirStatus(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTVmazeShowTypeAndAirStatus(t *testing.T) {
	for in, want := range map[string]string{
		"Scripted": "series", "Animation": "series", "Miniseries": "miniseries", "Reality": "reality",
		"Documentary": "documentary", "Talk Show": "other", "": "other",
	} {
		if got := showType(in); got != want {
			t.Errorf("showType(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"Running": "running", "Ended": "ended", "To Be Determined": "upcoming", "In Development": "upcoming", "": "other",
	} {
		if got := airStatus(in); got != want {
			t.Errorf("airStatus(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTVmazeLookup(t *testing.T) {
	var lookups []string
	show := `{"id":1,"name":"Dark","type":"Scripted","status":"Ended","externals":{"thetvdb":123,"imdb":"tt456"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/lookup/shows":
			lookups = append(lookups, r.URL.RawQuery)
			if r.URL.Query().Get("imdb") == "tt404" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(show))
		case "/shows/1":
			_, _ = w.Write([]byte(show))
		case "/shows/1/episodes":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	s := &tvmazeSource{c: newTVmazeClient(srv.URL, srv.Client())}
	ctx := context.Background()
	for _, tc := range []struct{ idType, value, wantQuery string }{
		{"tvmaze", "1", ""},
		{"tvdb", "123", "thetvdb=123"},
		{"imdb", "tt456", "imdb=tt456"},
	} {
		lookups = nil
		d, err := s.Lookup(ctx, KindShow, tc.idType, tc.value)
		if err != nil || d.ID != "1" {
			t.Errorf("%s %s: %+v %v", tc.idType, tc.value, d.ItemSummary, err)
		}
		if tc.wantQuery == "" && len(lookups) != 0 || tc.wantQuery != "" && (len(lookups) != 1 || lookups[0] != tc.wantQuery) {
			t.Errorf("%s: lookups %q, want %q", tc.idType, lookups, tc.wantQuery)
		}
	}
	if _, err := s.Lookup(ctx, KindShow, "imdb", "tt404"); !errors.Is(err, plugin.ErrNotFound) {
		t.Errorf("unknown imdb id: %v", err)
	}
	if _, err := s.Lookup(ctx, KindShow, "isbn", "1"); err == nil || !strings.Contains(err.Error(), "isbn") {
		t.Errorf("unsupported id type: %v", err)
	}
	if _, err := s.Lookup(ctx, "film", "tvmaze", "1"); !errors.Is(err, plugin.ErrNotFound) {
		t.Errorf("unknown kind: %v", err)
	}
	if recs, err := s.Recommendations(ctx, KindShow, "1"); recs != nil || err != nil {
		t.Errorf("Recommendations = %v, %v; TVmaze has none", recs, err)
	}
}

func TestTVmazeStatusErrors(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   error
	}{
		{http.StatusTooManyRequests, "", plugin.ErrRateLimited},
		{http.StatusInternalServerError, "", plugin.ErrUnavailable},
		{http.StatusRequestTimeout, "", plugin.ErrUnavailable},
		{http.StatusForbidden, "", plugin.ErrBadResponse},
		{http.StatusOK, "not json", plugin.ErrBadResponse},
		{http.StatusOK, `"` + strings.Repeat("x", tvmazeMaxBody) + `"`, plugin.ErrBadResponse},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ua := r.Header.Get("User-Agent"); ua != tvmazeUserAgent {
				t.Errorf("User-Agent = %q", ua)
			}
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		s := &tvmazeSource{c: newTVmazeClient(srv.URL+"/", srv.Client())}
		if _, err := s.Details(context.Background(), KindShow, "1"); !errors.Is(err, tc.want) {
			t.Errorf("status %d body %.10q: err = %v, want %v", tc.status, tc.body, err, tc.want)
		}
		srv.Close()
	}
}

func TestTVmazeNetworkErrorsAndCancel(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // nothing listens any more
	s := &tvmazeSource{c: newTVmazeClient(url, nil)}
	if _, err := s.Details(context.Background(), KindShow, "1"); !errors.Is(err, plugin.ErrUnavailable) {
		t.Errorf("closed server: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Details(ctx, KindShow, "1"); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
	if c := newTVmazeClient("", nil); c.base != tvmazeDefaultURL || c.hc != http.DefaultClient {
		t.Errorf("defaults = %q %v", c.base, c.hc)
	}
}
