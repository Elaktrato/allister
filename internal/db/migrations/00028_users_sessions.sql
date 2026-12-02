-- +goose Up
-- Users and login sessions for the optional password lock. User 1 always
-- exists (no name, no password until the lock is switched on); more users may
-- come later. Session tokens are stored as SHA-256 hashes only. Neither table
-- is part of the backup.
CREATE TABLE users (
    id            INTEGER PRIMARY KEY,
    username      TEXT UNIQUE,
    password_hash TEXT,
    created_at    TEXT NOT NULL
);
INSERT INTO users(id, created_at) VALUES(1, strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));

CREATE TABLE sessions (
    token_hash   TEXT PRIMARY KEY,
    user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at   TEXT NOT NULL,
    last_seen_at TEXT NOT NULL,
    expires_at   TEXT NOT NULL,
    label        TEXT NOT NULL DEFAULT ''
);
CREATE INDEX sessions_expires_at ON sessions(expires_at);

-- +goose Down
DROP TABLE sessions;
DROP TABLE users;
