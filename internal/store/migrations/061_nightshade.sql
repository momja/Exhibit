-- +goose Up
-- Widen the two look constraints in place as in 060. Inherited rows already
-- have the correct default, so only copy explicit choices.
ALTER TABLE artifacts ADD COLUMN look_new TEXT NOT NULL DEFAULT '' CHECK (look_new IN ('', 'folio', 'studio', 'grove', 'tide', 'kiln', 'iris', 'nightshade'));
UPDATE artifacts SET look_new = look WHERE look <> '';
ALTER TABLE artifacts DROP COLUMN look;
ALTER TABLE artifacts RENAME COLUMN look_new TO look;

ALTER TABLE owner_library_look ADD COLUMN look_new TEXT NOT NULL DEFAULT '' CHECK (look_new IN ('', 'folio', 'studio', 'grove', 'tide', 'kiln', 'iris', 'nightshade'));
UPDATE owner_library_look SET look_new = look WHERE look <> '';
ALTER TABLE owner_library_look DROP COLUMN look;
ALTER TABLE owner_library_look RENAME COLUMN look_new TO look;

-- +goose Down
-- Restore the previous choices. Only Nightshade reverts to inheritance.
ALTER TABLE owner_library_look ADD COLUMN look_old TEXT NOT NULL DEFAULT '' CHECK (look_old IN ('', 'folio', 'studio', 'grove', 'tide', 'kiln', 'iris'));
UPDATE owner_library_look SET look_old = look WHERE look NOT IN ('', 'nightshade');
ALTER TABLE owner_library_look DROP COLUMN look;
ALTER TABLE owner_library_look RENAME COLUMN look_old TO look;

ALTER TABLE artifacts ADD COLUMN look_old TEXT NOT NULL DEFAULT '' CHECK (look_old IN ('', 'folio', 'studio', 'grove', 'tide', 'kiln', 'iris'));
UPDATE artifacts SET look_old = look WHERE look NOT IN ('', 'nightshade');
ALTER TABLE artifacts DROP COLUMN look;
ALTER TABLE artifacts RENAME COLUMN look_old TO look;
