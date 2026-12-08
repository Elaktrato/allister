package guard

// The scope guard: SQL text in production code that names a table carrying
// user_id must bind a user for every reference to such a table.
//
// Known limits (each pinned by a planted case in TestScopeScannerLimits):
//   - A query that touches only child tables (entries, runs, ...) is invisible
//     by design: children inherit the user through their parent, and the
//     library's ownership checks protect them.
//   - Table names that come from a variable, a constant of another package or
//     a fmt.Sprintf argument are not seen (the text has no table name).
//   - Fragments joined at run time (strings.Join, appends) are judged one
//     string at a time, so a complete query split over strings fails safe: the
//     fragment naming the table is reported.
//   - Only conditions of the form <alias-or-table>.user_id = <bound value> (or
//     user_id IN (bound values)) cover a reference. A Go-side operand (such as
//     l.userID) is folded to a placeholder.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/allister/allister/internal/db"
)

// scopedTables are the tables that carry user_id (their children inherit the
// user through their parent). SQL that reads or writes one of them must say
// which user it means.
var scopedTables = []string{"items", "people", "item_aliases", "series", "lists", "user_tags", "goals", "imports", "source_refresh_runs", "notified_sequels", "fonts"}

// crossUserSQL lists the few statements that deliberately span users (cover
// reference sweep, user deletion, admin counts). Key "<file>:<Func>" or
// "<file>"; the value is the reason.
var crossUserSQL = map[string]string{
	"internal/db/migrate_00029_user_scope.go":                   "migration copies whole tables",
	"internal/library/library.go:Store.ImageReferenced":         "cover reference sweep across users (content-hash files are shared)",
	"internal/library/upgrades.go:Store.applyProgressUpgrade":   "instance progress upgrades over every user's items",
	"internal/appearance/fontstore.go:FontStore.fileReferenced": "a shared font file is removed only when no user references it",
	"internal/importer/runner.go:reconcile":                     "matches imports with their jobs across users",
	"internal/importer/runner.go:Runner.importOwner":            "an import_run job learns its import's owner",
	"internal/library/admin.go:Store.EntryCounts":               "admin counts: entries per user (numbers only)",
}

// offence is one SQL text that names a user table more often than it
// constrains its user.
type offence struct{ File, Func, Table, SQL string }

var (
	tblAlt    = strings.Join(scopedTables, "|")
	bound     = `(?:\?\d*|:\w+|\$\d+|@\w+)`
	stmtRe    = regexp.MustCompile(`(?is)\bselect\b.*\bfrom\b|\binsert\s+(?:or\s+\w+\s+)?into\s+\w+\s*(?:\(|values\b|select\b|default\b)|\bupdate\s+(?:or\s+\w+\s+)?\w+(?:\s+(?:as\s+)?\w+)?\s+set\b|\bdelete\s+from\s+\w+|\b(?:where|join)\b`)
	fromRef   = regexp.MustCompile(`(?i)\b(?:from|join)\s+(` + tblAlt + `)\b(?:\s+(?:as\s+)?(\w+))?`)
	updRef    = regexp.MustCompile(`(?i)\bupdate\s+(?:or\s+\w+\s+)?(` + tblAlt + `)\b(?:\s+(?:as\s+)?(\w+))?`)
	commaRef  = regexp.MustCompile(`(?i),\s*(` + tblAlt + `)\b(?:\s+(?:as\s+)?(\w+))?`)
	insRef    = regexp.MustCompile(`(?is)\binsert\s+(?:or\s+\w+\s+)?into\s+(` + tblAlt + `)\b\s*(?:\(([^)]*)\))?`)
	setClause = regexp.MustCompile(`(?is)\bset\b.*?(?:\bwhere\b|$)`)
	condEq    = regexp.MustCompile(`(?i)(?:\b(\w+)\.)?\buser_id\s*=\s*` + bound)
	condEqRev = regexp.MustCompile(`(?i)` + bound + `\s*=\s*(?:(\w+)\.)?\buser_id\b`)
	condIn    = regexp.MustCompile(`(?i)(?:\b(\w+)\.)?\buser_id\s+in\s*\(\s*` + bound + `(?:\s*,\s*` + bound + `)*\s*\)`)
	userIDCol = regexp.MustCompile(`(?i)\buser_id\b`)
	nonAlias  = map[string]bool{"where": true, "join": true, "on": true, "left": true, "right": true, "inner": true, "outer": true, "cross": true, "natural": true, "set": true, "order": true, "group": true, "limit": true, "using": true, "union": true, "values": true, "select": true, "having": true, "returning": true, "default": true, "except": true, "intersect": true, "window": true}
)

