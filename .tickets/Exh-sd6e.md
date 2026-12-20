---
id: Exh-sd6e
status: in_progress
deps: []
links: []
created: 2026-12-18T23:11:46Z
type: feature
priority: 2
assignee: Max Omdal
parent: Exh-8ymb
tags: [mcp, agent, ux]
---
# Give people a private artifact link in MCP chat after every build or edit

After a build or edit, I want to open the result directly from my agent’s reply. Today [create_artifact](../internal/mcpserver/library.go) returns an ID and [edit_artifact and write_artifact](../internal/mcpserver/mcpserver.go) return save text. Neither gives the agent a destination it can reliably share.

## Design

Return an absolute `artifact_url` for the signed-in app page `/artifacts/{id}` in successful create, edit and rewrite results. Include it on `get_artifact` for recovery. Keep the URL readable by text-only clients and preserve IDs, network warnings and revision handling. Use the [public Exhibit app origin](../docs/deployment.md#53-optional-remote-mcp-service) (`APP_ORIGIN` or its MCP equivalent `EXHIBIT_PUBLIC_URL`), including its port.

Update [MCP instructions](../internal/mcpserver/prompts/instructions.tmpl), tool descriptions and result guidance to include an **Open in Exhibit** link for each finished artifact in the final reply. Use the returned URL verbatim. Mention remaining setup when reported. Group intermediate saves into one link per artifact.

## Acceptance Criteria

- Test create, targeted edit, rewrite, rename and read with separate public app, MCP, render and internal API hosts. Only the trusted app URL appears as the handoff. No token, share creation, title-derived path or agent-supplied redirect.
- Opening while signed out returns to the same artifact after sign-in. With the wrong account, offer a way to check or change accounts without disclosing the artifact’s existence, title or setup. Test a deleted artifact too.
- A refused or conflicting save never produces a success handoff. An agent uncertain about a save can search and read back the artifact without duplicating it.
- Pin the result and instruction text in tests. Verify the visible reply in the [client journey](Exh-8nqe.md). External clients control their own rendering.
