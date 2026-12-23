package auth

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Access modes (setting access.mode).
const (
	ModeOpen     = "open"
	ModePassword = "password"
	ModeAccounts = "accounts"
)

const (
	keyMode          = "access.mode"
	keyCalendarToken = "access.calendar_token"

	// SessionLifetime is how long a session lasts without use. Use renews it,
	// at most once per SessionRenewEvery, to limit writes.
	SessionLifetime   = 90 * 24 * time.Hour
	SessionRenewEvery = time.Hour
	// SessionMaxAge is how long a session lasts at most, however often it
	// is used: a stolen cookie that keeps being used still ends.
	SessionMaxAge = 365 * 24 * time.Hour

	// OwnerID is the user the single-password lock belongs to.
	OwnerID int64 = 1
)

var (
	ErrWrongPassword  = errors.New("auth: wrong password")
	ErrWeakPassword   = errors.New("auth: a password must be 8 to 1024 characters")
	ErrAlreadyEnabled = errors.New("auth: password lock is already on")
)

// SettingsStore is the part of internal/settings the store needs: the
// instance store for access.mode and each user's view for the calendar
// token. The access.* keys are never part of a backup (the backup writes
// named settings only) and a restore never touches them.
type SettingsStore interface {
	Get(ctx context.Context, key string) (value string, ok bool, err error)
	Set(ctx context.Context, key, value string) error
}

// Store holds the users, their sessions, the access mode and the calendar
// token.
type Store struct {
	db      *sql.DB
	set     SettingsStore
	perUser func(userID int64) SettingsStore
	now     func() time.Time
	// modeMu serialises DisableAccounts (from its check that the admin is
	// alone to its mode write) and EnableAccounts with creating users.
	modeMu sync.Mutex
}

// SessionInfo describes a session for the Security page. Hash is the storage
// hash (safe to put in a URL); the plain token is never available.
type SessionInfo struct {
	Hash      string
	Label     string
	CreatedAt time.Time
	LastSeen  time.Time
}

// NewStore returns the store over the database, the instance settings st
// (access.mode) and perUser, which gives a user's settings (the calendar
// token is per user). It makes the login's dummy hash (once per process).
func NewStore(db *sql.DB, st SettingsStore, perUser func(userID int64) SettingsStore, now func() time.Time) *Store {
	// made here, at startup, so the first refused login does not take
	// longer than the others by making it
	dummyHash()
	return &Store{db: db, set: st, perUser: perUser, now: now}
}

func (s *Store) stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// Mode returns "open" (the default), "password" or "accounts". Any other
// stored value is an error, which the web guard answers with 503 (fail
// closed).
func (s *Store) Mode(ctx context.Context) (string, error) {
	v, ok, err := s.set.Get(ctx, keyMode)
	if err != nil {
		return "", err
	}
	switch {
	case !ok || v == "" || v == ModeOpen:
		return ModeOpen, nil
	case v == ModePassword:
		return ModePassword, nil
	case v == ModeAccounts:
		return ModeAccounts, nil
	}
	return "", fmt.Errorf("auth: unknown access mode %q", v)
}

func (s *Store) hash(ctx context.Context, userID int64) (string, error) {
	var h sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id = ?`, userID).Scan(&h)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return h.String, err
}

// Check reports whether pw is the owner's password (false when none is
// set).
func (s *Store) Check(ctx context.Context, pw string) bool {
	return s.CheckUser(ctx, OwnerID, pw)
}

// CheckUser reports whether pw is userID's password (false when the user is
// unknown or has none).
func (s *Store) CheckUser(ctx context.Context, userID int64, pw string) bool {
	h, err := s.hash(ctx, userID)
	if err != nil || h == "" {
		return false
	}
	return CheckPassword(h, pw)
}

// EnablePassword stores the password on the owner and switches to password
// mode with a new calendar token. It refuses while the lock is already on
// (use ChangePassword) and in Accounts mode (ErrAlreadyEnabled), and while
// users other than the owner exist (ErrOtherUsers, left over from a reset in
// Accounts mode): the password lock is single-user. The mode and the users
// are read inside the write transaction, under the lock the other switches
// and user creation hold, and the mode is written before that lock is let
// go.
func (s *Store) EnablePassword(ctx context.Context, pw string) error {
	if err := CheckNewPassword(pw); err != nil {
		return err
	}
	enc, err := HashPassword(pw)
	if err != nil {
		return err
	}
	s.modeMu.Lock()
	defer s.modeMu.Unlock()
	if err := s.setHashEndSessions(ctx, enc); err != nil {
		return err
	}
	if _, err := s.NewCalendarToken(ctx, OwnerID); err != nil {
		return err
	}
	return s.set.Set(ctx, keyMode, ModePassword)
}

// setHashEndSessions checks that the mode is Open and the owner is the only
// user, then stores the hash and deletes every session, all in one
// transaction, so nothing issued before can be valid under the new password.
func (s *Store) setHashEndSessions(ctx context.Context, enc string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// the first write takes the write lock before the reads below, so no
	// other writer can change what they see before the commit
	if _, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, enc, OwnerID); err != nil {
		return err
	}
	var mode string
	if err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, keyMode).Scan(&mode); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if mode != "" && mode != ModeOpen {
		if mode == ModePassword || mode == ModeAccounts {
			return ErrAlreadyEnabled
		}
		return fmt.Errorf("auth: unknown access mode %q", mode)
	}
	var users int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&users); err != nil {
		return err
	}
	if users > 1 {
		return ErrOtherUsers
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions`); err != nil {
		return err
	}
	return tx.Commit()
}

