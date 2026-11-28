---
id: mct-p9qa
status: open
deps: []
links: []
created: 2026-11-28T02:38:10Z
type: feature
priority: 1
assignee: Max Omdal
tags: [agent, connectors, managed]
---
# Bind managed connector consent to service, account and permissions

Standard managed connections should be approved by service identity, account and artifact access, without presenting an exact destination list as the user's lasting consent. Provider endpoints can change after approval. Trusted server configuration owns endpoint membership and routing; the agent cannot choose destinations or expand permissions. Advanced agent-proposed API-key connections retain their explicit exact-origin trust flow.

This is the backend foundation for the Connect account agent component and existing-account artifact-access approval. Reuse the Nango/Composio engines from [Exh-vdns](Exh-vdns.md) and preserve additive network behavior from [Exh-s47o](Exh-s47o.md).

## Design

Define stable reviewed service identity, connected-account identity and the access/permission boundary recorded by an artifact grant. Resolve allowed credential destinations through trusted provider configuration at runtime. Routine reviewed endpoint changes within the approved service should work without prompting the person for new raw-origin approvals. Service identity changes, broader access and credential-custody changes need explicit renewed consent; preserve existing pinned vendor engine/account ownership and do not silently transfer credentials.

Keep unrelated artifact origin approvals and multiple connectors additive. A service grant must not become blanket access to arbitrary URLs. Prevent arbitrary-origin relay or credential injection through agent-authored URLs, redirects, aliases or catalog changes. Define compatible migration/reconciliation for existing managed grants; never infer equivalent accounts solely from matching domains. Show only known permissions and do not invent read-only guarantees.

## Acceptance Criteria

A managed grant authorizes the reviewed service/account/access boundary, with no exact destination list in standard consent UI. A reviewed same-service endpoint addition works under the existing grant; an unreviewed destination, another service, broader permissions and a changed credential custodian cannot inherit consent silently. Agents cannot modify the trusted catalog or grants. Nango injection and Composio forwarding both enforce membership before credential use/handoff, respecting existing forwarding limitations. Standalone network approvals, recipients' own accounts, revocation, quotas and reconnect behavior remain correct. Advanced native exact-origin approval is unchanged. Tests cover endpoint changes, stale grants, malicious destinations, mixed connectors and both vendor adapters. Document the trust contract and migration.
