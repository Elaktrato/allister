package auth

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/allister/allister/internal/db"
	"github.com/allister/allister/internal/settings"
)

var bg = context.Background()

// fakeClock is a settable clock.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time      { return c.t }
func (c *fakeClock) add(d time.Duration) { c.t = c.t.Add(d) }
func newClock() *fakeClock               { return &fakeClock{t: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)} }
func openDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func newStore(t *testing.T) (*Store, *fakeClock, *sql.DB) {
	t.Helper()
	d := openDB(t)
	c := newClock()
	return NewStore(d, settings.New(d), perUser(d), c.now), c, d
}

// perUser gives the auth store each user's settings view.
func perUser(d *sql.DB) func(int64) SettingsStore {
	st := settings.New(d)
	return func(id int64) SettingsStore { return st.For(id) }
}

func TestEnableChangeDisable(t *testing.T) {
	s, _, d := newStore(t)
	if m, err := s.Mode(bg); err != nil || m != ModeOpen {
		t.Fatalf("default mode = %q, %v", m, err)
	}
	if s.Check(bg, "longenough") {
		t.Error("Check true with no password set")
	}
	if tok, err := s.CalendarToken(bg, OwnerID); err != nil || tok != "" {
		t.Errorf("open mode token = %q, %v", tok, err)
	}
	if err := s.EnablePassword(bg, "short"); !errors.Is(err, ErrWeakPassword) {
		t.Errorf("short password err = %v", err)
	}
	if m, _ := s.Mode(bg); m != ModeOpen {
		t.Error("mode changed by refused enable")
	}
	if err := s.EnablePassword(bg, "first password"); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.Mode(bg); m != ModePassword {
		t.Errorf("mode = %q", m)
	}
	if !s.Check(bg, "first password") || s.Check(bg, "nope") || s.Check(bg, "") {
		t.Error("Check wrong")
	}
	var hash string
	if err := d.QueryRow(`SELECT password_hash FROM users WHERE id = 1`).Scan(&hash); err != nil || hash == "first password" || !CheckPassword(hash, "first password") {
		t.Errorf("stored hash = %q, %v", hash, err)
	}
	tok1, err := s.CalendarToken(bg, OwnerID)
	if err != nil || tok1 == "" {
		t.Fatalf("token = %q, %v", tok1, err)
	}
	if err := s.EnablePassword(bg, "another one"); !errors.Is(err, ErrAlreadyEnabled) {
		t.Errorf("second enable err = %v", err)
	}

	keep, err := s.CreateSession(bg, 1, "this")
	if err != nil {
		t.Fatal(err)
	}
	other, _ := s.CreateSession(bg, 1, "other")
	if err := s.ChangePassword(bg, OwnerID, "wrong", "second password", keep); !errors.Is(err, ErrWrongPassword) {
		t.Errorf("wrong current err = %v", err)
	}
	if err := s.ChangePassword(bg, OwnerID, "first password", "tiny", keep); !errors.Is(err, ErrWeakPassword) {
		t.Errorf("weak new err = %v", err)
	}
	if !s.Check(bg, "first password") {
		t.Error("refused change altered the password")
	}
	if err := s.ChangePassword(bg, OwnerID, "first password", "second password", keep); err != nil {
		t.Fatal(err)
	}
	if s.Check(bg, "first password") || !s.Check(bg, "second password") {
		t.Error("password not changed")
	}
	if _, ok, _ := s.Session(bg, keep); !ok {
		t.Error("kept session ended")
	}
	if _, ok, _ := s.Session(bg, other); ok {
		t.Error("other session survived the change")
	}

	if err := s.Disable(bg, "wrong"); !errors.Is(err, ErrWrongPassword) {
		t.Errorf("disable wrong err = %v", err)
	}
	if m, _ := s.Mode(bg); m != ModePassword {
		t.Error("refused disable changed the mode")
	}
	if err := s.Disable(bg, "second password"); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.Mode(bg); m != ModeOpen {
		t.Errorf("mode = %q", m)
	}
	if err := d.QueryRow(`SELECT COALESCE(password_hash, '') FROM users WHERE id = 1`).Scan(&hash); err != nil || hash != "" {
		t.Errorf("hash after disable = %q, %v", hash, err)
	}
	if _, ok, _ := s.Session(bg, keep); ok {
		t.Error("session survived disable")
	}
	if tok, _ := s.CalendarToken(bg, OwnerID); tok != "" {
		t.Errorf("token after disable = %q", tok)
	}
	if calOK(s, tok1) {
		t.Error("old token accepted after disable")
	}
	// a later enable asks for a new password and makes a new token
	if err := s.EnablePassword(bg, "third password"); err != nil {
		t.Fatal(err)
	}
	if s.Check(bg, "second password") || !s.Check(bg, "third password") {
		t.Error("password after re-enable")
	}
	if tok2, _ := s.CalendarToken(bg, OwnerID); tok2 == "" || tok2 == tok1 {
		t.Errorf("token after re-enable = %q (was %q)", tok2, tok1)
	}

	// Reset needs no password and ends everything
	sess, _ := s.CreateSession(bg, 1, "x")
	if err := s.Reset(bg); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.Mode(bg); m != ModeOpen || s.Check(bg, "third password") {
		t.Error("reset did not reopen")
	}
	if _, ok, _ := s.Session(bg, sess); ok {
		t.Error("session survived reset")
	}
	if err := s.Reset(bg); err != nil {
		t.Errorf("reset of an open instance: %v", err)
	}
	if err := s.Disable(bg, "x"); !errors.Is(err, ErrWrongPassword) {
		t.Errorf("disable in open mode err = %v", err)
	}
}

