package db

import "testing"

// TestUsersMigration: 00028 creates user 1 (no name, no password) and the
// sessions table, whose rows follow their user.
func TestUsersMigration(t *testing.T) {
	path := tempPath(t)
	old := openAt(t, path, 27)
	old.Close()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var n int
	var name, hash *string
	if err := d.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("users = %d, %v", n, err)
	}
	if err := d.QueryRow(`SELECT username, password_hash FROM users WHERE id = 1`).Scan(&name, &hash); err != nil || name != nil || hash != nil {
		t.Fatalf("user 1 = %v %v, %v", name, hash, err)
	}
	mustExec(t, d, `INSERT INTO sessions(token_hash, user_id, created_at, last_seen_at, expires_at) VALUES('h', 1, 't', 't', 't')`)
	if _, err := d.Exec(`INSERT INTO sessions(token_hash, user_id, created_at, last_seen_at, expires_at) VALUES('x', 99, 't', 't', 't')`); err == nil {
		t.Error("session for an unknown user accepted")
	}
	mustExec(t, d, `DELETE FROM users WHERE id = 1`)
	if err := d.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&n); err != nil || n != 0 {
		t.Errorf("sessions after user delete = %d, %v", n, err)
	}
}
