-- +goose Up
-- The version is the sole content pointer. The initial-version trigger and
-- every existing history row naturally get an absent Home Screen definition.
ALTER TABLE artifact_versions ADD COLUMN home_blob_id TEXT NOT NULL DEFAULT '';
ALTER TABLE artifact_versions ADD COLUMN home_source_id TEXT NOT NULL DEFAULT '';
ALTER TABLE artifact_versions ADD COLUMN home_scope TEXT NOT NULL DEFAULT '';
ALTER TABLE artifact_versions ADD COLUMN home_title TEXT NOT NULL DEFAULT '';
CREATE INDEX version_home_blobs ON artifact_versions(home_blob_id) WHERE home_blob_id!='';

DROP VIEW blob_references;
CREATE VIEW blob_references AS
    SELECT source_blob_id AS blob_id, owner_id FROM artifacts WHERE source_blob_id != ''
    UNION ALL
    SELECT widget_blob_id AS blob_id, owner_id FROM artifacts WHERE widget_blob_id != ''
    UNION ALL
    SELECT aa.blob_id AS blob_id, a.owner_id AS owner_id
      FROM artifact_assets aa
      JOIN artifacts a ON a.id = aa.artifact_id
     WHERE aa.blob_id != ''
    UNION ALL
    SELECT v.body_blob_id AS blob_id, a.owner_id AS owner_id
      FROM artifact_versions v
      JOIN artifacts a ON a.id = v.artifact_id
     WHERE v.body_blob_id != ''
    UNION ALL
    SELECT v.widget_blob_id AS blob_id, a.owner_id AS owner_id
      FROM artifact_versions v
      JOIN artifacts a ON a.id = v.artifact_id
     WHERE v.widget_blob_id != ''
    UNION ALL
    SELECT va.blob_id, a.owner_id FROM artifact_version_assets va
      JOIN artifacts a ON a.id = va.artifact_id WHERE va.blob_id != ''
    UNION ALL
    SELECT v.home_blob_id, a.owner_id FROM artifact_versions v
      JOIN artifacts a ON a.id=v.artifact_id WHERE v.home_blob_id!='';

-- A durable per-principal clock covers all writers, including bulk restores,
-- imports, connection resets and scheduled snapshots. Keep it across clear.
CREATE TABLE state_generations (
    artifact_id TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
    user_id INTEGER NOT NULL,
    generation INTEGER NOT NULL,
    PRIMARY KEY(artifact_id,user_id)
) WITHOUT ROWID;
INSERT INTO state_generations SELECT artifact_id, user_id, 1 FROM artifact_state GROUP BY artifact_id,user_id;

-- +goose StatementBegin
CREATE TRIGGER state_inserted AFTER INSERT ON artifact_state BEGIN
    INSERT INTO state_generations VALUES(NEW.artifact_id,NEW.user_id,1)
        ON CONFLICT(artifact_id,user_id) DO UPDATE SET generation=generation+1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER state_updated AFTER UPDATE OF value ON artifact_state BEGIN
    UPDATE state_generations SET generation=generation+1
        WHERE artifact_id=NEW.artifact_id AND user_id=NEW.user_id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER state_deleted AFTER DELETE ON artifact_state BEGIN
    UPDATE state_generations SET generation=generation+1
        WHERE artifact_id=OLD.artifact_id AND user_id=OLD.user_id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER state_account_deleted AFTER DELETE ON users BEGIN
    DELETE FROM state_generations WHERE user_id=OLD.id;
END;
-- +goose StatementEnd

-- Exceptions to simple equality. A grant or binding can disappear and be
-- recreated between review and approval. A mode can change and change back.
ALTER TABLE artifacts ADD COLUMN home_epoch INTEGER NOT NULL DEFAULT 1;
ALTER TABLE mobile_devices ADD COLUMN review_epoch INTEGER NOT NULL DEFAULT 1;
CREATE TABLE home_bindings (
    id TEXT PRIMARY KEY,
    device_id TEXT NOT NULL REFERENCES mobile_devices(id) ON DELETE CASCADE,
    artifact_id TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
    generation INTEGER NOT NULL DEFAULT 1,
    approved_scope TEXT NOT NULL,
    active INTEGER NOT NULL DEFAULT 1,
    UNIQUE(device_id,artifact_id)
);
CREATE INDEX home_by_artifact ON home_bindings(artifact_id);
CREATE TABLE home_receipts (
    binding_id TEXT NOT NULL REFERENCES home_bindings(id) ON DELETE CASCADE,
    generation INTEGER NOT NULL,
    operation_id TEXT NOT NULL,
    fingerprint BLOB NOT NULL,
    committed_generation INTEGER NOT NULL,
    expires INTEGER NOT NULL,
    PRIMARY KEY(binding_id,generation,operation_id)
) WITHOUT ROWID;
CREATE INDEX receipt_expiry ON home_receipts(expires);

