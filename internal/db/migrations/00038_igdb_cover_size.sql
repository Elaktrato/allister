-- +goose Up
-- An import stored links to IGDB's original uploads as covers. Those can be
-- over 10 MB, more than a cover download accepts, so the items never finished
-- syncing. Point the links that are still remote at the display size; items
-- that are not done are queued again at the next start and fetch it.
UPDATE items
SET cover_path = replace(cover_path, '/upload/t_original/', '/upload/t_cover_big_2x/')
WHERE substr(cover_path, 1, 53) = 'https://images.igdb.com/igdb/image/upload/t_original/';

-- +goose Down
-- The original link is not kept; the display size stays valid.
SELECT 1;