// scopedRef is one reference to a scoped table in a SQL text; key is its
// alias, or the table name when it has none.
type scopedRef struct {
	table, key string
	covered    bool
}

func refKey(table, alias string) string {
	if alias != "" && !nonAlias[strings.ToLower(alias)] {
		return strings.ToLower(alias)
	}
	return strings.ToLower(table)
}

// sqlOffence reports whether text is SQL with a reference to a scoped table
// that no bound user condition covers; it returns the uncovered table names.
func sqlOffence(text string) (string, bool) {
	if !stmtRe.MatchString(text) {
		return "", false
	}
	var refs []*scopedRef
	for _, m := range fromRef.FindAllStringSubmatch(text, -1) {
		refs = append(refs, &scopedRef{table: strings.ToLower(m[1]), key: refKey(m[1], m[2])})
	}
	for _, m := range updRef.FindAllStringSubmatch(text, -1) {
		refs = append(refs, &scopedRef{table: strings.ToLower(m[1]), key: refKey(m[1], m[2])})
	}
	// comma joins: only inside a FROM list (a FROM with no WHERE, SELECT, ON,
	// SET or VALUES between it and the comma)
	for _, ix := range commaRef.FindAllStringSubmatchIndex(text, -1) {
		before := strings.ToLower(text[:ix[0]])
		f := strings.LastIndex(before, "from")
		if f < 0 || regexp.MustCompile(`\b(?:where|select|on|set|values)\b`).MatchString(before[f:]) {
			continue
		}
		alias := ""
		if ix[4] >= 0 {
			alias = text[ix[4]:ix[5]]
		}
		refs = append(refs, &scopedRef{table: strings.ToLower(text[ix[2]:ix[3]]), key: refKey(text[ix[2]:ix[3]], alias)})
	}
	// an INSERT is covered by naming user_id in its column list
	for _, m := range insRef.FindAllStringSubmatch(text, -1) {
		if !userIDCol.MatchString(m[2]) {
			refs = append(refs, &scopedRef{table: strings.ToLower(m[1]), key: strings.ToLower(m[1])})
		}
	}
	if len(refs) == 0 {
		return "", false
	}
	// conditions: the SET clause of an UPDATE is not one
	cond := setClause.ReplaceAllStringFunc(text, func(m string) string {
		if strings.HasSuffix(strings.ToLower(strings.TrimRight(m, " \t\r\n")), "where") {
			return " WHERE "
		}
		return " "
	})
	var quals []string
	for _, re := range []*regexp.Regexp{condEq, condEqRev, condIn} {
		for _, m := range re.FindAllStringSubmatch(cond, -1) {
			quals = append(quals, strings.ToLower(m[1]))
		}
	}
	// each condition covers one reference: a qualified one the reference
	// with that alias or table name, an unqualified one any
	used := make([]bool, len(quals))
	for i, q := range quals {
		if q == "" {
			continue
		}
		for _, r := range refs {
			if !r.covered && r.key == q {
				r.covered, used[i] = true, true
				break
			}
		}
	}
	for i, q := range quals {
		if q != "" || used[i] {
			continue
		}
		for _, r := range refs {
			if !r.covered {
				r.covered = true
				break
			}
		}
	}
	seen := map[string]bool{}
	var names []string
	for _, r := range refs {
		if !r.covered && !seen[r.table] {
			seen[r.table] = true
			names = append(names, r.table)
		}
	}
	if len(names) == 0 {
		return "", false
	}
	sort.Strings(names)
	return strings.Join(names, ","), true
}

