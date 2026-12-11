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

**2026-12-11T08:03:05Z**

Round-1 independent review (Codex gpt-6.2-sol) returned CHANGES REQUIRED at c56cf710. Both blocking findings are addressed. (1) The sandbox's own temp files: the sidecar's TMPDIR is now <scratch>/tmp, created with the session directory, so an oversized script output or a script-produced image is reaped with the rest of the scratch instead of sitting in the server's shared temp directory. A mock-LLM scenario (mock-codemode-spill) drives a real spill through the pinned sidecar; TestCodemodeSpillStaysInsideTheSessionScratch asserts the reported path is inside the work root and is gone after close, and fails when TMPDIR is reverted. (2) The models bridge is documented instead of overstated: agent.md now says plainly that models.classify/generateImages make provider requests with the session key (BYOK owner quota, or the instance's in platform mode), that neither the guardrail nor the save scan sees a nested request, that metering lands with the tool result and reconciles at settle, and that a run finishes what it started — the owner and session budgets are checked before the next prompt, so one run can carry a nested call past a budget. security.md §5.3 carries the same qualification. Pi exposes no setting to remove the bridge, so the choice is to state it; the system prompt tells the agent to use the sandbox to compute and leave models alone unless the person asked. Also from the review: the recorder now asserts every recorded request's tool list rather than a union, 'cannot wait' became 'cannot set a timer' (a script can await a tool), architecture.md no longer calls codemode the only non-artifact tool, and agent.md documents that an operator role override drops the codemode bullet, with --no-extensions in the spawn example.

**2026-12-11T08:43:05Z**

Owner decision after round 2: no agent may run a model it was not explicitly given, and an allowlist over Pi's bridge is not expressible. Verified on the pinned Pi Bolt: the bridge is credential-scoped, not model-scoped (an OpenRouter key exposes 74 image models and 45 classifiers; an opencode-go key exposes Jev classifiers and no image models); Pi's only codemode settings are mode and inlineBudget; before_provider_request cannot cancel a request; and a tool_call text block on 'models' is bypassable (globalThis['mod'+'els'] is the same object, Function exists). So Exhibit now loads codemode through Pi's exported factory instead of builtin:codemode: internal/agent/ext/codemode.ts is createCodemodeExtension({ models: false }), materialized next to exhibit.ts and passed as -e codemode.ts with --tools +codemode. A sandbox script now has no models global at all (typeof models === 'undefined') and the tool description no longer advertises it; verified on the pinned build and asserted by TestCodemodeSandboxCannotReachModels, which fails when the spawn line goes back to builtin:codemode (it then reports {"models":"object"}). The prompt bullet now says it computes and cannot call another model, and agent.md, architecture.md §3.7 and security.md §5.3 are rewritten to match: no provider request, no spend, and why the built-in cannot be substituted for our file (the flag is the factory's, not a setting). A pin bump must keep CodemodeExtensionOptions.models; that is recorded in the Pi compatibility notes.
