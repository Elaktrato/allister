package auth

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestValidUsername(t *testing.T) {
	ok := []string{"ann", "Anna.B", "a_b-c", "007", "a..", strings.Repeat("a", 32)}
	bad := []string{"", "ab", strings.Repeat("a", 33), ".", "..", ".ann", "-ann", "_ann", " ann", "ann ", "an n",
		"änna", "аnna" /* Cyrillic a */, "ann/x", "ann\x00", "ann\n", "ann\t"}
	for _, n := range ok {
		if err := ValidUsername(n); err != nil {
			t.Errorf("ValidUsername(%q) = %v, want nil", n, err)
		}
	}
	for _, n := range bad {
		if err := ValidUsername(n); !errors.Is(err, ErrBadUsername) {
			t.Errorf("ValidUsername(%q) = %v, want ErrBadUsername", n, err)
		}
	}
}

// addUser inserts user id with name and (when pw is not empty) a password.
func addUser(t *testing.T, d *sql.DB, id int64, name, pw string) {
	t.Helper()
	var h any
	if pw != "" {
		enc, err := HashPassword(pw)
		if err != nil {
			t.Fatal(err)
		}
		h = enc
	}
	if _, err := d.Exec(`INSERT INTO users(id, username, password_hash, created_at) VALUES(?, ?, ?, '2026-12-01T09:00:00Z')`, id, name, h); err != nil {
		t.Fatal(err)
	}
}

func TestChangePasswordEndsOnlyOwnSessions(t *testing.T) {
	s, _, d := newStore(t)
	if err := s.EnablePassword(bg, "owner password"); err != nil {
		t.Fatal(err)
	}
	addUser(t, d, 2, "Anna", "anna password")
	tok1a, _ := s.CreateSession(bg, 1, "1a")
	tok1b, _ := s.CreateSession(bg, 1, "1b")
	tokA2, _ := s.CreateSession(bg, 2, "2a")
	tokB2, _ := s.CreateSession(bg, 2, "2b")

	if err := s.ChangePassword(bg, 2, "owner password", "anna new password", tokA2); !errors.Is(err, ErrWrongPassword) {
		t.Errorf("user 2 changing with user 1's password: %v", err)
	}
	if err := s.ChangePassword(bg, 2, "anna password", "anna new password", tokA2); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		tok  string
		want bool
	}{{tok1a, true}, {tok1b, true}, {tokA2, true}, {tokB2, false}} {
		if _, ok, _ := s.Session(bg, c.tok); ok != c.want {
			t.Errorf("session %q alive = %v, want %v", c.tok[:6], ok, c.want)
		}
	}
	if !s.CheckUser(bg, 1, "owner password") || !s.Check(bg, "owner password") {
		t.Error("user 1's password changed")
	}
	if !s.CheckUser(bg, 2, "anna new password") || s.CheckUser(bg, 2, "anna password") {
		t.Error("user 2's password not changed")
	}
	if s.CheckUser(bg, 1, "anna new password") || s.CheckUser(bg, 3, "anna new password") || s.CheckUser(bg, 0, "") {
		t.Error("CheckUser accepted another user's password")
	}
}

func TestLoginByUsername(t *testing.T) {
	s, _, d := newStore(t)
	addUser(t, d, 2, "Anna", "anna password")
	addUser(t, d, 3, "nopw", "")
	for _, n := range []string{"Anna", "anna", "ANNA"} {
		if id, err := s.Login(bg, n, "anna password"); err != nil || id != 2 {
			t.Errorf("Login(%q) = %d, %v", n, id, err)
		}
	}
	for _, c := range [][2]string{
		{"Anna", "wrong password"}, {"nobody", "anna password"}, {"ab", "anna password"},
		{"nopw", "anna password"}, {"nopw", ""}, {"", ""}, {" Anna", "anna password"},
	} {
		id, err := s.Login(bg, c[0], c[1])
		if !errors.Is(err, ErrWrongLogin) || id != 0 {
			t.Errorf("Login(%q, %q) = %d, %v, want ErrWrongLogin", c[0], c[1], id, err)
		}
		if errors.Is(err, ErrNoUser) {
			t.Errorf("Login(%q) tells the user is unknown", c[0])
		}
	}
}

