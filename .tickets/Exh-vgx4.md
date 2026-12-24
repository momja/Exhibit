---
id: Exh-vgx4
status: in_progress
deps: []
links: []
created: 2026-12-08T04:11:59Z
type: feature
priority: 1
assignee: Max Omdal
tags: [agent, mcp, state, demo]
---
# Let agents change artifact data through the artifact's own actions

Agents must not hand-write an artifact's saved state: the tool's own business logic decides what a change means (a run log entry has an id, a date, validated minutes). Let an artifact declare named actions with window.jigsmith.actions.define(name, {description, params}, handler). The artifact's UI calls them through jigsmith.actions.call, and agents invoke the very same handler through POST /api/artifacts/:id/actions/:name, which runs the artifact in the confined headless Chromium (CHROMIUM_CDP_URL) and applies only the state changes the handler made. MCP gains list_actions and call_action; the built-in Pi agent gains the same two tools. The shared agent guidance documents how to define actions when building and how to use them when changing data.

## Design

Actions are JS in the artifact (one implementation), discovered at runtime (observe, don't predict). Server-side execution reuses internal/chromium with ReachOnly(render origin) and a top-level owner render, where the shim already keeps writes in memory. The preamble records the changes in a non-configurable hook; the API diffs and writes them as the viewer, through the same state store path as a PUT. Params are validated by one JSON-Schema subset validator in the preamble, so UI and agent calls are checked identically.

## Acceptance Criteria

A demo run tracker that logs only duration defines add_run/delete_run actions; its UI uses them; an MCP client can list and call them ("add a 20 minute run") and the run appears in the artifact; the built-in agent can do the same; guidance and docs updated; tests cover the API, preamble and MCP tools; verified on a real-inference dev instance.

