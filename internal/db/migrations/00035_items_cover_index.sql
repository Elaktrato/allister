-- +goose Up
-- A profile link page's cover route asks, per enabled plugin and kind,
-- whether a listed row of the owner shows the file (library.CoverShown:
-- items.user_id, plugin_id, kind and cover_path all bound). Without this
-- index the check walks every item of that plugin and kind; with it the row
-- is one index search.
CREATE INDEX items_user_cover ON items(user_id, plugin_id, kind, cover_path);

-- +goose Down
DROP INDEX items_user_cover;
