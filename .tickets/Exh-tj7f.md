---
id: Exh-tj7f
status: closed
deps: []
links: []
created: 2026-11-28T17:34:18Z
type: bug
priority: 3
assignee: Max Omdal
parent: Exh-zue3
tags: [inference, security]
---
# Bound the AI host's payload walk against shared-reference blowup

A tool that bypasses its own callAI bridge can post {__avInference, artifactId, channel, op:'complete', payload} straight to the host page (it holds the channel, which is inlined in its render). Structured clone keeps shared references, so a schema or messages value built like v = {l:v, r:v} repeated ~40 times is cheap to send but JSON.stringify in the host (web/gallery/complete-payload.js asSent, inference-host.js) expands it to 2^40 leaves. Measured by the PR #318 round-8 Claude review: depth 26 throws RangeError after ~16 s; depth 40 was still running after 110 s, blocking the detail page's main thread and leaving the call unanswered. Reached only after approval or consent, and main already stringified the same payload before PR #318, so this predates Exh-v81w. Fix: walk the cloned payload iteratively with a node or byte budget before the first stringify, and refuse over budget as invalid_request with fixed text.

## Acceptance Criteria

A payload with shared references expanding beyond a fixed node or byte budget is refused promptly (well under a second) with invalid_request, the call is answered exactly once, and a Node test covers depth 40.


## Notes

**2026-12-16T09:32:35Z**

Revalidated on 797c1949 after the schema-size update. With serialization disabled in a local Node fixture, complete and decide each reached the serializer on an over-budget shared payload before any preflight check. No request left the fixture. Keep the approval and consent order, existing schema diagnostics, message validation and image behavior. Return one fixed invalid_request without serializing the over-budget input.

**2026-12-16T09:46:23Z**

Both complete and decide now check expansion before their first JSON write. The iterative check counts up to 262,144 expanded entries plus a text budget for repeated keys and strings. It allows raw input for at most four image parts before normalization. It bounds amplification from sharing, while initial clone and own-key enumeration still depend on the original input. An oversized request gets one fixed invalid_request and no inference POST. Guarded depth-40 Node cases failed on 797c1949 and passed here in well under a second. All 103 focused tests pass, including existing schema, message and image cases.

**2026-12-16T09:51:05Z**

Follow-up from review: only plain JSON payload, message and part objects can contribute original image lengths. A regression test for named array properties failed before this adjustment and passes now. All 104 focused tests and 1,006 gallery tests passed with the repository's Node flags.

**2026-12-16T09:55:36Z**

Resolved the later cycle finding by accounting for image strings in the same walk as all other values, only at the corresponding complete() message position. No separate image credit is added. A guard-only cyclic regression failed before this change. All 105 focused cases pass and the 40 isolated timing checks took at most 72 ms per refusal.
