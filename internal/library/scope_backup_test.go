package library

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// backupScopeTests are the functions that run every Backup*/Restore*
// method of *Library as a second user against the first user's data:
// TestBackupHoldsOnlyOwnRows (through backupOf) and TestRestoreIsPerUser.
var backupScopeTests = map[string]bool{"TestBackupHoldsOnlyOwnRows": true, "backupOf": true, "TestRestoreIsPerUser": true}

// backupScopeExempt are the Backup*/Restore* methods those tests need not
// call, with the reason.
var backupScopeExempt = map[string]string{
	"BackupProgressUpgrades": "progress_upgrades is instance-wide (no user_id): every user's backup names the same applied upgrades",
}

// TestScopeWalkCoversBackupAndRestore: the id-method walk skips backup.go
// (its methods take no row id), so every exported Backup*/Restore* method
// of *Library, in any file, must be called by the two-user backup and
// restore tests or be exempt with a reason. A new one fails here until it
// is covered.
func TestScopeWalkCoversBackupAndRestore(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	methods := map[string]string{} // method -> file
	called := map[string]bool{}
	for _, file := range files {
		f, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if strings.HasSuffix(file, "_test.go") {
				if fn.Recv == nil && backupScopeTests[fn.Name.Name] && fn.Body != nil {
					ast.Inspect(fn.Body, func(n ast.Node) bool {
						if sel, ok := n.(*ast.SelectorExpr); ok {
							called[sel.Sel.Name] = true
						}
						return true
					})
				}
				continue
			}
			if fn.Recv == nil || len(fn.Recv.List) != 1 || !fn.Name.IsExported() {
				continue
			}
			if star, ok := fn.Recv.List[0].Type.(*ast.StarExpr); !ok || !isIdentNamed(star.X, "Library") {
				continue
			}
			if name := fn.Name.Name; strings.HasPrefix(name, "Backup") || strings.HasPrefix(name, "Restore") {
				methods[name] = file
			}
		}
	}
	if len(methods) < 10 {
		t.Fatalf("found only %d Backup*/Restore* methods", len(methods))
	}
	for name, file := range methods {
		_, exempt := backupScopeExempt[name]
		switch {
		case exempt && called[name]:
			t.Errorf("%s (%s) is exempt but the backup scope tests call it: drop the exemption", name, file)
		case !exempt && !called[name]:
			t.Errorf("%s (%s) is not called by the two-user backup/restore tests (%v)", name, file, backupScopeTests)
		}
	}
	for name := range backupScopeExempt {
		if _, ok := methods[name]; !ok {
			t.Errorf("backupScopeExempt lists %s, which is not a Backup*/Restore* method", name)
		}
	}
}

func isIdentNamed(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}
