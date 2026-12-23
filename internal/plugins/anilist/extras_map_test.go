package anilist

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/allister/allister/internal/plugin"
)

func intp(n int) *int { return &n }

func TestSeasonAndReleaseStatusValues(t *testing.T) {
	for in, want := range map[string]string{"WINTER": "winter", " FALL ": "fall", "SPRING": "spring", "SUMMER": "summer", "winter": "", "": ""} {
		if got := SeasonValue(in); got != want {
			t.Errorf("SeasonValue(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"FINISHED": "finished", "NOT_YET_RELEASED": "upcoming", " HIATUS": "hiatus", "CANCELLED": "cancelled", "RELEASING": "releasing", "DONE": ""} {
		if got := ReleaseStatusValue(in); got != want {
			t.Errorf("ReleaseStatusValue(%q) = %q, want %q", in, got, want)
		}
	}
	// every mapped value is one of the published enum values
	for _, v := range releaseStatuses {
		if !contains(ReleaseStatusValues, v) {
			t.Errorf("release status %q is not in ReleaseStatusValues", v)
		}
	}
	for _, v := range seasons {
		if !contains(SeasonValues, v) {
			t.Errorf("season %q is not in SeasonValues", v)
		}
	}
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func TestAdultValueAndFields(t *testing.T) {
	if got := AdultValue(AniList, true); got != "yes" {
		t.Errorf("AniList adult = %q", got)
	}
	if got := AdultValue(AniList, false); got != "no" {
		t.Errorf("AniList not adult = %q", got)
	}
	if got := AdultValue(Manual, true); got != "" {
		t.Errorf("manual adult = %q, want empty", got)
	}
	if got := AdultFields(nil, Manual, true); got != nil {
		t.Errorf("AdultFields for another source = %v, want nil", got)
	}
	got := AdultFields(nil, AniList, false)
	if got["adult"].Text != "no" || len(got) != 1 {
		t.Errorf("AdultFields(nil) = %v", got)
	}
	have := map[string]plugin.FieldValue{"country": {Text: "JP"}}
	got = AdultFields(have, AniList, true)
	if got["adult"].Text != "yes" || got["country"].Text != "JP" || len(have) != 2 {
		t.Errorf("AdultFields(have) = %v (have %v), want the same map extended", got, have)
	}
}

func TestExtraFields(t *testing.T) {
	m := Media{SearchResult: SearchResult{Source: AniList, Adult: true}, Status: "RELEASING", Country: " J\tP ",
		AverageScore: intp(87), Popularity: intp(1234)}
	f := ExtraFields(m)
	if f["release_status"].Text != "releasing" || f["country"].Text != "J P" || f["adult"].Text != "yes" {
		t.Errorf("text fields = %v", f)
	}
	if n := f["community_score"].Num; n == nil || *n != 87 {
		t.Errorf("community_score = %v", n)
	}
	if n := f["popularity"].Num; n == nil || *n != 1234 {
		t.Errorf("popularity = %v", n)
	}

	// out of range and unknown values are left out; the bounds are kept
	for _, tc := range []struct {
		score, pop *int
		wantScore  bool
		wantPop    bool
	}{
		{intp(0), intp(0), true, true},
		{intp(100), intp(maxPopularity), true, true},
		{intp(-1), intp(-1), false, false},
		{intp(101), intp(maxPopularity + 1), false, false},
		{nil, nil, false, false},
	} {
		f := ExtraFields(Media{AverageScore: tc.score, Popularity: tc.pop, Country: "   ", Status: "?"})
		if _, ok := f["community_score"]; ok != tc.wantScore {
			t.Errorf("score %v kept = %v", deref(tc.score), ok)
		}
		if _, ok := f["popularity"]; ok != tc.wantPop {
			t.Errorf("popularity %v kept = %v", deref(tc.pop), ok)
		}
		for _, k := range []string{"country", "release_status", "adult"} {
			if _, ok := f[k]; ok {
				t.Errorf("%s set for empty input: %v", k, f)
			}
		}
	}
	long := ExtraFields(Media{Country: "ABCDEFGHIJ"})
	if got := long["country"].Text; got != "ABCDEFGH" {
		t.Errorf("country cut to %q, want 8 runes", got)
	}
}

func deref(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestAltTitles(t *testing.T) {
	have := []plugin.Title{{Lang: "en", Text: "Main"}}
	got := AltTitles([]string{"Main", "Other", " Other ", "", "Third\nline"}, have)
	want := []plugin.Title{{Lang: plugin.AltTitleLang, Text: "Other"}, {Lang: plugin.AltTitleLang, Text: "Third line"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AltTitles = %v, want %v", got, want)
	}
	var many []string
	for i := range 30 {
		many = append(many, fmt.Sprintf("t%d", i))
	}
	if got := AltTitles(many, nil); len(got) != maxAltTitles || got[19].Text != "t19" {
		t.Errorf("AltTitles keeps %d (last %v), want the first %d", len(got), got[len(got)-1], maxAltTitles)
	}
	if got := AltTitles([]string{strings.Repeat("x", 400)}, nil); len([]rune(got[0].Text)) != maxAltTitleRunes {
		t.Errorf("long synonym kept %d runes", len([]rune(got[0].Text)))
	}
}

func TestStreamingLinks(t *testing.T) {
	got := StreamingLinks([]LinkRef{
		{Site: "Site A", URL: "https://a.example/x", Type: "STREAMING"},
		{Site: "Info", URL: "https://info.example/", Type: "INFO"},
		{Site: "", URL: "https://nolabel.example/", Type: "STREAMING"},
		{Site: "Plain", URL: "http://plain.example/", Type: "STREAMING"},
		{Site: "Bad", URL: "javascript:alert(1)", Type: "STREAMING"},
		{Site: "Site\tB", URL: " https://b.example/y ", Type: "STREAMING"},
	})
	want := []plugin.Link{{Label: "Site A", URL: "https://a.example/x"}, {Label: "Site B", URL: "https://b.example/y"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("StreamingLinks = %v, want %v", got, want)
	}
	var many []LinkRef
	for i := range 25 {
		many = append(many, LinkRef{Site: fmt.Sprint("s", i), URL: fmt.Sprintf("https://s%d.example/", i), Type: "STREAMING"})
	}
	if got := StreamingLinks(many); len(got) != maxLinks {
		t.Errorf("StreamingLinks kept %d, want %d", len(got), maxLinks)
	}
	if got := StreamingLinks(nil); got != nil {
		t.Errorf("StreamingLinks(nil) = %v", got)
	}
}

func TestTrailer(t *testing.T) {
	for _, tc := range []struct {
		in   *TrailerRef
		want *plugin.Trailer
	}{
		{nil, nil},
		{&TrailerRef{ID: "abc_-1", Site: "youtube", Thumbnail: "https://i.example/t.jpg"},
			&plugin.Trailer{URL: "https://www.youtube.com/watch?v=abc_-1", ThumbnailURL: "https://i.example/t.jpg"}},
		{&TrailerRef{ID: "x9", Site: " DailyMotion ", Thumbnail: "http://i.example/t.jpg"},
			&plugin.Trailer{URL: "https://www.dailymotion.com/video/x9"}},
		{&TrailerRef{ID: "x9", Site: "vimeo"}, nil},
		{&TrailerRef{ID: "a/b", Site: "youtube"}, nil},
		{&TrailerRef{ID: "", Site: "youtube"}, nil},
		{&TrailerRef{ID: strings.Repeat("a", 33), Site: "youtube"}, nil},
	} {
		got := Trailer(tc.in)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Trailer(%+v) = %+v, want %+v", tc.in, got, tc.want)
		}
	}
}

func TestAddExtras(t *testing.T) {
	d := plugin.ItemData{Titles: []plugin.Title{{Lang: "en", Text: "Main"}}}
	AddExtras(&d, Media{SearchResult: SearchResult{Source: AniList}, Status: "FINISHED", Synonyms: []string{"Main", "Alt"},
		StreamingLinks: []LinkRef{{Site: "S", URL: "https://s.example/", Type: "STREAMING"}},
		BannerURL:      "https://b.example/banner.jpg", Trailer: &TrailerRef{ID: "v1", Site: "youtube"}})
	if d.Fields["release_status"].Text != "finished" || d.Fields["adult"].Text != "no" {
		t.Errorf("fields = %v", d.Fields)
	}
	if len(d.Titles) != 2 || d.Titles[1].Text != "Alt" {
		t.Errorf("titles = %v", d.Titles)
	}
	if len(d.Links) != 1 || d.BannerURL != "https://b.example/banner.jpg" || d.Trailer == nil {
		t.Errorf("links %v banner %q trailer %v", d.Links, d.BannerURL, d.Trailer)
	}

	// existing fields are kept; an http banner is dropped
	d = plugin.ItemData{Fields: map[string]plugin.FieldValue{"year": {Text: "keep"}}}
	AddExtras(&d, Media{BannerURL: "http://b.example/banner.jpg"})
	if d.Fields["year"].Text != "keep" || d.BannerURL != "" || d.Trailer != nil {
		t.Errorf("AddExtras on existing fields: %+v", d)
	}
}
