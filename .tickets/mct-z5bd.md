---
id: mct-z5bd
status: open
deps: [mct-p9qa, mct-1rdv]
links: []
created: 2026-11-28T02:38:10Z
type: feature
priority: 2
assignee: Max Omdal
tags: [agent, connectors, managed]
---
# Approve artifact access to existing accounts in the connection component

When the user already has a connector but the current artifact is not authorized to use it, the agent component should request artifact access using that existing account. No new account connection, OAuth round trip or key entry is needed. If access is already ready, return ready without another prompt or write.

Example copy: "Allow GitHub Profile Card to use your GitHub account?" Standard consent names the service, account and artifact access, with known permission information; exact endpoints are backend-managed and must not be listed as the lasting approval contract.

## Design

Resolve three situations server-side: account connection required, existing account needs artifact access, and already ready. Offer an account chooser when several valid accounts exist. Reuse verified account identity (owner, reviewed service/provider, engine and external account identity), not destination matching alone. Different legitimate accounts must remain selectable; native and managed accounts that appear to serve the same purpose require a verified mapping or user selection rather than silent merging or substitution.

Approve only the missing artifact access using the service-based permission contract. Never silently reconnect, replace a credential, broaden access, grant another user's account, or disturb unrelated connector/network permissions. Make grant and pending-request resolution idempotent and race-safe. Denial leaves the account intact and the artifact unauthorized. Re-check ownership, revocation, provider status and requested access at approval time; direct stale/revoked accounts to explicit repair rather than treating them as ready. Resume the agent only after the server verifies the final access state.

## Acceptance Criteria

With an active existing Nango/Composio account and no artifact grant, the component offers artifact-access approval and completes it without key input or hosted authentication. With an existing sufficient grant, no new prompt, connector, vendor flow or grant row is created. Multiple accounts remain distinguishable and selectable. Denial creates no access, preserves the connector, and is safely reported to the agent. Competing requests, repeated clicks, retries and replay create at most the intended grant. Foreign accounts/artifacts, revoked or stale connections and permission expansion fail safely. The UI displays service/account/artifact and accurate known permissions, without exact endpoint lists for standard managed consent. Cover both vendor engines, existing/native account coexistence, additive network behavior, reconnects and a real-agent demo of approve/decline/ready states. Update component/API/security docs.
