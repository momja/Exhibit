-- +goose Up
-- Private Modify conversation attachments (Exh-b81t).
--
-- A conversation may reference images and documents that are never artifact
-- assets: they live in History beside the messages that used them and are only
-- projected into a model request while the conversation is live. The blob
-- stays behind internal/blob; this table holds only opaque IDs, safe display
-- metadata, ownership via the artifact and lifecycle. Pi's saved session file
-- remains the ordered record of which messages carried which attachment IDs.
--
-- Nothing here is shared with rendering, exports, forks or version snapshots.
-- The artifact row owns every attachment, so deleting an artifact (or its
-- account) cascades the rows and the deletion queue reclaims their bytes
-- through blob_references below.
CREATE TABLE agent_attachments (
    id          TEXT PRIMARY KEY,
    artifact_id TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
    session_id  TEXT NOT NULL,
    name        TEXT NOT NULL,
    mime_type   TEXT NOT NULL,
    size_bytes  INTEGER NOT NULL CHECK (size_bytes >= 0),
    blob_id     TEXT NOT NULL DEFAULT '',
    status      TEXT NOT NULL CHECK (status IN ('staged', 'saved', 'unavailable')),
    expires_at  TEXT,
    created_at  DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at  DATETIME NOT NULL DEFAULT (datetime('now')),
    CHECK (
        (status = 'staged' AND expires_at IS NOT NULL AND blob_id <> '') OR
        (status = 'saved' AND expires_at IS NULL AND blob_id <> '') OR
        (status = 'unavailable' AND expires_at IS NULL AND blob_id = '')
    )
);

CREATE INDEX agent_attachments_scope
    ON agent_attachments (artifact_id, session_id, status);
CREATE INDEX agent_attachments_expiry
    ON agent_attachments (expires_at) WHERE status = 'staged';
CREATE INDEX agent_attachments_blob
    ON agent_attachments (blob_id) WHERE blob_id <> '';

-- Staged and saved attachment blobs are charged to their owner through the
-- artifact. Unavailable rows hold no blob id, so removing one releases its
-- charge in the same transaction.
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
      JOIN artifacts a ON a.id = v.artifact_id WHERE v.home_blob_id != ''
    UNION ALL
    SELECT att.blob_id, a.owner_id
      FROM agent_attachments att
      JOIN artifacts a ON a.id = att.artifact_id
     WHERE att.blob_id != '' AND att.status IN ('staged', 'saved');

-- +goose Down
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
      JOIN artifacts a ON a.id = v.artifact_id WHERE v.home_blob_id != '';

DROP INDEX agent_attachments_blob;
DROP INDEX agent_attachments_expiry;
DROP INDEX agent_attachments_scope;
DROP TABLE agent_attachments;
