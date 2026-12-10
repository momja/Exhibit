---
id: Exh-1axc
status: in_progress
deps: []
links: []
created: 2026-12-10T19:36:44Z
type: feature
priority: 2
assignee: Max Omdal
tags: [state, live-updates]
---
# Push saved-data changes to open artifacts

An open artifact learns about saved-data changes only when its tab becomes visible again, every 5 seconds for shared-data artifacts, or when a Modify turn ends. Changes made by the agent in the current tab, by another device, another person on a shared board, a relay schedule, an import or a restore should reach every open view of that data right away, without htmx inside artifacts and without anything Exhibit-specific in the artifact, so exported HTML keeps running unchanged.

## Design

Store publishes (artifact, principal) after every committed artifact_state write. An in-process broker fans out to an authenticated, principal-filtered app-origin event stream per artifact. The artifact page reads it with a streamed fetch (no tickets), and each event runs the existing resync handshake, so the shim fires standard storage events. Agent guidance tells new artifacts to redraw on the storage event and to read before they write. Lost-write prevention (conditional saves) is out of scope.

## Acceptance Criteria

An agent's set_state in Modify updates a listening artifact before the turn ends. A write from another tab, device or shared user updates a listening artifact within about a second. Recipients in own mode get no events for other people's rows. Revoked access ends the stream. Exported HTML is unchanged and still runs. Polling remains only as a fallback while the stream is down.

