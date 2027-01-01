package tv

import (
	"context"
	"slices"
	"testing"

	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugins/tmdb"
)

func TestTMDBEpisodesPerSeason(t *testing.T) {
	// specials (season 0) and an announced season without episodes are left out
	srv := tmdbServer(t, `{"id":1,"name":"Dark","number_of_seasons":3,"number_of_episodes":18,"seasons":[
		{"season_number":0,"episode_count":4},{"season_number":2,"episode_count":8},{"season_number":1,"episode_count":10},{"season_number":3,"episode_count":0}]}`)
	s := &tmdbSource{c: tmdb.New(srv.URL, keyFunc("key"), srv.Client())}
	d, err := s.Details(context.Background(), KindShow, "1")
	want := []plugin.GroupCount{{Number: 1, Units: 10}, {Number: 2, Units: 8}}
	if err != nil || !slices.Equal(d.Groups, want) {
		t.Fatalf("groups = %v, %v; want %v", d.Groups, err, want)
	}
}

func TestTVmazeEpisodesPerSeason(t *testing.T) {
	d := tvmazeData(tvShow{ID: 1, Name: "Dark"}, []tvEpisode{{Season: 1, Number: 1}, {Season: 1, Number: 2}, {Season: 2, Number: 1}, {Season: 0, Number: 1}})
	want := []plugin.GroupCount{{Number: 1, Units: 2}, {Number: 2, Units: 1}}
	if !slices.Equal(d.Groups, want) || *d.Fields["seasons"].Num != 2 || *d.Fields["episodes"].Num != 3 {
		t.Fatalf("data = %+v", d)
	}
}
