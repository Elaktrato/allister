-- +goose Up
-- The highest user id ever given out (one row), so a deleted user's id is
-- never given to a new user: a late job, a cached page or a log line naming
-- that id can never reach someone else. Creating a user takes
-- MAX(high, MAX(users.id)) + 1 and stores it here in the same transaction.
CREATE TABLE user_ids (
    high INTEGER NOT NULL
);
INSERT INTO user_ids(high) SELECT COALESCE(MAX(id), 1) FROM users;

-- +goose Down
DROP TABLE user_ids;
