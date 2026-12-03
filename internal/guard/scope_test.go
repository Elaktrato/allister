package guard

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

// pendingScope lists the packages that still have unscoped SQL because their
// porting task has not run yet (value: the task). Each porting task shrinks
// it; the last one removes it.
var pendingScope = map[string]string{
	"internal/library":    "Tasks 4-6",
	"internal/settings":   "Task 7",
	"internal/appearance": "Task 7",
	"internal/importer":   "Task 9",
}

// crossUserSQL lists the few statements that deliberately span users (cover
// reference sweep, user deletion, admin counts). Key "<file>:<Func>" or
// "<file>"; the value is the reason.
var crossUserSQL = map[string]string{
	"internal/db/migrate_00029_user_scope.go": "migration copies whole tables",
}

// offence is one SQL text that names a user table more often than it
// constrains its user.
type offence struct{ File, Func, Table, SQL string }

var (
	sqlWord    = regexp.MustCompile(`\b(SELECT|INSERT|UPDATE|DELETE|WHERE|JOIN|FROM)\b`)
	tableRef   = regexp.MustCompile(`(?i)\b(?:FROM|JOIN|INTO|UPDATE)\s+(` + strings.Join(scopedTables, "|") + `)\b`)
	scopeCond  = regexp.MustCompile(`(?i)\buser_id\s*(?:=|in\b|is\b)`)
	scopeRight = regexp.MustCompile(`=\s*(?:\w+\.)?user_id\b`)
	scopeIns   = regexp.MustCompile(`(?i)\bINSERT\s+INTO\s+(?:` + strings.Join(scopedTables, "|") + `)\s*\([^)]*\buser_id\b`)
)

// foldString folds e into one text: string literals, + chains and
// identifiers naming string constants. Any other operand becomes one space.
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
			l = " "
		}
		if !rok {
			r = " "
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

// sqlOffence reports whether text is SQL that names more scoped tables than
// it has user conditions; it returns the table names it names.
func sqlOffence(text string) (string, bool) {
	if !sqlWord.MatchString(text) {
		return "", false
	}
	refs := tableRef.FindAllStringSubmatch(text, -1)
	if len(refs) == 0 {
		return "", false
	}
	mentions := len(scopeCond.FindAllString(text, -1)) + len(scopeRight.FindAllString(text, -1)) + len(scopeIns.FindAllString(text, -1))
	if mentions >= len(refs) {
		return "", false
	}
	seen := map[string]bool{}
	var names []string
	for _, r := range refs {
		n := strings.ToLower(r[1])
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return strings.Join(names, ","), true
}

// scopeOffences returns the SQL strings of files (one package, token file
// set fset) that touch a user table without a user_id condition.
func scopeOffences(fset *token.FileSet, files []*ast.File, consts map[string]string) []offence {
	var out []offence
	for _, f := range files {
		file := fset.Position(f.Pos()).Filename
		scan := func(unit string, n ast.Node) {
			ast.Inspect(n, func(n ast.Node) bool {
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
				return false
			})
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

func pkgOf(file string) string { return filepath.ToSlash(filepath.Dir(file)) }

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
		if _, ok := pendingScope[pkgOf(o.File)]; ok {
			continue
		}
		if _, ok := crossUserKey(o); ok {
			continue
		}
		t.Errorf("%s %s: SQL on %s without a user_id condition:\n\t%s", o.File, o.Func, o.Table, strings.Join(strings.Fields(o.SQL), " "))
	}
}

func TestScopeAllowListsAreNotStale(t *testing.T) {
	offs := treeOffences(t)
	pending := map[string]int{}
	used := map[string]bool{}
	for _, o := range offs {
		pending[pkgOf(o.File)]++
		if k, ok := crossUserKey(o); ok {
			used[k] = true
		}
	}
	for pkg, task := range pendingScope {
		if pending[pkg] == 0 {
			t.Errorf("pendingScope[%q] (%s) has no offence left: remove it", pkg, task)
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
