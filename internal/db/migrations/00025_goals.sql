-- +goose Up
-- Yearly goals: a target number for one calendar year, scoped to one plugin
-- (plugin_id) or to everything (NULL). No foreign key: a goal of a disabled
-- or removed plugin is kept (and hidden) until the plugin is back. Progress
-- is computed on view; nothing but the goal is stored.
CREATE TABLE goals (
    id         INTEGER PRIMARY KEY,
    year       INTEGER NOT NULL CHECK (year BETWEEN 1 AND 9999),
    plugin_id  TEXT CHECK (plugin_id IS NULL OR plugin_id <> ''),
    metric     TEXT NOT NULL CHECK (metric IN ('finished', 'hours', 'units', 'backlog')),
    target     INTEGER NOT NULL CHECK (target >= 1),
    label      TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);
CREATE INDEX goals_year ON goals(year);

-- +goose Down
DROP TABLE goals;
