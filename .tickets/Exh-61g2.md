---
id: Exh-61g2
status: open
deps: []
links: []
created: 2026-11-02T15:59:41Z
type: feature
priority: 2
assignee: Max Omdal
parent: Exh-qkl7
tags: [connectors, security, experimental]
---
# Warn when a connected key is broader than a tool needs

An artifact never sees a connection's key, but a granted tool can use everything that key allows, including creating new credentials or adding an SSH key where the provider permits it. The provider's credential scope is the only reliable limit ([Exh-cxzb](Exh-cxzb.md)), so help people choose a narrow key when they connect one.

## Design

- Extend the recognized formats in internal/connectors/credential_origin.go with the ones known to be broad. Start with OpenAI admin keys (`sk-admin-`), classic GitHub tokens (`ghp_`) and live Stripe secret keys (`sk_live_`). Confirm each provider's current key types before writing its copy: a classic GitHub token can have limited scopes, but cannot be limited to selected repositories.
- Before saving, name the kind of key, say what makes it broad and suggest the narrower type (a project key, a fine-grained token, a restricted key). The person can confirm and continue. This is a warning, never a block.
- Follow the existing destination-mismatch warning: checked in the trusted app when the credential is submitted, with the secret never included in the message, logs or agent-visible results. If both warnings apply, show them together with one confirmation. Confirming one must not silently dismiss the other.
- For keys Exhibit does not recognize, show short general advice to use the least access the tool needs. Do not imply an unrecognized key was checked and found safe.
- Cover both places a person enters a key: custom connection setup and the approval card for an agent-proposed connection. An agent cannot confirm the warning.

## Out of scope

Decided 2026-12-22. This ticket previously proposed both of these:

- **A deny list of credential-minting endpoints.** Exhibit cannot vet every connector: custom connections reach any API, providers add endpoints, and method and path do not describe a GraphQL operation. A partial list would suggest protection that does not exist.
- **Redacting anything in a response that looks like a token.** A tool that loads a file, edits it and saves it back would overwrite token-shaped text with the redaction marker. The benefit is narrow: the new credential would still exist at the provider. Exact-match scrubbing of the stored credential stays as it is.

Accepted risk: a granted tool can do anything its key allows, including creating access that outlives the grant.

## Acceptance Criteria

- Each listed broad format shows its warning and can be saved after confirmation. Narrower formats from the same providers (`sk-proj-`, `github_pat_`, `rk_live_`) do not show it.
- A key that is both broad and aimed at the wrong site shows both warnings before it is saved.
- Tests cover both entry points and confirm the secret does not appear in the warning, logs or agent-visible results.
- docs/relay-connectors.md explains the warning and states the accepted risk. docs/security.md records it.
- UI screenshots are updated.
