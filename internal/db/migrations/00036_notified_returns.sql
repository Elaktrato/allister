-- +goose Up
-- The new groups (a new season of a finished entry) a notification was sent
-- for, so each is notified once. Unlike notified_releases these rows are
-- never pruned: a group announced months ahead must not be notified again.
CREATE TABLE notified_returns (
    item_id     INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    season      INTEGER NOT NULL,
    notified_at TEXT NOT NULL,
    PRIMARY KEY (item_id, season)
);

-- +goose Down
DROP TABLE notified_returns;
