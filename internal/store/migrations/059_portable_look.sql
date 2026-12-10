-- +goose Up
-- Portable UI looks (mct-4egj): an optional per-artifact look and an optional
-- per-owner library default, both outside authored source. Stored values are
-- canonical 'folio' or 'studio'; empty means inherit. Resolution is artifact
-- override, then owner default, then built-in Folio. The owner table has no
-- FK to users so a no-login instance (owner 1 with no users row) keeps a
-- valid preference; account deletion removes the owner's row explicitly and
-- the users-delete trigger covers hosted/self-hosted cascades.
--
-- Version numbering: read migration_repair.go's header and technical_stack.md
-- §3 before adding another. 059 was the next number above every version in
-- the ledger when this was written; rebase and renumber if main has moved past it.
ALTER TABLE artifacts ADD COLUMN look TEXT NOT NULL DEFAULT '' CHECK (look IN ('', 'folio', 'studio'));

CREATE TABLE owner_library_look (
    owner_id INTEGER PRIMARY KEY,
    look TEXT NOT NULL DEFAULT '' CHECK (look IN ('', 'folio', 'studio'))
);

-- +goose StatementBegin
CREATE TRIGGER owner_library_look_user_delete AFTER DELETE ON users
BEGIN
    DELETE FROM owner_library_look WHERE owner_id = OLD.id;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER owner_library_look_user_delete;
DROP TABLE owner_library_look;
ALTER TABLE artifacts DROP COLUMN look;
