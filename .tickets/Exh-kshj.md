---
id: Exh-kshj
status: in_progress
deps: []
links: []
created: 2026-12-18T23:44:52Z
type: feature
priority: 2
assignee: Max Omdal
parent: Exh-8ymb
tags: [mcp, themes, agent, ux]
---
# Make MCP-built artifacts follow Exhibit themes by default

When I ask an external agent for an ordinary tool, I expect it to use my Exhibit theme without having to mention themes. Changing my theme should visibly restyle the artifact, including after an edit or rewrite.

## Current behavior

The [MCP startup instructions](../internal/mcpserver/prompts/instructions.tmpl) already include the [portable UI guide](../internal/agentguidance/portable_ui.tmpl). A local Streamable HTTP client confirmed the exact class and CSS variables arrive at initialization. The [tool descriptions and input schemas](../internal/mcpserver/mcpserver.go) omit that guidance. Creating an unmarked document succeeds silently. Adding the class and removing it in a rewrite both return the same save confirmation.

## Design

- Put a short, concrete example in the create and rewrite tools where the agent supplies HTML. Default to `<html class="exhibit-ui-v1">` in saved markup. Use native elements and `--ex-*` variables such as `--ex-surface`, `--ex-ink`, `--ex-accent` and `--ex-font-body` for custom styling. Leave the palette and stylesheet to Exhibit. Keep guidance consistent with [portable themes](../docs/designs/portable-ui.md).
- Tell editors to preserve existing theme support. Match an HTML gallery widget to its artifact. Respect explicit custom designs, partial opt-ins and unrelated edits to older unmarked artifacts.
- On read and successful source saves, report whether the saved HTML opts in, using the [renderer’s detection](../internal/portableui/inject.go). Give a brief corrective hint for an unmarked new document or a save that loses the marker. A marker alone cannot prove that fixed CSS follows the theme. Keep the result advisory. Never silently rewrite source, force a palette, block a save or add a permission prompt.

## Acceptance Criteria

- Check the wire responses for initialization, tool discovery, create, read, targeted edit and rewrite. Cover an actual class on the root or a section, a lookalike class, CSS and JavaScript strings, and loss of a previous marker. Preserve the normal link, warnings, version and conflict behavior.
- Ask an external agent for an ordinary data tool without mentioning themes. Verify the theme picker appears and switching between two distinct themes visibly changes the artifact’s surfaces, text and controls in light and dark modes. Repeat after an unrelated edit and a rewrite. Include a marked fixture with overriding fixed colors so a class-only check cannot pass for visible support.
- Verify a deliberately custom design stays intact and an explicit request to add theme support preserves content, interactions and saved data. Document the existing **Edit source → Appearance → Update artifact** option where the built-in agent is available.
