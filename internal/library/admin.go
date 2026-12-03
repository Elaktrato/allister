package library

import (
	"context"
	"fmt"
)

// EntryCounts returns the number of entries per user, for the admin's user
// list (numbers only, never titles). Users without entries are missing.
func (s *Store) EntryCounts(ctx context.Context) (map[int64]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT i.user_id, COUNT(*) FROM entries e JOIN items i ON i.id = e.item_id GROUP BY i.user_id`)
	if err != nil {
		return nil, fmt.Errorf("entry counts: %w", err)
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var user int64
		var n int
		if err := rows.Scan(&user, &n); err != nil {
			return nil, fmt.Errorf("entry counts: %w", err)
		}
		out[user] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("entry counts: %w", err)
	}
	return out, nil
}

// UserExists reports whether userID is a user. A job whose user was deleted
// while it ran asks it to end for good instead of retrying.
func (s *Store) UserExists(ctx context.Context, userID int64) (bool, error) {
	var ok bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id = ?)`, userID).Scan(&ok); err != nil {
		return false, fmt.Errorf("user exists: %w", err)
	}
	return ok, nil
}
