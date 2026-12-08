package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"
)

// InviteLifetime is how long an invite link can be used.
const InviteLifetime = 7 * 24 * time.Hour

// InviteStatus is what an invite link is now.
type InviteStatus int

const (
	InviteValid InviteStatus = iota
	InviteUnknown
	InviteExpired
	InviteUsed
	InviteCancelled
)

func (st InviteStatus) String() string {
	switch st {
	case InviteValid:
		return "valid"
	case InviteExpired:
		return "expired"
	case InviteUsed:
		return "used"
	case InviteCancelled:
		return "cancelled"
	default:
		return "unknown"
	}
}

// ErrInviteInvalid refuses an invite that cannot be used; the error is an
// *InviteError, which says why.
var ErrInviteInvalid = errors.New("auth: invite not usable")

// InviteError is ErrInviteInvalid with the invite's status.
type InviteError struct{ Status InviteStatus }

func (e *InviteError) Error() string { return "auth: invite not usable: " + e.Status.String() }

// Is makes errors.Is(err, ErrInviteInvalid) true.
func (e *InviteError) Is(target error) bool { return target == ErrInviteInvalid }

// ErrNoCalendarToken is returned by AcceptInvite, together with the new
// user's id, when the account was made but its calendar token could not be:
// the account exists and the invite is used, so the caller treats it as a
// success; the token is made when the user's Security page is shown.
var ErrNoCalendarToken = errors.New("auth: no calendar token yet")

// Invite is a pending invite as the admin sees it (never its token).
type Invite struct {
	ID        int64
	CreatedAt time.Time
	ExpiresAt time.Time
}

// modeTx reads the access mode inside tx ("" while none is stored, which is
// open).
func modeTx(ctx context.Context, tx *sql.Tx) (string, error) {
	var mode string
	err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, keyMode).Scan(&mode)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	return mode, nil
}

// CreateInvite makes a single-use invite by createdBy that expires after
// InviteLifetime and returns its plain token, which is not stored (only its
// hash is) and cannot be shown again. It works only in Accounts mode
// (ErrNotAccounts), read inside its transaction and under the lock
// DisableAccounts holds until its mode write, so no invite outlives a
// switch-off as pending.
func (s *Store) CreateInvite(ctx context.Context, createdBy int64) (string, Invite, error) {
	plain, hash, err := NewToken()
	if err != nil {
		return "", Invite{}, err
	}
	s.modeMu.Lock()
	defer s.modeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", Invite{}, err
	}
	defer func() { _ = tx.Rollback() }()
	mode, err := modeTx(ctx, tx)
	if err != nil {
		return "", Invite{}, err
	}
	if mode != ModeAccounts {
		return "", Invite{}, ErrNotAccounts
	}
	now := s.now().UTC().Truncate(time.Second)
	inv := Invite{CreatedAt: now, ExpiresAt: now.Add(InviteLifetime)}
	res, err := tx.ExecContext(ctx, `INSERT INTO invites(token_hash, created_by, created_at, expires_at) VALUES(?, ?, ?, ?)`,
		hash, createdBy, s.stamp(inv.CreatedAt), s.stamp(inv.ExpiresAt))
	if err != nil {
		return "", Invite{}, err
	}
	if inv.ID, err = res.LastInsertId(); err != nil {
		return "", Invite{}, err
	}
	if err := tx.Commit(); err != nil {
		return "", Invite{}, err
	}
	return plain, inv, nil
}

// Invites lists the pending invites (not used, not cancelled, not expired),
// newest first. Outside Accounts mode there are none.
func (s *Store) Invites(ctx context.Context) ([]Invite, error) {
	mode, err := s.Mode(ctx)
	if err != nil || mode != ModeAccounts {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, created_at, expires_at FROM invites
		WHERE used_at IS NULL AND cancelled_at IS NULL AND expires_at > ?
		ORDER BY created_at DESC, id DESC`, s.stamp(s.now()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Invite
	for rows.Next() {
		var inv Invite
		var created, expires string
		if err := rows.Scan(&inv.ID, &created, &expires); err != nil {
			return nil, err
		}
		// an unreadable stamp (never written by Allister) leaves its time
		// zero and is logged; the invite stays listed so it can be cancelled
		inv.CreatedAt = parseStamp("invite created_at", created)
		inv.ExpiresAt = parseStamp("invite expires_at", expires)
		out = append(out, inv)
	}
	return out, rows.Err()
}

// CancelInvite cancels the pending invite id. A used, cancelled, expired or
// unknown one is left as it is (nil).
func (s *Store) CancelInvite(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE invites SET cancelled_at = ?
		WHERE id = ? AND used_at IS NULL AND cancelled_at IS NULL AND expires_at > ?`,
		s.stamp(s.now()), id, s.stamp(s.now()))
	return err
}

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// inviteState returns the status of the invite stored under hash at now:
// cancelled before used before expired (now at or after expires_at) before
// valid; InviteUnknown when there is no such invite. The lookup is by the
// token's SHA-256 hash, so no plain token is ever compared.
func (s *Store) inviteState(ctx context.Context, q queryer, hash string, now time.Time) (InviteStatus, error) {
	var used, cancelled, expired bool
	err := q.QueryRowContext(ctx, `SELECT used_at IS NOT NULL, cancelled_at IS NOT NULL, expires_at <= ?
		FROM invites WHERE token_hash = ?`, s.stamp(now), hash).Scan(&used, &cancelled, &expired)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return InviteUnknown, nil
	case err != nil:
		return InviteUnknown, err
	case cancelled:
		return InviteCancelled, nil
	case used:
		return InviteUsed, nil
	case expired:
		return InviteExpired, nil
	}
	return InviteValid, nil
}

