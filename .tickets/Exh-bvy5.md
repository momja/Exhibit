---
id: Exh-bvy5
status: in_progress
deps: [Exh-cvy2]
links: []
created: 2026-12-18T23:11:46Z
type: feature
priority: 2
assignee: Max Omdal
parent: Exh-8ymb
tags: [mcp, ui, permissions, inference]
---
# Review requested access on the first signed-in visit to an artifact

When I first open an MCP-built artifact, I want Exhibit to tell me what it needs, why, and what will work if I skip a step. I should be able to use the rest of the artifact immediately.

## Design

Show one skippable review in trusted Exhibit UI on the first interactive owner visit with outstanding requests, including after edits. Use the [current review state](Exh-cvy2.md) on the ordinary artifact page. No special link parameter, active chat or built-in agent is required.

- Name the artifact and requesting agent using trusted provenance. For edits, lead with what changed. Label agent explanations as suggestions and render them as plain text. Use server-owned service names, destinations, warnings and access descriptions.
- Group requests by feature and label optional ones. Offer **Review** for accounts, individual site decisions, separate server request consent and an AI choice that explains what may leave the device and whose allowance or key pays. Show relevant sharing and **Any site** warnings. No blanket approval.
- If the scan and a connector both identify the same site, explain it once. Include new sites detected in MCP source even when there is no manifest. Preserve the runtime flow for sites discovered later.
- Let the owner approve some, decline, or choose **Not now**. Keep **Review access** easy to find on the artifact afterwards. Show a useful next step if access is unavailable, declined or fails to save.
- Coordinate with existing first-use prompts so a page-load request cannot race the review, repeat a skipped choice or spend credits behind the dialog. Keep runtime checks for undeclared needs. Device permissions still wait for use.

## Acceptance Criteria

- Test chat link, post-login return, gallery open and a fresh device. Link previews, prefetch, background pages and bare GETs neither grant access nor consume the first review. Nothing outstanding means no interruption.
- No owner setup UI or private request text leaks into a shared recipient view, anonymous share, export, widget, version preview or direct render. Recipients keep their existing personal connection and AI consent paths.
- Verify partial approval, close, retry, reload and manual return. Keep the review keyboard and screen-reader accessible, with focus restored on close. Cover narrow phones, desktop and dark mode. Follow [UI conventions](../docs/ui-components.md) and [catalog copy](../docs/messages.md).
