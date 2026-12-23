package game

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/allister/allister/internal/plugin"
)

// noNetwork is an HTTP client that fails the test on any request.
func noNetwork(t *testing.T) *http.Client {
	t.Helper()
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Errorf("unexpected request to %s", r.URL)
		return nil, errors.New("no network in this test")
	})}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestSourcesRefuseUnknownKinds: every source of the plugin answers a kind
// it does not serve with ErrNotFound (Recommendations may answer nothing)
// before any request.
func TestSourcesRefuseUnknownKinds(t *testing.T) {
	key := func(context.Context) (string, error) { return "key", nil }
	p := New(Options{HTTP: noNetwork(t), IGDBURL: "https://igdb.invalid", IGDBTokenURL: "https://token.invalid", SteamAPIURL: "https://steam.invalid", SteamStoreURL: "https://store.invalid", IGDBClientID: key, IGDBClientSecret: key, SteamKey: key})
	ctx := context.Background()
	const kind = "no-such-kind"
	for _, sd := range p.Manifest().Sources {
		s := p.Source(sd.ID)
		if s == nil {
			t.Errorf("source %q declared but not provided", sd.ID)
			continue
		}
		if _, err := s.Search(ctx, kind, "q"); !errors.Is(err, plugin.ErrNotFound) {
			t.Errorf("%s Search: %v", sd.ID, err)
		}
		if _, err := s.Details(ctx, kind, "1"); !errors.Is(err, plugin.ErrNotFound) {
			t.Errorf("%s Details: %v", sd.ID, err)
		}
		if _, err := s.People(ctx, kind, "1"); !errors.Is(err, plugin.ErrNotFound) {
			t.Errorf("%s People: %v", sd.ID, err)
		}
		if recs, err := s.Recommendations(ctx, kind, "1"); len(recs) != 0 || (err != nil && !errors.Is(err, plugin.ErrNotFound)) {
			t.Errorf("%s Recommendations: %v %v", sd.ID, recs, err)
		}
		if _, err := s.Lookup(ctx, kind, "isbn", "1"); !errors.Is(err, plugin.ErrNotFound) {
			t.Errorf("%s Lookup: %v", sd.ID, err)
		}
	}
}
