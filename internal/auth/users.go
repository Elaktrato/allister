package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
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

// dummyFallback is a well-formed hash of nothing anyone knows, with the
// real iteration count (a test checks it), used only if a random one cannot
// be made, so a refusal always costs one PBKDF2 run.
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

// ErrAdminUser refuses deleting the admin.
var ErrAdminUser = errors.New("auth: the admin cannot be deleted")

// afterDisableCommit runs in DisableAccounts between its transaction and
// its mode write; a seam for the test that a user created meanwhile waits.
var afterDisableCommit = func() {}

// CreateUser makes a user (never the admin) with username, stored as typed,
// and password, and gives them a calendar token. It works only in Accounts
// mode (ErrNotAccounts), read inside the insert's transaction and under the
// lock DisableAccounts holds until its mode write, so no user can appear
// while the mode is switched off. A name taken in any case is
// ErrUsernameTaken. When the calendar token cannot be made after the
// insert, the new id is returned with ErrNoCalendarToken (the account
// stands; its token is made when its Security page is shown).
func (s *Store) CreateUser(ctx context.Context, username, password string) (int64, error) {
	if err := ValidUsername(username); err != nil {
		return 0, err
	}
	if err := CheckNewPassword(password); err != nil {
		return 0, err
	}
	enc, err := HashPassword(password)
	if err != nil {
		return 0, err
	}
	id, err := s.createUser(ctx, username, enc)
	if err != nil {
		return 0, err
	}
	if _, err := s.NewCalendarToken(ctx, id); err != nil {
		return id, fmt.Errorf("%w: %w", ErrNoCalendarToken, err)
	}
	return id, nil
}

// createUser inserts the user with the password hash enc in Accounts mode.
func (s *Store) createUser(ctx context.Context, username, enc string) (int64, error) {
	s.modeMu.Lock()
	defer s.modeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	var mode string
	if err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, keyMode).Scan(&mode); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if mode != ModeAccounts {
		return 0, ErrNotAccounts
	}
	id, err := InsertUserTx(ctx, tx, username, enc, s.now())
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// InsertUserTx inserts a user (never the admin) named username with the
// password hash enc inside tx and returns the new id. The id is one above
// both the highest id ever given out (user_ids) and the highest existing
// one, and is stored as the new high mark in the same transaction, so once
// tx commits a deleted user's id is never given out again. A name taken in
// any case is ErrUsernameTaken, returned before the mark is written; the
// caller then rolls tx back, and nothing of this call is kept. Every way of
// making a user (CreateUser, accepting an invite) goes through it; the
// caller checks the mode and commits.
func InsertUserTx(ctx context.Context, tx *sql.Tx, username, enc string, now time.Time) (int64, error) {
	var id int64
	if err := tx.QueryRowContext(ctx, `SELECT MAX(COALESCE((SELECT MAX(high) FROM user_ids), 0), COALESCE((SELECT MAX(id) FROM users), 0)) + 1`).Scan(&id); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO users(id, username, password_hash, created_at, is_admin) VALUES(?, ?, ?, ?, 0)`,
		id, username, enc, now.UTC().Format(time.RFC3339)); err != nil {
		if isUniqueViolation(err) {
			return 0, ErrUsernameTaken
		}
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE user_ids SET high = ?`, id)
	if err != nil {
		return 0, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return 0, err
	} else if n == 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO user_ids(high) VALUES(?)`, id); err != nil {
			return 0, err
		}
	}
	return id, nil
}

// SetUserPassword is the admin's reset of userID's password: the new hash
// is stored and every session of that user ends, in one transaction.
// ErrNoUser for an unknown id.
func (s *Store) SetUserPassword(ctx context.Context, userID int64, password string) error {
	if err := CheckNewPassword(password); err != nil {
		return err
	}
	enc, err := HashPassword(password)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, enc, userID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrNoUser
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteUser deletes userID and everything of theirs (PurgeUserTx) in one
// transaction. The admin (ErrAdminUser) and unknown ids (ErrNoUser) are
// refused.
func (s *Store) DeleteUser(ctx context.Context, userID int64) error {
	if userID == OwnerID {
		return ErrAdminUser
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var admin bool
	if err := tx.QueryRowContext(ctx, `SELECT is_admin FROM users WHERE id = ?`, userID).Scan(&admin); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoUser
		}
		return err
	}
	if admin {
		return ErrAdminUser
	}
	if err := PurgeUserTx(ctx, tx, userID); err != nil {
		return err
	}
	return tx.Commit()
}

// PurgeUserTx deletes userID inside tx: their jobs in every state (the user
// is in the payload), their settings (u.<id>.*), then the users row, whose
// foreign keys cascade to their sessions, the invites they created and
// every table of their library (TestEveryTableReachesUsers proves the
// cascade map). It does not refuse the admin; DeleteUser does.
func PurgeUserTx(ctx context.Context, tx *sql.Tx, userID int64) error {
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM jobs WHERE CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.user_id') END = ?`, userID); err != nil {
		return fmt.Errorf("purge user %d: jobs: %w", userID, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key GLOB ?`, "u."+strconv.FormatInt(userID, 10)+".*"); err != nil {
		return fmt.Errorf("purge user %d: settings: %w", userID, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, userID); err != nil {
		return fmt.Errorf("purge user %d: %w", userID, err)
	}
	return nil
}