// ChangePassword replaces userID's password after checking current. Every
// session of userID except the one whose plain token is keepToken ends;
// other users' sessions are untouched.
func (s *Store) ChangePassword(ctx context.Context, userID int64, current, next, keepToken string) error {
	if !s.CheckUser(ctx, userID, current) {
		return ErrWrongPassword
	}
	if err := CheckNewPassword(next); err != nil {
		return err
	}
	enc, err := HashPassword(next)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, enc, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND token_hash != ?`, userID, HashToken(keepToken)); err != nil {
		return err
	}
	return tx.Commit()
}

// Disable switches back to open mode after checking current. In Accounts
// mode it is DisableAccounts to Open, with its rules (only while the admin is
// the only user).
func (s *Store) Disable(ctx context.Context, current string) error {
	if m, err := s.Mode(ctx); err != nil {
		return err
	} else if m == ModeAccounts {
		return s.DisableAccounts(ctx, current, ModeOpen, "")
	}
	if !s.Check(ctx, current) {
		return ErrWrongPassword
	}
	return s.Reset(ctx)
}

// Reset switches to open mode without a password check (in any mode; the
// switch to Open and the undo of a failed switch): the owner's password, all
// sessions and every user's calendar token are gone and pending invites are
// cancelled. Profile links stay (they work in every mode); ResetAccess, the
// reset variable, revokes them too. Other users (Accounts
// mode) keep their accounts, data and passwords; their data is unreachable
// in Open mode and they can log in again once Accounts mode is switched on.
// The mode is written first, so a stop part-way leaves the instance open (the
// reset's purpose); a later switch ends the sessions left. An error means the
// reset is incomplete: the instance may already be open.
func (s *Store) Reset(ctx context.Context) error {
	if err := s.set.Set(ctx, keyMode, ModeOpen); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = NULL WHERE id = ?`, OwnerID); err != nil {
		return err
	}
	if err := s.cancelInvites(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE settings SET value = '' WHERE key GLOB ?`, calendarTokenGlob); err != nil {
		return err
	}
	return tx.Commit()
}

// ResetAccess is the lockout recovery of ALLISTER_RESET_ACCESS: Reset, then
// every user's profile link is revoked (the profile switches stay), so a
// link shared before the recovery is dead and a new one must be made. The
// instance is open first, as with Reset; an error means the links may still
// work.
func (s *Store) ResetAccess(ctx context.Context) error {
	if err := s.Reset(ctx); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE users SET profile_link_hash = NULL, profile_link_token = NULL`)
	return err
}

// CreateSession starts a session for userID and returns the plain token for
// the cookie; only its hash is stored. It records userID's last activity.
func (s *Store) CreateSession(ctx context.Context, userID int64, label string) (string, error) {
	plain, hash, err := NewToken()
	if err != nil {
		return "", err
	}
	now := s.now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO sessions(token_hash, user_id, created_at, last_seen_at, expires_at, label) VALUES(?, ?, ?, ?, ?, ?)`,
		hash, userID, s.stamp(now), s.stamp(now), s.stamp(now.Add(SessionLifetime)), label); err != nil {
		return "", err
	}
	if err := s.touchUser(ctx, tx, userID, now); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return plain, nil
}

// Session resolves a plain token. An expired session is deleted and refused.
// A valid one is renewed (last use and expiry) when the last renewal is an
// hour old, so a busy session costs one write per hour; the renewal also
// records the user's last activity.
func (s *Store) Session(ctx context.Context, plain string) (userID int64, ok bool, err error) {
	if plain == "" {
		return 0, false, nil
	}
	hash := HashToken(plain)
	var created, lastSeen, expires string
	err = s.db.QueryRowContext(ctx, `SELECT user_id, created_at, last_seen_at, expires_at FROM sessions WHERE token_hash = ?`, hash).Scan(&userID, &created, &lastSeen, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	now := s.now()
	exp, perr := time.Parse(time.RFC3339, expires)
	born, cerr := time.Parse(time.RFC3339, created)
	end := born.Add(SessionMaxAge)
	if perr != nil || cerr != nil || !now.Before(exp) || !now.Before(end) {
		return 0, false, s.DeleteSessionByHash(ctx, hash)
	}
	if seen, perr := time.Parse(time.RFC3339, lastSeen); perr != nil || now.Sub(seen) >= SessionRenewEvery {
		if err := s.renew(ctx, hash, userID, now, end); err != nil {
			return 0, false, err
		}
	}
	return userID, true, nil
}

// renew moves a session's last use and the user's last activity to now, and
// its expiry to SessionLifetime from now but never past end (its creation
// plus SessionMaxAge), in one transaction.
func (s *Store) renew(ctx context.Context, hash string, userID int64, now, end time.Time) error {
	exp := now.Add(SessionLifetime)
	if exp.After(end) {
		exp = end
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE sessions SET last_seen_at = ?, expires_at = ? WHERE token_hash = ?`,
		s.stamp(now), s.stamp(exp), hash); err != nil {
		return err
	}
	if err := s.touchUser(ctx, tx, userID, now); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) DeleteSession(ctx context.Context, plain string) error {
	return s.DeleteSessionByHash(ctx, HashToken(plain))
}

