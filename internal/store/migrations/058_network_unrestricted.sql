-- +goose Up
-- Unrestricted network access (Exh-rxbp): the owner may switch an artifact's
-- network allowlist off altogether, after an explicit confirmation in
-- Exhibit's own chrome. While set, the render CSP permits every network
-- request from the artifact (and its widget); the allow and block rows are
-- kept untouched so switching it back restores the previous allowlist.
--
-- Version numbering: read migration_repair.go's header and technical_stack.md
-- §3 before adding another. 058 was the next number above every version in the
-- ledger when this was written; rebase and renumber if main has moved past it.
ALTER TABLE artifacts ADD COLUMN network_unrestricted INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE artifacts DROP COLUMN network_unrestricted;
