---
id: Exh-9sy8
status: in_progress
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

