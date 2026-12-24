-- +goose Up
-- Committed theme choices are kept beside Pi's session file, never in it:
-- a conversation's session bytes stay exactly what Pi wrote so resume sees
-- the same entry chain.
ALTER TABLE agent_transcripts ADD COLUMN theme_choices TEXT NOT NULL DEFAULT '[]';

-- +goose Down
ALTER TABLE agent_transcripts DROP COLUMN theme_choices;
