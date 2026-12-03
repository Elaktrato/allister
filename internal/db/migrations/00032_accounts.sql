-- +goose Up
-- Accounts mode: an admin flag (user 1 is the admin and stays so), the last
-- time a user was active (NULL = never), case-insensitive unique usernames
-- (users without a name never collide) and single-use invite links. Invites
-- keep their row after use, cancel or expiry so the link can say what
-- happened; only the hash of the token is stored. Invites are instance-wide
-- admin data (created_by, not user_id); they go with the user who made them.
ALTER TABLE users ADD COLUMN is_admin INTEGER NOT NULL DEFAULT 0 CHECK (is_admin IN (0, 1));
ALTER TABLE users ADD COLUMN last_active_at TEXT;
UPDATE users SET is_admin = 1 WHERE id = 1;
CREATE UNIQUE INDEX users_username_nocase ON users(username COLLATE NOCASE);

CREATE TABLE invites (
    id           INTEGER PRIMARY KEY,
    token_hash   TEXT NOT NULL UNIQUE,
    created_by   INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at   TEXT NOT NULL,
    expires_at   TEXT NOT NULL,
    used_at      TEXT,
    used_by      INTEGER REFERENCES users(id) ON DELETE SET NULL,
    cancelled_at TEXT
);
CREATE INDEX invites_pending ON invites(expires_at) WHERE used_at IS NULL AND cancelled_at IS NULL;

-- +goose Down
DROP INDEX invites_pending;
DROP TABLE invites;
DROP INDEX users_username_nocase;
ALTER TABLE users DROP COLUMN last_active_at;
ALTER TABLE users DROP COLUMN is_admin;
