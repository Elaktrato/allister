package auth

import "context"

type userCtxKey struct{}

// WithUser returns ctx carrying the id of the logged-in user (set by the web
// guard for a request with a valid session).
func WithUser(ctx context.Context, userID int64) context.Context {
	return context.WithValue(ctx, userCtxKey{}, userID)
}

// UserID returns the logged-in user of ctx; ok is false in open mode and for
// requests without a session.
func UserID(ctx context.Context) (userID int64, ok bool) {
	userID, ok = ctx.Value(userCtxKey{}).(int64)
	return userID, ok
}
