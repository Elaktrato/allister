package stats

import (
	"sort"
	"strings"
	"time"

	"github.com/allister/allister/internal/library"
)

// Year review limits: the genres and entries a card lists.
const (
	reviewTopGenres  = 5
	reviewTopEntries = 5
)

// Units of KindYear.Months.
const (
	MonthsTime    = "time"
	MonthsEntries = "entries"
)

// RankedTerm is one genre of a kind's year. Genres rank by the time of every
// run when the kind measures time and by finished entries (completed display
// runs) otherwise (ties: the other measure, then the name); Count is always
// the finished entries. Share is the ranking measure over the kind's time or
// finished entries (an entry carries several genres, so shares do not add up
// to one). Rank is
// 1-based; PrevRank is the rank in the previous year, 0 when the genre had
// none there.
type RankedTerm struct {
	Name           string
	Count          int
	Seconds, Share float64
	Rank, PrevRank int
}

// TopEntry is one entry on a review card. Rating is the entry's rating (nil
// when unrated); FinishedOn is the finish day the card refers to; Cover is the
// item's stored cover path as is (a local file name or a remote URL).
type TopEntry struct {
	ItemID     int64
	Title      string
	Rating     *int
	FinishedOn time.Time
	Cover      string
}

// KindYear is the review of one kind for one year. Totals equal the
// statistics page's totals of that kind for the calendar year. Months holds
// the seconds per month (MonthsUnit MonthsTime) or, for a kind without a time
// measure, the finished entries per month (MonthsEntries). Ratings is the
// distribution over the rating scale 0-10 (unrated entries left out);
// Finished counts the completed display runs of the year. Rewatches counts
// the repeat runs (run number above 1) completed in the year; MostRepeated is
// the entry with the most of them (MostRepeatedTimes), nil without repeats.
// A kind has a KindYear only with a finished entry, time, a finished repeat
// run or an unlocked achievement in the year.
type KindYear struct {
	PluginID, Kind    string
	Totals            Totals
	TopGenres         []RankedTerm
	Climber           *RankedTerm
	Months            [12]float64
	MonthsUnit        string
	TopEntries        []TopEntry
	Ratings           []int
	RatingAvg         float64
	Rated, Finished   int
	Rewatches         int
	MostRepeated      *TopEntry
	MostRepeatedTimes int
	// Achievements is nil when none was unlocked in the year.
	Achievements *AchievementsYear
}

// PluginTime is the time one plugin's kinds measured in the year.
type PluginTime struct {
	PluginID string
	Seconds  float64
}

// AllYear compares the plugins: the time per plugin (most first, plugins
// without time left out), the plugin with the most finished entries and the
// genre with the most finished entries over every kind (merged
// case-insensitively). Empty strings mean none.
type AllYear struct {
	TimeByPlugin       []PluginTime
	MostFinishedPlugin string
	TopGenre           string
}

// Review is the year in review: the kinds with activity in the year, in input
// order, and the comparison across them.
type Review struct {
	Kinds []KindYear
	All   AllYear
}

// YearReview builds the review of the calendar year from the same inputs as
// the statistics page (no status filter): the numbers equal Build's for the
// period 1 January to 31 December. prev holds the inputs of the previous year
// and only feeds the genres' previous ranks (nil when unknown). A kind gets a
// review only when it has a finished entry, time, a finished repeat run or an
// unlocked achievement (Input.Unlocks, the caller's selection) in the year (a dated dropped entry alone is no activity). Finished dates are
// calendar days and keep their written day; loc is the configured zone the
// caller resolved the year in and does not shift them.
func YearReview(inputs []Input, prev []Input, year int, loc *time.Location) Review {
	_ = loc // stored dates are calendar days: no zone conversion applies
	opts := yearOptions(year)
	rep := Build(inputs, opts)
	facts, _ := collectFacts(inputs, opts)
	prevRanks := previousRanks(prev, year-1)

	var rv Review
	for i, in := range inputs {
		kr := rep.Kinds[i]
		rewatches, mostRepeated, mostTimes := repeats(facts[i])
		achievements := achievementsYear(in)
		if kr.Completed == 0 && kr.TimeSeconds == 0 && rewatches == 0 && achievements == nil {
			continue
		}
		hasTime := in.Kind.Stats != nil && in.Kind.Stats.Time != nil
		ky := KindYear{
			PluginID:          in.PluginID,
			Kind:              in.Kind.Key,
			Totals:            kr.Totals,
			Ratings:           append([]int(nil), kr.RatingDistribution[:]...),
			RatingAvg:         kr.RatingAverage,
			Rated:             kr.Rated,
			Finished:          kr.Completed,
			Rewatches:         rewatches,
			MostRepeated:      mostRepeated,
			MostRepeatedTimes: mostTimes,
			Achievements:      achievements,
		}
		if in.Kind.Genres.Enabled {
			ranked := rankGenres(facts[i], hasTime, kr.Totals)
			if ranks, ok := prevRanks[in.PluginID+"/"+in.Kind.Key]; ok {
				for j := range ranked {
					ranked[j].PrevRank = ranks[ranked[j].Name]
				}
			}
			if len(ranked) > reviewTopGenres {
				ranked = ranked[:reviewTopGenres]
			}
			ky.TopGenres = ranked
			ky.Climber = climber(ranked)
		}
		ky.Months, ky.MonthsUnit = months(facts[i], hasTime)
		ky.TopEntries = topEntries(facts[i])
		rv.Kinds = append(rv.Kinds, ky)
	}
	rv.All = allYear(rv.Kinds, inputs, facts)
	return rv
}

