package stats_test

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/stats"
)

func yearOpts(year int) stats.Options {
	return stats.Options{From: day(year, 1, 1), To: day(year, 12, 31), Bucket: stats.BucketMonth}
}

// firstKind returns the first kind of a review, failing without one.
func firstKind(t *testing.T, rv stats.Review) stats.KindYear {
	t.Helper()
	if len(rv.Kinds) == 0 {
		t.Fatal("review has no kind")
	}
	return rv.Kinds[0]
}

func withRunNumber(r library.Row, n int) library.Row {
	r.Entry.RunNumber = n
	return r
}

func withTitle(r library.Row, title, cover string) library.Row {
	r.Title = title
	r.Item.CoverPath = cover
	return r
}

// reviewInputs is goldenInputs plus repeat runs, so the review sees both
// entries and runs.
func reviewInputs() []stats.Input {
	in := goldenInputs()
	rewatch := withRunNumber(movieRuntime(withGenres(withRating(mkRow(7, library.Completed, day(2025, 11, 2)), 6), "Drama"), 100), 3)
	rewatch = withRuns(rewatch,
		library.Run{Number: 2, Status: library.Completed, FinishedOn: day(2025, 5, 5)},
		library.Run{Number: 1, Status: library.Completed, FinishedOn: day(2023, 1, 1)})
	in[0].Rows = append(in[0].Rows, rewatch)
	return in
}

func TestYearReviewMatchesStats(t *testing.T) {
	for _, year := range []int{2024, 2025, 2026} {
		in := reviewInputs()
		rep := stats.Build(in, yearOpts(year))
		rv := stats.YearReview(in, nil, year, time.UTC)
		got := map[string]stats.KindYear{}
		for _, k := range rv.Kinds {
			got[k.PluginID+"/"+k.Kind] = k
		}
		for i, kr := range rep.Kinds {
			// the inclusion rule: a finished entry, time or a finished repeat
			k, ok := got[kr.PluginID+"/"+kr.Kind]
			active := kr.Completed > 0 || kr.TimeSeconds > 0
			if !ok {
				if active {
					t.Fatalf("%d: kind %s with a finished entry or time has no review", year, kr.Kind)
				}
				continue
			}
			if !active && k.Rewatches == 0 {
				t.Fatalf("%d: kind %s without activity has a review", year, kr.Kind)
			}
			if !reflect.DeepEqual(k.Totals, kr.Totals) {
				t.Fatalf("%d: %s totals\n got %+v\nwant %+v", year, kr.Kind, k.Totals, kr.Totals)
			}
			if k.Finished != kr.Completed || k.Rated != kr.Rated || k.RatingAvg != kr.RatingAverage {
				t.Fatalf("%d: %s finished/rated/avg = %d/%d/%v, want %d/%d/%v", year, kr.Kind, k.Finished, k.Rated, k.RatingAvg, kr.Completed, kr.Rated, kr.RatingAverage)
			}
			if !reflect.DeepEqual(k.Ratings, kr.RatingDistribution[:]) {
				t.Fatalf("%d: %s ratings = %v, want %v", year, kr.Kind, k.Ratings, kr.RatingDistribution)
			}
			if k.MonthsUnit == "time" {
				for m, b := range rep.Kinds[i].Buckets {
					if k.Months[m] != b.Seconds {
						t.Fatalf("%d: %s month %d = %v, want %v", year, kr.Kind, m+1, k.Months[m], b.Seconds)
					}
				}
			}
		}
	}
}

