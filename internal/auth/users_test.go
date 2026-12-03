package auth

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allister/allister/internal/settings"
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

// TestDummyHashMadeAtStartup: the store makes the dummy hash when it is
// built, so the first login of an unknown user does not pay for making it
// (a first-request timing signal), and it costs the real iteration count.
func TestDummyHashMadeAtStartup(t *testing.T) {
	dummyOnce, dummyEnc = sync.Once{}, ""
	newStore(t)
	if dummyEnc == "" {
		t.Fatal("NewStore did not make the dummy hash")
	}
	for _, enc := range []string{dummyEnc, dummyFallback} {
		parts := strings.Split(enc, "$")
		if len(parts) != 4 || parts[0] != algorithm || parts[1] != strconv.Itoa(iterations) {
			t.Errorf("dummy hash %q does not use %d iterations", enc, iterations)
		}
		if !strings.HasPrefix(enc, algorithm+"$") || CheckPassword(enc, "x") {
			t.Errorf("dummy hash %q is not a well-formed hash of nothing known", enc)
		}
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

// TestCreateUser: a new user is no admin, keeps the name as typed, gets a
// calendar token, and the name rules and the case-insensitive uniqueness
// hold; a deleted user's name is free again.
func TestCreateUser(t *testing.T) {
	s, _, d := newStore(t)
	toAccounts(t, s)
	id, err := s.CreateUser(bg, "Anna", annaPW)
	if err != nil || id != 2 {
		t.Fatalf("CreateUser = %d, %v", id, err)
	}
	u, err := s.User(bg, id)
	if err != nil || u.Username != "Anna" || u.IsAdmin || !u.HasPassword || u.CreatedAt.IsZero() {
		t.Fatalf("user = %+v, %v", u, err)
	}
	if admin, _ := s.IsAdmin(bg, id); admin {
		t.Error("a created user is admin")
	}
	if tok, err := s.CalendarToken(bg, id); err != nil || tok == "" {
		t.Errorf("calendar token = %q, %v", tok, err)
	} else if got, ok := s.CheckCalendarToken(bg, tok); !ok || got != id {
		t.Errorf("calendar token resolves to %d, %v", got, ok)
	}
	if got, err := s.Login(bg, "anna", annaPW); err != nil || got != id {
		t.Errorf("Login = %d, %v", got, err)
	}
	for _, c := range []struct {
		name, pw string
		want     error
	}{
		{"anna", annaPW, ErrUsernameTaken},
		{"ADMIN", annaPW, ErrUsernameTaken},
		{"..", annaPW, ErrBadUsername},
		{" Bob", annaPW, ErrBadUsername},
		{"Bob", "short", ErrWeakPassword},
	} {
		if n, err := s.CreateUser(bg, c.name, c.pw); !errors.Is(err, c.want) || n != 0 {
			t.Errorf("CreateUser(%q, %q) = %d, %v, want %v", c.name, c.pw, n, err, c.want)
		}
	}
	if n, _ := s.UserCount(bg); n != 2 {
		t.Errorf("%d users after the refusals", n)
	}
	if err := s.DeleteUser(bg, id); err != nil {
		t.Fatal(err)
	}
	again, err := s.CreateUser(bg, "anna", annaPW)
	if err != nil {
		t.Fatalf("reusing a deleted name: %v", err)
	}
	if u, _ := s.User(bg, again); u.Username != "anna" {
		t.Errorf("reused name stored as %q", u.Username)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM users WHERE is_admin = 1`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d admins, %v", n, err)
	}
}

// TestCreateUserOnlyInAccountsMode: outside Accounts mode no user can be
// made, also when the mode is switched off while the admin creates one.
func TestCreateUserOnlyInAccountsMode(t *testing.T) {
	s, _, _ := newStore(t)
	if _, err := s.CreateUser(bg, "Anna", annaPW); !errors.Is(err, ErrNotAccounts) {
		t.Errorf("open mode: %v, want ErrNotAccounts", err)
	}
	if err := s.EnablePassword(bg, adminPW); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateUser(bg, "Anna", annaPW); !errors.Is(err, ErrNotAccounts) {
		t.Errorf("password mode: %v, want ErrNotAccounts", err)
	}
	if n, _ := s.UserCount(bg); n != 1 {
		t.Errorf("%d users", n)
	}

	// the mode is read inside the insert's transaction: a mode stored as
	// password by the time the transaction runs refuses the insert
	s2, _, d2 := newStore(t)
	toAccounts(t, s2)
	if _, err := d2.Exec(`UPDATE settings SET value = 'password' WHERE key = 'access.mode'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.CreateUser(bg, "Anna", annaPW); !errors.Is(err, ErrNotAccounts) {
		t.Errorf("switched off: %v, want ErrNotAccounts", err)
	}
}

// TestSetUserPasswordEndsTheirSessions: the admin's reset changes only
// that user's password and ends only that user's sessions.
func TestSetUserPasswordEndsTheirSessions(t *testing.T) {
	s, _, _ := newStore(t)
	toAccounts(t, s)
	id, err := s.CreateUser(bg, "Anna", annaPW)
	if err != nil {
		t.Fatal(err)
	}
	tok1, _ := s.CreateSession(bg, 1, "admin")
	tokA, _ := s.CreateSession(bg, id, "a")
	tokB, _ := s.CreateSession(bg, id, "b")
	if err := s.SetUserPassword(bg, id, "short"); !errors.Is(err, ErrWeakPassword) {
		t.Errorf("weak: %v", err)
	}
	if err := s.SetUserPassword(bg, 99, "anna new password"); !errors.Is(err, ErrNoUser) {
		t.Errorf("unknown user: %v", err)
	}
	if _, ok, _ := s.Session(bg, tokA); !ok {
		t.Fatal("a refused reset ended a session")
	}
	if err := s.SetUserPassword(bg, id, "anna new password"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		tok  string
		want bool
	}{{tok1, true}, {tokA, false}, {tokB, false}} {
		if _, ok, _ := s.Session(bg, c.tok); ok != c.want {
			t.Errorf("session %q alive = %v, want %v", c.tok[:6], ok, c.want)
		}
	}
	if got, err := s.Login(bg, "Anna", "anna new password"); err != nil || got != id {
		t.Errorf("Login with the new password = %d, %v", got, err)
	}
	if _, err := s.Login(bg, "Anna", annaPW); !errors.Is(err, ErrWrongLogin) {
		t.Errorf("old password still works: %v", err)
	}
	if !s.CheckUser(bg, 1, adminPW) {
		t.Error("the admin's password changed")
	}
}

// TestDeleteUserKeepsOthers: the admin and unknown ids are refused; a
// deleted user's sessions, calendar token, settings, invites and jobs go,
// and nothing of the admin's changes.
func TestDeleteUserKeepsOthers(t *testing.T) {
	s, _, d := newStore(t)
	toAccounts(t, s)
	if err := s.DeleteUser(bg, OwnerID); !errors.Is(err, ErrAdminUser) {
		t.Errorf("DeleteUser(1) = %v, want ErrAdminUser", err)
	}
	if err := s.DeleteUser(bg, 99); !errors.Is(err, ErrNoUser) {
		t.Errorf("DeleteUser(99) = %v, want ErrNoUser", err)
	}
	if err := s.DeleteUser(bg, 0); !errors.Is(err, ErrNoUser) && !errors.Is(err, ErrAdminUser) {
		t.Errorf("DeleteUser(0) = %v", err)
	}
	id, err := s.CreateUser(bg, "Anna", annaPW)
	if err != nil {
		t.Fatal(err)
	}
	sess1, _ := s.CreateSession(bg, 1, "admin")
	sess2, _ := s.CreateSession(bg, id, "anna")
	cal1, _ := s.CalendarToken(bg, 1)
	cal2, _ := s.CalendarToken(bg, id)
	st := settings.New(d)
	for _, u := range []int64{1, id} {
		if err := st.For(u).Set(bg, "time_zone", "Europe/Berlin"); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`INSERT INTO invites(token_hash, created_by, created_at, expires_at) VALUES(?, ?, 't', '2099-01-01T00:00:00Z')`,
			HashToken(fmt.Sprintf("invite-%d", u)), u); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`INSERT INTO jobs(kind, payload_json, state, attempts, run_after) VALUES('k', ?, 'pending', 0, 't')`,
			fmt.Sprintf(`{"user_id":%d}`, u)); err != nil {
			t.Fatal(err)
		}
	}
	// user 2 used an invite of the admin's: the admin's invite stays
	if _, err := d.Exec(`UPDATE invites SET used_at = 't', used_by = ? WHERE created_by = 1`, id); err != nil {
		t.Fatal(err)
	}
	others := func() string {
		var out []string
		for _, q := range []string{
			`SELECT COUNT(*) FROM users WHERE id = 1`,
			`SELECT COUNT(*) FROM sessions WHERE user_id = 1`,
			`SELECT COUNT(*) FROM settings WHERE key GLOB 'u.1.*'`,
			`SELECT COUNT(*) FROM settings WHERE key = 'access.mode'`,
			`SELECT COUNT(*) FROM invites WHERE created_by = 1`,
			`SELECT COUNT(*) FROM jobs WHERE payload_json = '{"user_id":1}'`,
		} {
			var n int
			if err := d.QueryRow(q).Scan(&n); err != nil {
				t.Fatal(err)
			}
			out = append(out, fmt.Sprint(n))
		}
		return strings.Join(out, ",")
	}
	before := others()

	if err := s.DeleteUser(bg, id); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Session(bg, sess2); ok {
		t.Error("the deleted user's session lives")
	}
	if _, ok := s.CheckCalendarToken(bg, cal2); ok {
		t.Error("the deleted user's calendar token works")
	}
	if _, err := s.User(bg, id); !errors.Is(err, ErrNoUser) {
		t.Errorf("User(deleted) = %v", err)
	}
	if _, err := s.Login(bg, "Anna", annaPW); !errors.Is(err, ErrWrongLogin) {
		t.Errorf("deleted user logs in: %v", err)
	}
	for _, q := range []string{
		`SELECT COUNT(*) FROM sessions WHERE user_id = 2`,
		`SELECT COUNT(*) FROM settings WHERE key GLOB 'u.2.*'`,
		`SELECT COUNT(*) FROM invites WHERE created_by = 2 OR used_by = 2`,
		`SELECT COUNT(*) FROM jobs WHERE payload_json LIKE '%"user_id":2%'`,
	} {
		var n int
		if err := d.QueryRow(q).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s = %d, %v", q, n, err)
		}
	}
	if got := others(); got != before {
		t.Errorf("the admin's rows changed: %s, want %s", got, before)
	}
	if uid, ok, _ := s.Session(bg, sess1); !ok || uid != 1 {
		t.Error("the admin's session ended")
	}
	if uid, ok := s.CheckCalendarToken(bg, cal1); !ok || uid != 1 {
		t.Error("the admin's calendar token stopped working")
	}
	if err := s.DeleteUser(bg, id); !errors.Is(err, ErrNoUser) {
		t.Errorf("deleting twice: %v", err)
	}
}

