-- +goose Up
-- A suggestion is one durable request. Only a foreground presentation
-- records delivery. Existing unresolved requests have no delivery receipt.
ALTER TABLE artifact_connection_requests ADD COLUMN seen INTEGER NOT NULL DEFAULT 0 CHECK (seen IN (0, 1));

-- +goose Down
ALTER TABLE artifact_connection_requests DROP COLUMN seen;