func TestYearReviewGolden(t *testing.T) {
	var all []stats.Review
	for _, year := range []int{2024, 2025, 2026} {
		all = append(all, stats.YearReview(reviewInputs(), reviewInputs(), year, time.UTC))
	}
	got, err := json.MarshalIndent(all, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	const path = "testdata/golden_review.json"
	if *updateGolden {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("year review changed\n got: %s\nwant: %s", got, want)
	}
}

func TestYearReviewRepeatRuns(t *testing.T) {
	// three runs: the first in 2024, a repeat in 2025 and the display run, a
	// second repeat, in 2025
	a := withRunNumber(withTitle(movieRuntime(mkRow(1, library.Completed, day(2025, 9, 1)), 100), "A", "a.jpg"), 3)
	a = withRuns(a,
		library.Run{Number: 2, Status: library.Completed, FinishedOn: day(2025, 3, 1)},
		library.Run{Number: 1, Status: library.Completed, FinishedOn: day(2024, 6, 1)})
	// one repeat in 2025; a dropped repeat does not count
	b := withRunNumber(withTitle(withRating(movieRuntime(mkRow(2, library.Dropped, day(2025, 10, 1)), 50), 4), "B", ""), 3)
	b = withRuns(b,
		library.Run{Number: 2, Status: library.Completed, FinishedOn: day(2025, 2, 1)},
		library.Run{Number: 1, Status: library.Completed, FinishedOn: day(2025, 1, 1)})
	in := movieInput(a, b)

	rv := stats.YearReview(in, nil, 2025, time.UTC)
	k := firstKind(t, rv)
	if k.Rewatches != 3 {
		t.Fatalf("Rewatches = %d, want 3 (two of A, one of B; the dropped run and first runs are none)", k.Rewatches)
	}
	if k.MostRepeated == nil || k.MostRepeated.ItemID != 1 || k.MostRepeatedTimes != 2 {
		t.Fatalf("MostRepeated = %+v x%d, want A x2", k.MostRepeated, k.MostRepeatedTimes)
	}
	if k.MostRepeated.Title != "A" || k.MostRepeated.Cover != "a.jpg" || !k.MostRepeated.FinishedOn.Equal(*day(2025, 9, 1)) {
		t.Fatalf("MostRepeated = %+v, want A with its cover and its latest repeat", k.MostRepeated)
	}
	// every run's time counts in its own year, as on the statistics page
	approx(t, "time", k.Totals.TimeSeconds, 100*60*2+50*60*2)
	if k.Finished != 1 {
		t.Fatalf("Finished = %d, want 1 (the completed display run)", k.Finished)
	}

	rv24 := stats.YearReview(in, nil, 2024, time.UTC)
	if k := firstKind(t, rv24); k.Rewatches != 0 || k.MostRepeated != nil || k.MostRepeatedTimes != 0 {
		t.Fatalf("2024 = %d %+v: a first run is no repeat", k.Rewatches, k.MostRepeated)
	}
	approx(t, "2024 time", firstKind(t, rv24).Totals.TimeSeconds, 6000)

	// a tie goes to the latest repeat in the year
	c := withRunNumber(withTitle(movieRuntime(mkRow(3, library.Completed, day(2025, 12, 1)), 10), "C", ""), 2)
	c = withRuns(c, library.Run{Number: 1, Status: library.Completed, FinishedOn: day(2025, 1, 1)})
	d := withRunNumber(withTitle(movieRuntime(mkRow(4, library.Completed, day(2025, 4, 1)), 10), "D", ""), 2)
	rv = stats.YearReview(movieInput(d, c), nil, 2025, time.UTC)
	if k := firstKind(t, rv); k.MostRepeated == nil || k.MostRepeated.ItemID != 3 || k.MostRepeatedTimes != 1 || k.Rewatches != 2 {
		t.Fatalf("MostRepeated = %+v, want C (latest)", k.MostRepeated)
	}
}

func genreRow(id int64, minutes float64, genres ...string) library.Row {
	return withGenres(movieRuntime(mkRow(id, library.Completed, day(2025, 6, 1)), minutes), genres...)
}

func TestYearReviewTopGenresAndClimber(t *testing.T) {
	// 2025 by time: Action 600, Drama 300, Comedy 200, Mystery 150, Horror 100, Romance 50
	cur := movieInput(
		genreRow(1, 400, "Action"),
		genreRow(2, 200, "Action", "Drama"),
		genreRow(3, 100, "Drama", "Mystery"),
		genreRow(4, 200, "Comedy"),
		genreRow(5, 50, "Mystery"),
		genreRow(6, 100, "Horror"),
		genreRow(7, 50, "Romance"),
	)
	// 2024: Romance, Horror, Drama, Mystery, Action; Comedy absent
	prevRow := func(id int64, minutes float64, g string) library.Row {
		return withGenres(movieRuntime(mkRow(id, library.Completed, day(2024, 3, 1)), minutes), g)
	}
	prev := movieInput(prevRow(11, 500, "Romance"), prevRow(12, 400, "Horror"), prevRow(13, 300, "Drama"),
		prevRow(14, 200, "Mystery"), prevRow(15, 100, "Action"))
	k := firstKind(t, stats.YearReview(cur, prev, 2025, time.UTC))
	type rank struct {
		name       string
		rank, prev int
	}
	var got []rank
	for _, g := range k.TopGenres {
		got = append(got, rank{g.Name, g.Rank, g.PrevRank})
	}
	want := []rank{{"Action", 1, 5}, {"Drama", 2, 3}, {"Comedy", 3, 0}, {"Mystery", 4, 4}, {"Horror", 5, 2}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("top genres = %v, want %v", got, want)
	}
	g := k.TopGenres[0]
	approx(t, "Action seconds", g.Seconds, 600*60)
	approx(t, "Action share", g.Share, 600.0/1100.0)
	if g.Count != 2 {
		t.Fatalf("Action count = %d, want 2", g.Count)
	}
	if k.Climber == nil || k.Climber.Name != "Action" || k.Climber.PrevRank != 5 || k.Climber.Rank != 1 {
		t.Fatalf("climber = %+v, want Action from #5 to #1", k.Climber)
	}
	// without a previous year there is no climber and no previous rank
	k = firstKind(t, stats.YearReview(cur, nil, 2025, time.UTC))
	if k.Climber != nil || k.TopGenres[0].PrevRank != 0 {
		t.Fatalf("climber = %+v, prev rank %d: no previous data", k.Climber, k.TopGenres[0].PrevRank)
	}
	// the same ranks a year earlier: nothing climbed, no climber
	same := movieInput()
	for _, r := range cur[0].Rows {
		r.Entry.FinishedOn = day(2024, 6, 1)
		same[0].Rows = append(same[0].Rows, r)
	}
	k = firstKind(t, stats.YearReview(cur, same, 2025, time.UTC))
	if k.TopGenres[0].PrevRank != 1 {
		t.Fatalf("prev rank = %d, want 1", k.TopGenres[0].PrevRank)
	}
	if k.Climber != nil {
		t.Fatalf("climber = %+v, want none when the ranks are equal", k.Climber)
	}
}

func TestYearReviewGenresByEntriesWithoutTime(t *testing.T) {
	row := func(id int64, genres ...string) library.Row {
		return withGenres(mkRow(id, library.Completed, day(2025, 2, 2)), genres...)
	}
	in := []stats.Input{{PluginID: "p", Kind: bookKind(), Rows: []library.Row{
		row(1, "Fantasy"), row(2, "Fantasy", "Drama"), row(3, "Drama"), row(4, "Crime", "Fantasy"),
	}}}
	k := firstKind(t, stats.YearReview(in, nil, 2025, time.UTC))
	if len(k.TopGenres) != 3 || k.TopGenres[0].Name != "Fantasy" || k.TopGenres[0].Count != 3 || k.TopGenres[1].Name != "Drama" || k.TopGenres[2].Name != "Crime" {
		t.Fatalf("top genres = %+v, want Fantasy 3, Drama 2, Crime 1", k.TopGenres)
	}
	approx(t, "share", k.TopGenres[0].Share, 0.75)
}

func TestYearReviewKindWithoutGenres(t *testing.T) {
	kind := bookKind()
	kind.Genres = plugin.TermDef{}
	r := withGenres(mkRow(1, library.Completed, day(2025, 2, 2)), "Drama")
	k := firstKind(t, stats.YearReview([]stats.Input{{PluginID: "p", Kind: kind, Rows: []library.Row{r}}}, nil, 2025, time.UTC))
	if k.TopGenres != nil || k.Climber != nil {
		t.Fatalf("top genres = %+v, climber %+v: the kind has no genres", k.TopGenres, k.Climber)
	}
}

func TestYearReviewTopEntries(t *testing.T) {
	e := func(id int64, status library.Status, finished *time.Time, r *int) library.Row {
		row := withTitle(mkRow(id, status, finished), "T", "c.jpg")
		row.Entry.Rating = r
		return row
	}
	rows := []library.Row{
		e(1, library.Completed, day(2025, 1, 1), rating(9)),
		e(2, library.Completed, day(2025, 8, 1), rating(9)), // same rating, newer: first
		e(3, library.Completed, day(2025, 3, 1), nil),       // unrated: left out
		e(4, library.Completed, day(2025, 3, 1), rating(0)), // 0 is a rating
		e(5, library.Dropped, day(2025, 3, 1), rating(10)),  // not finished
		e(6, library.Completed, day(2024, 3, 1), rating(10)),
		e(7, library.Completed, day(2025, 5, 1), rating(7)),
		e(8, library.Completed, day(2025, 6, 1), rating(10)),
		e(9, library.Completed, day(2025, 6, 1), rating(2)),
	}
	k := firstKind(t, stats.YearReview([]stats.Input{{PluginID: "p", Kind: seriesKind(), Rows: rows}}, nil, 2025, time.UTC))
	var ids []int64
	for _, te := range k.TopEntries {
		ids = append(ids, te.ItemID)
	}
	if want := []int64{8, 2, 1, 7, 9}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("top entries = %v, want %v", ids, want)
	}
	if te := k.TopEntries[0]; te.Title != "T" || te.Cover != "c.jpg" || te.Rating == nil || *te.Rating != 10 || !te.FinishedOn.Equal(*day(2025, 6, 1)) {
		t.Fatalf("top entry = %+v", te)
	}
	// with fewer rated entries the explicit 0 is listed, the unrated one is not
	k = firstKind(t, stats.YearReview([]stats.Input{{PluginID: "p", Kind: seriesKind(), Rows: rows[:4]}}, nil, 2025, time.UTC))
	ids = nil
	for _, te := range k.TopEntries {
		ids = append(ids, te.ItemID)
	}
	if want := []int64{2, 1, 4}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("top entries = %v, want %v", ids, want)
	}
	if k.Rated != 3 || k.Ratings[0] != 1 || k.Ratings[9] != 2 || len(k.Ratings) != 11 {
		t.Fatalf("rated %d, ratings %v: the 0 counts, the unrated entry does not", k.Rated, k.Ratings)
	}
	approx(t, "avg", k.RatingAvg, 6)
}

