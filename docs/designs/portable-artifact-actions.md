# Portable artifact actions for Exhibit

A user can click **Log run** or tell an agent “log a five-mile run.” Both execute the same JavaScript function shipped with the tracker. The browser saves locally and redraws immediately, including offline. While the browser is closed, an authorized agent can act on the last synced state. The downloaded HTML remains a working standalone tracker.

## 1. Define the portable action contract

Package a discoverable action declaration and its handler in the versioned artifact source. Each declaration specifies the name, description, input and result schemas, and retry policy. A handler receives state, validated arguments, and explicit context such as the effective date and operation ID. It returns updated state and a structured result. The runner owns persistence. Keep DOM access, storage APIs, ambient time, and credentials outside handlers. Validate schemas and limits at invocation.

Ship the existing run tracker as the first supported artifact. Move distance validation, unit conversion, rounding, date handling, and note normalization into log_run. Generate the run ID and resolve the date once per command so retries preserve them. Retain the existing state shape and historical IDs. Route other mutations, including removing a run, through the same persistence path. Only publish actions intended for agents.

### Declarative HTMX views and container transport

Ship a versioned, opt-in format comprising a manifest, portable action handlers, region renderers, and declarative form-to-action bindings. Each renderer receives the same reconciled snapshot and produces HTML for its declared target. The runtime validates targets and uses a bundled htmx swap inside the artifact frame. Forms, focus, transient filters and drafts live outside replaceable regions where appropriate. Escape user data when rendering HTML. Keep generated code confined to the artifact origin. Provide working authoring examples and generation/edit guidance to both agent surfaces.

The parent page acts as the hosted transport. It owns authenticated state requests, durable local pending operations for sandboxed frames, and an authorized SSE subscription. Publish revision notifications after database commit, scoped to the effective state principal and artifact. Recheck authorization on reconnect and revocation. Hand snapshots into the current frame using the checked port/channel handshake. Coalesce duplicate or reordered notifications, refetch after gaps, and reconcile pending work before passing state to the renderer. Local form dispatch and first paint of a local change require no server round trip. Multiple collaborators see committed changes where the underlying artifact explicitly shares a state principal. Maintain isolation everywhere else.

For standalone use, materialize the same runtime, htmx, handlers, templates, and assets into the HTML. A standalone persistence adapter stores local state without a parent frame, CDN, or network. Support existing data JSON import/export and clean HTML export. Exercise every existing export entry point and source reimport. Keep legacy single-file artifacts working.

## 2. Detect stale writes before enabling agent mutations

Today the browser mirror writes saved state with last-write-wins semantics. Introduce an opaque revision for each viewer’s artifact state. Read state and revision consistently. Commit a change only if the expected revision still matches, advancing the revision in the same transaction. Distinguish empty state from an unconditional write. Treat an action touching several keys as one commit.

Cover every path that can change participating state, including the browser mirror, maintenance edits, deletes, clears, and imports. An explicit owner replacement can supersede earlier state, but it must invalidate outstanding revisions. Roll out a per-artifact migration if needed. Keep agent writes disabled wherever a legacy client can still overwrite participating state unconditionally. Preserve ordinary use and export of existing artifacts.

## 3. Execute browser actions locally and synchronize afterward

Persist the pending command and local change together before showing “saved on this device.” Keep the last acknowledged revision and an ordered queue per viewer and artifact. Send pending changes in order, showing “synced” after acknowledgement. Deduplicate committed operation IDs atomically with the state write so a lost response can be retried safely.

On a revision conflict, fetch the latest snapshot. For log_run, reapply the command with its original run ID and date. Recognize an already committed operation even if that run was later deleted. Automatic replay is opt-in for actions with demonstrated retry semantics. Otherwise retain the pending work, pause dependent commands, and let the user inspect the conflict and choose how to proceed. A source upgrade must preserve or explicitly reconcile pending commands created under the earlier action version.

Notify open views after hosted commits and refetch on reconnect. Reconcile incoming revisions with local pending work before rendering. Update history and totals while preserving form drafts and keyboard focus. Show an actionable sync failure when the local copy is ahead of Exhibit.

## 4. Add headless invocation

Expose list_actions and invoke_action through Exhibit Core to the built-in agent and existing MCP service. Authorize the caller for the target viewer, artifact, action version, and effects. Editing an implementation must invalidate approval tied to the previous version. Keep raw saved-state writes outside the agent tool interface.

Execute packaged JavaScript in a resource-limited worker outside Core. Core supplies inputs and owns authorization, idempotency, and revision-checked commits. Select a production runner with no DOM or browser dependency for portable actions. Verify resource enforcement, reproducible packaging and parity with browser execution. Evaluate reuse of existing action discovery and agent tools on the artifact-actions feature branch while preserving their legacy contract. Keep the engine out of the artifact format. Return success only after commit, with the recorded run ID, distance, and date. Surface validation, authorization, conflict, and runtime errors distinctly.

