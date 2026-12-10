-- +goose Up
-- Portable UI looks, second set: grove, tide, kiln and iris alongside folio
-- and studio. Widens both look CHECKs with a temporary-column dance (add,
-- copy, drop, rename) so the artifacts triggers, indexes, views and child
-- FOREIGN KEYs are never renamed or rebuilt. The WHERE skips the inherited
-- majority, whose new column already defaults to '', so the copy fires no
-- UPDATE triggers on untouched rows.
--
-- Version numbering: read migration_repair.go's header and technical_stack.md
-- §3 before adding another. 060 was the next number above every version in
-- the ledger when this was written (main's head is 058, this branch holds
-- 059); rebase and renumber if main has moved past it.
ALTER TABLE artifacts ADD COLUMN look_new TEXT NOT NULL DEFAULT '' CHECK (look_new IN ('', 'folio', 'studio', 'grove', 'tide', 'kiln', 'iris'));
UPDATE artifacts SET look_new = look WHERE look <> '';
ALTER TABLE artifacts DROP COLUMN look;
ALTER TABLE artifacts RENAME COLUMN look_new TO look;

ALTER TABLE owner_library_look ADD COLUMN look_new TEXT NOT NULL DEFAULT '' CHECK (look_new IN ('', 'folio', 'studio', 'grove', 'tide', 'kiln', 'iris'));
UPDATE owner_library_look SET look_new = look WHERE look <> '';
ALTER TABLE owner_library_look DROP COLUMN look;
ALTER TABLE owner_library_look RENAME COLUMN look_new TO look;

-- +goose Down
-- Rows holding a look this version introduced fall back to inherit (''), so
-- the narrowed copy keeps every value the older CHECK accepts.
ALTER TABLE owner_library_look ADD COLUMN look_old TEXT NOT NULL DEFAULT '' CHECK (look_old IN ('', 'folio', 'studio'));
UPDATE owner_library_look SET look_old = CASE WHEN look IN ('', 'folio', 'studio') THEN look ELSE '' END WHERE look <> '';
ALTER TABLE owner_library_look DROP COLUMN look;
ALTER TABLE owner_library_look RENAME COLUMN look_old TO look;

ALTER TABLE artifacts ADD COLUMN look_old TEXT NOT NULL DEFAULT '' CHECK (look_old IN ('', 'folio', 'studio'));
UPDATE artifacts SET look_old = CASE WHEN look IN ('', 'folio', 'studio') THEN look ELSE '' END WHERE look <> '';
ALTER TABLE artifacts DROP COLUMN look;
ALTER TABLE artifacts RENAME COLUMN look_old TO look;
