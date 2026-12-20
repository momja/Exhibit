---
id: Exh-v9rv
status: in_progress
deps: [Exh-dabu, Exh-7bq3]
links: []
created: 2026-12-18T23:11:46Z
type: feature
priority: 2
assignee: Max Omdal
parent: Exh-8ymb
tags: [mcp, connectors, inference, api]
---
# Save connection and AI requests with MCP creates and edits

An agent should finish a build while the owner is away. When the owner opens the saved artifact, the requests should be there even if the MCP session has ended.

## Design

Accept an optional `setup` manifest on `create_artifact`, `edit_artifact` and `write_artifact`. This example assumes the instance offers a provider named `calendar`.

```json
{
  "setup": {
    "connections": [
      { "provider": "calendar", "reason": "Show your upcoming meetings." }
    ],
    "ai": { "reason": "Summarize the meetings you select.", "optional": true }
  }
}
```

Use IDs from [discovery](Exh-dabu.md). Each item names the feature it enables in a short plain-text reason and can be marked optional. Both kinds are skippable. Derive sites from the saved source scan and reviewed provider configuration. Include relay consent where needed. Use the existing AI capability and its viewer consent rules. Only Exhibit determines actual access.

- Each manifest describes the whole desired set. An empty object withdraws MCP suggestions. A changed body without a manifest retires earlier MCP suggestions, preserving existing grants. Teach agents to carry still-needed items through each source save. Title-only and widget-only changes leave the set alone.
- Store source and requests together in the core under the same owner and revision checks. Reuse [connection request rules](../internal/store/connection_requests.go), including provider identity, deduplication and limits. Preserve unrelated built-in chat suggestions.
- Return immediately with what was saved and what needs review. Include the current declaration on read for later edits. No open client, callback, polling or separate request call is required.

## Acceptance Criteria

- Validate the complete manifest before committing. Reject unknown or disabled providers, duplicate or oversized entries, unrecognized fields, credentials, setup URLs, account choices and approval flags with actionable errors. A conflict or failed save publishes neither a new version nor orphan requests.
- Verify all three saves with and without setup, including multiple providers, AI only, resubmission and removal. Restart the service before opening. No duplicate review, provider call, AI charge or grant results from saving.
- Update tool schemas, descriptions, guidance and tests. Report unsupported setup explicitly when core and MCP versions differ. Never claim setup was queued without confirmation.
- Check the advertised AI methods against the [configured AI guidance](../docs/inference.md). Teach artifacts to call `window.exhibit.ai.available()` and handle refusal or unavailability without disabling unrelated features.
