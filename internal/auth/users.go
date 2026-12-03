package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"regexp"
	"sync"
	"time"
)

// Username length bounds (ASCII characters).
const (
	MinUsernameLen = 3
	MaxUsernameLen = 32
)

var (
	ErrBadUsername   = errors.New("auth: a username is 3 to 32 letters, digits, '-', '_' or '.', starting with a letter or digit")
	ErrUsernameTaken = errors.New("auth: username is taken")
	ErrWrongLogin    = errors.New("auth: wrong username or password")
	ErrNoUser        = errors.New("auth: no such user")
)

// usernameRe is the whole username rule: ASCII letters, digits, '.', '_'
// and '-', starting with a letter or digit (so never ".", ".." or a dot
// file as a path), MinUsernameLen to MaxUsernameLen characters. The database
// index compares with NOCASE, which is exact for ASCII.
var usernameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{2,31}$`)

// ValidUsername returns ErrBadUsername unless name follows the username
// rule. Nothing is trimmed: a space anywhere is refused.
func ValidUsername(name string) error {
	if !usernameRe.MatchString(name) {
		return ErrBadUsername
	}
	return nil
}

// User describes an account. A zero LastActive means never.
type User struct {
	ID          int64
	Username    string
	IsAdmin     bool
	HasPassword bool
	CreatedAt   time.Time
	LastActive  time.Time
}

// checkPassword is CheckPassword, a seam for tests counting hash compares.
var checkPassword = CheckPassword

var (
	dummyOnce sync.Once
	dummyEnc  string
)

// dummyFallback is a well-formed hash of nothing anyone knows, used only if
// a random one cannot be made, so a refusal always costs one PBKDF2 run.
const dummyFallback = "pbkdf2-sha256$600000$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// dummyHash returns a hash of a random value, made once, which Login
// compares against when there is no real hash, so an unknown user takes as
// long as a wrong password.
func dummyHash() string {
	dummyOnce.Do(func() {
		enc, err := HashPassword(rand.Text())
		if err != nil {
			enc = dummyFallback
		}
		dummyEnc = enc
	})
	return dummyEnc
}

const userCols = `id, COALESCE(username, ''), is_admin, COALESCE(password_hash, '') <> '', created_at, last_active_at`

type rowScanner interface{ Scan(dest ...any) error }

func scanUser(r rowScanner) (User, error) {
	var u User
	var created string
	var last sql.NullString
	if err := r.Scan(&u.ID, &u.Username, &u.IsAdmin, &u.HasPassword, &created, &last); err != nil {
		return User{}, err
	}
	u.CreatedAt, _ = time.Parse(time.RFC3339, created)
	if last.Valid {
		u.LastActive, _ = time.Parse(time.RFC3339, last.String)
	}
	return u, nil
}

// User returns the user id (ErrNoUser when there is none).
func (s *Store) User(ctx context.Context, id int64) (User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNoUser
	}
	return u, err
}

// Users lists every user by id.
func (s *Store) Users(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userCols+` FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// UserCount returns the number of users.
func (s *Store) UserCount(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

// IsAdmin reports whether id is the admin (false for 0 or an unknown id).
func (s *Store) IsAdmin(ctx context.Context, id int64) (bool, error) {
	if id <= 0 {
		return false, nil
	}
	var a bool
	err := s.db.QueryRowContext(ctx, `SELECT is_admin FROM users WHERE id = ?`, id).Scan(&a)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return a, err
}

// Login resolves a username (any case) and password to the user. Every
// refusal is ErrWrongLogin, whether the name is unknown, malformed, has no
// password or the password is wrong, and each costs one hash compare (a
// dummy one when there is no real hash), so neither the answer nor its
// timing tells whether the username exists. Throttling is the caller's.
func (s *Store) Login(ctx context.Context, username, pw string) (int64, error) {
	var id int64
	var enc string
	if ValidUsername(username) == nil {
		err := s.db.QueryRowContext(ctx,
			`SELECT id, COALESCE(password_hash, '') FROM users WHERE username = ? COLLATE NOCASE`, username).Scan(&id, &enc)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
	}
	if enc == "" {
		checkPassword(dummyHash(), pw)
		return 0, ErrWrongLogin
	}
	if !checkPassword(enc, pw) {
		return 0, ErrWrongLogin
	}
	return id, nil
}

// touchUser records userID's last activity at now.
func (s *Store) touchUser(ctx context.Context, ex execer, userID int64, now time.Time) error {
	_, err := ex.ExecContext(ctx, `UPDATE users SET last_active_at = ? WHERE id = ?`, s.stamp(now), userID)
	return err
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}
