-- +goose Up
-- A declaration belongs to the current source only. A restore must never
-- reach into history and bring old setup requests back with an old blob.
CREATE TABLE artifact_setups (
    artifact_id TEXT PRIMARY KEY REFERENCES artifacts(id) ON DELETE CASCADE,
    id TEXT NOT NULL UNIQUE,
    source_blob_id TEXT NOT NULL,
    agent TEXT NOT NULL,
    updated INTEGER NOT NULL CHECK (updated IN (0, 1)),
    declaration TEXT NOT NULL CHECK (json_valid(declaration))
);

-- Item identity is independent of wording and of the source revision.
-- Keep the owner's answer when a later save drops and re-adds the item.
-- 'requested' tracks an item for later revocation even when access was
-- already granted at first request. It is never an owner's choice.
CREATE TABLE artifact_setup_decisions (
    artifact_id TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
    item TEXT NOT NULL,
    decision TEXT NOT NULL CHECK (decision IN ('requested', 'seen', 'deferred', 'denied', 'approved')),
    PRIMARY KEY (artifact_id, item)
);

-- Independent owner controls may undo access that predates the review.
-- Update only previously requested items, even after the declaration has
-- been retired. A default false value must not consume an unseen request.
-- +goose StatementBegin
CREATE TRIGGER artifact_setup_ai_revoked AFTER UPDATE OF inference_approved ON artifacts
WHEN OLD.inference_approved=1 AND NEW.inference_approved=0
BEGIN
    UPDATE artifact_setup_decisions SET decision='denied'
    WHERE artifact_id=NEW.id AND item='ai';
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER artifact_setup_relay_revoked AFTER UPDATE OF allowed ON artifact_relay_grants
WHEN OLD.allowed=1 AND NEW.allowed=0
 AND EXISTS (SELECT 1 FROM artifacts WHERE id=NEW.artifact_id AND owner_id=NEW.viewer_id)
BEGIN
    UPDATE artifact_setup_decisions SET decision='denied'
    WHERE artifact_id=NEW.artifact_id AND item='relay';
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER artifact_setup_site_revoked AFTER DELETE ON artifact_network_origins
WHEN OLD.decision='allow'
BEGIN
    UPDATE artifact_setup_decisions SET decision='denied'
    WHERE artifact_id=OLD.artifact_id AND item='site:' || OLD.origin;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER artifact_setup_site_revoked;
DROP TRIGGER artifact_setup_relay_revoked;
DROP TRIGGER artifact_setup_ai_revoked;
DROP TABLE artifact_setup_decisions;
DROP TABLE artifact_setups;
