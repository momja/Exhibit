---
id: Exh-5kzm
status: closed
deps: []
links: []
created: 2026-11-27T07:27:28Z
type: feature
priority: 1
assignee: Max Omdal
---
# Agent-proposed advanced API connectors with private key approval

Build on PR #315 typed interactions. An agent proposes a validated, secret-free API connector stub; an owner privately enters an API key and explicitly trusts the exact destination before any connector is created. Never expose credentials to agents. Prevent duplicates and handle denial gracefully. Explore integrations.sh for endpoint/schema discovery. Verify with opus, sol and ds-flash security/UX/correctness panel.

## Acceptance Criteria

Validated HTTPS endpoint/auth fields; explicit domain trust and private key input; owner-only approval; no secrets in interactions, tools, history or logs; atomic duplicate prevention; denial/cancellation safe; integration discovery guidance; regression tests and browser evidence.


## Notes

**2026-11-27T08:03:24Z**

Implemented agent-proposed advanced API connectors on PR #315 typed interactions. Secret-free immutable proposals; private owner-only key/trust card; exact normalized HTTPS origin validation; known key/destination mismatch refusal; encrypted credentials; atomic duplicate prevention across proposal and manual native creation; sticky denials and safe disconnected outcomes. Stop retires approvals before Pi acknowledgement; failed replies reconcile to Continue without key recollection. integrations.sh endpoint/OpenAPI discovery investigated and documented as untrusted guidance with no runtime dependency. Opus security and Sol correctness PASS at implementation 0aa35373016e1cc23dfb2cac2f36e59f2bbe43ac; DS Flash UX PASS on e3eb1686 (subsequent changes were tests/docs only). Reports/screenshots outside checkout: http://t3code:18483/security-final.md, correctness-final.md, ux-final.md, connector-1280.png, connector-390.png (dark), connector-320.png. Focused API/route checks42.6s, saved-question regressions52.4s, mismatch retry browser10.1s,49 Node checks, extension/golden/service checks and account/store checks passed. Custody concurrent approval/manual-create and agent lifecycle tests passed under race detector. Broad short suite passed all completed packages but API reached default10m timeout during unrelated remaining tests; current full API rerun uses20m. Known limits: stopped durable proposals retain pending slots (cap8); private-input guarantee does not cover chat-pasted keys; manual native duplicates share owner/origin/header identity. Leave PR unmerged for human review.

**2026-11-27T08:22:42Z**

Final broad verification is incomplete: full API rerun reached20m and reported TestImportCompleteSnapshotExportsAtCollectorLimits/expanded_payloads missing2 assets in unchanged import code. The same snapshot test passed in isolation on this branch7.903s and PR315 base7.961s. All focused connector/browser/race checks and Opus security, Sol correctness, DS Flash UX reviews passed; Migration versions CI passed. Detailed results and screenshots: http://t3code:18483/verification.md . PR https://github.com/momja/Exhibit/pull/317 remains open, stacked on315 and unmerged.

**2026-11-28T02:53:20Z**

User authorized pre-ship interface improvements after discussion with the interaction-framework author. Coordinate shared decision/completion internals and question migration in PR315; consume them in PR317 with isolated private HTTP decoding, explicit safe redelivery, machine-readable recovery and regression coverage. Keep managed vendor/service-consent features in their separate tickets. No merge authorized.

**2026-11-28T16:48:19Z**

Completed pre-ship interface dialog with PR315 author. Foundation 5e0c5770 provides shared ResolveInteraction/RedeliverInteraction and question-specific RespondQuestions, safe completion construction, bounded Stop/Close writer recovery, and deterministic cancellation/busy regressions. Integrated code f8448185319d92fa472fd33880ab7643ac7f8af0 separates private credential DTOs by stored kind, uses explicit read-only saved-decision reconciliation, distinguishes lifecycle errors from correctable conflicts, and preserves drafts/focus. Final Opus security, Sol correctness and DS Flash UX reviews all PASS at f8448185. Final API/Chromium tests PASS89.358s; agent race count3 PASS44.645s; Node52 PASS. Real OpenCode Go agent approved a Notion proposal with a fake key, then on rebuilt final code answered a question and declined OpenAI without retries. Two saved transcripts/logs omit the fake key; encrypted credentials omit plaintext; artifact grants remain0. Real dev stopped. Updated evidence: http://t3code:18483/verification.md and general-api/connector-continue.png. Broad API suite remains historically incomplete; minor nonblocking review notes are recorded in reports. PR317 remains open, stacked on PR315, unmerged for human review; no merge authority granted.