func (s *Store) DeleteSessionByHash(ctx context.Context, hash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hash)
	return err
}

// DeleteAll ends every session of userID.
func (s *Store) DeleteAll(ctx context.Context, userID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID)
	return err
}

// Sessions lists the live sessions of userID, most recently used first.
func (s *Store) Sessions(ctx context.Context, userID int64) ([]SessionInfo, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT token_hash, label, created_at, last_seen_at FROM sessions
		 WHERE user_id = ? AND expires_at > ? ORDER BY last_seen_at DESC, created_at DESC`, userID, s.stamp(s.now()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionInfo
	for rows.Next() {
		var si SessionInfo
		var created, seen string
		if err := rows.Scan(&si.Hash, &si.Label, &created, &seen); err != nil {
			return nil, err
		}
		si.CreatedAt, _ = time.Parse(time.RFC3339, created)
		si.LastSeen, _ = time.Parse(time.RFC3339, seen)
		out = append(out, si)
	}
	return out, rows.Err()
}

// PruneExpired deletes the sessions that have expired.
func (s *Store) PruneExpired(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, s.stamp(s.now()))
	return err
}

// calendarTokenGlob matches every user's stored calendar token key,
// u.<id>.access.calendar_token (and look-alikes, which calendarTokenUser
// rejects).
const calendarTokenGlob = "u.*." + keyCalendarToken

// calendarTokenUser parses the user id of a stored calendar token key; ok is
// false for any key that is not exactly u.<id>.access.calendar_token with a
// positive decimal id.
func calendarTokenUser(key string) (userID int64, ok bool) {
	rest, found := strings.CutPrefix(key, "u.")
	if !found {
		return 0, false
	}
	id, tail, found := strings.Cut(rest, ".")
	if !found || tail != keyCalendarToken || id == "" || strings.TrimLeft(id, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// CalendarToken returns userID's calendar feed token ("" while none exists,
// which is open mode). It is the one secret kept in plain form, because the
// Security page shows the link; it is excluded from backups.
func (s *Store) CalendarToken(ctx context.Context, userID int64) (string, error) {
	v, _, err := s.perUser(userID).Get(ctx, keyCalendarToken)
	return v, err
}

// NewCalendarToken replaces userID's calendar token and returns it.
func (s *Store) NewCalendarToken(ctx context.Context, userID int64) (string, error) {
	plain, _, err := NewToken()
	if err != nil {
		return "", err
	}
	if err := s.perUser(userID).Set(ctx, keyCalendarToken, plain); err != nil {
		return "", err
	}
	return plain, nil
}

// CheckCalendarToken resolves plain to the user whose calendar token it is.
// It compares plain in constant time with every stored token (never
// stopping early), so the time taken does not tell which one matched. An
// empty plain or token never matches.
func (s *Store) CheckCalendarToken(ctx context.Context, plain string) (userID int64, ok bool) {
	if plain == "" {
		return 0, false
	}
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings WHERE key GLOB ?`, calendarTokenGlob)
	if err != nil {
		return 0, false
	}
	defer rows.Close()
	matches := 0
	for rows.Next() {
		var key, tok string
		if err := rows.Scan(&key, &tok); err != nil {
			return 0, false
		}
		id, valid := calendarTokenUser(key)
		if subtle.ConstantTimeCompare([]byte(tok), []byte(plain)) == 1 && valid && tok != "" {
			userID = id
			matches++
		}
	}
	if rows.Err() != nil || matches != 1 {
		return 0, false
	}
	return userID, true
}
