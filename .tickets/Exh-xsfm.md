---
id: Exh-xsfm
status: open
deps: []
links: []
created: 2026-12-22T20:32:08Z
type: bug
priority: 4
assignee: Max Omdal
tags: [ui, state-sync]
---
# Held-edit reload can discard input in a frame that loaded an older shim after a rollback

Found in round 21 of the Exh-3qkq review (PR #381), in the Node harness; browser timing inferred. Needs all of: a page left open across a server rollback to before Exh-3qkq, edits already held by its banner, the artifact reloading itself, and a slow subresource delaying the frame's load event. The older shim does not say that a document has started, so until the load event, or the first save, the banner still offers to discard the document before it. Pressing it discards anything typed in the new document.

## Design

Ask the frame for its document's name when the button is pressed, and act only on a matching answer. If none comes, withdraw the offer and offer the page reload afresh. A frame that is merely busy must still be reloadable.

## Acceptance Criteria

With a hold showing and a frame that loaded a shim that sends no start message, pressing the earlier offer before the load event discards nothing.