-- +goose StatementBegin
CREATE TRIGGER home_deleted AFTER DELETE ON home_bindings BEGIN
    UPDATE mobile_devices SET review_epoch=review_epoch+1 WHERE id=OLD.device_id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER home_unshared AFTER DELETE ON share_grants BEGIN
    DELETE FROM home_bindings WHERE artifact_id=OLD.artifact_id AND
        device_id IN (SELECT id FROM mobile_devices WHERE owner_id=OLD.recipient_id);
    UPDATE artifacts SET home_epoch=home_epoch+1 WHERE id=OLD.artifact_id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER home_mode AFTER UPDATE OF share_state_mode,owner_id ON artifacts
WHEN NEW.share_state_mode!=OLD.share_state_mode OR NEW.owner_id!=OLD.owner_id BEGIN
    UPDATE home_bindings SET active=0,generation=generation+1 WHERE artifact_id=NEW.id;
    UPDATE artifacts SET home_epoch=home_epoch+1 WHERE id=NEW.id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER home_content AFTER INSERT ON artifact_versions
WHEN NEW.seq>1 BEGIN
    DELETE FROM home_bindings WHERE artifact_id=NEW.artifact_id AND NEW.home_blob_id='';
    UPDATE home_bindings SET active=0,generation=generation+1
        WHERE artifact_id=NEW.artifact_id AND (
            NEW.origin='restore' OR NEW.home_scope!=approved_scope OR NEW.body_blob_id!=NEW.home_source_id
        );
END;
-- +goose StatementEnd

-- +goose Down
-- Back up and restore the pre-upgrade DB and blob directory as a pair.
-- A database with Home Screen history cannot be downgraded losslessly.
DROP TRIGGER home_content;
DROP TRIGGER home_mode;
DROP TRIGGER home_unshared;
DROP TRIGGER home_deleted;
DROP TABLE home_receipts;
DROP TABLE home_bindings;
ALTER TABLE mobile_devices DROP COLUMN review_epoch;
ALTER TABLE artifacts DROP COLUMN home_epoch;
DROP TRIGGER state_account_deleted;
DROP TRIGGER state_deleted;
DROP TRIGGER state_updated;
DROP TRIGGER state_inserted;
DROP TABLE state_generations;
DROP VIEW blob_references;
CREATE VIEW blob_references AS
    SELECT source_blob_id AS blob_id, owner_id FROM artifacts WHERE source_blob_id != ''
    UNION ALL
    SELECT widget_blob_id AS blob_id, owner_id FROM artifacts WHERE widget_blob_id != ''
    UNION ALL
    SELECT aa.blob_id AS blob_id, a.owner_id AS owner_id
      FROM artifact_assets aa
      JOIN artifacts a ON a.id = aa.artifact_id
     WHERE aa.blob_id != ''
    UNION ALL
    SELECT v.body_blob_id AS blob_id, a.owner_id AS owner_id
      FROM artifact_versions v
      JOIN artifacts a ON a.id = v.artifact_id
     WHERE v.body_blob_id != ''
    UNION ALL
    SELECT v.widget_blob_id AS blob_id, a.owner_id AS owner_id
      FROM artifact_versions v
      JOIN artifacts a ON a.id = v.artifact_id
     WHERE v.widget_blob_id != ''
    UNION ALL
    SELECT va.blob_id, a.owner_id FROM artifact_version_assets va
      JOIN artifacts a ON a.id = va.artifact_id WHERE va.blob_id != '';
DROP INDEX version_home_blobs;
ALTER TABLE artifact_versions DROP COLUMN home_title;
ALTER TABLE artifact_versions DROP COLUMN home_scope;
ALTER TABLE artifact_versions DROP COLUMN home_source_id;
ALTER TABLE artifact_versions DROP COLUMN home_blob_id;