// InviteState says what the invite link plain is now. An empty or unknown
// token, or any mode other than Accounts, is InviteUnknown.
func (s *Store) InviteState(ctx context.Context, plain string) (InviteStatus, error) {
	if plain == "" {
		return InviteUnknown, nil
	}
	mode, err := s.Mode(ctx)
	if err != nil {
		return InviteUnknown, err
	}
	if mode != ModeAccounts {
		return InviteUnknown, nil
	}
	return s.inviteState(ctx, s.db, HashToken(plain), s.now())
}

// AcceptInvite uses the invite link plain to make the user username with
// password and returns the new id. The username and password are checked
// first (ErrBadUsername, ErrWeakPassword). Then one transaction, under the
// lock DisableAccounts holds until its mode write, reads the mode (anything
// but Accounts is InviteUnknown) and the invite (an *InviteError unless it
// is valid), inserts the user (ErrUsernameTaken rolls everything back, so
// the invite stays usable) and marks the invite used by them with one
// conditional update, which must change exactly one row. Afterwards the new
// user gets a calendar token; when that fails the new id is returned with
// ErrNoCalendarToken (the account stands). Every refused invite is
// ErrInviteInvalid.
func (s *Store) AcceptInvite(ctx context.Context, plain, username, password string) (int64, error) {
	if err := ValidUsername(username); err != nil {
		return 0, err
	}
	if err := CheckNewPassword(password); err != nil {
		return 0, err
	}
	if plain == "" {
		return 0, &InviteError{Status: InviteUnknown}
	}
	enc, err := HashPassword(password)
	if err != nil {
		return 0, err
	}
	id, err := s.acceptInvite(ctx, HashToken(plain), username, enc)
	if err != nil {
		return 0, err
	}
	if _, err := s.NewCalendarToken(ctx, id); err != nil {
		return id, fmt.Errorf("%w: %w", ErrNoCalendarToken, err)
	}
	return id, nil
}

// acceptInvite is AcceptInvite's transaction, with the password hash enc.
func (s *Store) acceptInvite(ctx context.Context, hash, username, enc string) (int64, error) {
	s.modeMu.Lock()
	defer s.modeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	mode, err := modeTx(ctx, tx)
	if err != nil {
		return 0, err
	}
	if mode != ModeAccounts {
		return 0, &InviteError{Status: InviteUnknown}
	}
	now := s.now()
	st, err := s.inviteState(ctx, tx, hash, now)
	if err != nil {
		return 0, err
	}
	if st != InviteValid {
		return 0, &InviteError{Status: st}
	}
	id, err := InsertUserTx(ctx, tx, username, enc, now)
	if err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE invites SET used_at = ?, used_by = ?
		WHERE token_hash = ? AND used_at IS NULL AND cancelled_at IS NULL AND expires_at > ?`,
		s.stamp(now), id, hash, s.stamp(now))
	if err != nil {
		return 0, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return 0, err
	} else if n != 1 {
		st, err := s.inviteState(ctx, tx, hash, now)
		if err != nil {
			return 0, err
		}
		if st == InviteValid {
			st = InviteUnknown
		}
		return 0, &InviteError{Status: st}
	}
	return id, tx.Commit()
}

// parseStamp reads a stored RFC 3339 stamp; an unreadable one is logged
// (naming what) and read as the zero time.
func parseStamp(what, v string) time.Time {
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		log.Printf("auth: unreadable %s %q: %v", what, v, err)
		return time.Time{}
	}
	return t
}