func TestYearReviewMonths(t *testing.T) {
	book := func(id int64, status library.Status, m time.Month) library.Row {
		return mkRow(id, status, day(2025, m, 10))
	}
	in := []stats.Input{{PluginID: "p", Kind: bookKind(), Rows: []library.Row{
		book(1, library.Completed, time.March), book(2, library.Completed, time.March),
		book(3, library.Completed, time.December), book(4, library.Dropped, time.May),
	}}}
	k := firstKind(t, stats.YearReview(in, nil, 2025, time.UTC))
	if k.MonthsUnit != "entries" {
		t.Fatalf("unit = %q, want entries for a kind without time", k.MonthsUnit)
	}
	want := [12]float64{2: 2, 11: 1}
	if k.Months != want {
		t.Fatalf("months = %v, want %v", k.Months, want)
	}

	k = firstKind(t, stats.YearReview(movieInput(genreRow(1, 90)), nil, 2025, time.UTC))
	if k.MonthsUnit != "time" || k.Months[5] != 5400 {
		t.Fatalf("months = %v %q, want 5400 s in June", k.Months, k.MonthsUnit)
	}
}

func TestYearReviewAll(t *testing.T) {
	movies := stats.Input{PluginID: "pm", Kind: movieKind(), Rows: []library.Row{
		genreRow(1, 60, "Drama"), genreRow(2, 60, "drama", "Action"),
	}}
	shows := stats.Input{PluginID: "ps", Kind: showKind(), Rows: []library.Row{
		withGenres(withProgress(withKeys(withFields(mkRow(3, library.Completed, day(2025, 2, 1)),
			map[string]plugin.FieldValue{"runtime": {Num: num(30)}}), "episode"), map[string]float64{"episode": 10}), "Action"),
	}}
	books := stats.Input{PluginID: "pb", Kind: bookKind(), Rows: []library.Row{
		withGenres(mkRow(4, library.Completed, day(2025, 2, 1)), "DRAMA"), mkRow(5, library.Completed, day(2025, 3, 1)), mkRow(6, library.Completed, day(2025, 4, 1)),
	}}
	idle := stats.Input{PluginID: "pi", Kind: gameKind(), Rows: []library.Row{mkRow(7, library.Completed, day(2020, 1, 1))}}
	rv := stats.YearReview([]stats.Input{movies, shows, books, idle}, nil, 2025, time.UTC)
	if len(rv.Kinds) != 3 {
		t.Fatalf("kinds = %d, want 3 (the idle kind has no row)", len(rv.Kinds))
	}
	want := []stats.PluginTime{{PluginID: "ps", Seconds: 18000}, {PluginID: "pm", Seconds: 7200}}
	if !reflect.DeepEqual(rv.All.TimeByPlugin, want) {
		t.Fatalf("time by plugin = %+v, want %+v", rv.All.TimeByPlugin, want)
	}
	if rv.All.MostFinishedPlugin != "pb" {
		t.Fatalf("most finished = %q, want pb", rv.All.MostFinishedPlugin)
	}
	if rv.All.TopGenre != "Drama" {
		t.Fatalf("top genre = %q, want Drama (merged case-insensitively, ties by name)", rv.All.TopGenre)
	}
	empty := stats.YearReview([]stats.Input{idle}, nil, 2025, time.UTC)
	if len(empty.Kinds) != 0 || empty.All.MostFinishedPlugin != "" || empty.All.TopGenre != "" || len(empty.All.TimeByPlugin) != 0 {
		t.Fatalf("empty review = %+v", empty)
	}
}

