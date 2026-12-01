-- +goose Up
-- Needs-attention problems the owner marked "It's fine": one row per item and
-- problem type, kept until "Show again" (a data change does not reset it).
CREATE TABLE dismissed_attention (
    item_id      INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    problem      TEXT NOT NULL CHECK (problem IN ('rating', 'progress', 'length', 'cover', 'year')),
    dismissed_at TEXT NOT NULL,
    PRIMARY KEY (item_id, problem)
);

-- +goose Down
DROP TABLE dismissed_attention;