func TestLoginUnknownUserComparesDummy(t *testing.T) {
	s, _, d := newStore(t)
	addUser(t, d, 2, "Anna", "anna password")
	addUser(t, d, 3, "nopw", "")
	orig := checkPassword
	t.Cleanup(func() { checkPassword = orig })
	calls := 0
	checkPassword = func(enc, pw string) bool { calls++; return orig(enc, pw) }
	for _, n := range []string{"nobody", "nopw", "ab", "Anna"} {
		calls = 0
		if _, err := s.Login(bg, n, "some password"); !errors.Is(err, ErrWrongLogin) {
			t.Errorf("Login(%q): %v", n, err)
		}
		if calls != 1 {
			t.Errorf("Login(%q) compared %d hashes, want 1", n, calls)
		}
	}
	if first := dummyHash(); first == "" || dummyHash() != first {
		t.Error("dummy hash is not made once")
	}
}

func TestUsersListsAdminAndActivity(t *testing.T) {
	s, c, _ := newStore(t)
	us, err := s.Users(bg)
	if err != nil || len(us) != 1 {
		t.Fatalf("Users = %+v, %v", us, err)
	}
	if u := us[0]; u.ID != 1 || !u.IsAdmin || u.HasPassword || !u.LastActive.IsZero() || u.CreatedAt.IsZero() {
		t.Errorf("fresh user 1 = %+v", u)
	}
	if n, err := s.UserCount(bg); err != nil || n != 1 {
		t.Errorf("UserCount = %d, %v", n, err)
	}
	t0 := c.t
	tok, err := s.CreateSession(bg, 1, "x")
	if err != nil {
		t.Fatal(err)
	}
	if u, err := s.User(bg, 1); err != nil || !u.LastActive.Equal(t0) {
		t.Errorf("after CreateSession: %+v, %v", u, err)
	}
	c.add(30 * time.Minute)
	if _, ok, _ := s.Session(bg, tok); !ok {
		t.Fatal("session lost")
	}
	if u, _ := s.User(bg, 1); !u.LastActive.Equal(t0) {
		t.Errorf("last active moved within the hour: %v", u.LastActive)
	}
	c.add(SessionRenewEvery)
	if _, ok, _ := s.Session(bg, tok); !ok {
		t.Fatal("session lost")
	}
	if u, _ := s.User(bg, 1); !u.LastActive.Equal(c.t) {
		t.Errorf("last active after renewal = %v, want %v", u.LastActive, c.t)
	}
	if err := s.EnablePassword(bg, "owner password"); err != nil {
		t.Fatal(err)
	}
	if u, _ := s.User(bg, 1); !u.HasPassword || u.Username != "" {
		t.Errorf("user 1 with password = %+v", u)
	}
	if _, err := s.User(bg, 2); !errors.Is(err, ErrNoUser) {
		t.Errorf("User(2) err = %v", err)
	}
	for id, want := range map[int64]bool{1: true, 2: false, 0: false, -1: false} {
		if got, err := s.IsAdmin(bg, id); err != nil || got != want {
			t.Errorf("IsAdmin(%d) = %v, %v", id, got, err)
		}
	}
	addUser(t, s.db, 3, "Zed", "zed password")
	addUser(t, s.db, 2, "anna", "")
	us, err = s.Users(bg)
	if err != nil || len(us) != 3 || us[0].ID != 1 || us[1].ID != 2 || us[2].ID != 3 {
		t.Fatalf("Users = %+v, %v", us, err)
	}
	if u := us[2]; u.Username != "Zed" || u.IsAdmin || !u.HasPassword || u.CreatedAt.IsZero() {
		t.Errorf("user 3 = %+v", u)
	}
	if got, _ := s.IsAdmin(bg, 3); got {
		t.Error("IsAdmin(3) true")
	}
	if n, _ := s.UserCount(bg); n != 3 {
		t.Errorf("UserCount = %d", n)
	}
}
