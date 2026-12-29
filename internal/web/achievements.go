package web

import (
	"slices"
	"strconv"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/stats"
)

// achievementsText is the count shown in the lists, "" without achievements.
func achievementsText(c library.AchievementCount) string {
	if c.Total == 0 {
		return ""
	}
	return strconv.Itoa(c.Unlocked) + " / " + strconv.Itoa(c.Total)
}

// achievementsView is the achievements section of an item: Done newest first
// (those without a known time last), Open in the source's order. CompletedOn
// is the day of the last unlock once every achievement is unlocked.
type achievementsView struct {
	Unlocked, Total, Pct int
	CompletedOn          string
	Done, Open           []achievementRow
}

type achievementRow struct{ Name, Description, Day string }

// buildAchievements is the section's view, nil without achievements. Unlock
// days are those of loc.
func buildAchievements(list []plugin.Achievement, loc *time.Location) *achievementsView {
	if len(list) == 0 {
		return nil
	}
	v := &achievementsView{Total: len(list)}
	sorted := slices.Clone(list)
	slices.SortStableFunc(sorted, func(a, b plugin.Achievement) int {
		switch {
		case a.UnlockedAt == nil && b.UnlockedAt == nil:
			return 0
		case a.UnlockedAt == nil:
			return 1
		case b.UnlockedAt == nil:
			return -1
		}
		return b.UnlockedAt.Compare(*a.UnlockedAt)
	})
	for _, a := range sorted {
		row := achievementRow{Name: a.Name, Description: a.Description}
		if !a.Unlocked {
			v.Open = append(v.Open, row)
			continue
		}
		if a.UnlockedAt != nil {
			row.Day = a.UnlockedAt.In(loc).Format("2006-01-02")
		}
		v.Done = append(v.Done, row)
	}
	v.Unlocked = len(v.Done)
	v.Pct = v.Unlocked * 100 / v.Total
	if v.Unlocked == v.Total {
		v.CompletedOn = v.Done[0].Day
	}
	return v
}

// reviewAchievementsShown caps the entries the review card lists as completed.
const reviewAchievementsShown = 5

// reviewAchievements is the achievements card of the year in review.
type reviewAchievements struct {
	Count, Entries       int
	EntriesLabel         string
	Busiest              string
	BusiestCount         int
	Best                 reviewEntry
	BestCount            int
	Completed            []reviewEntry
	CompletedCount, More int
	Last, LastDay        string
}

func reviewAchievementsOf(y *stats.AchievementsYear, m plugin.Manifest, k plugin.KindDef, byItem map[int64]library.Row) *reviewAchievements {
	if y == nil {
		return nil
	}
	v := &reviewAchievements{Count: y.Count, Entries: y.Entries, EntriesLabel: lowerFirst(reviewKindPlural(k)),
		Busiest: y.Busiest.String(), BusiestCount: y.BusiestCount, Best: reviewEntryOf(y.Best, 1, m, byItem), BestCount: y.BestCount,
		CompletedCount: len(y.Completed), Last: y.Last.Name, LastDay: y.Last.Day.Format("2 Jan")}
	if y.Entries == 1 {
		v.EntriesLabel = lowerFirst(k.Label)
	}
	// the latest ones when they do not all fit
	v.More = max(0, len(y.Completed)-reviewAchievementsShown)
	for i, te := range y.Completed[v.More:] {
		v.Completed = append(v.Completed, reviewEntryOf(te, i+1, m, byItem))
	}
	return v
}
