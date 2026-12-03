-- +goose Up
-- Settings become per user: every key except the instance key access.mode
-- moves to u.<id>.<key>, and every existing setting belongs to user 1. The
-- values stay byte for byte as they are.
UPDATE settings SET key = 'u.1.' || key WHERE key <> 'access.mode';

-- +goose Down
UPDATE settings SET key = substr(key, 5) WHERE key GLOB 'u.1.*';
