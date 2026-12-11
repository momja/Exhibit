-- +goose Up
-- Portable (v2) artifact state: revision-controlled, atomic commits (mct-ioe4).
-- docs/designs/portable-store-contract.md is the contract; this migration is
-- its schema half.
--
-- Two new facts about an artifact:
--
--   portable_protocol is the level of the portable action protocol its current
--   source declares, detected from a <script data-exhibit-protocol="2"> element
--   (store.DetectPortableProtocol). 0 is a legacy artifact, which accepts no
--   portable commit at all.
--
--   artifact_state_revisions is the opaque revision of one principal's saved
--   state. A principal is artifact_state.user_id: the viewer, or the owner on a
--   shared-state artifact. No row means revision 0 — state that no writer has
--   touched since this migration — so no backfill is needed and a pre-059
--   artifact's first write becomes revision 1.
--
-- Version numbering: read migration_repair.go's header and technical_stack.md
-- §3 before adding another. 059 was the next number above every version in the
-- ledger when this was written; rebase and renumber if main has moved past it.
--
-- If this file has already reached main with an earlier shape of
-- artifact_state_operations, add a numbered migration instead of editing the
-- table here: goose records applied versions, not content, so a database that
-- took the earlier shape would silently keep it.

ALTER TABLE artifacts ADD COLUMN portable_protocol INTEGER NOT NULL DEFAULT 0;
ALTER TABLE artifact_versions ADD COLUMN portable_protocol INTEGER NOT NULL DEFAULT 0;

CREATE TABLE artifact_state_revisions (
    artifact_id TEXT     NOT NULL,
    user_id     INTEGER  NOT NULL,
    revision    INTEGER  NOT NULL,
    updated_at  DATETIME NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (artifact_id, user_id)
);

-- Committed operations, so a lost response can be retried without applying an
-- action twice. action_hash binds the receipt to the implementation that made
-- the change and request_fingerprint binds it to the arguments: the same
-- operation id with a different action *or different arguments* is a conflict,
-- not a replay (a reused id must never be read as "already done"). result is
-- the action's own answer, replayed verbatim so a retry reports what the first
-- attempt decided rather than recomputing it.
--
-- retired_at is the tombstone. Receipts past the live window keep their identity
-- and lose their result, so a late retry is still recognised as an operation
-- that already landed instead of being applied a second time (which would
-- resurrect state a later commit removed). Retired receipts are pruned past a
-- larger bound; the ladder is in portable.go and contract §4.
CREATE TABLE artifact_state_operations (
    artifact_id         TEXT     NOT NULL,
    user_id             INTEGER  NOT NULL,
    operation_id        TEXT     NOT NULL,
    action_hash         TEXT     NOT NULL,
    request_fingerprint TEXT     NOT NULL,
    revision            INTEGER  NOT NULL,
    result              TEXT     NOT NULL DEFAULT '',
    retired_at          DATETIME,
    created_at          DATETIME NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (artifact_id, user_id, operation_id)
);

-- The revision advances in the schema, not in the store's Go, so every writer
-- advances it and a writer added later cannot forget to. The coverage argument
-- is in the contract doc §3: SetState/DeleteState/ClearState and their AsViewer
-- delegates, the versioned frame write, ImportState, RestoreVersion,
-- ClearConnectionData, duplication and relay schedules all reach artifact_state
-- through these triggers.
--
-- The EXISTS guard is what a delete cascade looks like from inside: when an
-- artifact is deleted, its state rows go with it, and a revision row for an
-- artifact that no longer exists is litter the AFTER DELETE trigger below would
-- have to race to clean up. Refusing to create it is simpler than agreeing on
-- an order.
-- +goose StatementBegin
CREATE TRIGGER artifact_state_revision_insert
AFTER INSERT ON artifact_state
WHEN EXISTS (SELECT 1 FROM artifacts WHERE artifacts.id = NEW.artifact_id)
BEGIN
    INSERT INTO artifact_state_revisions (artifact_id, user_id, revision)
    VALUES (NEW.artifact_id, NEW.user_id, 1)
    ON CONFLICT(artifact_id, user_id)
    DO UPDATE SET revision = revision + 1, updated_at = datetime('now');
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER artifact_state_revision_update
AFTER UPDATE ON artifact_state
WHEN EXISTS (SELECT 1 FROM artifacts WHERE artifacts.id = NEW.artifact_id)
BEGIN
    INSERT INTO artifact_state_revisions (artifact_id, user_id, revision)
    VALUES (NEW.artifact_id, NEW.user_id, 1)
    ON CONFLICT(artifact_id, user_id)
    DO UPDATE SET revision = revision + 1, updated_at = datetime('now');
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER artifact_state_revision_delete
AFTER DELETE ON artifact_state
WHEN EXISTS (SELECT 1 FROM artifacts WHERE artifacts.id = OLD.artifact_id)
BEGIN
    INSERT INTO artifact_state_revisions (artifact_id, user_id, revision)
    VALUES (OLD.artifact_id, OLD.user_id, 1)
    ON CONFLICT(artifact_id, user_id)
    DO UPDATE SET revision = revision + 1, updated_at = datetime('now');
END;
-- +goose StatementEnd

-- An artifact's revisions and receipts are about that artifact and die with it,
-- whatever path deleted it (DeleteArtifact, DeleteAccount, a cascade).
-- +goose StatementBegin
CREATE TRIGGER artifacts_portable_state_delete
AFTER DELETE ON artifacts
BEGIN
    DELETE FROM artifact_state_revisions WHERE artifact_id = OLD.id;
    DELETE FROM artifact_state_operations WHERE artifact_id = OLD.id;
END;
-- +goose StatementEnd

-- Version 1 is written by the trigger rather than by PutArtifact (migration
-- 032), so the new column has to be carried by the trigger for version 1 to
-- record the level its code declared.
DROP TRIGGER artifacts_initial_version;

-- +goose StatementBegin
CREATE TRIGGER artifacts_initial_version
AFTER INSERT ON artifacts
BEGIN
    INSERT INTO artifact_versions (artifact_id, seq, origin, body_blob_id, widget_blob_id, portable_protocol, created_at)
    VALUES (NEW.id, 1, 'initial', NEW.source_blob_id, NEW.widget_blob_id, NEW.portable_protocol, NEW.created_at);
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER artifacts_initial_version;

-- +goose StatementBegin
CREATE TRIGGER artifacts_initial_version
AFTER INSERT ON artifacts
BEGIN
    INSERT INTO artifact_versions (artifact_id, seq, origin, body_blob_id, widget_blob_id, created_at)
    VALUES (NEW.id, 1, 'initial', NEW.source_blob_id, NEW.widget_blob_id, NEW.created_at);
END;
-- +goose StatementEnd

DROP TRIGGER artifacts_portable_state_delete;
DROP TRIGGER artifact_state_revision_delete;
DROP TRIGGER artifact_state_revision_update;
DROP TRIGGER artifact_state_revision_insert;

DROP TABLE artifact_state_operations;
DROP TABLE artifact_state_revisions;

ALTER TABLE artifact_versions DROP COLUMN portable_protocol;
ALTER TABLE artifacts DROP COLUMN portable_protocol;
