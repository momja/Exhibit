# Artifact actions (Exh-vgx4)

An artifact names the changes its saved data accepts, and a person's buttons
and an agent both run the same code to make them.

## Why

An artifact's saved state is the tool's private format. "Log a 20 minute run"
means whatever the tool's code makes of it: an id, a date, a duration checked
against a daily limit, a goal kept beside the list. An agent writing
localStorage keys by hand has to reverse-engineer that from the source, and
gets it subtly wrong: a missing id, a number stored as text, a rule skipped.
So agents do not write state. They ask the tool to make the change.

Before this, MCP agents could only read saved data, and Pi wrote it raw with
`set_state`. Now both call the artifact's actions, and Pi's raw writes are
refused on any artifact that defines actions.

## The contract an artifact keeps

Every render and every export installs `window.exhibit.actions` before the
artifact's scripts run (`internal/artifactactions/script.go`):

```js
exhibit.actions.define('add_run', {
  description: 'Log a run. Only its duration is tracked, in whole minutes. The day defaults to today.',
  params: { type: 'object', properties: {
    minutes: { type: 'integer', minimum: 1, maximum: 1440, description: 'Minutes run' },
    date:    { type: 'string', pattern: '^\\d{4}-\\d{2}-\\d{2}$', description: 'YYYY-MM-DD; omit for today' }
  }, required: ['minutes'], additionalProperties: false }
}, function (args) {
  // read localStorage, enforce the rule (throw new Error('…') to refuse),
  // write localStorage, re-render, return a small JSON summary
});

// The tool's own button:
exhibit.actions.call('add_run', { minutes: 20 }).then(render, showError);
```

- **One validator for everyone.** `call` checks the arguments against `params`
  with a JSON Schema subset (type, properties, required, additionalProperties,
  items, enum, const, minimum/maximum and their exclusive forms,
  minLength/maxLength, pattern, minItems/maxItems), then runs the handler. A
  button's call and an agent's call meet the same check and the same handler.
- **Refusals are sentences.** A schema miss rejects with an
  `ExhibitActionError` (`invalid_args`, `unknown_action`); a handler's own
  `throw` passes its message through (`action_failed`). Agents receive that
  text as data and fix their arguments or tell the person.
- **Handlers are self-contained.** An agent's call runs in a copy of the tool
  loaded with nobody watching and no network, so a handler takes everything
  from `args` and the stored data: no `prompt()`, no reading an input field,
  no fetch.
- **Open tools follow along.** The artifact listens for `storage` events and
  re-renders, so a change an agent made shows up in a tool left open.

The agent-facing version of these rules is `internal/agentguidance/actions.tmpl`,
shared by the Pi system prompt and the MCP server instructions, so both
harnesses build artifacts with actions and change data through them.

## How an agent's call runs

```
agent ──list_actions / call_action──▶ MCP service or Pi extension
      ──GET/POST /api/artifacts/:id/actions──▶ API (internal/api/actions.go)
      ──mint render token (owner, caller as viewer)──▶ headless Chromium
      ──top-level RENDER_ORIGIN/a/:id──▶ render surface (caller's state inlined)
      ◀── window.__exhibitActions.run(name, args): result + changed keys
API writes each changed key with SetStateAsViewer / DeleteStateAsViewer
```

- **Discovery is observation.** The list comes from loading the artifact and
  reading what it defined, cached per artifact and body blob, not from
  scanning its source (architecture §1, "observe, don't predict").
- **Only the run's difference is written.** The runtime snapshots
  localStorage before and after the handler. What the page wrote while it
  loaded stays in the throwaway browser, and keys the handler did not touch
  are not rewritten.
- **A top-level render keeps writes in the page.** There is no host frame
  to post to, so the storage shim persists nothing itself. The API is the
  only writer, through the same store calls as `PUT`/`DELETE …/state`, as the
  caller (`StatePrincipal` decides whose rows, as everywhere else).
- **Runs on one artifact are serialized.** Each run starts from the state
  inlined into its document, so two concurrent runs would each start from
  the same snapshot and the second would undo the first. A process-local
  lock per artifact orders them. Edits from an open browser tab are still
  last-write-wins, as for all state (§5.3 of the product doc).
- **Limits.** One run: 20 s including page load, at most 256 changed keys,
  at most 1 MiB of result and changes. Over any of them nothing is written.

## Who may call

| Caller | Reach |
|---|---|
| Owner (session or service token) | their artifacts |
| Grant recipient | artifacts shared with them; writes their rows or the shared board, per `share_state_mode` |
| Pi session | its one bound artifact (`agentSubResources`) |
| MCP library grant | the owner's own artifacts (`libraryAgentSubResources`); still no raw state writes |
| Public-link visitor | none: the API requires an account |

## Where it runs, and what it may reach

The runner (`internal/artifactactions/runner.go`) uses the operator's headless
Chromium (`CHROMIUM_CDP_URL`). Without it, the action routes answer 503
`actions_unavailable`. The artifact's own buttons still work, because they
run in the visitor's browser.

Each run gets a fresh browser context confined by `chromium.ReachOnly` to the
render origin, which is the same confinement as link previews (`security.md`
§1.10). The artifact's network allowlist is a decision about the visitor's
browser, not this one, so actions run offline. A connection-protected artifact
refuses a top-level render, so its actions are reported as unavailable
(`artifact_unavailable`) rather than run without its policy.

## Exports

An exported HTML or ZIP keeps the runtime, so the artifact's own buttons go
on working offline. There is no agent path in an export.

## The demo

`docs/demos/run-tracker.html` (with `run-tracker-widget.html`) is a run
tracker that logs only time. It defines `add_run`, `delete_run` and
`set_weekly_goal`, and its buttons use them.
`TestDemoRunTrackerLogsARunThroughItsAction` keeps it working.
