-- +goose Up
-- Exh-3qkq: the ID of the browser edit that last set a row, so a resend of an
-- edit whose response was lost can be told apart from a second edit that
-- happens to save the same value. NULL for rows set any other way.
ALTER TABLE artifact_state ADD COLUMN write_id TEXT;

-- +goose Down
ALTER TABLE artifact_state DROP COLUMN write_id;
