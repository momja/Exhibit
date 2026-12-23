---
id: mct-1rdv
status: open
deps: [mct-p9qa, Exh-leka]
links: []
created: 2026-11-28T02:38:10Z
type: feature
priority: 2
assignee: Max Omdal
tags: [agent, connectors, managed]
---
# Add a reusable managed Connect account interaction to agent chat

Make standard managed connection setup a reusable typed agent component. The agent requests an approved provider and supplies a reason; Jigsmith offers a private Connect account card, drives the existing Nango/Composio authentication flow, and resumes the waiting agent with a safe outcome. Make this the default standard connection pattern; keep arbitrary API-key setup behind Advanced.

Build on the typed interaction foundation in [Exh-leka](Exh-leka.md), reusing lifecycle hardening from [Exh-5kzm](Exh-5kzm.md) where applicable. Existing vendor adapters and browser-bound begin/complete routes already exist; this work connects them to durable agent interactions.

## Design

Render service name, selected account when known, reason and known access information from trusted server data. Do not show exact destinations as the standard consent contract, and do not accept agent-supplied auth URLs, provider recipes or arbitrary integration configuration. The agent selects only operator-approved providers.

Reference a durable domain request with correlation, ownership and revision checks. Reuse existing hosted authentication begin/complete and cleanup paths. Verify the vendor account and completion server-side, bind them to the correct user/request/browser, and reconcile after refresh, reconnect or process restart without reviving obsolete Pi RPCs. Report connected-but-needs-artifact-access distinctly from ready; only verified artifact access is ready. Support Connect, existing-account selection and Decline through the shared component seam. The separate artifact-access ticket completes the existing-account/access step.

Keep credentials, authorization codes and sensitive vendor flow/session details out of model context, events and transcripts. Only safe status/account metadata returns. Decline, cancellation, expiry, provider failure and Stop must settle safely; repeated requests reuse pending work, retries do not duplicate remote accounts, and abandoned flows are cleaned up without permanently consuming pending-request slots.

## Acceptance Criteria

A real agent can request a configured managed service and display the server-rendered card without collecting credentials in chat. Nango and Composio flows use existing adapters; success is accepted only after server verification. Denied/cancelled/expired/failed/stopped outcomes remain distinct, safe and actionable, with no implicit permission or automatic retry after denial. Refreshes, competing tabs, replay, lost completion replies and restarts reconcile from durable state. No duplicate pending/vendor account is created by retries. Ready is not reported until the selected account has the required artifact access. Use registered Stimulus behavior, Go partials and htmx; verify keyboard, mobile and dark states with screenshots/recording. Provide both vendor fixture coverage and a deliberate real-agent test. Live vendor consent checks require configured test accounts; coordinate evidence with existing [Exh-3kvx](Exh-3kvx.md), without treating mocks as live verification.
