package auth

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/allister/allister/internal/settings"
)

const (
	adminPW = "admin password"
	annaPW  = "anna password"
)

// modeOf returns the current mode, failing the test on an error.
func modeOf(t *testing.T, s *Store) string {
	t.Helper()
	m, err := s.Mode(bg)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// sessionCount counts the stored sessions.
func sessionCount(t *testing.T, d *sql.DB) int {
	t.Helper()
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// ownerHash returns user 1's stored hash ("" for none).
func ownerHash(t *testing.T, d *sql.DB) string {
	t.Helper()
	var h string
	if err := d.QueryRow(`SELECT COALESCE(password_hash, '') FROM users WHERE id = 1`).Scan(&h); err != nil {
		t.Fatal(err)
	}
	return h
}

// toAccounts switches a fresh store from Open to Accounts as "Admin".
func toAccounts(t *testing.T, s *Store) {
	t.Helper()
	if err := s.EnableAccounts(bg, "Admin", adminPW, ""); err != nil {
		t.Fatal(err)
	}
}

// addInvite inserts an invite made by user 1 with the given stamps (nil for
// NULL).
func addInvite(t *testing.T, d *sql.DB, id int64, expires string, used, cancelled any) {
	t.Helper()
	if _, err := d.Exec(`INSERT INTO invites(id, token_hash, created_by, created_at, expires_at, used_at, cancelled_at)
		VALUES(?, ?, 1, '2026-12-01T09:00:00Z', ?, ?, ?)`, id, HashToken(string(rune('a'+id))), expires, used, cancelled); err != nil {
		t.Fatal(err)
	}
}

// inviteStamps returns an invite's used_at and cancelled_at ("" for NULL).
func inviteStamps(t *testing.T, d *sql.DB, id int64) (used, cancelled string) {
	t.Helper()
	if err := d.QueryRow(`SELECT COALESCE(used_at, ''), COALESCE(cancelled_at, '') FROM invites WHERE id = ?`, id).Scan(&used, &cancelled); err != nil {
		t.Fatal(err)
	}
	return used, cancelled
}

func TestModeAccountsIsKnown(t *testing.T) {
	s, _, _ := newStore(t)
	if err := s.set.Set(bg, keyMode, ModeAccounts); err != nil {
		t.Fatal(err)
	}
	if m, err := s.Mode(bg); err != nil || m != ModeAccounts {
		t.Errorf("Mode = %q, %v", m, err)
	}
}

func TestModeTransitions(t *testing.T) {
	t.Run("open to accounts", func(t *testing.T) {
		s, _, d := newStore(t)
		stale, _ := s.CreateSession(bg, 1, "stale")
		if err := s.EnableAccounts(bg, "Admin", adminPW, stale); err != nil {
			t.Fatal(err)
		}
		if m := modeOf(t, s); m != ModeAccounts {
			t.Errorf("mode = %q", m)
		}
		if u, err := s.User(bg, 1); err != nil || u.Username != "Admin" {
			t.Errorf("user 1 = %+v, %v", u, err)
		}
		if !s.CheckUser(bg, 1, adminPW) {
			t.Error("admin password not set")
		}
		if tok, _ := s.CalendarToken(bg, 1); tok == "" {
			t.Error("no calendar token")
		}
		if n := sessionCount(t, d); n != 0 {
			t.Errorf("sessions after switching on from open = %d, want 0 (keepToken is ignored from open)", n)
		}
	})
	t.Run("open to accounts needs a usable password", func(t *testing.T) {
		s, _, _ := newStore(t)
		if err := s.EnableAccounts(bg, "Admin", "short", ""); !errors.Is(err, ErrWeakPassword) {
			t.Errorf("err = %v", err)
		}
		if m := modeOf(t, s); m != ModeOpen {
			t.Errorf("mode = %q", m)
		}
	})
	t.Run("password to accounts", func(t *testing.T) {
		s, _, d := newStore(t)
		if err := s.EnablePassword(bg, adminPW); err != nil {
			t.Fatal(err)
		}
		cal, _ := s.CalendarToken(bg, 1)
		hash := ownerHash(t, d)
		keep, _ := s.CreateSession(bg, 1, "keep")
		other, _ := s.CreateSession(bg, 1, "other")
		if err := s.EnableAccounts(bg, "Admin", "wrong password", keep); !errors.Is(err, ErrWrongPassword) {
			t.Errorf("wrong current: %v", err)
		}
		if m := modeOf(t, s); m != ModePassword {
			t.Errorf("mode after refusal = %q", m)
		}
		if u, _ := s.User(bg, 1); u.Username != "" {
			t.Errorf("refusal stored username %q", u.Username)
		}
		if err := s.EnableAccounts(bg, "Admin", adminPW, keep); err != nil {
			t.Fatal(err)
		}
		if m := modeOf(t, s); m != ModeAccounts {
			t.Errorf("mode = %q", m)
		}
		if _, ok, _ := s.Session(bg, keep); !ok {
			t.Error("current session ended")
		}
		if _, ok, _ := s.Session(bg, other); ok {
			t.Error("other session survived")
		}
		if tok, _ := s.CalendarToken(bg, 1); tok != cal {
			t.Errorf("calendar token changed: %q -> %q", cal, tok)
		}
		if h := ownerHash(t, d); h != hash {
			t.Error("hash changed")
		}
	})
	t.Run("accounts refuses enabling again", func(t *testing.T) {
		s, _, _ := newStore(t)
		toAccounts(t, s)
		if err := s.EnableAccounts(bg, "Admin", adminPW, ""); !errors.Is(err, ErrAlreadyEnabled) {
			t.Errorf("EnableAccounts: %v", err)
		}
		if err := s.EnablePassword(bg, "another password"); !errors.Is(err, ErrAlreadyEnabled) {
			t.Errorf("EnablePassword: %v", err)
		}
		if m := modeOf(t, s); m != ModeAccounts {
			t.Errorf("mode = %q", m)
		}
		if !s.CheckUser(bg, 1, adminPW) {
			t.Error("refused EnablePassword changed the password")
		}
	})
	t.Run("off refused while other users exist", func(t *testing.T) {
		for _, to := range []string{ModeOpen, ModePassword} {
			s, _, d := newStore(t)
			toAccounts(t, s)
			addUser(t, d, 2, "Anna", annaPW)
			keep, _ := s.CreateSession(bg, 1, "keep")
			if err := s.DisableAccounts(bg, adminPW, to, keep); !errors.Is(err, ErrOtherUsers) {
				t.Errorf("to %s: %v", to, err)
			}
			if m := modeOf(t, s); m != ModeAccounts {
				t.Errorf("to %s: mode = %q", to, m)
			}
			if _, ok, _ := s.Session(bg, keep); !ok {
				t.Errorf("to %s: refusal ended the session", to)
			}
			if !s.CheckUser(bg, 1, adminPW) {
				t.Errorf("to %s: refusal cleared the password", to)
			}
		}
	})
	t.Run("off refusals", func(t *testing.T) {
		s, _, _ := newStore(t)
		if err := s.DisableAccounts(bg, adminPW, ModeOpen, ""); !errors.Is(err, ErrNotAccounts) {
			t.Errorf("from open: %v", err)
		}
		toAccounts(t, s)
		if err := s.DisableAccounts(bg, "wrong password", ModeOpen, ""); !errors.Is(err, ErrWrongPassword) {
			t.Errorf("wrong current: %v", err)
		}
		if err := s.DisableAccounts(bg, adminPW, ModeAccounts, ""); err == nil {
			t.Error("target accounts accepted")
		}
		if err := s.DisableAccounts(bg, adminPW, "bogus", ""); err == nil {
			t.Error("target bogus accepted")
		}
		if m := modeOf(t, s); m != ModeAccounts {
			t.Errorf("mode = %q", m)
		}
	})
	t.Run("accounts to password", func(t *testing.T) {
		s, _, _ := newStore(t)
		toAccounts(t, s)
		keep, _ := s.CreateSession(bg, 1, "keep")
		other, _ := s.CreateSession(bg, 1, "other")
		cal, _ := s.CalendarToken(bg, 1)
		if err := s.DisableAccounts(bg, adminPW, ModePassword, keep); err != nil {
			t.Fatal(err)
		}
		if m := modeOf(t, s); m != ModePassword {
			t.Errorf("mode = %q", m)
		}
		if _, ok, _ := s.Session(bg, keep); !ok {
			t.Error("current session ended")
		}
		if _, ok, _ := s.Session(bg, other); ok {
			t.Error("other session survived")
		}
		if !s.Check(bg, adminPW) {
			t.Error("password not kept")
		}
		if tok, _ := s.CalendarToken(bg, 1); tok != cal {
			t.Error("calendar token changed")
		}
		if u, _ := s.User(bg, 1); u.Username != "Admin" {
			t.Errorf("username = %q, want it kept", u.Username)
		}
	})
	t.Run("accounts to open", func(t *testing.T) {
		s, _, d := newStore(t)
		toAccounts(t, s)
		keep, _ := s.CreateSession(bg, 1, "keep")
		if err := s.DisableAccounts(bg, adminPW, ModeOpen, keep); err != nil {
			t.Fatal(err)
		}
		if m := modeOf(t, s); m != ModeOpen {
			t.Errorf("mode = %q", m)
		}
		if n := sessionCount(t, d); n != 0 {
			t.Errorf("sessions = %d", n)
		}
		if ownerHash(t, d) != "" {
			t.Error("password kept")
		}
		if tok, _ := s.CalendarToken(bg, 1); tok != "" {
			t.Errorf("calendar token = %q", tok)
		}
	})
	t.Run("password lock refused with users left over", func(t *testing.T) {
		s, _, d := newStore(t)
		addUser(t, d, 2, "Anna", annaPW)
		if err := s.EnablePassword(bg, adminPW); !errors.Is(err, ErrOtherUsers) {
			t.Errorf("err = %v", err)
		}
		if m := modeOf(t, s); m != ModeOpen {
			t.Errorf("mode = %q", m)
		}
		if ownerHash(t, d) != "" {
			t.Error("refusal stored a password")
		}
	})
	t.Run("accounts on with users left over", func(t *testing.T) {
		s, _, d := newStore(t)
		addUser(t, d, 2, "Anna", annaPW)
		if err := s.EnableAccounts(bg, "Admin", adminPW, ""); err != nil {
			t.Fatal(err)
		}
		if m := modeOf(t, s); m != ModeAccounts {
			t.Errorf("mode = %q", m)
		}
		if id, err := s.Login(bg, "anna", annaPW); err != nil || id != 2 {
			t.Errorf("left-over user login = %d, %v", id, err)
		}
	})
	t.Run("username rules", func(t *testing.T) {
		s, _, d := newStore(t)
		if err := s.EnableAccounts(bg, "..", adminPW, ""); !errors.Is(err, ErrBadUsername) {
			t.Errorf("..: %v", err)
		}
		addUser(t, d, 2, "Anna", annaPW)
		if err := s.EnableAccounts(bg, "ANNA", adminPW, ""); !errors.Is(err, ErrUsernameTaken) {
			t.Errorf("taken: %v", err)
		}
		for _, check := range []func() bool{
			func() bool { return modeOf(t, s) == ModeOpen },
			func() bool { return ownerHash(t, d) == "" },
		} {
			if !check() {
				t.Error("a refused username changed the instance")
			}
		}
		// a stored username is fixed: the same name in any case, nothing else
		if _, err := d.Exec(`UPDATE users SET username = 'Admin' WHERE id = 1`); err != nil {
			t.Fatal(err)
		}
		if err := s.EnableAccounts(bg, "Other", adminPW, ""); !errors.Is(err, ErrBadUsername) {
			t.Errorf("other name: %v", err)
		}
		if err := s.EnableAccounts(bg, "admin", adminPW, ""); err != nil {
			t.Fatal(err)
		}
		if u, _ := s.User(bg, 1); u.Username != "Admin" {
			t.Errorf("username = %q, want the stored one", u.Username)
		}
	})
}

// TestDisableStaysWithinItsMode: Disable (password to open) does not bypass
// the Accounts rules: with another user it is refused like DisableAccounts.
func TestDisableStaysWithinItsMode(t *testing.T) {
	s, _, d := newStore(t)
	toAccounts(t, s)
	addUser(t, d, 2, "Anna", annaPW)
	if err := s.Disable(bg, adminPW); !errors.Is(err, ErrOtherUsers) {
		t.Errorf("err = %v", err)
	}
	if m := modeOf(t, s); m != ModeAccounts {
		t.Errorf("mode = %q", m)
	}
}

func TestDisableAccountsCancelsInvites(t *testing.T) {
	s, c, d := newStore(t)
	toAccounts(t, s)
	future := s.stamp(c.now().Add(7 * 24 * 3600e9))
	past := s.stamp(c.now().Add(-3600e9))
	addInvite(t, d, 1, future, nil, nil)                    // pending
	addInvite(t, d, 2, future, "2026-12-01T10:00:00Z", nil) // used
	addInvite(t, d, 3, past, nil, nil)                      // expired
	addInvite(t, d, 4, future, nil, "2026-12-01T11:00:00Z") // cancelled before
	if err := s.DisableAccounts(bg, adminPW, ModePassword, ""); err != nil {
		t.Fatal(err)
	}
	if _, cancelled := inviteStamps(t, d, 1); cancelled == "" {
		t.Error("pending invite not cancelled")
	}
	if used, cancelled := inviteStamps(t, d, 2); used != "2026-12-01T10:00:00Z" || cancelled != "" {
		t.Errorf("used invite = %q, %q", used, cancelled)
	}
	if _, cancelled := inviteStamps(t, d, 4); cancelled != "2026-12-01T11:00:00Z" {
		t.Errorf("earlier cancel stamp = %q", cancelled)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM invites`).Scan(&n); err != nil || n != 4 {
		t.Errorf("invites = %d, %v (no row may be deleted)", n, err)
	}
}

func TestResetInAccountsMode(t *testing.T) {
	s, c, d := newStore(t)
	toAccounts(t, s)
	addUser(t, d, 2, "Anna", annaPW)
	if _, err := s.NewCalendarToken(bg, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO lists(user_id, name, name_key, created_at, updated_at) VALUES(2, 'Annas list', 'annas list', '2026-12-01', '2026-12-01')`); err != nil {
		t.Fatal(err)
	}
	s.CreateSession(bg, 1, "admin")
	s.CreateSession(bg, 2, "anna 1")
	s.CreateSession(bg, 2, "anna 2")
	addInvite(t, d, 1, s.stamp(c.now().Add(24*3600e9)), nil, nil)

	if err := s.Reset(bg); err != nil {
		t.Fatal(err)
	}
	if m := modeOf(t, s); m != ModeOpen {
		t.Errorf("mode = %q", m)
	}
	if n := sessionCount(t, d); n != 0 {
		t.Errorf("sessions = %d", n)
	}
	if ownerHash(t, d) != "" {
		t.Error("admin password kept")
	}
	if !s.CheckUser(bg, 2, annaPW) {
		t.Error("user 2's password cleared")
	}
	if n, _ := s.UserCount(bg); n != 2 {
		t.Errorf("users = %d", n)
	}
	var lists int
	if err := d.QueryRow(`SELECT COUNT(*) FROM lists WHERE user_id = 2`).Scan(&lists); err != nil || lists != 1 {
		t.Errorf("user 2's lists = %d, %v", lists, err)
	}
	for _, id := range []int64{1, 2} {
		if tok, _ := s.CalendarToken(bg, id); tok != "" {
			t.Errorf("user %d calendar token = %q", id, tok)
		}
	}
	if _, cancelled := inviteStamps(t, d, 1); cancelled == "" {
		t.Error("pending invite not cancelled")
	}
	if u, _ := s.User(bg, 1); u.Username != "Admin" {
		t.Errorf("admin username = %q, want it kept", u.Username)
	}
	// switching Accounts on again brings the left-over user back
	if err := s.EnableAccounts(bg, "Admin", adminPW, ""); err != nil {
		t.Fatal(err)
	}
	if id, err := s.Login(bg, "Anna", annaPW); err != nil || id != 2 {
		t.Errorf("login after re-enable = %d, %v", id, err)
	}
}

// failModeSet fails every write of access.mode, as a crash right before it
// would leave things.
type failModeSet struct{ SettingsStore }

func (f failModeSet) Set(ctx context.Context, key, value string) error {
	if key == keyMode {
		return errors.New("disk full")
	}
	return f.SettingsStore.Set(ctx, key, value)
}

// TestAccountsSwitchesWriteTheModeLast: when the mode write fails (or the
// process stops right before it), the instance stays in its old mode and the
// way in still works: never a locked instance without a way in.
func TestAccountsSwitchesWriteTheModeLast(t *testing.T) {
	t.Run("on from open", func(t *testing.T) {
		s, c, d := newStore(t)
		broken := NewStore(d, failModeSet{settings.New(d)}, perUser(d), c.now)
		if err := broken.EnableAccounts(bg, "Admin", adminPW, ""); err == nil {
			t.Fatal("mode write failure not reported")
		}
		if m := modeOf(t, s); m != ModeOpen {
			t.Errorf("mode = %q", m)
		}
		// a retry works with the name now stored
		if err := s.EnableAccounts(bg, "admin", adminPW, ""); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("on from password", func(t *testing.T) {
		s, c, d := newStore(t)
		if err := s.EnablePassword(bg, adminPW); err != nil {
			t.Fatal(err)
		}
		keep, _ := s.CreateSession(bg, 1, "keep")
		broken := NewStore(d, failModeSet{settings.New(d)}, perUser(d), c.now)
		if err := broken.EnableAccounts(bg, "Admin", adminPW, keep); err == nil {
			t.Fatal("mode write failure not reported")
		}
		if m := modeOf(t, s); m != ModePassword || !s.Check(bg, adminPW) {
			t.Errorf("mode = %q, password works = %v", m, s.Check(bg, adminPW))
		}
		if _, ok, _ := s.Session(bg, keep); !ok {
			t.Error("current session ended")
		}
	})
	t.Run("off to password", func(t *testing.T) {
		s, c, d := newStore(t)
		toAccounts(t, s)
		keep, _ := s.CreateSession(bg, 1, "keep")
		broken := NewStore(d, failModeSet{settings.New(d)}, perUser(d), c.now)
		if err := broken.DisableAccounts(bg, adminPW, ModePassword, keep); err == nil {
			t.Fatal("mode write failure not reported")
		}
		if m := modeOf(t, s); m != ModeAccounts {
			t.Errorf("mode = %q", m)
		}
		if id, err := s.Login(bg, "Admin", adminPW); err != nil || id != 1 {
			t.Errorf("admin login = %d, %v", id, err)
		}
		if _, ok, _ := s.Session(bg, keep); !ok {
			t.Error("current session ended")
		}
	})
}

// TestEnableAccountsWaitsForModeMu: EnableAccounts holds modeMu for its whole
// run, like DisableAccounts, so it cannot interleave with another switch. In
// Accounts mode its answer (ErrAlreadyEnabled) is fast, so any delay is the
// lock.
func TestEnableAccountsWaitsForModeMu(t *testing.T) {
	s, _, _ := newStore(t)
	toAccounts(t, s)
	s.modeMu.Lock()
	done := make(chan error, 1)
	go func() { done <- s.EnableAccounts(bg, "Admin", adminPW, "") }()
	select {
	case err := <-done:
		t.Fatalf("EnableAccounts returned while modeMu was held: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	s.modeMu.Unlock()
	select {
	case err := <-done:
		if !errors.Is(err, ErrAlreadyEnabled) {
			t.Fatalf("EnableAccounts = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("EnableAccounts did not finish after modeMu was released")
	}
}

// TestEnableAccountsCancelsLeftoverInvites: an invite left pending from
// before a reset is cancelled when Accounts mode is switched on again.
func TestEnableAccountsCancelsLeftoverInvites(t *testing.T) {
	s, _, d := newStore(t)
	addInvite(t, d, 7, "2099-01-01T00:00:00Z", nil, nil)
	toAccounts(t, s)
	if used, cancelled := inviteStamps(t, d, 7); used != "" || cancelled == "" {
		t.Fatalf("used %q cancelled %q: the leftover invite is not cancelled", used, cancelled)
	}
	plain := string(rune('a' + 7))
	if st := stateOf(t, s, plain); st != InviteCancelled {
		t.Fatalf("state = %v, want cancelled", st)
	}
	_, err := s.AcceptInvite(bg, plain, "Anna", "a long enough password")
	var ie *InviteError
	if !errors.As(err, &ie) || ie.Status != InviteCancelled {
		t.Fatalf("AcceptInvite = %v, want the cancelled answer", err)
	}
}

// failCalendarSet fails every write of the calendar token, as a full disk
// right after Reset's transaction would.
type failCalendarSet struct{ SettingsStore }

func (f failCalendarSet) Set(ctx context.Context, key, value string) error {
	if key == keyCalendarToken {
		return errors.New("disk full")
	}
	return f.SettingsStore.Set(ctx, key, value)
}

// TestResetClearsTokensInItsTransaction: Reset clears every calendar token,
// the admin's included, in its one transaction; it writes no token through
// the per-user settings afterwards, so a committed reset never reports a
// failure.
func TestResetClearsTokensInItsTransaction(t *testing.T) {
	s, c, d := newStore(t)
	if err := s.EnablePassword(bg, adminPW); err != nil {
		t.Fatal(err)
	}
	if tok, err := s.CalendarToken(bg, OwnerID); err != nil || tok == "" {
		t.Fatalf("token before = %q, %v", tok, err)
	}
	st := settings.New(d)
	broken := NewStore(d, st, func(id int64) SettingsStore { return failCalendarSet{st.For(id)} }, c.now)
	if err := broken.Reset(bg); err != nil {
		t.Fatalf("Reset = %v", err)
	}
	if tok, err := s.CalendarToken(bg, OwnerID); err != nil || tok != "" {
		t.Errorf("token after = %q, %v", tok, err)
	}
}
