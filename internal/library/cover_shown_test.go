package library

import (
	"strconv"
	"strings"
	"testing"

	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
)

// coverName is a stored cover file name (sha256 hex plus extension) made
// from c.
func coverName(c byte) string { return strings.Repeat(string(c), 64) + ".jpg" }

// TestCoverShown: a cover file counts as shown only when an entry the query
// lists has it as its item's cover; another user's covers, series covers,
// person images, banners, items without an entry, hidden rows and other
// kinds do not count.
func TestCoverShown(t *testing.T) {
	p := richBook(plugintest.WithID("flagged"))
	k := &p.M.Kinds[0]
	k.Fields = append(k.Fields, plugin.FieldDef{Key: "adult", Label: "Adult", Type: plugin.FieldEnum, EnumValues: []string{"yes", "no"}, Editable: true, Filterable: true})
	k.AdultField = "adult"
	e := newEnvWith(t, p)
	if _, err := e.db.Exec(`INSERT INTO users(id, created_at) VALUES (2, 't')`); err != nil {
		t.Fatal(err)
	}
	l, other := e.lib, New(e.db, e.reg).For(2)
	a, b, c, s, pi, ban, loose, show := coverName('a'), coverName('b'), coverName('c'), coverName('5'), coverName('9'), coverName('d'), coverName('e'), coverName('f')
	add := func(l *Library, pluginID, kind string, d plugin.ItemData, cover string) int64 {
		t.Helper()
		id, err := l.AddToList(bg, pluginID, kind, d, Entry{Status: Planned})
		if err != nil {
			t.Fatal(err)
		}
		if err := l.SetCoverPath(bg, id, cover); err != nil {
			t.Fatal(err)
		}
		return id
	}
	da := bookData("a")
	da.Fields["adult"] = plugin.FieldValue{Text: "no"}
	ida := add(l, "flagged", "book", da, a)
	db := bookData("b")
	db.Fields["adult"] = plugin.FieldValue{Text: "yes"}
	add(l, "flagged", "book", db, b)
	add(other, "flagged", "book", bookData("c"), c)
	add(l, "tv", "show", plugin.ItemData{ItemSummary: plugin.ItemSummary{Source: "tv", ID: "s1", Kind: "show", Titles: []plugin.Title{{Lang: "en", Text: "Show"}}}}, show)
	// an item without an entry is on no list
	idl := mustSave(t, l, "flagged", "book", bookData("loose"))
	if err := l.SetCoverPath(bg, idl, loose); err != nil {
		t.Fatal(err)
	}
	if _, err := l.CreateSeries(bg, ida, "Saga"); err != nil {
		t.Fatal(err)
	}
	if err := l.SaveCredits(bg, ida, []plugin.Credit{{Role: "author", Person: plugin.PersonRef{ID: "p1", Name: "Writer"}}}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`UPDATE series SET cover_path = '` + s + `' WHERE user_id = 1`,
		`UPDATE people SET image_path = '` + pi + `'`,
		`UPDATE items SET banner_path = '` + ban + `' WHERE id = ` + strconv.FormatInt(ida, 10),
	} {
		if _, err := e.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	q := Query{PluginID: "flagged", Kind: "book"}
	hidden := q
	hidden.HideField = "adult"
	active := q
	st := Active
	active.Status = &st
	for _, tc := range []struct {
		what string
		q    Query
		name string
		want bool
	}{
		{"the item's cover", q, a, true},
		{"an adult item's cover", q, b, true},
		{"an adult item's cover while hidden", hidden, b, false},
		{"a cover while adult items are hidden", hidden, a, true},
		{"another user's cover", q, c, false},
		{"a series cover", q, s, false},
		{"a person image", q, pi, false},
		{"a banner", q, ban, false},
		{"an item without an entry", q, loose, false},
		{"another kind's cover", q, show, false},
		{"a status the entry does not have", active, a, false},
		{"the other kind's own query", Query{PluginID: "tv", Kind: "show"}, show, true},
		{"empty", q, "", false},
		{"unknown", q, coverName('0'), false},
	} {
		got, err := l.CoverShown(bg, tc.q, tc.name)
		if err != nil {
			t.Fatalf("%s: %v", tc.what, err)
		}
		if got != tc.want {
			t.Errorf("%s: %v, want %v", tc.what, got, tc.want)
		}
	}
	// the other user sees its own cover only
	if got, err := other.CoverShown(bg, q, c); err != nil || !got {
		t.Errorf("user 2's own cover: %v %v", got, err)
	}
	if got, err := other.CoverShown(bg, q, a); err != nil || got {
		t.Errorf("user 1's cover through user 2: %v %v", got, err)
	}
	// a bad query is an error, never true
	if got, err := l.CoverShown(bg, Query{PluginID: "flagged", Kind: "book", HideField: "nope"}, a); err == nil || got {
		t.Errorf("bad query: %v %v", got, err)
	}
}

// TestCoverShownUsesTheCoverIndex: every /p/ cover request runs CoverShown
// once per kind, so the statement finds the row through the
// items_user_cover index (migration 00035) instead of walking every item of
// the user's plugin and kind.
func TestCoverShownUsesTheCoverIndex(t *testing.T) {
	e := newEnv(t)
	for _, q := range []Query{{PluginID: "book", Kind: "book"}, {PluginID: "book", Kind: "book", Text: "x"}} {
		query, args, err := e.lib.coverShownSQL(q, coverName('a'))
		if err != nil {
			t.Fatal(err)
		}
		rows, err := e.db.Query(`EXPLAIN QUERY PLAN `+query, args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(plan, "\n"), "INDEX items_user_cover (user_id=? AND plugin_id=? AND kind=? AND cover_path=?)") {
			t.Errorf("text %q: the plan does not use items_user_cover:\n%s", q.Text, strings.Join(plan, "\n"))
		}
	}
}
