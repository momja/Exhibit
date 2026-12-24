-- +goose Up
-- Committed theme choices are kept beside Pi's session file, never in it:
-- a conversation's session bytes stay exactly what Pi wrote so resume sees
-- the same entry chain. A theme can commit before the first settled turn has
-- created the transcript row, so this table is keyed independently.
CREATE TABLE agent_transcript_theme_choices (
    artifact_id TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
    session_id TEXT NOT NULL,
    theme_choices TEXT NOT NULL DEFAULT '[]',
    updated_at DATETIME NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (artifact_id, session_id)
);

-- +goose Down
DROP TABLE agent_transcript_theme_choices;