func TestYearReviewGenresCountFinishedOnly(t *testing.T) {
	book := func(id int64, status library.Status, year int, genres ...string) library.Row {
		return withGenres(mkRow(id, status, day(year, 4, 4)), genres...)
	}
	cur := []stats.Input{{PluginID: "p", Kind: bookKind(), Rows: []library.Row{
		book(1, library.Completed, 2025, "Fantasy"), book(2, library.Completed, 2025, "Fantasy"),
		book(3, library.Completed, 2025, "Drama"),
		// dropped with a finish day: no finished entry, so no genre count
		book(4, library.Dropped, 2025, "Drama"), book(5, library.Dropped, 2025, "Drama"),
	}}}
	// the previous year: only a dropped Drama would put Drama first
	prev := []stats.Input{{PluginID: "p", Kind: bookKind(), Rows: []library.Row{
		book(11, library.Completed, 2024, "Fantasy"),
		book(12, library.Dropped, 2024, "Drama"), book(13, library.Dropped, 2024, "Drama"),
	}}}
	k := firstKind(t, stats.YearReview(cur, prev, 2025, time.UTC))
	if len(k.TopGenres) != 2 || k.TopGenres[0].Name != "Fantasy" || k.TopGenres[0].Count != 2 || k.TopGenres[1].Name != "Drama" || k.TopGenres[1].Count != 1 {
		t.Fatalf("top genres = %+v, want Fantasy 2, Drama 1 (finished only)", k.TopGenres)
	}
	approx(t, "share", k.TopGenres[0].Share, 2.0/3.0)
	if k.TopGenres[0].PrevRank != 1 || k.TopGenres[1].PrevRank != 0 || k.Climber != nil {
		t.Fatalf("prev ranks %d/%d, climber %+v: the dropped previous entries rank nothing", k.TopGenres[0].PrevRank, k.TopGenres[1].PrevRank, k.Climber)
	}

	// a kind with time: the time of every run counts, the count is finished only
	dropped := withProgress(withKeys(withGenres(movieRuntime(mkRow(2, library.Dropped, day(2025, 6, 1)), 100), "Action"), "position"),
		map[string]float64{"position": 1800})
	k = firstKind(t, stats.YearReview(movieInput(genreRow(1, 60, "Action"), dropped), nil, 2025, time.UTC))
	if g := k.TopGenres[0]; g.Count != 1 {
		t.Fatalf("Action count = %d, want 1 finished", g.Count)
	}
	approx(t, "Action seconds", k.TopGenres[0].Seconds, 3600+1800)
}

