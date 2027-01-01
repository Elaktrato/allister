-- +goose Up
-- How many units each group of an item has, as its source last reported it.
CREATE TABLE item_groups (
    item_id INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    number  INTEGER NOT NULL CHECK (number > 0),
    units   INTEGER NOT NULL CHECK (units > 0),
    PRIMARY KEY (item_id, number)
);

-- When the source was last asked for the groups (RFC 3339 UTC). No row: never.
CREATE TABLE item_group_syncs (
    item_id   INTEGER PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
    synced_at TEXT NOT NULL
);

-- +goose Down
DROP TABLE item_group_syncs;
DROP TABLE item_groups;