// TestCreateUserWaitsForDisable: a user created while the admin switches
// Accounts mode off, between the switch's check that the admin is alone and
// its mode write, waits for the switch and is then refused, so the instance
// never ends in Password mode with a second user.
func TestCreateUserWaitsForDisable(t *testing.T) {
	s, _, _ := newStore(t)
	toAccounts(t, s)
	enc, err := HashPassword(annaPW)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		id  int64
		err error
	}
	done := make(chan result, 1)
	early := false
	orig := afterDisableCommit
	t.Cleanup(func() { afterDisableCommit = orig })
	afterDisableCommit = func() {
		go func() {
			id, err := s.createUser(bg, "Anna", enc)
			done <- result{id, err}
		}()
		select {
		case r := <-done:
			early = true
			done <- r
		case <-time.After(300 * time.Millisecond):
		}
	}
	if err := s.DisableAccounts(bg, adminPW, ModePassword, ""); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if early {
		t.Error("CreateUser ran inside the switch-off")
	}
	if !errors.Is(r.err, ErrNotAccounts) || r.id != 0 {
		t.Errorf("CreateUser during the switch-off = %d, %v, want ErrNotAccounts", r.id, r.err)
	}
	if n, _ := s.UserCount(bg); n != 1 || modeOf(t, s) != ModePassword {
		t.Errorf("%d users in mode %q", n, modeOf(t, s))
	}
}