### Live feedback in Modify mode

Target the artifact already attached to the conversation. For “log a five-mile run,” invoke its published action. After the successful state commit, notify the open detail page immediately, even while the agent is still composing its reply. Reuse the detail page’s state-resync handshake to deliver the committed revision to the existing frame. Reconcile pending local operations, then render the chart and history once. Duplicate delivery through the session and state subscriptions must be harmless. Preserve the draft, focus, and conversation. Show failures in the conversation and leave the last confirmed state visible.

For “show miles in the chart,” edit the artifact source. On an authoritative source save, automatically load the saved version into the preview in Modify mode. Keep chat attached, serialize overlapping refreshes, and ensure the latest committed version wins. Follow the existing fresh-host policy flow when an edit changes required permissions. A request that changes both source and data must show the latest committed state after the new frame is ready.

## 5. Prove portability and concurrency before rollout

Run the production tracker in two authorized browser contexts. With a note half typed, invoke the packaged action through the agent. Verify both views swap the history, chart and totals exactly once before the turn finishes while preserving the draft. Test independent private viewers, connection loss, permission changes, and a disconnected standalone export. Cover multiple artifact definitions so the implementation is reusable.

- Run identical fixtures against the browser and hosted worker. Compare accepted inputs, errors, results, and resulting state, including miles, kilometers, rounding, and date defaults.
- Disconnect an already-open hosted page, log a run, reconnect and verify the pending command survives. Confirm standalone HTML can reopen from a cold start offline. Log a different run through an agent, reconnect, and verify both entries and the total. Simulate a lost acknowledgement and verify one entry per command.
- Exercise stale browser tabs, legacy writes, simultaneous agents, deletes, restores or imports affecting state, and actions without automatic replay. Verify rejected writes preserve the committed state and the user's pending work. Confirm that one viewer cannot read or change another viewer's state.
- In Modify mode, deliberately hold the agent turn open after a successful action. Verify the five-mile entry appears exactly once before the final reply, without a frame reload or a manual refresh. Repeat with a chart source edit and verify the updated preview appears automatically. Exercise a rejected action and a combined source and state change.
- While a user is typing a note, commit an agent action and verify the history updates without clearing the draft. Reconnect after a missed notification and verify convergence.
- Download the HTML and export the viewer’s state separately. With all Exhibit requests blocked, open the tracker, import the history, log five miles, and reload. Reimport the HTML into Exhibit and verify the same action is discoverable. Keep a clean HTML export free of private history by default.

Ship browser execution and revision checks first. Enable headless writes for the tracker after every participating writer honors the revision contract and the offline, retry, and export tests pass. Expand to other artifacts as their authors move business rules into portable handlers. General-purpose conflict merging is outside this first release.

## Production design decisions after Opus review

The authenticated parent stores opaque commands and forwards a revision, snapshot and pending operations over the verified frame channel. Only the sandboxed artifact frame or isolated headless worker executes handler code and rebases. Use one queue owner across tabs. Widgets, historical frames and anonymous views cannot commit. Derive read, write and notification scope from the same current state principal.

Use a transaction for all keys, the principal revision and an operation receipt bound to the request and action hash. Cover relay schedules, inspector writes, clears, imports, version restore, duplication, agent tools and legacy mirrors. Hold old-source pending operations for review. Resolve dates at admission using an explicit date or timezone; preserve the result across retries. Notifications are revision-only and authenticated; a reconnect reconciles against durable state. Test revocation and share-mode changes.

Refuse an unconditional viewer write on a portable artifact inside the write's own transaction, rather than bumping a revision after it has already overwritten a committed action. A revision that moves after the fact records the loss instead of preventing it. The refusal is an actionable 428 that names the revisioned route; a stale frame, a raw agent PUT/DELETE and a scheduled refresh are all the same answer. Explicit maintenance writes (import, restore, released connection data, duplication) stay allowed and invalidate outstanding revisions instead. Legacy artifacts keep their unconditional routes exactly as they were.

Bind each receipt to the request, not just the action: same operation id with different arguments is a used id, not a retry. Persist the action's result with the receipt so a retry reports the decision that landed. Retain the latest 256 results and up to 4,096 additional operation identities per state principal. A retry within the identity window leaves the state untouched, including when a later command deleted the run. After an identity is evicted, the store cannot recognize it. Clients must reconcile an older uncertain command before submitting a new decision. Pin the artifact source revision alongside the state revision so action code that has since been replaced cannot be run against the new source.

Pin the distance tracker in dev/samples/run-tracker and preserve its data contract. Inline the same runtime and htmx bytes in all standalone exports. Hosted offline use covers already-open authenticated pages through a network drop. Standalone HTML supports offline cold starts. The production headless runner is browser-independent and must work without Chromium or CDP.
