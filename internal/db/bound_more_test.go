package db

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// TestBoundQueriesAndStatements: reads, prepared statements and the driver
// of the bound database go to the one raw connection, inside the
// transaction.
func TestBoundQueriesAndStatements(t *testing.T) {
	d := boundDB(t)
	err := InTransaction(context.Background(), d, func(tx *sql.DB) error {
		st, err := tx.Prepare(`INSERT INTO settings(key, value) VALUES (?, ?)`)
		if err != nil {
			return err
		}
		if _, err := st.Exec("b", "2"); err != nil {
			return err
		}
		if err := st.Close(); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(`SELECT count(*) FROM settings`).Scan(&n); err != nil {
			return err
		}
		if n != 2 {
			t.Errorf("bound read sees %d rows, want 2 (its own insert included)", n)
		}
		if _, err := tx.Driver().Open(""); err == nil {
			t.Error("the bound driver opened a connection")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := settingValues(t, d); !reflect.DeepEqual(got, []string{"a=1", "b=2"}) {
		t.Errorf("after commit = %v", got)
	}
}

// TestBoundConnLegacyEntryPoints: Begin and Prepare without a context
// behave like their context forms (a savepoint; a statement on the raw
// connection), and a second Connect is refused until Close.
func TestBoundConnLegacyEntryPoints(t *testing.T) {
	d := boundDB(t)
	ctx := context.Background()
	conn, err := d.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	err = conn.Raw(func(dc any) error {
		raw, ok := dc.(rawConn)
		if !ok {
			t.Fatalf("driver connection %T is not a rawConn", dc)
		}
		c := &boundConn{raw: raw}
		if _, err := c.Connect(ctx); err != nil {
			return err
		}
		if _, err := c.Connect(ctx); !errors.Is(err, ErrSecondConnection) {
			t.Errorf("second Connect = %v, want ErrSecondConnection", err)
		}
		if err := c.Close(); err != nil {
			return err
		}
		if _, err := c.Connect(ctx); err != nil {
			t.Errorf("Connect after Close: %v", err)
		}
		if !c.IsValid() || c.ResetSession(ctx) != nil {
			t.Error("bound connection not valid or not resettable")
		}
		if _, ok := c.Driver().(boundDriver); !ok {
			t.Errorf("Driver() = %T", c.Driver())
		}

		tx, err := c.Begin()
		if err != nil {
			return err
		}
		st, err := c.Prepare(`INSERT INTO settings(key, value) VALUES ('c', '3')`)
		if err != nil {
			return err
		}
		if _, err := st.Exec(nil); err != nil { //nolint:staticcheck // driver.Stmt.Exec is the legacy entry point under test
			return err
		}
		st.Close()
		if err := tx.Rollback(); err != nil {
			return err
		}
		tx, err = c.Begin()
		if err != nil {
			return err
		}
		if _, err := c.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES ('d', '4')`, nil); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if c.depth != 2 {
			t.Errorf("savepoints opened = %d, want 2 (unique names)", c.depth)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	// outside any transaction, so the released savepoint is committed and
	// the rolled-back one left nothing
	if got := settingValues(t, d); !reflect.DeepEqual(got, []string{"a=1", "d=4"}) {
		t.Errorf("settings = %v, want a=1 d=4", got)
	}
}

// TestOpenFailures: a path in a missing folder fails at the ping, and a
// file that is not a database fails before or at the migration; neither
// leaves an open handle behind.
func TestOpenFailures(t *testing.T) {
	dir := t.TempDir()
	if d, err := Open(filepath.Join(dir, "missing", "t.db")); err == nil || d != nil {
		t.Errorf("missing folder: %v %v", d, err)
	}
	junk := filepath.Join(dir, "junk.db")
	if err := os.WriteFile(junk, bytes.Repeat([]byte("not a database "), 512), 0o600); err != nil {
		t.Fatal(err)
	}
	if d, err := Open(junk); err == nil || d != nil {
		t.Errorf("junk file: %v %v", d, err)
	}
}