// TestUserIDsAreNeverReused: a deleted user's id never comes back, even
// when it was the highest one, and the high-water mark follows each create.
func TestUserIDsAreNeverReused(t *testing.T) {
	s, _, d := newStore(t)
	toAccounts(t, s)
	id, err := s.CreateUser(bg, "Anna", annaPW)
	if err != nil || id != 2 {
		t.Fatalf("first = %d, %v", id, err)
	}
	if err := s.DeleteUser(bg, id); err != nil {
		t.Fatal(err)
	}
	again, err := s.CreateUser(bg, "Anna", annaPW)
	if err != nil || again != 3 {
		t.Fatalf("after deleting 2: id %d, %v, want 3", again, err)
	}
	// a user inserted past the mark (as a restore of an old database
	// might) still moves the next id beyond it
	addUser(t, d, 9, "nine", "")
	next, err := s.CreateUser(bg, "Bob", annaPW)
	if err != nil || next != 10 {
		t.Fatalf("after user 9: id %d, %v, want 10", next, err)
	}
	var high int64
	if err := d.QueryRow(`SELECT high FROM user_ids`).Scan(&high); err != nil || high != 10 {
		t.Errorf("high = %d, %v, want 10", high, err)
	}
	// a refused create does not move the mark
	if _, err := s.CreateUser(bg, "bob", annaPW); !errors.Is(err, ErrUsernameTaken) {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT high FROM user_ids`).Scan(&high); err != nil || high != 10 {
		t.Errorf("high after a refusal = %d, %v", high, err)
	}
}

// TestUniqueViolationIsTheUsernameOnly: only a clash on the username (the
// column or its case-insensitive index) reads as a taken name; a primary
// key clash is another error.
func TestUniqueViolationIsTheUsernameOnly(t *testing.T) {
	_, _, d := newStore(t)
	addUser(t, d, 2, "Anna", "")
	ins := func(id int64, name string) error {
		_, err := d.Exec(`INSERT INTO users(id, username, created_at) VALUES(?, ?, '2026-01-01T00:00:00Z')`, id, name)
		return err
	}
	for _, c := range []struct {
		what  string
		err   error
		taken bool
	}{
		{"same name", ins(3, "Anna"), true},
		{"name in another case", ins(3, "ANNA"), true},
		{"existing id", ins(2, "Bert"), false},
	} {
		if c.err == nil {
			t.Fatalf("%s: inserted", c.what)
		}
		if got := isUniqueViolation(c.err); got != c.taken {
			t.Errorf("%s (%v): isUniqueViolation = %v, want %v", c.what, c.err, got, c.taken)
		}
	}
}

// TestCreateUserWithoutCalendarToken: when the calendar token cannot be
// made after the user was committed, CreateUser still returns the new id
// (the account exists and can log in), with ErrNoCalendarToken, like
// AcceptInvite; the token is made later.
func TestCreateUserWithoutCalendarToken(t *testing.T) {
	s, _, d := newStore(t)
	toAccounts(t, s)
	if _, err := d.Exec(`CREATE TRIGGER no_cal BEFORE INSERT ON settings WHEN NEW.key = 'u.2.access.calendar_token'
		BEGIN SELECT RAISE(ABORT, 'no calendar token'); END`); err != nil {
		t.Fatal(err)
	}
	id, err := s.CreateUser(bg, "Bob", annaPW)
	if id != 2 || !errors.Is(err, ErrNoCalendarToken) {
		t.Fatalf("CreateUser = %d, %v, want 2 and ErrNoCalendarToken", id, err)
	}
	if got, err := s.Login(bg, "bob", annaPW); err != nil || got != id {
		t.Errorf("Login = %d, %v", got, err)
	}
}

// TestEnablePasswordWaitsForDisable: the password lock switched on while
// the admin switches Accounts mode off waits for that switch (the same lock
// as the other switches) and then reads the mode and the users in its own
// transaction: it is not refused by the old mode, and it ends in Password
// mode with the one user.
func TestEnablePasswordWaitsForDisable(t *testing.T) {
	s, _, _ := newStore(t)
	toAccounts(t, s)
	done := make(chan error, 1)
	early := false
	orig := afterDisableCommit
	t.Cleanup(func() { afterDisableCommit = orig })
	afterDisableCommit = func() {
		go func() { done <- s.EnablePassword(bg, "new lock password") }()
		select {
		case err := <-done:
			early = true
			done <- err
		case <-time.After(1500 * time.Millisecond):
		}
	}
	if err := s.DisableAccounts(bg, adminPW, ModeOpen, ""); err != nil {
		t.Fatal(err)
	}
	err := <-done
	if early {
		t.Error("EnablePassword ran inside the switch-off")
	}
	if err != nil {
		t.Errorf("EnablePassword after the switch-off: %v", err)
	}
	if n, _ := s.UserCount(bg); n != 1 || modeOf(t, s) != ModePassword || !s.Check(bg, "new lock password") {
		t.Errorf("%d users in mode %q", n, modeOf(t, s))
	}
}
