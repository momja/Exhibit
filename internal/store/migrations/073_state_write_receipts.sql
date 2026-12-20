-- +goose Up
-- Exh-3qkq: the names of browser edits to saved data that committed. A page
-- that lost the response to an edit sends it again under the same name, and is
-- told it saved instead of having it refused as a conflict, or applied a
-- second time over a change made since. Honored for a week, well past the day
-- a page keeps resending (docs/home-widgets.md), and pruned on that user's next
-- save to the artifact: a later resend is checked against its predecessor like
-- any other edit.
CREATE TABLE artifact_state_writes (
    artifact_id TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
    user_id INTEGER NOT NULL,
    write_id TEXT NOT NULL,
    saved_at DATETIME NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (artifact_id, user_id, write_id)
);
CREATE INDEX artifact_state_writes_user ON artifact_state_writes(user_id);
-- Each save drops the saver's receipts on that artifact older than a week.
CREATE INDEX artifact_state_writes_expiry ON artifact_state_writes(artifact_id, user_id, saved_at);

-- A receipt names whose edit it was, so it goes with that person, like their
-- artifact_state rows (014), including on another owner's artifact.
-- +goose StatementBegin
CREATE TRIGGER artifact_state_writes_user_delete AFTER DELETE ON users BEGIN
    DELETE FROM artifact_state_writes WHERE user_id = OLD.id;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS artifact_state_writes_user_delete;
DROP TABLE IF EXISTS artifact_state_writes;