func TestSessionLifecycle(t *testing.T) {
	s, c, d := newStore(t)
	plain, err := s.CreateSession(bg, 1, "Firefox on Linux")
	if err != nil || plain == "" {
		t.Fatal(plain, err)
	}
	var stored string
	if err := d.QueryRow(`SELECT token_hash FROM sessions`).Scan(&stored); err != nil || stored == plain || stored != HashToken(plain) {
		t.Fatalf("stored = %q, %v", stored, err)
	}
	if uid, ok, err := s.Session(bg, plain); err != nil || !ok || uid != 1 {
		t.Fatalf("lookup = %d %v %v", uid, ok, err)
	}
	if _, ok, err := s.Session(bg, "unknown"); ok || err != nil {
		t.Errorf("unknown token = %v %v", ok, err)
	}
	if _, ok, err := s.Session(bg, ""); ok || err != nil {
		t.Errorf("empty token = %v %v", ok, err)
	}
	expiry := func() string {
		var e string
		if err := d.QueryRow(`SELECT expires_at FROM sessions WHERE token_hash = ?`, HashToken(plain)).Scan(&e); err != nil {
			t.Fatal(err)
		}
		return e
	}
	first := expiry()
	if first != c.t.Add(SessionLifetime).Format(time.RFC3339) {
		t.Errorf("expiry = %s", first)
	}

	// within the hour: no write
	c.add(59 * time.Minute)
	if _, ok, _ := s.Session(bg, plain); !ok {
		t.Fatal("lost within the hour")
	}
	if expiry() != first {
		t.Error("renewed before an hour passed")
	}
	// after the hour: renewed
	c.add(2 * time.Minute)
	if _, ok, _ := s.Session(bg, plain); !ok {
		t.Fatal("lost after an hour")
	}
	if got := expiry(); got != c.t.Add(SessionLifetime).Format(time.RFC3339) {
		t.Errorf("renewed expiry = %s", got)
	}
	infos, err := s.Sessions(bg, 1)
	if err != nil || len(infos) != 1 || infos[0].Label != "Firefox on Linux" || infos[0].Hash != HashToken(plain) || !infos[0].LastSeen.Equal(c.t) || infos[0].CreatedAt.Equal(infos[0].LastSeen) {
		t.Errorf("sessions = %+v, %v", infos, err)
	}

	// expiry: refused and deleted
	c.add(SessionLifetime + time.Second)
	if _, ok, err := s.Session(bg, plain); ok || err != nil {
		t.Errorf("expired session = %v %v", ok, err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows after expiry = %d, %v", n, err)
	}

	// delete by token and by hash
	a, _ := s.CreateSession(bg, 1, "a")
	b, _ := s.CreateSession(bg, 1, "b")
	cc, _ := s.CreateSession(bg, 1, "c")
	if err := s.DeleteSession(bg, a); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Session(bg, a); ok {
		t.Error("deleted session valid")
	}
	if err := s.DeleteSessionByHash(bg, HashToken(b)); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Session(bg, b); ok {
		t.Error("session deleted by hash valid")
	}
	if _, ok, _ := s.Session(bg, cc); !ok {
		t.Error("untouched session lost")
	}
	if err := s.DeleteSession(bg, "never existed"); err != nil {
		t.Errorf("deleting an unknown session: %v", err)
	}
	// DeleteAll
	s.CreateSession(bg, 1, "d")
	if err := s.DeleteAll(bg, 1); err != nil {
		t.Fatal(err)
	}
	if infos, _ := s.Sessions(bg, 1); len(infos) != 0 {
		t.Errorf("sessions after DeleteAll = %v", infos)
	}

	// PruneExpired removes only the expired
	live, _ := s.CreateSession(bg, 1, "live")
	c.add(SessionLifetime - time.Hour)
	fresh, _ := s.CreateSession(bg, 1, "fresh")
	c.add(2 * time.Hour) // live expired, fresh not
	if err := s.PruneExpired(bg); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&n); err != nil || n != 1 {
		t.Errorf("rows after prune = %d, %v", n, err)
	}
	if _, ok, _ := s.Session(bg, fresh); !ok {
		t.Error("fresh session pruned")
	}
	_ = live
}

