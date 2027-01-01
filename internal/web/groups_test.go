package web

import (
	"testing"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
)

func TestItemPageShowsGroups(t *testing.T) {
	e := newFixtureEnv(t, func(_, tv *plugintest.Plugin) {
		k := &tv.M.Kinds[0]
		k.Progress.GroupKey = "season"
		k.Sections = append(k.Sections, plugin.SectionDef{Type: plugin.SectionGroups})
	})
	d := tvShow("1", "Grouped")
	d.Groups = []plugin.GroupCount{{Number: 1, Units: 10}, {Number: 2, Units: 1}}
	e.addFixture(t, "tv", "show", d, library.Entry{Status: library.Active})
	b := e.get("/tv/tvdata/1").Body.String()
	mustContain(t, b, ">Episodes per season<", ">Season 1<", ">10 episodes<", ">Season 2<", ">1 episode<")
	mustNotContain(t, b, " more</summary>")

	// without counts there is no section
	e.addFixture(t, "tv", "show", tvShow("2", "Unknown"), library.Entry{Status: library.Active})
	mustNotContain(t, e.get("/tv/tvdata/2").Body.String(), "data-groups")

	// a long list folds
	long := tvShow("3", "Long")
	for n := 1; n <= 15; n++ {
		long.Groups = append(long.Groups, plugin.GroupCount{Number: n, Units: 20})
	}
	e.addFixture(t, "tv", "show", long, library.Entry{Status: library.Active})
	mustContain(t, e.get("/tv/tvdata/3").Body.String(), "Show 3 more</summary>", ">Season 15<")

	// a show that is not in the list shows what the source answers
	e.tv.Data = tvShow("4", "Live")
	e.tv.Data.Groups = []plugin.GroupCount{{Number: 1, Units: 7}}
	mustContain(t, e.get("/tv/tvdata/4").Body.String(), ">7 episodes<")
}
