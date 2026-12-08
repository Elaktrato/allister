-- +goose Up
-- Profiles: a user's switch "visible to accounts on this Allister" (off by
-- default) and the "anyone with the link" token. The link has two columns on
-- purpose: profile_link_hash (SHA-256 of the token, unique) is what a request
-- is looked up by, so the lookup never compares the secret itself, and
-- profile_link_token (the plain token) exists only so the owner's Settings >
-- Profile can show the link again, like the calendar token. The store always
-- writes or clears both together (SQLite's ADD COLUMN cannot add a
-- cross-column CHECK, so the pairing is kept by the store and tested). Both
-- NULL means the link is off. The users table is not part of backups, so
-- neither column ever leaves the database.
ALTER TABLE users ADD COLUMN profile_accounts INTEGER NOT NULL DEFAULT 0 CHECK (profile_accounts IN (0, 1));
ALTER TABLE users ADD COLUMN profile_link_hash TEXT;
ALTER TABLE users ADD COLUMN profile_link_token TEXT;
CREATE UNIQUE INDEX users_profile_link ON users(profile_link_hash) WHERE profile_link_hash IS NOT NULL;

-- +goose Down
DROP INDEX users_profile_link;
ALTER TABLE users DROP COLUMN profile_link_token;
ALTER TABLE users DROP COLUMN profile_link_hash;
ALTER TABLE users DROP COLUMN profile_accounts;
