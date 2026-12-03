-- +goose Up
-- Jobs carry their user: every queued (pending, running or failed) job
-- whose payload is a JSON object without a user belongs to user 1. Finished
-- jobs, malformed payloads (they fail on their own) and valid JSON that is
-- not an object stay byte for byte as they are. The CASE keeps json_type
-- from ever seeing malformed JSON, which would make it raise an error.
UPDATE jobs SET payload_json = json_set(payload_json, '$.user_id', 1)
WHERE state IN ('pending','running','failed')
  AND CASE WHEN json_valid(payload_json)
      THEN json_type(payload_json) = 'object' AND json_type(payload_json, '$.user_id') IS NULL
      ELSE 0 END;

-- +goose Down
UPDATE jobs SET payload_json = json_remove(payload_json, '$.user_id')
WHERE state IN ('pending','running','failed')
  AND CASE WHEN json_valid(payload_json)
      THEN json_type(payload_json) = 'object' AND json_type(payload_json, '$.user_id') = 'integer'
      ELSE 0 END;
