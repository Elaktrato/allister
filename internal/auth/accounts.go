package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

var (
	ErrOtherUsers  = errors.New("auth: other users exist")
	ErrNotAccounts = errors.New("auth: accounts mode is off")
)

// Every switch here follows the same order: the checks, then one
// transaction with the password, username, session and invite changes, and
// the access mode last. A failure (or a stop) before the mode write leaves
// the instance in its old mode with its old way in; after it, the new way in
// is already complete.

// EnableAccounts switches to Accounts mode, with user 1 as the admin named
// username. From Open, password is the admin's new password: it is stored,
// every session ends and user 1 gets a new calendar token. From Password,
// password must be the current one: the hash and the calendar token stay,
// and every session but user 1's keepToken ends. A username stored before
// is fixed: username must be the same in any case (ErrBadUsername) and the
// stored spelling stays; otherwise username is stored as typed
// (ErrUsernameTaken when a left-over user has it). Users left over from a
// reset may exist; they can log in again once the mode is on, and invites
// left pending from before are cancelled in the same transaction as the
// username. It holds modeMu for its whole run, like DisableAccounts.
func (s *Store) EnableAccounts(ctx context.Context, username, password, keepToken string) error {
	if err := ValidUsername(username); err != nil {
		return err
	}
	s.modeMu.Lock()
	defer s.modeMu.Unlock()
	mode, err := s.Mode(ctx)
	if err != nil {
		return err
	}
	switch mode {
	case ModeAccounts:
		return ErrAlreadyEnabled
	case ModeOpen:
		if err := CheckNewPassword(password); err != nil {
			return err
		}
		enc, err := HashPassword(password)
		if err != nil {
			return err
		}
		if err := s.adminTx(ctx, username, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, enc, OwnerID)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil {
				return err
			} else if n != 1 {
				return ErrNoUser
			}
			// nothing issued before may be valid under the new password
			_, err = tx.ExecContext(ctx, `DELETE FROM sessions`)
			return err
		}); err != nil {
			return err
		}
		if _, err := s.NewCalendarToken(ctx, OwnerID); err != nil {
			return err
		}
	case ModePassword:
		if !s.CheckUser(ctx, OwnerID, password) {
			return ErrWrongPassword
		}
		if err := s.adminTx(ctx, username, func(tx *sql.Tx) error {
			return endSessionsExcept(ctx, tx, keepToken)
		}); err != nil {
			return err
		}
	}
	return s.set.Set(ctx, keyMode, ModeAccounts)
}

// adminTx runs change, cancels pending invites and stores the admin's
// username in one transaction.
func (s *Store) adminTx(ctx context.Context, username string, change func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := change(tx); err != nil {
		return err
	}
	if err := s.cancelInvites(ctx, tx); err != nil {
		return err
	}
	var stored sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT username FROM users WHERE id = ?`, OwnerID).Scan(&stored); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoUser
		}
		return err
	}
	switch {
	case stored.String != "":
		// usernames are ASCII (ValidUsername), so EqualFold is NOCASE
		if !strings.EqualFold(stored.String, username) {
			return ErrBadUsername
		}
	default:
		if _, err := tx.ExecContext(ctx, `UPDATE users SET username = ? WHERE id = ?`, username, OwnerID); err != nil {
			if isUniqueViolation(err) {
				return ErrUsernameTaken
			}
			return err
		}
	}
	return tx.Commit()
}

// endSessionsExcept ends every session except user 1's keepToken (all of
// them when keepToken is empty or not user 1's).
func endSessionsExcept(ctx context.Context, tx *sql.Tx, keepToken string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE NOT (user_id = ? AND token_hash = ?)`, OwnerID, HashToken(keepToken))
	return err
}

// isUniqueViolation reports whether err is SQLite's unique constraint
// failure on the username (SQLite names the column, users.username, for
// the column's own constraint and for its case-insensitive index alike).
// Any other clash, such as on the primary key, is not a taken name.
func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed: users.username")
}

// DisableAccounts switches Accounts mode off, to ModePassword or ModeOpen,
// after checking the admin's current password. It is allowed only while the
// admin is the only user (ErrOtherUsers) and cancels pending invites. To
// Password, the admin's password and keepToken's session stay and every
// other session ends; to Open, it is Reset. The username stays stored.
func (s *Store) DisableAccounts(ctx context.Context, current, to, keepToken string) error {
	if to != ModePassword && to != ModeOpen {
		return fmt.Errorf("auth: accounts mode cannot be switched off to %q", to)
	}
	mode, err := s.Mode(ctx)
	if err != nil {
		return err
	}
	if mode != ModeAccounts {
		return ErrNotAccounts
	}
	if !s.CheckUser(ctx, OwnerID, current) {
		return ErrWrongPassword
	}
	// held until the mode is written, so no user is created between the
	// count below and the mode write (CreateUser takes it too)
	s.modeMu.Lock()
	defer s.modeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// the cancel is the first write, so the transaction holds the write
	// lock before it counts: an invite accepted at the same time either
	// counts as a user here or finds itself cancelled
	if err := s.cancelInvites(ctx, tx); err != nil {
		return err
	}
	var users int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&users); err != nil {
		return err
	}
	if users > 1 {
		return ErrOtherUsers
	}
	if to == ModePassword {
		if err := endSessionsExcept(ctx, tx, keepToken); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	afterDisableCommit()
	if to == ModeOpen {
		return s.Reset(ctx)
	}
	return s.set.Set(ctx, keyMode, ModePassword)
}

// cancelInvites cancels every pending invite (not used, not cancelled);
// used and cancelled ones keep their stamps and no row is deleted. Expired
// ones are cancelled too, which changes nothing about their use.
func (s *Store) cancelInvites(ctx context.Context, ex execer) error {
	_, err := ex.ExecContext(ctx, `UPDATE invites SET cancelled_at = ? WHERE used_at IS NULL AND cancelled_at IS NULL`, s.stamp(s.now()))
	return err
}
