-- +goose Up
-- Merge two sorted indexes for permission pages. The setup projection
-- carries no authority. Only the network decisions table records approval.
CREATE INDEX artifact_allowed_sites ON artifact_network_origins(artifact_id, origin)
    WHERE decision = 'allow';

-- Reading the small connection list and the AI flag must not parse a
-- declaration with thousands of scanned sites on each permission check.
CREATE INDEX artifact_setup_metadata ON artifact_setups (
    artifact_id, source_blob_id, id,
    json_extract(declaration, '$.connections'), json_type(declaration, '$.ai')
);

CREATE TABLE artifact_setup_sites (
    artifact_id TEXT NOT NULL REFERENCES artifact_setups(artifact_id) ON DELETE CASCADE,
    origin TEXT NOT NULL,
    PRIMARY KEY (artifact_id, origin)
) WITHOUT ROWID;

INSERT OR IGNORE INTO artifact_setup_sites(artifact_id, origin)
    SELECT s.artifact_id, j.value FROM artifact_setups s, json_each(s.declaration, '$.sites') j
    WHERE j.type = 'text';

-- A source save can replace the entire declaration, including when there
-- are no sites left. Keep the index current even across a binary rollback.
-- +goose StatementBegin
CREATE TRIGGER index_setup_sites AFTER INSERT ON artifact_setups
BEGIN
    INSERT OR IGNORE INTO artifact_setup_sites(artifact_id, origin)
        SELECT NEW.artifact_id, value FROM json_each(NEW.declaration, '$.sites') WHERE type = 'text';
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER replace_setup_sites AFTER UPDATE OF declaration ON artifact_setups
WHEN OLD.declaration <> NEW.declaration
BEGIN
    DELETE FROM artifact_setup_sites WHERE artifact_id = NEW.artifact_id;
    INSERT OR IGNORE INTO artifact_setup_sites(artifact_id, origin)
        SELECT NEW.artifact_id, value FROM json_each(NEW.declaration, '$.sites') WHERE type = 'text';
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER replace_setup_sites;
DROP TRIGGER index_setup_sites;
DROP TABLE artifact_setup_sites;
DROP INDEX artifact_setup_metadata;
DROP INDEX artifact_allowed_sites;