// foldString folds e into one text: string literals, + chains and
// identifiers naming string constants. Any other operand becomes a bound-value placeholder.
// ok is false when e holds no string at all.
func foldString(e ast.Expr, consts map[string]string) (string, bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			if s, err := strconv.Unquote(x.Value); err == nil {
				return s, true
			}
		}
	case *ast.Ident:
		if s, ok := consts[x.Name]; ok {
			return s, true
		}
	case *ast.ParenExpr:
		return foldString(x.X, consts)
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return "", false
		}
		l, lok := foldString(x.X, consts)
		r, rok := foldString(x.Y, consts)
		if !lok && !rok {
			return "", false
		}
		if !lok {
			l = " ? "
		}
		if !rok {
			r = " ? "
		}
		return l + r, true
	}
	return "", false
}

// collectConsts returns the string constants and variables of one package
// (top-level), resolving constants that refer to each other.
func collectConsts(files []*ast.File) map[string]string {
	consts := map[string]string{}
	for pass := 0; pass < 4; pass++ {
		for _, f := range files {
			for _, d := range f.Decls {
				gd, ok := d.(*ast.GenDecl)
				if !ok || (gd.Tok != token.CONST && gd.Tok != token.VAR) {
					continue
				}
				for _, sp := range gd.Specs {
					vs := sp.(*ast.ValueSpec)
					for i, n := range vs.Names {
						if i < len(vs.Values) {
							if s, ok := foldString(vs.Values[i], consts); ok {
								consts[n.Name] = s
							}
						}
					}
				}
			}
		}
	}
	return consts
}

// unitName names a top-level function ("Recv.Method" or "Func").
func funcName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	t := fd.Recv.List[0].Type
	for {
		switch x := t.(type) {
		case *ast.StarExpr:
			t = x.X
			continue
		case *ast.IndexExpr:
			t = x.X
			continue
		case *ast.Ident:
			return x.Name + "." + fd.Name.Name
		}
		return "?." + fd.Name.Name
	}
}

// scopeOffences returns the SQL strings of files (one package, token file
// set fset) that touch a user table without a user_id condition.
func scopeOffences(fset *token.FileSet, files []*ast.File, consts map[string]string) []offence {
	var out []offence
	for _, f := range files {
		file := fset.Position(f.Pos()).Filename
		scan := func(unit string, n ast.Node) {
			var walk func(n ast.Node) bool
			walk = func(n ast.Node) bool {
				e, ok := n.(ast.Expr)
				if !ok {
					return true
				}
				switch e.(type) {
				case *ast.BasicLit, *ast.BinaryExpr:
				default:
					return true
				}
				text, ok := foldString(e, consts)
				if !ok {
					return true
				}
				if tbl, bad := sqlOffence(text); bad {
					out = append(out, offence{File: file, Func: unit, Table: tbl, SQL: text})
				}
				// the string parts are folded; calls and other operands inside the
				// chain are still inspected
				if be, ok := e.(*ast.BinaryExpr); ok {
					var leaves func(x ast.Expr)
					leaves = func(x ast.Expr) {
						switch y := x.(type) {
						case *ast.BinaryExpr:
							if y.Op == token.ADD {
								leaves(y.X)
								leaves(y.Y)
								return
							}
						case *ast.ParenExpr:
							leaves(y.X)
							return
						case *ast.BasicLit, *ast.Ident:
							return
						}
						ast.Inspect(x, walk)
					}
					leaves(be)
				}
				return false
			}
			ast.Inspect(n, walk)
		}
		for _, d := range f.Decls {
			switch x := d.(type) {
			case *ast.FuncDecl:
				if x.Body != nil {
					scan(funcName(x), x.Body)
				}
			case *ast.GenDecl:
				if x.Tok != token.CONST && x.Tok != token.VAR {
					continue
				}
				for _, sp := range x.Specs {
					vs := sp.(*ast.ValueSpec)
					name := "const:"
					if len(vs.Names) > 0 {
						name += vs.Names[0].Name
					}
					for _, v := range vs.Values {
						scan(name, v)
					}
				}
			}
		}
	}
	return out
}

