---
id: Exh-a1gp
status: open
deps: []
links: []
created: 2026-12-22T19:27:27Z
type: bug
priority: 3
assignee: Max Omdal
---
# Pick wrapped neighbours and custom buttons when circling in Modify

Two rare cases left over from the circling accuracy work (Exh-0n8d, PR #391). Both pick correctly without that change. The final Codex review reproduced them at `cdd27d1d` and agreed they need not block the PR.

- **Wrapped neighbour:** circle a group of two buttons plus a third button beside it. If the third sits in its own plain wrapper, such as a `display: flex` div, it can be dropped. The wrapper counts as a second group, so `enclosures` in `internal/render/snippet.go` does not offer the finer selection. It failed in 28 of 56 size and spacing combinations.
- **Custom button:** a loose ring on a 120x50px `div role="button"` with a centred 100x30px caption can pick the caption. `isControl` recognises native controls but not `[role=button]`. The benchmark can also score the caption as correct, so it hides this case.

## Acceptance Criteria

Circling the group and its wrapped neighbour selects all three buttons, or their common container. A loose ring on a `role="button"` element selects that element, as it does for a native button. Browser tests in `e2e/specs/modify-ring.spec.ts` cover both, and benchmark accuracy does not drop.
