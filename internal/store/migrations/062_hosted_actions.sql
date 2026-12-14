-- +goose Up
-- A preview build registered these same objects at 061. Preserve its
-- existing approvals, revisions and receipts when moving to 062.
-- Keep protection independent of the editable source. Neither replacing the
-- HTML nor removing the declaration may turn unrestricted writes back on.
CREATE TABLE IF NOT EXISTS artifact_action_policy (
    artifact_id TEXT PRIMARY KEY REFERENCES artifacts(id) ON DELETE CASCADE,
    approval TEXT NOT NULL,
    source_revision TEXT NOT NULL,
    modify INTEGER NOT NULL,
    grants TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS artifact_action_heads (
    artifact_id TEXT NOT NULL REFERENCES artifact_action_policy(artifact_id) ON DELETE CASCADE,
    user_id INTEGER NOT NULL,
    revision INTEGER NOT NULL,
    PRIMARY KEY(artifact_id, user_id)
);
-- Only the identity of the result belongs in a receipt. No private copies
-- of arguments, previous values or deleted records.
CREATE TABLE IF NOT EXISTS artifact_action_receipts (
    artifact_id TEXT NOT NULL,
    user_id INTEGER NOT NULL,
    operation_id TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    record_id TEXT NOT NULL,
    revision INTEGER NOT NULL,
    PRIMARY KEY(artifact_id, user_id, operation_id),
    FOREIGN KEY(artifact_id, user_id) REFERENCES artifact_action_heads(artifact_id, user_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS artifact_action_receipt_revision ON artifact_action_receipts(artifact_id, user_id, revision);

-- The single-user installation need not have a users row. Mirror the
-- artifact_state cleanup for a deleted recipient's private rows.
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS artifact_action_user_delete AFTER DELETE ON users BEGIN
    DELETE FROM artifact_action_heads WHERE user_id = OLD.id;
END;
-- +goose StatementEnd

-- Owner imports, restores and connection-data cleanup invalidate in-flight
-- commands just as a completed action does. Legacy rows need no heads.
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS artifact_action_insert AFTER INSERT ON artifact_state
WHEN EXISTS (SELECT 1 FROM artifact_action_policy WHERE artifact_id = NEW.artifact_id)
BEGIN
    INSERT INTO artifact_action_heads(artifact_id, user_id, revision)
        VALUES(NEW.artifact_id, NEW.user_id, 1)
        ON CONFLICT(artifact_id, user_id) DO UPDATE SET revision = revision + 1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS artifact_action_update AFTER UPDATE ON artifact_state
WHEN EXISTS (SELECT 1 FROM artifact_action_policy WHERE artifact_id = NEW.artifact_id)
BEGIN
    INSERT INTO artifact_action_heads(artifact_id, user_id, revision)
        VALUES(NEW.artifact_id, NEW.user_id, 1)
        ON CONFLICT(artifact_id, user_id) DO UPDATE SET revision = revision + 1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS artifact_action_delete AFTER DELETE ON artifact_state
WHEN EXISTS (SELECT 1 FROM artifact_action_policy WHERE artifact_id = OLD.artifact_id)
 AND (EXISTS (SELECT 1 FROM users WHERE id = OLD.user_id)
      OR EXISTS (SELECT 1 FROM artifacts WHERE id = OLD.artifact_id AND owner_id = OLD.user_id))
BEGIN
    INSERT INTO artifact_action_heads(artifact_id, user_id, revision)
        VALUES(OLD.artifact_id, OLD.user_id, 1)
        ON CONFLICT(artifact_id, user_id) DO UPDATE SET revision = revision + 1;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER artifact_action_insert;
DROP TRIGGER artifact_action_update;
DROP TRIGGER artifact_action_delete;
DROP TRIGGER artifact_action_user_delete;
DROP TABLE artifact_action_receipts;
DROP TABLE artifact_action_heads;
DROP TABLE artifact_action_policy;
