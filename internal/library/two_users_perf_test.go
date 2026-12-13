package library

import (
	"fmt"
	"strings"
	"testing"
)

// TestTwoUsersListUsesTheUserIndex: a user's list never walks another
// user's items. User 1 holds many entries and user 2 a few; user 2's list
// answers only its own, and every list statement (the count and the page,
// with the common filters and sorts) finds the items through an index that
// starts with user_id instead of scanning the items or entries of every
// user. Without statistics (Allister runs no ANALYZE) the plan does not
// depend on the data, so this is the deterministic form of the two-user
// performance check.
func TestTwoUsersListUsesTheUserIndex(t *testing.T) {
	e, u1, u2 := twoUsers(t)
	for i := range 300 {
		addBook(t, u1, fmt.Sprintf("one-%d", i), fp(100), Entry{Status: Active, Progress: map[string]float64{"pages": 3}})
	}
	for i := range 3 {
		addBook(t, u2, fmt.Sprintf("two-%d", i), fp(100), Entry{Status: Active})
	}
	pg, err := u2.List(bg, Query{PluginID: "book", Kind: "book"}, "en")
	if err != nil || pg.Total != 3 || len(pg.Rows) != 3 {
		t.Fatalf("user 2's list: total %d, %d rows, %v", pg.Total, len(pg.Rows), err)
	}
	active := Active
	// the statements List runs (its count and loadRows' page, without the
	// selected columns)
	for _, tc := range []struct {
		name string
		q    Query
	}{
		{"plain", Query{PluginID: "book", Kind: "book"}},
		{"text", Query{PluginID: "book", Kind: "book", Text: "two"}},
		{"status", Query{PluginID: "book", Kind: "book", Status: &active}},
		{"title sort", Query{PluginID: "book", Kind: "book", Sort: Sort{Kind: SortTitle}}},
		{"rating sort", Query{PluginID: "book", Kind: "book", Sort: Sort{Kind: SortRating, Desc: true}}},
		{"progress sort", Query{PluginID: "book", Kind: "book", Sort: Sort{Kind: SortProgress}}},
	} {
		q := tc.q
		c, err := u2.compile(q)
		if err != nil {
			t.Fatal(err)
		}
		whereSQL, whereArgs := c.where()
		order, orderArgs, err := c.orderBy(q.Sort, "en")
		if err != nil {
			t.Fatal(err)
		}
		for name, stmt := range map[string]struct {
			sql  string
			args []any
		}{
			"count": {`SELECT COUNT(*)` + fromSQL + whereSQL, u2.userArgs(whereArgs...)},
			"page":  {`SELECT items.id` + fromSQL + whereSQL + order + ` LIMIT 50`, append(u2.userArgs(whereArgs...), orderArgs...)},
		} {
			plan := queryPlan(t, e, stmt.sql, stmt.args...)
			if !strings.Contains(plan, "SEARCH items USING") || !strings.Contains(plan, "(user_id=?") {
				t.Errorf("%s %s: items are not found by user:\n%s", tc.name, name, plan)
			}
			for _, scan := range []string{"SCAN items", "SCAN e", "SCAN entries", "SCAN entry_runs", "SCAN r\n"} {
				if strings.Contains(plan+"\n", scan) {
					t.Errorf("%s %s: the plan has %q:\n%s", tc.name, name, scan, plan)
				}
			}
		}
	}
}

// queryPlan is the EXPLAIN QUERY PLAN of query, one detail per line.
func queryPlan(t *testing.T, e *env, query string, args ...any) string {
	t.Helper()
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
	if err := closeRows(rows); err != nil {
		t.Fatal(err)
	}
	return strings.Join(plan, "\n")
}