// scanSource parses one in-memory source and returns its offences.
func scanSource(t *testing.T, src string) []offence {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	return scopeOffences(fset, []*ast.File{f}, collectConsts([]*ast.File{f}))
}

func TestScopeScannerFlagsPlantedSQL(t *testing.T) {
	cases := []struct {
		name, src string
		want      int
		fn        string
	}{
		{"unscoped select", "package p\nfunc F() { _ = `SELECT id FROM items WHERE id = ?` }", 1, "F"},
		{"scoped select", "package p\nfunc F() { _ = `SELECT id FROM items WHERE user_id = ? AND id = ?` }", 0, ""},
		{"union with one scoped side", "package p\nfunc F() { _ = `SELECT 1 FROM items WHERE user_id = ?1 UNION SELECT item_id FROM item_aliases WHERE plugin_id = ?` }", 1, "F"},
		{"const table name", "package p\nconst tablePeople = \"people\"\nfunc F() { _ = \"DELETE FROM \" + tablePeople + \" WHERE id = ?\" }", 1, "F"},
		{"insert with user column", "package p\nfunc F() { _ = `INSERT INTO items(user_id, plugin_id) VALUES (?, ?)` }", 0, ""},
		{"insert without user column", "package p\nfunc F() { _ = `INSERT INTO items(plugin_id) VALUES (?)` }", 1, "F"},
		{"select list is no condition", "package p\nfunc F() { _ = `SELECT user_id FROM imports WHERE id = ?` }", 1, "F"},
		{"not sql", "package p\nfunc F() { _ = \"could not remove from items list\" }", 0, ""},
		{"child table", "package p\nfunc F() { _ = `SELECT * FROM entries WHERE item_id = ?` }", 0, ""},
		{"join both scoped", "package p\nfunc F() { _ = `SELECT 1 FROM series s JOIN items i ON i.id = s.linked_item_id WHERE s.user_id = ?1 AND i.user_id = ?1` }", 0, ""},
		{"const unit", "package p\nconst identityWhere = `id = (SELECT id FROM items WHERE plugin_id = ?)`", 1, "const:identityWhere"},
		{"method name", "package p\ntype L struct{}\nfunc (l *L) M() { _ = `DELETE FROM goals WHERE id = ?` }", 1, "L.M"},
		{"dynamic operand", "package p\nfunc F(w string) { _ = \"SELECT id FROM lists WHERE \" + w }", 1, "F"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := scanSource(t, c.src)
			if len(got) != c.want {
				t.Fatalf("got %d offences %+v, want %d", len(got), got, c.want)
			}
			if c.want == 1 && got[0].Func != c.fn {
				t.Errorf("Func = %q, want %q", got[0].Func, c.fn)
			}
		})
	}
}

// treeOffences scans the production Go files of the core, package by
// package, and returns the offences with repository-relative file names.
func treeOffences(t *testing.T) []offence {
	t.Helper()
	byDir := map[string][]string{}
	for _, rel := range productionFiles(t) {
		if strings.HasSuffix(rel, ".go") {
			byDir[filepath.ToSlash(filepath.Dir(rel))] = append(byDir[filepath.ToSlash(filepath.Dir(rel))], rel)
		}
	}
	var out []offence
	for _, rels := range byDir {
		fset := token.NewFileSet()
		var files []*ast.File
		for _, rel := range rels {
			f, err := parser.ParseFile(fset, filepath.Join(root, rel), nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", rel, err)
			}
			files = append(files, f)
		}
		for _, o := range scopeOffences(fset, files, collectConsts(files)) {
			rel, err := filepath.Rel(root, o.File)
			if err != nil {
				t.Fatal(err)
			}
			o.File = filepath.ToSlash(rel)
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		return out[i].Func < out[j].Func
	})
	return out
}

