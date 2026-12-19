-- +goose Up
-- Private saved data (Exh-uf6a): the owner may keep an artifact's saved data
-- away from every agent. While set, an agent credential that has no
-- conversation choice of its own (a connected MCP agent, a background widget
-- or theme job, a native app conversation) is refused the artifact's state and
-- hosted actions; a Modify conversation starts from it and may override it.
-- Only the owner sets it, from Exhibit's own page; an agent never can.
--
-- Version numbering: read migration_repair.go's header and technical_stack.md
-- §3 before adding another. 072 is taken by the connector custody branch
-- (Exh-rrjy), so 073 was the next number above every version in flight when
-- this was written; rebase and renumber if main has moved past it.
ALTER TABLE artifacts ADD COLUMN agent_state_private INTEGER NOT NULL DEFAULT 0;

-- A kept conversation remembers its own choice, so continuing it later holds
-- it to what it was held to before. NULL means it made none and follows the
-- artifact's setting. It goes with the conversation's row, which account and
-- artifact deletion already remove.
ALTER TABLE agent_transcripts ADD COLUMN state_private INTEGER CHECK (state_private IN (0, 1));

-- +goose Down
ALTER TABLE agent_transcripts DROP COLUMN state_private;
ALTER TABLE artifacts DROP COLUMN agent_state_private;
