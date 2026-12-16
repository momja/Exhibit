-- +goose Up
-- A device is one enrollment, never a hardware identifier. A legacy operator
-- can have no users row, so deletion and disablement explicitly remove grants.
CREATE TABLE mobile_devices (
    id TEXT PRIMARY KEY,
    owner_id INTEGER NOT NULL,
    issuer TEXT NOT NULL,
    legacy INTEGER NOT NULL,
    label TEXT NOT NULL,
    created INTEGER NOT NULL,
    last_used INTEGER NOT NULL,
    expires INTEGER NOT NULL
);
CREATE INDEX mobile_devices_owner ON mobile_devices(owner_id);

-- Rotating the app token never disturbs the widget's token. Retain spent
-- refresh digests to detect replay until the original refresh lifetime ends.
CREATE TABLE mobile_tokens (
    refresh_hash BLOB PRIMARY KEY,
    access_hash BLOB UNIQUE,
    device_id TEXT NOT NULL REFERENCES mobile_devices(id) ON DELETE CASCADE,
    audience TEXT NOT NULL CHECK (audience IN ('app', 'widget')),
    access_until INTEGER NOT NULL,
    refresh_until INTEGER NOT NULL
);
CREATE INDEX mobile_tokens_device ON mobile_tokens(device_id);
CREATE UNIQUE INDEX mobile_active_token ON mobile_tokens(device_id, audience) WHERE access_hash IS NOT NULL;
CREATE INDEX mobile_tokens_expiry ON mobile_tokens(refresh_until);

-- Only the operator CLI can create these. Issuing a new code cancels the last.
CREATE TABLE mobile_pairing (
    singleton INTEGER PRIMARY KEY CHECK (singleton=1),
    digest BLOB NOT NULL,
    issuer TEXT NOT NULL,
    expires INTEGER NOT NULL
);

-- +goose StatementBegin
CREATE TRIGGER mobile_account_delete AFTER DELETE ON users BEGIN
    DELETE FROM mobile_devices WHERE owner_id=OLD.id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER mobile_account_disable AFTER UPDATE OF disabled_at ON users
WHEN NEW.disabled_at IS NOT NULL BEGIN
    DELETE FROM mobile_devices WHERE owner_id=NEW.id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER mobile_end_legacy AFTER INSERT ON users BEGIN
    DELETE FROM mobile_devices WHERE legacy=1;
    DELETE FROM mobile_pairing;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER mobile_end_legacy;
DROP TRIGGER mobile_account_disable;
DROP TRIGGER mobile_account_delete;
DROP TABLE mobile_pairing;
DROP TABLE mobile_tokens;
DROP TABLE mobile_devices;
