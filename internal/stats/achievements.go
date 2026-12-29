package stats

import (
	"time"

	"github.com/allister/allister/internal/library"
)

// Unlock is one achievement unlocked in the reviewed year. Day is its
// calendar day in the user's time zone (UTC midnight, like every date here).
type Unlock struct {
	ItemID int64
	Name   string
	Day    time.Time
}

// AchievementsYear is what a kind's achievements add to a year review: how
// many were unlocked and in how many entries, the busiest month, the entry
// with the most of them (ties: the one that got there first) and the entries
// that got their last missing achievement in the year, oldest first.
type AchievementsYear struct {
	Count, Entries int
	Busiest        time.Month
	BusiestCount   int
	Best           TopEntry
	BestCount      int
	Completed      []TopEntry
	First, Last    Unlock
}

// achievementsYear sums up the input's unlocks (oldest first), nil without any.
func achievementsYear(in Input) *AchievementsYear {
	if len(in.Unlocks) == 0 {
		return nil
	}
	rows := make(map[int64]library.Row, len(in.Rows))
	for _, r := range in.Rows {
		rows[r.Item.ID] = r
	}
	entry := func(id int64, day time.Time) TopEntry {
		r := rows[id]
		return TopEntry{ItemID: id, Title: r.Title, Rating: r.Entry.Rating, FinishedOn: day, Cover: r.Item.CoverPath}
	}
	y := &AchievementsYear{Count: len(in.Unlocks), First: in.Unlocks[0], Last: in.Unlocks[len(in.Unlocks)-1]}
	var months [13]int
	perItem, last := map[int64]int{}, map[int64]time.Time{}
	for _, u := range in.Unlocks {
		months[u.Day.Month()]++
		perItem[u.ItemID]++
		last[u.ItemID] = u.Day
		if perItem[u.ItemID] > y.BestCount {
			y.BestCount, y.Best.ItemID = perItem[u.ItemID], u.ItemID
		}
	}
	y.Entries = len(perItem)
	y.Best = entry(y.Best.ItemID, last[y.Best.ItemID])
	for m := time.January; m <= time.December; m++ {
		if months[m] > y.BusiestCount {
			y.Busiest, y.BusiestCount = m, months[m]
		}
	}
	for _, id := range in.Completed {
		y.Completed = append(y.Completed, entry(id, last[id]))
	}
	return y
}
