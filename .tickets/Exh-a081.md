---
id: Exh-a081
status: in_progress
deps: [Exh-cvy2]
links: []
created: 2026-12-18T23:11:46Z
type: feature
priority: 2
assignee: Max Omdal
parent: Exh-8ymb
tags: [mcp, ui, connectors]
---
# Choose or connect an account and return to the same artifact

From an artifact’s access review, I want to choose the right account, complete sign-in if necessary and come back to the feature I opened. I should never have to search for the artifact again or start a Modify conversation.

## Design

Reuse the [Connections directory and access review](../docs/relay-connectors.md#using-a-connection). Provide a return to the artifact independent of the built-in chat handoff. Carry the specific artifact and request through provider setup with a validated Exhibit destination.

- An existing active account goes directly to link review. When several match, show recognizable labels and let the person choose. Never silently pick the first. Offer sign-in when none exists and reconnect when a linked account needs repair.
- Keep sign-in, linking, site access and relay consent distinct. Show what the chosen account can authorize without promising read-only access. Completion of OAuth alone cannot grant artifact access.
- Bring the person back to the same artifact with completed choices intact. Show remaining steps or make the newly enabled feature usable. Recheck current access and refresh the sandbox safely if needed. Avoid losing input or replaying a write or paid AI call.

## Acceptance Criteria

- Browser-test saved, multiple, new, expired and already-linked accounts. Cover provider cancellation, Back, interrupted sign-in, partial site approval, stale request, a second provider and retry. Completed choices stay completed.
- A failed, stale or mismatched return cannot grant access, switch accounts, redirect outside Exhibit or strand the user. Explain how to continue without the connection or retry from the artifact.
- Verify an authenticated fixture request succeeds only after all required decisions. No secret enters the agent, artifact or handoff URL. Verify mobile and desktop with the built-in agent disabled. Preserve the existing return to a Modify conversation for reviews started there.