func TestYearReviewTopGenreCountsFinishedOnly(t *testing.T) {
	row := func(id int64, status library.Status, g string) library.Row {
		return withGenres(mkRow(id, status, day(2025, 2, 2)), g)
	}
	in := []stats.Input{{PluginID: "p", Kind: bookKind(), Rows: []library.Row{
		row(1, library.Completed, "Drama"), row(2, library.Dropped, "Action"), row(3, library.Dropped, "Action"),
	}}}
	if got := stats.YearReview(in, nil, 2025, time.UTC).All.TopGenre; got != "Drama" {
		t.Fatalf("top genre = %q, want Drama (the only finished one)", got)
	}
}

func TestYearReviewInclusion(t *testing.T) {
	// a dated dropped entry without time: nothing finished, no time
	dropped := []stats.Input{{PluginID: "p", Kind: bookKind(), Rows: []library.Row{mkRow(1, library.Dropped, day(2025, 2, 2))}}}
	if rv := stats.YearReview(dropped, nil, 2025, time.UTC); len(rv.Kinds) != 0 {
		t.Fatalf("kinds = %+v, want none", rv.Kinds)
	}
	// a finished repeat run of a kind without time
	r := withRunNumber(mkRow(2, library.Completed, day(2026, 2, 2)), 3)
	r = withRuns(r, library.Run{Number: 2, Status: library.Completed, FinishedOn: day(2025, 5, 5)},
		library.Run{Number: 1, Status: library.Completed, FinishedOn: day(2024, 5, 5)})
	repeat := []stats.Input{{PluginID: "p", Kind: bookKind(), Rows: []library.Row{r}}}
	if k := firstKind(t, stats.YearReview(repeat, nil, 2025, time.UTC)); k.Rewatches != 1 || k.Finished != 0 {
		t.Fatalf("rewatches/finished = %d/%d, want 1/0", k.Rewatches, k.Finished)
	}
}

func TestYearReviewMostRepeatedRatingFromItsEntry(t *testing.T) {
	// the repeat is a past run; the display run (rated) finished a year later
	r := withRunNumber(withRating(movieRuntime(mkRow(5, library.Completed, day(2026, 2, 2)), 10), 8), 3)
	r = withRuns(r, library.Run{Number: 2, Status: library.Completed, FinishedOn: day(2025, 5, 5), Rating: rating(3)},
		library.Run{Number: 1, Status: library.Completed, FinishedOn: day(2024, 5, 5)})
	other := withRating(movieRuntime(mkRow(6, library.Completed, day(2025, 1, 1)), 10), 2)
	k := firstKind(t, stats.YearReview(movieInput(other, r), nil, 2025, time.UTC))
	if k.MostRepeated == nil || k.MostRepeated.Rating == nil || *k.MostRepeated.Rating != 8 {
		t.Fatalf("most repeated = %+v, want the entry's rating 8", k.MostRepeated)
	}
}
