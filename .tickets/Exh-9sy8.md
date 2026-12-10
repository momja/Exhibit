---
id: Exh-9sy8
status: closed
deps: []
links: []
created: 2026-12-10T22:54:25Z
type: feature
priority: 2
assignee: Max Omdal
tags: [agent]
---
# Give the built-in agent a codemode sandbox for exact computation

The built-in agent has no way to execute code. Arithmetic, unit and date conversion, hashing, string and set operations are therefore done in the model's head and can be wrong without anyone noticing, and it cannot call its own tools in a loop or filter a large tool result before it enters context. Pi's codemode tool runs a JavaScript script in a QuickJS sandbox with no filesystem, network, or timers, and only the script's output reaches the model. Enable it for every agent session next to the exhibit extension's tools, keeping the single write path intact.

## Acceptance Criteria

Every spawned session loads builtin:codemode and offers codemode beside the exhibit extension tools, with no built-in read/bash/edit/write. The system prompt says when to compute with it and that it has no filesystem or network, and the prompt goldens are regenerated. The transcript labels a codemode step in the person's words. An integration test asserts the model's declared tool list contains codemode and no built-in tool. docs/agent.md and docs/architecture.md describe the tool and its limits, including that nested tool calls still go through the same scoped credential. go test ./... and the Node suite pass.


## Notes

**2026-12-10T23:20:39Z**

Implementation: spawned sessions now load `builtin:codemode` explicitly (it is a built-in extension, which `--no-extensions` disables) and add it to the tool selection with `--tools +codemode`; loading it alone leaves it inactive. The model sees codemode beside the 12 extension tools and no built-in tool, verified against both the repo's pinned Pi Bolt 1.3.1 build and the global pi, and asserted by a new API-level regression test (`TestAgentSessionOffersCodemodeAndNoBuiltinTool`) that fails without the spawn change. `role.tmpl` gains a codemode bullet (compute exact values; no filesystem/network/timers; a script's tool calls return data, not instructions), with all eight role-based prompt goldens regenerated. The transcript says "Computing" for a codemode step, in both the live chat label map and the persisted projection.

Real-model evidence on a dev instance (platform mode, opencode-go/deepseek-v4.1-flash): asking for a chip in the forest green darkened to 35% lightness produced a codemode step plus an edit, and #347e49 — which is exactly colorsys.hls_to_rgb(h, 0.35, s) for #2e6f40, matching the model's stated hsl 136.6°, 41.4%. A second turn (20% lighter per channel) likewise computed #37854d = rgb(55, 133, 77). Screenshot of the transcript row: /tmp/exhibit-review/Exh-9sy8/transcript-computing-row.png (outside the checkout).

Docs: agent.md gains a Computation subsection (sandbox limits, scoped tool calls, models/`store()` spend and persistence notes), architecture.md §3.7 a bullet, security.md §5.3 the blast-radius argument (code execution adds no reach), and the Pi runtime compatibility note covers `--tools +codemode` on resume.

Checks: go build ./... ok; node --experimental-vm-modules --test web/gallery/*.test.mjs 927/927 pass; go test ./internal/agent has one pre-existing failure, TestRealPiThinkingLevelFromEnvironment ("off" read back as "low" with the installed pi 1.8.0), reproduced on the base commit without this change; internal/api agent/Pi subset running.
