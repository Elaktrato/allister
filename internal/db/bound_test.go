package db

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func boundDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if _, err := d.Exec(`INSERT INTO settings(key, value) VALUES ('a', '1')`); err != nil {
		t.Fatal(err)
	}
	return d
}

func settingValues(t *testing.T, d *sql.DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT key || '=' || value FROM settings ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestInTransactionCommits(t *testing.T) {
	d := boundDB(t)
	err := InTransaction(context.Background(), d, func(tx *sql.DB) error {
		if _, err := tx.Exec(`DELETE FROM settings`); err != nil {
			return err
		}
		// a transaction begun on the bound database is a savepoint
		inner, err := tx.Begin()
		if err != nil {
			return err
		}
		if _, err := inner.Exec(`INSERT INTO settings(key, value) VALUES ('b', '2')`); err != nil {
			return err
		}
		return inner.Commit()
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := settingValues(t, d); len(got) != 1 || got[0] != "b=2" {
		t.Errorf("settings = %v", got)
	}
}

func TestInTransactionRollsBackEverythingOnError(t *testing.T) {
	d := boundDB(t)
	boom := errors.New("boom")
	err := InTransaction(context.Background(), d, func(tx *sql.DB) error {
		if _, err := tx.Exec(`DELETE FROM settings`); err != nil {
			return err
		}
		inner, err := tx.Begin()
		if err != nil {
			return err
		}
		if _, err := inner.Exec(`INSERT INTO settings(key, value) VALUES ('b', '2')`); err != nil {
			return err
		}
		if err := inner.Commit(); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if got := settingValues(t, d); len(got) != 1 || got[0] != "a=1" {
		t.Errorf("settings = %v", got)
	}
}

func TestInTransactionInnerRollbackKeepsTheRest(t *testing.T) {
	d := boundDB(t)
	err := InTransaction(context.Background(), d, func(tx *sql.DB) error {
		if _, err := tx.Exec(`INSERT INTO settings(key, value) VALUES ('c', '3')`); err != nil {
			return err
		}
		inner, err := tx.Begin()
		if err != nil {
			return err
		}
		if _, err := inner.Exec(`DELETE FROM settings`); err != nil {
			return err
		}
		return inner.Rollback()
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := settingValues(t, d); len(got) != 2 || got[0] != "a=1" || got[1] != "c=3" {
		t.Errorf("settings = %v", got)
	}
}

// A second connection would wait forever for the one the transaction holds:
// it is refused instead, and the whole transaction rolls back.
func TestInTransactionRefusesASecondConnection(t *testing.T) {
	d := boundDB(t)
	done := make(chan error, 1)
	go func() {
		done <- InTransaction(context.Background(), d, func(tx *sql.DB) error {
			if _, err := tx.Exec(`DELETE FROM settings`); err != nil {
				return err
			}
			inner, err := tx.Begin()
			if err != nil {
				return err
			}
			defer inner.Rollback()
			var n int
			return tx.QueryRow(`SELECT count(*) FROM settings`).Scan(&n)
		})
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrSecondConnection) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("hung")
	}
	if got := settingValues(t, d); len(got) != 1 || got[0] != "a=1" {
		t.Errorf("settings = %v", got)
	}
}

// Other connections see the old state until the commit.
func TestInTransactionIsInvisibleUntilCommit(t *testing.T) {
	d := boundDB(t)
	err := InTransaction(context.Background(), d, func(tx *sql.DB) error {
		if _, err := tx.Exec(`DELETE FROM settings`); err != nil {
			return err
		}
		if got := settingValues(t, d); len(got) != 1 {
			t.Errorf("outside view during the transaction = %v", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := settingValues(t, d); len(got) != 0 {
		t.Errorf("settings = %v", got)
	}
}