// yearOptions is the period of one calendar year with month buckets.
func yearOptions(year int) Options {
	from := time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(year, time.December, 31, 0, 0, 0, 0, time.UTC)
	return Options{From: &from, To: &to, Bucket: BucketMonth}
}

// previousRanks ranks the genres of every kind of prev in year, keyed by
// "plugin/kind" and then by genre name.
func previousRanks(prev []Input, year int) map[string]map[string]int {
	if len(prev) == 0 {
		return nil
	}
	opts := yearOptions(year)
	rep := Build(prev, opts)
	facts, _ := collectFacts(prev, opts)
	out := map[string]map[string]int{}
	for i, in := range prev {
		if !in.Kind.Genres.Enabled || len(facts[i]) == 0 {
			continue
		}
		hasTime := in.Kind.Stats != nil && in.Kind.Stats.Time != nil
		ranks := map[string]int{}
		for _, t := range rankGenres(facts[i], hasTime, rep.Kinds[i].Totals) {
			ranks[t.Name] = t.Rank
		}
		out[in.PluginID+"/"+in.Kind.Key] = ranks
	}
	return out
}

// genreTally is one genre of a year: its finished entries (completed
// display runs) and the time of every run that carries it.
type genreTally struct {
	name     string
	finished int
	seconds  float64
}

// tallyGenres counts the genres of facts, each once per row. With fold set,
// names merge case-insensitively and the first spelling wins. The result keeps
// the order of first appearance.
func tallyGenres(facts []rowFacts, fold bool, into []genreTally, index map[string]int) ([]genreTally, map[string]int) {
	if index == nil {
		index = map[string]int{}
	}
	for _, f := range facts {
		finished := !f.runOnly && f.row.Entry.Status == library.Completed
		seen := map[string]bool{}
		for _, name := range f.row.Item.Genres {
			if strings.TrimSpace(name) == "" {
				continue
			}
			key := name
			if fold {
				key = strings.ToLower(name)
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			i, ok := index[key]
			if !ok {
				i = len(into)
				index[key] = i
				into = append(into, genreTally{name: name})
			}
			if finished {
				into[i].finished++
			}
			if f.hasTime {
				into[i].seconds += f.seconds
			}
		}
	}
	return into, index
}

// rankGenres ranks every genre of one kind's facts with a positive ranking
// measure: the time of every run when the kind measures time, else the
// finished entries; ties go to the other measure, then to the name. Share is
// the measure over the kind's time or finished entries; Count is always the
// finished entries.
func rankGenres(facts []rowFacts, byTime bool, totals Totals) []RankedTerm {
	tally, _ := tallyGenres(facts, false, nil, nil)
	measure := func(g genreTally) (float64, float64) {
		if byTime {
			return g.seconds, float64(g.finished)
		}
		return float64(g.finished), g.seconds
	}
	var ranked []genreTally
	for _, g := range tally {
		if m, _ := measure(g); m > 0 {
			ranked = append(ranked, g)
		}
	}
	if len(ranked) == 0 {
		return nil
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		mi, si := measure(ranked[i])
		mj, sj := measure(ranked[j])
		if mi != mj {
			return mi > mj
		}
		if si != sj {
			return si > sj
		}
		return ranked[i].name < ranked[j].name
	})
	total := float64(totals.Completed)
	if byTime {
		total = totals.TimeSeconds
	}
	out := make([]RankedTerm, len(ranked))
	for i, g := range ranked {
		m, _ := measure(g)
		out[i] = RankedTerm{Name: g.name, Count: g.finished, Seconds: g.seconds, Rank: i + 1}
		if total > 0 {
			out[i].Share = m / total
		}
	}
	return out
}

// climber is the listed genre that rose the most places against the
// previous year (ties: the better current rank), nil when none rose.
func climber(ranked []RankedTerm) *RankedTerm {
	var best *RankedTerm
	for i := range ranked {
		t := ranked[i]
		if t.PrevRank == 0 || t.PrevRank <= t.Rank {
			continue
		}
		if best == nil || t.PrevRank-t.Rank > best.PrevRank-best.Rank {
			c := t
			best = &c
		}
	}
	return best
}

