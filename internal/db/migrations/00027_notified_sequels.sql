-- +goose Up
-- The sequels a notification was sent for, keyed by the sequel's kind and
-- source identity (not an item: it usually is not in the library). A sequel is
-- alerted once, even when it is added and removed again or Allister
-- restarts. Not part of the backup.
CREATE TABLE notified_sequels (
    kind        TEXT NOT NULL,
    source      TEXT NOT NULL,
    source_id   TEXT NOT NULL,
    notified_at TEXT NOT NULL,
    PRIMARY KEY (kind, source, source_id)
);

-- +goose Down
DROP TABLE notified_sequels;
