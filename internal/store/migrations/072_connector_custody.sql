-- +goose Up
-- Only credentials present at the upgrade need the old, unbound decoder.
-- The server supplies the key after opening SQLite, before serving requests.
UPDATE connections SET encrypted_secret='legacy:' || encrypted_secret
WHERE instr(encrypted_secret, ':')=0;

-- Earlier responses could contain copies of provider and operator secrets.
-- They are expendable and must never be served by the new cache.
DELETE FROM connection_cache;

-- +goose Down
-- Bound credentials cannot be read by an older server. Restore a matching
-- pre-upgrade database and key to roll back.
SELECT 1;