// months sums the year per month: the time of every run (as the time chart
// does) or, without a time measure, the completed display runs.
func months(facts []rowFacts, hasTime bool) ([12]float64, string) {
	var out [12]float64
	for _, f := range facts {
		if f.row.Entry.FinishedOn == nil {
			continue
		}
		m := int(f.row.Entry.FinishedOn.Month()) - 1
		switch {
		case hasTime && f.hasTime:
			out[m] += f.seconds
		case !hasTime && !f.runOnly && f.row.Entry.Status == library.Completed:
			out[m]++
		}
	}
	if hasTime {
		return out, MonthsTime
	}
	return out, MonthsEntries
}

// topEntries lists the highest-rated completed display runs of the year:
// rating first, then the newest finish day, then the item id. Unrated entries
// are left out; an explicit 0 is a rating.
func topEntries(facts []rowFacts) []TopEntry {
	var out []TopEntry
	for _, f := range facts {
		e := f.row.Entry
		if f.runOnly || e.Status != library.Completed || e.Rating == nil || e.FinishedOn == nil {
			continue
		}
		r := *e.Rating
		out = append(out, TopEntry{ItemID: f.row.Item.ID, Title: f.row.Title, Rating: &r, FinishedOn: day(*e.FinishedOn), Cover: f.row.Item.CoverPath})
	}
	sort.Slice(out, func(i, j int) bool {
		if *out[i].Rating != *out[j].Rating {
			return *out[i].Rating > *out[j].Rating
		}
		if !out[i].FinishedOn.Equal(out[j].FinishedOn) {
			return out[i].FinishedOn.After(out[j].FinishedOn)
		}
		return out[i].ItemID < out[j].ItemID
	})
	if len(out) > reviewTopEntries {
		out = out[:reviewTopEntries]
	}
	return out
}

// repeats counts the repeat runs (run number above 1) completed in the year,
// display or past, and finds the entry with the most of them: ties go to the
// latest such finish, then to the lower item id. The entry's rating is its
// own display run's.
func repeats(facts []rowFacts) (int, *TopEntry, int) {
	type acc struct {
		count  int
		latest time.Time
		row    library.Row
		rating *int
	}
	byItem := map[int64]*acc{}
	total := 0
	for _, f := range facts {
		e := f.row.Entry
		if e.RunNumber <= 1 || e.Status != library.Completed || e.FinishedOn == nil {
			continue
		}
		total++
		a, ok := byItem[f.row.Item.ID]
		if !ok {
			a = &acc{row: f.row, rating: f.displayRating}
			byItem[f.row.Item.ID] = a
		}
		a.count++
		if d := day(*e.FinishedOn); d.After(a.latest) {
			a.latest = d
		}
	}
	if total == 0 {
		return 0, nil, 0
	}
	var best *acc
	for _, a := range byItem {
		switch {
		case best == nil, a.count > best.count:
			best = a
		case a.count < best.count:
		case a.latest.After(best.latest):
			best = a
		case a.latest.Equal(best.latest) && a.row.Item.ID < best.row.Item.ID:
			best = a
		}
	}
	te := &TopEntry{ItemID: best.row.Item.ID, Title: best.row.Title, FinishedOn: best.latest, Cover: best.row.Item.CoverPath}
	if best.rating != nil {
		r := *best.rating
		te.Rating = &r
	}
	return total, te, best.count
}

// allYear compares the reviewed kinds per plugin, in input order on ties.
// The top genre has the most finished entries over every kind with genres,
// merged case-insensitively (the first spelling wins; ties by name).
func allYear(kinds []KindYear, inputs []Input, facts [][]rowFacts) AllYear {
	timed := map[string]bool{}
	for _, in := range inputs {
		if in.Kind.Stats != nil && in.Kind.Stats.Time != nil {
			timed[in.PluginID+"/"+in.Kind.Key] = true
		}
	}
	var order []string
	seconds, finished := map[string]float64{}, map[string]int{}
	for _, k := range kinds {
		if _, ok := finished[k.PluginID]; !ok {
			order = append(order, k.PluginID)
		}
		finished[k.PluginID] += k.Finished
		if timed[k.PluginID+"/"+k.Kind] {
			seconds[k.PluginID] += k.Totals.TimeSeconds
		}
	}
	var all AllYear
	most := 0
	for _, id := range order {
		if s := seconds[id]; s > 0 {
			all.TimeByPlugin = append(all.TimeByPlugin, PluginTime{PluginID: id, Seconds: s})
		}
		if finished[id] > most {
			most, all.MostFinishedPlugin = finished[id], id
		}
	}
	sort.SliceStable(all.TimeByPlugin, func(i, j int) bool {
		return all.TimeByPlugin[i].Seconds > all.TimeByPlugin[j].Seconds
	})
	var tally []genreTally
	var index map[string]int
	for i, in := range inputs {
		if in.Kind.Genres.Enabled {
			tally, index = tallyGenres(facts[i], true, tally, index)
		}
	}
	best := genreTally{}
	for _, g := range tally {
		if g.finished > best.finished || (g.finished == best.finished && g.finished > 0 && strings.ToLower(g.name) < strings.ToLower(best.name)) {
			best = g
		}
	}
	all.TopGenre = best.name
	return all
}