// allowed reports whether crossUserSQL lists the offence.
func crossUserKey(o offence) (string, bool) {
	if _, ok := crossUserSQL[o.File+":"+o.Func]; ok {
		return o.File + ":" + o.Func, true
	}
	if _, ok := crossUserSQL[o.File]; ok {
		return o.File, true
	}
	return "", false
}

func TestSQLTouchingUserTablesIsScoped(t *testing.T) {
	for _, o := range treeOffences(t) {
		if _, ok := crossUserKey(o); ok {
			continue
		}
		t.Errorf("%s %s: SQL on %s without a user_id condition:\n\t%s", o.File, o.Func, o.Table, strings.Join(strings.Fields(o.SQL), " "))
	}
}

func TestScopeAllowListsAreNotStale(t *testing.T) {
	offs := treeOffences(t)
	used := map[string]bool{}
	for _, o := range offs {
		if k, ok := crossUserKey(o); ok {
			used[k] = true
		}
	}
	for k := range crossUserSQL {
		if !used[k] {
			t.Errorf("crossUserSQL[%q] matches no offence: remove it", k)
		}
	}
}

func TestScopedTablesCarryUserID(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	rows, err := d.Query(`SELECT m.name FROM sqlite_master m JOIN pragma_table_info(m.name) p
		WHERE m.type = 'table' AND p.name = 'user_id' AND m.name <> 'sessions'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	listed := map[string]bool{}
	for _, s := range scopedTables {
		listed[s] = true
	}
	carries := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		carries[name] = true
		if !listed[name] {
			t.Errorf("table %s has a user_id column but is not in scopedTables", name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, s := range scopedTables {
		if !carries[s] {
			t.Errorf("scopedTables lists %s, which has no user_id column", s)
		}
	}
}

func TestScopeCountsPerTableConditions(t *testing.T) {
	cases := []struct {
		name, sql string
		want      int
	}{
		{"lower-case keywords", "select id from items where id = ?", 1},
		{"lower-case scoped", "select id from items where user_id = ? and id = ?", 0},
		{"comma join, second table uncovered", "SELECT 1 FROM goals g, items i WHERE g.user_id = ?", 1},
		{"comma join, both covered", "SELECT 1 FROM goals g, items i WHERE g.user_id = ?1 AND i.user_id = ?1", 0},
		{"join equality does not count", "SELECT 1 FROM series s JOIN items i ON i.user_id = s.user_id WHERE s.user_id = ?", 1},
		{"same condition twice for one table", "SELECT 1 FROM series s JOIN items i ON i.id = s.linked_item_id WHERE s.user_id = ? AND s.user_id = ?", 1},
		{"condition on a non-scoped table", "SELECT 1 FROM items i JOIN entries e ON e.item_id = i.id WHERE e.user_id = ?", 1},
		{"is not null", "SELECT 1 FROM items WHERE user_id IS NOT NULL", 1},
		{"literal number", "SELECT 1 FROM items WHERE user_id = 0", 1},
		{"set user_id", "UPDATE items SET user_id = ? WHERE id = ?", 1},
		{"update scoped", "UPDATE items SET title = ? WHERE user_id = ? AND id = ?", 0},
		{"in list", "SELECT 1 FROM items WHERE user_id IN (?, ?)", 0},
		{"in subselect is not bound", "SELECT 1 FROM items WHERE user_id IN (SELECT id FROM users)", 1},
		{"named and numbered binds", "SELECT 1 FROM items WHERE user_id = :uid UNION ALL SELECT 1 FROM goals WHERE user_id = $1", 0},
		{"reversed", "SELECT 1 FROM items WHERE ? = user_id", 0},
		{"go-side value", "package p\nfunc F(l L) { _ = \"SELECT id FROM items WHERE user_id = \" + strconv.FormatInt(l.userID, 10) }", 0},
		{"insert without user column", "INSERT INTO lists(name) VALUES (?)", 1},
		{"insert with user column", "INSERT INTO lists(user_id, name) VALUES (?, ?)", 0},
		{"alias covers by alias", "SELECT 1 FROM items AS i WHERE i.user_id = ?", 0},
		{"table name does not cover an alias", "SELECT 1 FROM items i JOIN series s ON s.id = i.id WHERE items.user_id = ? AND s.user_id = ?", 1},
	}
	for _, c := range cases {
		src := c.sql
		if !strings.HasPrefix(src, "package") {
			src = "package p\nfunc F() { _ = `" + src + "` }"
		}
		if got := scanSource(t, src); len(got) != c.want {
			t.Errorf("%s: %d offences %+v, want %d", c.name, len(got), got, c.want)
		}
	}
}

func TestScopeScannerChecksCallsInsideChains(t *testing.T) {
	got := scanSource(t, "package p\nfunc F() { _ = \"SELECT id FROM items WHERE \" + helper(\"DELETE FROM goals WHERE id = ?\") }")
	if len(got) != 2 {
		t.Fatalf("want 2 offences (outer and the call argument), got %+v", got)
	}
}

// TestScopeScannerLimits pins the documented limits of the scanner.
func TestScopeScannerLimits(t *testing.T) {
	cases := []struct {
		name, src string
		want      int
	}{
		{"child-table-only query is invisible", "package p\nfunc F() { _ = `SELECT * FROM entries WHERE item_id = ?` }", 0},
		{"table from a variable", "package p\nfunc F(tbl string) { _ = \"SELECT id FROM \" + tbl + \" WHERE id = ?\" }", 0},
		{"table from another package's const", "package p\nfunc F() { _ = \"DELETE FROM \" + other.Table + \" WHERE id = ?\" }", 0},
		{"table as a Sprintf argument", "package p\nfunc F() { _ = fmt.Sprintf(\"SELECT id FROM %s WHERE id = ?\", \"items\") }", 0},
		{"strings.Join fragments are judged separately (fails safe)", "package p\nfunc F() { _ = strings.Join([]string{\"SELECT id FROM items\", \"WHERE user_id = ?\"}, \" \") }", 1},
	}
	for _, c := range cases {
		if got := scanSource(t, c.src); len(got) != c.want {
			t.Errorf("%s: %d offences %+v, want %d", c.name, len(got), got, c.want)
		}
	}
}

// TestCrossUserAllowListIsExactlyTheInstanceStatements pins the allow-list:
// a new cross-user statement needs a deliberate change here, with a reason.
func TestCrossUserAllowListIsExactlyTheInstanceStatements(t *testing.T) {
	want := []string{
		"internal/appearance/fontstore.go:FontStore.fileReferenced",
		"internal/db/migrate_00029_user_scope.go",
		"internal/importer/runner.go:Runner.importOwner",
		"internal/importer/runner.go:reconcile",
		"internal/library/admin.go:Store.EntryCounts",
		"internal/library/library.go:Store.ImageReferenced",
		"internal/library/upgrades.go:Store.applyProgressUpgrade",
	}
	var got []string
	for k, reason := range crossUserSQL {
		if strings.TrimSpace(reason) == "" {
			t.Errorf("crossUserSQL[%q] has no reason", k)
		}
		got = append(got, k)
	}
	sort.Strings(got)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("crossUserSQL keys = %q, want exactly %q", got, want)
	}
}