func TestCalendarToken(t *testing.T) {
	s, _, d := newStore(t)
	if calOK(s, "") || calOK(s, "anything") {
		t.Error("token accepted while none exists")
	}
	if err := s.EnablePassword(bg, "long enough pw"); err != nil {
		t.Fatal(err)
	}
	tok, err := s.CalendarToken(bg, OwnerID)
	if err != nil || tok == "" {
		t.Fatal(tok, err)
	}
	if again, _ := s.CalendarToken(bg, OwnerID); again != tok {
		t.Error("token not stable")
	}
	if !calOK(s, tok) || calOK(s, tok+"x") || calOK(s, "") || calOK(s, tok[:len(tok)-1]) {
		t.Error("CheckCalendarToken wrong")
	}
	fresh, err := s.NewCalendarToken(bg, OwnerID)
	if err != nil || fresh == "" || fresh == tok {
		t.Fatalf("new token = %q, %v", fresh, err)
	}
	if calOK(s, tok) || !calOK(s, fresh) {
		t.Error("old token still valid or new one not")
	}
	var v string
	if err := d.QueryRow(`SELECT value FROM settings WHERE key = 'u.1.access.calendar_token'`).Scan(&v); err != nil || v != fresh {
		t.Errorf("setting = %q, %v", v, err)
	}
}

