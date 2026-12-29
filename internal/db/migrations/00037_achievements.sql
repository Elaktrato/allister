-- +goose Up
-- The achievements of an item as its import source last reported them, with
-- the unlock state of the item's owner. unlocked_at is NULL while locked and
-- for an unlock the source has no time of (RFC 3339 UTC otherwise).
CREATE TABLE achievements (
    item_id     INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    key         TEXT NOT NULL,
    seq         INTEGER NOT NULL,
    name        TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    unlocked    INTEGER NOT NULL DEFAULT 0 CHECK (unlocked IN (0, 1)),
    unlocked_at TEXT,
    PRIMARY KEY (item_id, key)
);

-- completed_total: how many achievements the item had when an import last
-- completed its entry for having all of them (0: never). An entry the user
-- reopens is completed again only when there are more achievements than that.
CREATE TABLE achievement_sets (
    item_id         INTEGER PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
    completed_total INTEGER NOT NULL DEFAULT 0
);

-- +goose Down
DROP TABLE achievement_sets;
DROP TABLE achievements;
