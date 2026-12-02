-- +goose Up
-- The releases a notification was sent for, so a release is notified once
-- even when a re-synced schedule moves it or Allister restarts. Keyed like
-- the airings (no run: restarting an entry does not matter); rows older
-- than 90 days are pruned by the release check.
CREATE TABLE notified_releases (
    item_id     INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    season      INTEGER NOT NULL,
    number      INTEGER NOT NULL,
    notified_at TEXT NOT NULL,
    PRIMARY KEY (item_id, season, number)
);
CREATE INDEX notified_releases_at ON notified_releases(notified_at);

-- +goose Down
DROP TABLE notified_releases;
