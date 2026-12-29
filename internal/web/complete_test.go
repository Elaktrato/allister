package web

import (
	"context"
	"maps"
	"net/url"
	"testing"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugins/book"
	"github.com/allister/allister/internal/plugins/game"
	"github.com/allister/allister/internal/plugins/movie"
)

// Completing an entry in the edit dialog fills its progress to the known
// totals; a value changed in the form wins.
func TestEditCompletedFillsProgress(t *testing.T) {
	type m = map[string]float64
	for _, tc := range []struct {
		name   string
		from   library.Status
		stored m
		pages  float64 // 0: unknown
		form   url.Values
		want   m
	}{
		{"unchanged progress", library.Active, m{"pages": 40}, 300, url.Values{"progress.pages": {"40"}}, m{"pages": 300}},
		{"no progress yet", library.Planned, nil, 300, url.Values{"progress.pages": {""}}, m{"pages": 300}},
		{"field not posted", library.Active, m{"pages": 40}, 300, nil, m{"pages": 300}},
		{"a typed value wins", library.Active, m{"pages": 40}, 300, url.Values{"progress.pages": {"250"}}, m{"pages": 250}},
		{"unknown total", library.Active, m{"pages": 40}, 0, url.Values{"progress.pages": {"40"}}, m{"pages": 40}},
		{"switched to percent", library.Active, m{"pages": 40}, 300, url.Values{"progress_keys": {"percent"}, "progress.percent": {""}}, m{"percent": 100}},
		{"completed before without progress", library.Completed, nil, 300, url.Values{"progress.pages": {"0"}}, m{"pages": 300}},
		{"completed before keeps its progress", library.Completed, m{"pages": 250}, 300, url.Values{"progress.pages": {"250"}}, m{"pages": 250}},
		{"completed before, cleared", library.Completed, m{"pages": 250}, 300, url.Values{"progress.pages": {""}}, m{"pages": 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newFixtureEnv(t)
			d := bookItem("1", "Paged")
			if tc.pages > 0 {
				d.Fields["pages"] = plugin.FieldValue{Num: num(tc.pages)}
			}
			id := e.addFixture(t, "book", "book", d, library.Entry{Status: tc.from, Progress: tc.stored})
			form := url.Values{"status": {"completed"}}
			maps.Copy(form, tc.form)
			if rec := e.do("POST", "/list/"+idStr(id)+"/edit", form, true); rec.Code != 204 {
				t.Fatal(rec.Code, rec.Body.String())
			}
			if en := e.entryOf(t, id); en.Status != library.Completed || !maps.Equal(en.Progress, tc.want) {
				t.Fatalf("%s %v, want %v", en.Status, en.Progress, tc.want)
			}
		})
	}
	// another status fills nothing
	e := newFixtureEnv(t)
	d := bookItem("1", "Paged")
	d.Fields["pages"] = plugin.FieldValue{Num: num(300)}
	id := e.addFixture(t, "book", "book", d, library.Entry{Status: library.Active, Progress: m{"pages": 40}})
	e.do("POST", "/list/"+idStr(id)+"/edit", url.Values{"status": {"paused"}, "progress.pages": {"40"}}, true)
	if en := e.entryOf(t, id); en.Progress["pages"] != 40 {
		t.Fatalf("paused: %v", en.Progress)
	}
}

// Adding an item as completed fills its progress too, from a source and by hand.
func TestAddCompletedFillsProgress(t *testing.T) {
	e := newFixtureEnv(t)
	e.tv.Data = tvWithEpisodes("7", "Done", 12)
	if rec := e.do("POST", "/tv/tvdata/7/add", url.Values{"status": {"completed"}, "progress.episode": {""}}, false); rec.Code != 303 {
		t.Fatal(rec.Code, rec.Body.String())
	}
	var id int64
	if err := e.d.QueryRow(`SELECT id FROM items WHERE source_id = '7'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if en := e.entryOf(t, id); en.Progress["episode"] != 12 {
		t.Fatalf("added: %v", en.Progress)
	}
	for typed, want := range map[string]float64{"": 183, "20": 20} {
		e := newFixtureEnv(t)
		it := e.createAt(t, "/book/manual/new", url.Values{"title": {"Earthsea"}, "field.pages": {"183"}, "status": {"completed"}, "progress.pages": {typed}}, nil)
		if en := e.entryOf(t, it.ID); en.Progress["pages"] != want {
			t.Fatalf("manual, typed %q: %v", typed, en.Progress)
		}
	}
}

// The real kinds with a time: an audiobook's listened time and a movie's
// position move to the length, a game's playtime is the user's own.
func TestCompletedFillsTimeOfRealKinds(t *testing.T) {
	e := newEnvWith(t, withPlugins(book.New(book.Options{}), movie.New(movie.Options{}), game.New(game.Options{})))
	for _, id := range []string{"book", "movie", "game"} {
		if err := e.reg.For(1).SetEnabled(context.Background(), id, true); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		plugin, kind, form string
		stored             map[string]float64
		field, value       string
		key                string
		want               float64
	}{
		{"book", "audiobook", "progress.listened", nil, "field.length", "1017", "listened", 1017 * 60},
		{"movie", "movie", "progress.position", nil, "field.runtime", "136", "position", 136 * 60},
		{"game", "game", "progress.playtime", nil, "field.time_main", "600", "playtime", 0},
	} {
		form := url.Values{"title": {"Real " + tc.kind}, tc.field: {tc.value}, "status": {"active"}}
		it := e.createAt(t, "/"+tc.plugin+"/manual/new?kind="+tc.kind, form, nil)
		if it.Fields[tc.field[len("field."):]].Num == nil {
			t.Fatalf("%s: %s not saved", tc.kind, tc.field)
		}
		if rec := e.do("POST", "/list/"+idStr(it.ID)+"/edit", url.Values{"status": {"completed"}, tc.form: {"0:00:00"}}, true); rec.Code != 204 {
			t.Fatal(tc.kind, rec.Code, rec.Body.String())
		}
		if en := e.entryOf(t, it.ID); en.Progress[tc.key] != tc.want {
			t.Errorf("%s: %v, want %s %v", tc.kind, en.Progress, tc.key, tc.want)
		}
	}
}
