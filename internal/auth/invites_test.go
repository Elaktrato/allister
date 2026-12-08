package auth

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// inviteStatus returns the status in err (InviteError), failing the test
// when err is not ErrInviteInvalid.
func inviteStatus(t *testing.T, err error) InviteStatus {
	t.Helper()
	var ie *InviteError
	if !errors.Is(err, ErrInviteInvalid) || !errors.As(err, &ie) {
		t.Fatalf("err = %v, want an InviteError", err)
	}
	return ie.Status
}

// stateOf returns InviteState(plain), failing the test on an error.
func stateOf(t *testing.T, s *Store, plain string) InviteStatus {
	t.Helper()
	st, err := s.InviteState(bg, plain)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// newInvite creates an invite by the admin, failing the test on an error.
func newInvite(t *testing.T, s *Store) (string, Invite) {
	t.Helper()
	plain, inv, err := s.CreateInvite(bg, OwnerID)
	if err != nil {
		t.Fatal(err)
	}
	return plain, inv
}

// listed reports whether Invites lists id.
func listed(t *testing.T, s *Store, id int64) bool {
	t.Helper()
	invs, err := s.Invites(bg)
	if err != nil {
		t.Fatal(err)
	}
	for _, inv := range invs {
		if inv.ID == id {
			return true
		}
	}
	return false
}

func userCount(t *testing.T, s *Store) int {
	t.Helper()
	n, err := s.UserCount(bg)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestInviteStates(t *testing.T) {
	s, c, d := newStore(t)
	if _, _, err := s.CreateInvite(bg, OwnerID); !errors.Is(err, ErrNotAccounts) {
		t.Errorf("CreateInvite in open mode = %v, want ErrNotAccounts", err)
	}
	toAccounts(t, s)
	start := c.now()

	plain, inv := newInvite(t, s)
	if plain == "" || inv.ID == 0 {
		t.Fatalf("CreateInvite = %q, %+v", plain, inv)
	}
	if !inv.CreatedAt.Equal(start) || !inv.ExpiresAt.Equal(start.Add(InviteLifetime)) || InviteLifetime != 7*24*time.Hour {
		t.Errorf("invite times = %v .. %v", inv.CreatedAt, inv.ExpiresAt)
	}
	if st := stateOf(t, s, plain); st != InviteValid {
		t.Errorf("new invite = %v", st)
	}
	invs, err := s.Invites(bg)
	if err != nil || len(invs) != 1 || invs[0] != inv {
		t.Errorf("Invites = %+v, %v, want [%+v]", invs, err, inv)
	}

	// only the hash is stored
	var plainRows, hashRows int
	if err := d.QueryRow(`SELECT COUNT(*) FROM invites WHERE token_hash = ?`, plain).Scan(&plainRows); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT COUNT(*) FROM invites WHERE token_hash = ?`, HashToken(plain)).Scan(&hashRows); err != nil {
		t.Fatal(err)
	}
	if plainRows != 0 || hashRows != 1 {
		t.Errorf("rows by plain token = %d, by hash = %d", plainRows, hashRows)
	}

	// newest first
	c.add(time.Minute)
	plain2, inv2 := newInvite(t, s)
	if invs, _ := s.Invites(bg); len(invs) != 2 || invs[0].ID != inv2.ID || invs[1].ID != inv.ID {
		t.Errorf("Invites order = %+v", invs)
	}

	// cancelled
	if err := s.CancelInvite(bg, inv2.ID); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, s, plain2); st != InviteCancelled {
		t.Errorf("cancelled invite = %v", st)
	}
	if listed(t, s, inv2.ID) {
		t.Error("cancelled invite listed")
	}
	if _, err := s.AcceptInvite(bg, plain2, "Bob", annaPW); inviteStatus(t, err) != InviteCancelled {
		t.Errorf("accepting a cancelled invite: %v", err)
	}
	if err := s.CancelInvite(bg, inv2.ID); err != nil {
		t.Errorf("cancelling twice = %v", err)
	}
	if err := s.CancelInvite(bg, 999); err != nil {
		t.Errorf("cancelling an unknown invite = %v", err)
	}

	// expiry, exactly at expires_at
	c.t = start.Add(InviteLifetime - time.Second)
	if st := stateOf(t, s, plain); st != InviteValid || !listed(t, s, inv.ID) {
		t.Errorf("one second before expiry = %v", st)
	}
	c.t = start.Add(InviteLifetime)
	if st := stateOf(t, s, plain); st != InviteExpired || listed(t, s, inv.ID) {
		t.Errorf("at expiry = %v", st)
	}
	if _, err := s.AcceptInvite(bg, plain, "Bob", annaPW); inviteStatus(t, err) != InviteExpired {
		t.Errorf("accepting at expiry: %v", err)
	}
	if err := s.CancelInvite(bg, inv.ID); err != nil {
		t.Fatal(err)
	}
	if used, cancelled := inviteStamps(t, d, inv.ID); used != "" || cancelled != "" {
		t.Errorf("cancelling an expired invite stamped %q, %q", used, cancelled)
	}
	if n := userCount(t, s); n != 1 {
		t.Errorf("users = %d", n)
	}

	// unknown tokens
	for _, p := range []string{"nope", "", HashToken(plain)} {
		if st := stateOf(t, s, p); st != InviteUnknown {
			t.Errorf("InviteState(%q) = %v", p, st)
		}
		if _, err := s.AcceptInvite(bg, p, "Bob", annaPW); inviteStatus(t, err) != InviteUnknown {
			t.Errorf("AcceptInvite(%q): %v", p, err)
		}
	}

	// switching Accounts off: unknown while off, cancelled once on again
	plain3, _ := newInvite(t, s)
	if err := s.DisableAccounts(bg, adminPW, ModePassword, ""); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, s, plain3); st != InviteUnknown {
		t.Errorf("in password mode = %v", st)
	}
	if err := s.EnableAccounts(bg, "Admin", adminPW, ""); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, s, plain3); st != InviteCancelled {
		t.Errorf("after switching Accounts off and on = %v", st)
	}
	plain4, _ := newInvite(t, s)
	if err := s.Reset(bg); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, s, plain4); st != InviteUnknown {
		t.Errorf("in open mode = %v", st)
	}
	if n := userCount(t, s); n != 1 {
		t.Errorf("users = %d", n)
	}
}

// TestAcceptInviteOutsideAccountsMode: a pending invite left in the table
// while the mode is not Accounts makes no user.
func TestAcceptInviteOutsideAccountsMode(t *testing.T) {
	for _, mode := range []string{ModeOpen, ModePassword} {
		t.Run(mode, func(t *testing.T) {
			s, c, d := newStore(t)
			if mode == ModePassword {
				if err := s.EnablePassword(bg, adminPW); err != nil {
					t.Fatal(err)
				}
			}
			plain := "left over"
			if _, err := d.Exec(`INSERT INTO invites(token_hash, created_by, created_at, expires_at) VALUES(?, 1, ?, ?)`,
				HashToken(plain), s.stamp(c.now()), s.stamp(c.now().Add(InviteLifetime))); err != nil {
				t.Fatal(err)
			}
			if _, err := s.AcceptInvite(bg, plain, "Bob", annaPW); inviteStatus(t, err) != InviteUnknown {
				t.Errorf("AcceptInvite: %v", err)
			}
			if used, _ := inviteStamps(t, d, 1); used != "" || userCount(t, s) != 1 {
				t.Errorf("used_at = %q, users = %d", used, userCount(t, s))
			}
			if invs, err := s.Invites(bg); err != nil || len(invs) != 0 {
				t.Errorf("Invites outside Accounts mode = %+v, %v", invs, err)
			}
		})
	}
}

func TestAcceptInviteOnlyOnce(t *testing.T) {
	s, _, d := newStore(t)
	toAccounts(t, s)
	plain, inv := newInvite(t, s)
	const n = 8
	ids := make([]int64, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ids[i], errs[i] = s.AcceptInvite(bg, plain, fmt.Sprintf("user%d", i), annaPW)
		}()
	}
	close(start)
	wg.Wait()
	var won int64
	for i := range n {
		switch {
		case errs[i] == nil && ids[i] > 0:
			if won != 0 {
				t.Errorf("a second account %d from one invite", ids[i])
			}
			won = ids[i]
		case ids[i] != 0:
			t.Errorf("accept %d returned id %d with %v", i, ids[i], errs[i])
		default:
			if st := inviteStatus(t, errs[i]); st != InviteUsed {
				t.Errorf("accept %d: status %v", i, st)
			}
		}
	}
	if won == 0 {
		t.Fatal("no accept succeeded")
	}
	if c := userCount(t, s); c != 2 {
		t.Errorf("users = %d, want 2", c)
	}
	var usedBy sql.NullInt64
	if err := d.QueryRow(`SELECT used_by FROM invites WHERE id = ?`, inv.ID).Scan(&usedBy); err != nil || usedBy.Int64 != won {
		t.Errorf("used_by = %v, %v, want %d", usedBy, err, won)
	}
	if _, err := s.AcceptInvite(bg, plain, "later", annaPW); inviteStatus(t, err) != InviteUsed {
		t.Errorf("a later accept: %v", err)
	}
	if st := stateOf(t, s, plain); st != InviteUsed || listed(t, s, inv.ID) {
		t.Errorf("state = %v", st)
	}
	if err := s.CancelInvite(bg, inv.ID); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, s, plain); st != InviteUsed {
		t.Errorf("cancelling a used invite changed it to %v", st)
	}
}

// TestCancelRacesAccept: a cancel and an accept of the same invite at once
// have exactly one outcome.
func TestCancelRacesAccept(t *testing.T) {
	s, _, d := newStore(t)
	toAccounts(t, s)
	users := 1
	for i := range 6 {
		plain, inv := newInvite(t, s)
		var id int64
		var acceptErr, cancelErr error
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			id, acceptErr = s.AcceptInvite(bg, plain, fmt.Sprintf("racer%d", i), annaPW)
		}()
		go func() {
			defer wg.Done()
			<-start
			cancelErr = s.CancelInvite(bg, inv.ID)
		}()
		close(start)
		wg.Wait()
		if cancelErr != nil {
			t.Fatal(cancelErr)
		}
		used, cancelled := inviteStamps(t, d, inv.ID)
		if acceptErr == nil {
			users++
			if id == 0 || used == "" || cancelled != "" || stateOf(t, s, plain) != InviteUsed {
				t.Errorf("round %d: accepted %d, stamps %q, %q", i, id, used, cancelled)
			}
		} else {
			if inviteStatus(t, acceptErr) != InviteCancelled || used != "" || cancelled == "" {
				t.Errorf("round %d: %v, stamps %q, %q", i, acceptErr, used, cancelled)
			}
		}
		if n := userCount(t, s); n != users {
			t.Errorf("round %d: users = %d, want %d", i, n, users)
		}
	}
}

// TestAcceptInviteWaitsForDisable: an invite accepted while the admin
// switches Accounts mode off waits for the switch and is then refused.
func TestAcceptInviteWaitsForDisable(t *testing.T) {
	s, _, _ := newStore(t)
	toAccounts(t, s)
	plain, _ := newInvite(t, s)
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
			id, err := s.AcceptInvite(bg, plain, "Anna", annaPW)
			done <- result{id, err}
		}()
		select {
		case r := <-done:
			early = true
			done <- r
		case <-time.After(2 * time.Second):
		}
	}
	if err := s.DisableAccounts(bg, adminPW, ModePassword, ""); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if early {
		t.Error("AcceptInvite ran inside the switch-off")
	}
	if r.id != 0 || inviteStatus(t, r.err) != InviteUnknown {
		t.Errorf("AcceptInvite during the switch-off = %d, %v", r.id, r.err)
	}
	if n := userCount(t, s); n != 1 || modeOf(t, s) != ModePassword {
		t.Errorf("%d users in mode %q", n, modeOf(t, s))
	}
}

func TestTakenUsernameKeepsInvite(t *testing.T) {
	s, _, d := newStore(t)
	toAccounts(t, s)
	if _, err := s.CreateUser(bg, "Anna", annaPW); err != nil {
		t.Fatal(err)
	}
	plain, inv := newInvite(t, s)
	for _, c := range []struct {
		name, pw string
		want     error
	}{
		{"ANNA", annaPW, ErrUsernameTaken},
		{"admin", annaPW, ErrUsernameTaken},
		{"..", annaPW, ErrBadUsername},
		{"Bob", "short", ErrWeakPassword},
	} {
		if id, err := s.AcceptInvite(bg, plain, c.name, c.pw); !errors.Is(err, c.want) || id != 0 {
			t.Errorf("AcceptInvite(%q) = %d, %v, want %v", c.name, id, err, c.want)
		}
		if st := stateOf(t, s, plain); st != InviteValid || !listed(t, s, inv.ID) {
			t.Errorf("after %q: state %v", c.name, st)
		}
	}
	if n := userCount(t, s); n != 2 {
		t.Errorf("users = %d", n)
	}
	id, err := s.AcceptInvite(bg, plain, "Bob", "bob password")
	if err != nil || id != 3 {
		t.Fatalf("AcceptInvite(Bob) = %d, %v", id, err)
	}
	if got, err := s.Login(bg, "bob", "bob password"); err != nil || got != id {
		t.Errorf("Login(bob) = %d, %v", got, err)
	}
	u, err := s.User(bg, id)
	if err != nil || u.Username != "Bob" || u.IsAdmin {
		t.Errorf("User = %+v, %v", u, err)
	}
	if tok, err := s.CalendarToken(bg, id); err != nil || tok == "" {
		t.Errorf("calendar token = %q, %v", tok, err)
	}
	var usedBy int64
	if err := d.QueryRow(`SELECT used_by FROM invites WHERE id = ?`, inv.ID).Scan(&usedBy); err != nil || usedBy != id {
		t.Errorf("used_by = %d, %v", usedBy, err)
	}
	// a used invite says so, even for a taken name
	if _, err := s.AcceptInvite(bg, plain, "anna", annaPW); inviteStatus(t, err) != InviteUsed {
		t.Errorf("used invite with a taken name: %v", err)
	}
}

func TestInviteGoesWithItsCreator(t *testing.T) {
	s, _, d := newStore(t)
	toAccounts(t, s)
	addUser(t, d, 2, "Anna", annaPW)
	plain, _, err := s.CreateInvite(bg, 2)
	if err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, s, plain); st != InviteValid {
		t.Fatalf("state = %v", st)
	}
	if err := s.DeleteUser(bg, 2); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, s, plain); st != InviteUnknown {
		t.Errorf("after deleting its creator = %v", st)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM invites`).Scan(&n); err != nil || n != 0 {
		t.Errorf("invites = %d, %v", n, err)
	}
}

// TestAcceptInviteWithoutCalendarToken: when the calendar token cannot be
// made after the account was committed, AcceptInvite still returns the new
// id (the account exists and the invite is used), with ErrNoCalendarToken,
// so the caller can log the new user in; the token is made later.
func TestAcceptInviteWithoutCalendarToken(t *testing.T) {
	s, _, d := newStore(t)
	toAccounts(t, s)
	plain, _ := newInvite(t, s)
	if _, err := d.Exec(`CREATE TRIGGER no_cal BEFORE INSERT ON settings WHEN NEW.key = 'u.2.access.calendar_token'
		BEGIN SELECT RAISE(ABORT, 'no calendar token'); END`); err != nil {
		t.Fatal(err)
	}
	id, err := s.AcceptInvite(bg, plain, "Bob", "bob password")
	if id != 2 || !errors.Is(err, ErrNoCalendarToken) {
		t.Fatalf("AcceptInvite = %d, %v, want 2 and ErrNoCalendarToken", id, err)
	}
	if errors.Is(err, ErrInviteInvalid) {
		t.Error("a missing calendar token reads as a refused invite")
	}
	if st := stateOf(t, s, plain); st != InviteUsed {
		t.Errorf("state %v", st)
	}
	if got, err := s.Login(bg, "bob", "bob password"); err != nil || got != id {
		t.Errorf("Login = %d, %v", got, err)
	}
	if tok, err := s.CalendarToken(bg, id); err != nil || tok != "" {
		t.Errorf("CalendarToken = %q, %v", tok, err)
	}
}

// TestInvitesUnreadableStamp: a pending invite whose stored stamps cannot be
// read is still listed (so it can be cancelled), with zero times, and the
// problem is logged instead of passing silently.
func TestInvitesUnreadableStamp(t *testing.T) {
	s, _, d := newStore(t)
	toAccounts(t, s)
	if _, err := d.Exec(`INSERT INTO invites(token_hash, created_by, created_at, expires_at) VALUES('h', 1, 'garbled', '9999-garbled')`); err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	invs, err := s.Invites(bg)
	if err != nil || len(invs) != 1 {
		t.Fatalf("Invites = %v, %v", invs, err)
	}
	if !invs[0].CreatedAt.IsZero() || !invs[0].ExpiresAt.IsZero() {
		t.Errorf("times %v %v, want zero", invs[0].CreatedAt, invs[0].ExpiresAt)
	}
	if got := buf.String(); !strings.Contains(got, "invite") || !strings.Contains(got, "garbled") {
		t.Errorf("log %q does not name the unreadable stamp", got)
	}
}