func TestMalformedModeIsAnError(t *testing.T) {
	s, _, d := newStore(t)
	if _, err := d.Exec(`INSERT INTO settings(key, value) VALUES('access.mode', 'bogus')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Mode(bg); err == nil {
		t.Error("unknown mode accepted")
	}
}

// TestEnableEndsOldSessions: sessions left over from a partly failed reset
// (mode already open, sessions still stored) never become valid again under a
// new password.
func TestEnableEndsOldSessions(t *testing.T) {
	s, _, _ := newStore(t)
	if err := s.EnablePassword(bg, "first password"); err != nil {
		t.Fatal(err)
	}
	old, err := s.CreateSession(bg, 1, "old")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.set.Set(bg, keyMode, ModeOpen); err != nil { // simulated half reset
		t.Fatal(err)
	}
	if err := s.EnablePassword(bg, "second password"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Session(bg, old); ok {
		t.Error("old session valid under the new password")
	}
}

// TestNewPasswordLength: a new password needs MinPasswordLen characters and
// at most MaxPasswordLen bytes, when enabling and when changing; both
// failures are ErrWeakPassword.
func TestNewPasswordLength(t *testing.T) {
	s, _, _ := newStore(t)
	long := strings.Repeat("z", MaxPasswordLen+1)
	for _, pw := range []string{"short", long} {
		if err := s.EnablePassword(bg, pw); !errors.Is(err, ErrWeakPassword) {
			t.Errorf("enable %d bytes: %v", len(pw), err)
		}
	}
	if err := CheckNewPassword(strings.Repeat("z", MaxPasswordLen)); err != nil {
		t.Errorf("longest allowed: %v", err)
	}
	if err := s.EnablePassword(bg, "long enough"); err != nil {
		t.Fatal(err)
	}
	for _, pw := range []string{"short", long} {
		if err := s.ChangePassword(bg, OwnerID, "long enough", pw, ""); !errors.Is(err, ErrWeakPassword) {
			t.Errorf("change %d bytes: %v", len(pw), err)
		}
	}
}

// calOK reports whether plain is a valid calendar token of any user.
func calOK(s *Store, plain string) bool {
	_, ok := s.CheckCalendarToken(bg, plain)
	return ok
}

func TestCalendarTokenResolvesItsUser(t *testing.T) {
	s, _, d := newStore(t)
	if _, err := d.Exec(`INSERT INTO users(id, created_at) VALUES(2, '2026-12-03T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	t1, err := s.NewCalendarToken(bg, 1)
	if err != nil {
		t.Fatal(err)
	}
	t2, err := s.NewCalendarToken(bg, 2)
	if err != nil {
		t.Fatal(err)
	}
	if t1 == t2 {
		t.Fatal("two users got the same token")
	}
	if got, _ := s.CalendarToken(bg, 2); got != t2 {
		t.Errorf("CalendarToken(2) = %q, want %q", got, t2)
	}
	for _, c := range []struct {
		plain string
		id    int64
		ok    bool
	}{{t1, 1, true}, {t2, 2, true}, {"", 0, false}, {"junk", 0, false}, {t1 + "x", 0, false}} {
		if id, ok := s.CheckCalendarToken(bg, c.plain); id != c.id || ok != c.ok {
			t.Errorf("CheckCalendarToken(%q) = %d, %v, want %d, %v", c.plain, id, ok, c.id, c.ok)
		}
	}
	var key string
	if err := d.QueryRow(`SELECT key FROM settings WHERE value = ?`, t2).Scan(&key); err != nil || key != "u.2.access.calendar_token" {
		t.Errorf("token key = %q, %v", key, err)
	}
	// a key that only looks like a token key resolves to nobody
	if _, err := d.Exec(`INSERT INTO settings(key, value) VALUES('u.1.plugin.x.access.calendar_token', 'lookalike'), ('u.0.access.calendar_token', 'zero'), ('u.x.access.calendar_token', 'nan')`); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"lookalike", "zero", "nan"} {
		if id, ok := s.CheckCalendarToken(bg, p); ok {
			t.Errorf("look-alike %q resolved to user %d", p, id)
		}
	}
	if err := s.Reset(bg); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{1, 2} {
		if tok, err := s.CalendarToken(bg, id); err != nil || tok != "" {
			t.Errorf("after Reset user %d token = %q, %v", id, tok, err)
		}
	}
	if calOK(s, t1) || calOK(s, t2) {
		t.Error("a token still works after Reset")
	}
}

// TestSessionMaxAge: however busy, a session ends SessionMaxAge after it
// was created (threat model T4): renewals never move its expiry past that,
// and a session older than that is refused and deleted.
func TestSessionMaxAge(t *testing.T) {
	s, c, d := newStore(t)
	created := c.t
	plain, err := s.CreateSession(bg, 1, "x")
	if err != nil {
		t.Fatal(err)
	}
	limit := created.Add(SessionMaxAge)
	// used every 30 days: still valid, expiry capped at the limit near the end
	for c.t.Add(30 * 24 * time.Hour).Before(limit) {
		c.add(30 * 24 * time.Hour)
		if _, ok, err := s.Session(bg, plain); !ok || err != nil {
			t.Fatalf("lost at %s: %v", c.t, err)
		}
	}
	var e string
	if err := d.QueryRow(`SELECT expires_at FROM sessions`).Scan(&e); err != nil {
		t.Fatal(err)
	}
	if exp, _ := time.Parse(time.RFC3339, e); exp.After(limit) {
		t.Errorf("expiry %s after the limit %s", e, limit)
	}
	c.t = limit
	if _, ok, err := s.Session(bg, plain); ok || err != nil {
		t.Errorf("session past its maximum age = %v %v", ok, err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows = %d, %v", n, err)
	}
}
