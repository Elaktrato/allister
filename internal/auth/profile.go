package auth

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
)

// profileTokenLen is the length of a profile link token (32 random bytes,
// base64url without padding).
const profileTokenLen = 43

// Profile is a user's sharing state: whether accounts of this Allister may
// open /u/{username}, and the plain link token ("" while the link is off).
type Profile struct {
	UserID   int64
	Username string
	Accounts bool
	Link     string
}

const profileCols = `SELECT id, COALESCE(username, ''), profile_accounts, COALESCE(profile_link_token, '') FROM users`

func scanProfile(row *sql.Row) (Profile, error) {
	var p Profile
	var accounts int
	if err := row.Scan(&p.UserID, &p.Username, &accounts, &p.Link); err != nil {
		return Profile{}, err
	}
	p.Accounts = accounts == 1
	return p, nil
}

// Profile returns userID's sharing state; ErrNoUser for userID <= 0 or a
// missing row.
func (s *Store) Profile(ctx context.Context, userID int64) (Profile, error) {
	if userID <= 0 {
		return Profile{}, ErrNoUser
	}
	p, err := scanProfile(s.db.QueryRowContext(ctx, profileCols+` WHERE id = ?`, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return Profile{}, ErrNoUser
	}
	return p, err
}

// ProfileByUsername finds a user by username, case-insensitively (Username
// has the stored spelling). A name that is not a valid username is ErrNoUser
// without a query, and a user without a username never matches.
func (s *Store) ProfileByUsername(ctx context.Context, name string) (Profile, error) {
	if ValidUsername(name) != nil {
		return Profile{}, ErrNoUser
	}
	p, err := scanProfile(s.db.QueryRowContext(ctx, profileCols+` WHERE username = ? COLLATE NOCASE`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return Profile{}, ErrNoUser
	}
	return p, err
}

// ProfileByLink resolves a profile link token. It is false for a token of
// the wrong length (no query is made), for an unknown token and on a read
// error (the caller logs nothing here: the path holds the token). The row
// is looked up by the token's hash, then the stored plain token is compared
// with the presented one in constant time.
func (s *Store) ProfileByLink(ctx context.Context, plain string) (Profile, bool) {
	if len(plain) != profileTokenLen {
		return Profile{}, false
	}
	p, err := scanProfile(s.db.QueryRowContext(ctx, profileCols+` WHERE profile_link_hash = ?`, HashToken(plain)))
	if err != nil || p.Link == "" {
		return Profile{}, false
	}
	if subtle.ConstantTimeCompare([]byte(p.Link), []byte(plain)) != 1 {
		return Profile{}, false
	}
	return p, true
}

// SetProfileAccounts switches userID's "visible to accounts" on or off;
// ErrNoUser when no row changed.
func (s *Store) SetProfileAccounts(ctx context.Context, userID int64, on bool) error {
	v := 0
	if on {
		v = 1
	}
	return s.profileExec(ctx, userID, `UPDATE users SET profile_accounts = ? WHERE id = ?`, v, userID)
}

// NewProfileLink gives userID a new link token and returns it, replacing the
// old one (hash and plain in one statement). It switches the link on and is
// also "New link".
func (s *Store) NewProfileLink(ctx context.Context, userID int64) (string, error) {
	plain, hash, err := NewToken()
	if err != nil {
		return "", err
	}
	if err := s.profileExec(ctx, userID, `UPDATE users SET profile_link_hash = ?, profile_link_token = ? WHERE id = ?`, hash, plain, userID); err != nil {
		return "", err
	}
	return plain, nil
}

// DisableProfileLink switches userID's link off: the token is deleted, so an
// old link never works again.
func (s *Store) DisableProfileLink(ctx context.Context, userID int64) error {
	return s.profileExec(ctx, userID, `UPDATE users SET profile_link_hash = NULL, profile_link_token = NULL WHERE id = ?`, userID)
}

func (s *Store) profileExec(ctx context.Context, userID int64, q string, args ...any) error {
	if userID <= 0 {
		return ErrNoUser
	}
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNoUser
	}
	return nil
}
