# Hosted actions

An app can define named operations that its forms and approved agents share.
An agent can run one with every browser closed. Jigsmith waits for the database
commit before confirming a save. The existing data stream wakes open views.

## Enable and approve

1. Set `HOSTED_ACTIONS=1` on the core server and restart it. The default is off.
   The worker is part of the server binary. No extra service or port is needed.
2. Open the [run tracker](../dev/samples/run-tracker/artifact.html) in Jigsmith,
   then open **Edit → Actions**. Review the saved app, the operations, and the
   handler code. The app's author supplies the descriptions.
3. Optionally allow **Modify** and individual connected agents. Each starts
   unchecked. Approve the actions. In this sample the form can log or remove a
   run. Approved agents can only log one.
4. Ask an approved agent to log five miles for a specific date. A successful
   call adds one record with a new ID and 8.05 km. If another edit wins the
   race, the agent receives both revisions and can reconsider.

Approving an app permanently protects all its keys from direct writes,
including from old tabs, the saved-data editor and scheduled raw edits. Check
that its forms use actions before approving. Owner imports, version restores
and connection-data cleanup remain available. Export a backup before testing.
**Pause actions** keeps the protection. Disabling the feature also keeps it.
Changing the saved HTML invalidates approval for the new content. Approval is
pinned to the source digest, so restoring identical approved bytes can enable
them again unless the owner has paused or replaced the approval.

Enabling the server option switches Modify to named writes **for the entire
instance**. Legacy apps keep normal browser storage, but their agents can only
read data. They need a declaration and approval to make changes. With the
option off, legacy Modify tools behave as before. Library grants can never
perform raw state writes or approve actions. A named recipient can use app
forms with the existing private or shared data mode. Their agents get no
access through an incoming share. Background widget generation can read the
app and save its tile. Approving Modify never gives that job access to actions.

## Author an app

Include one inline `<script type="application/json" id="jigsmith-actions">`
and one plain inline `<script id="jigsmith-handlers">`. The former names one
storage key containing a JSON object of record arrays. The latter defines
synchronous JS functions on `globalThis.jigsmithActions`. Both travel in an
HTML export. A minimal example follows.

```html
<script type="application/json" id="jigsmith-actions">
{
  "key": "tasks.v1",
  "collections": {
    "tasks": {
      "type": "object", "required": ["id", "label"],
      "properties": {"id": {"type":"string"}, "label": {"type":"string","maxLength":100}}
    }
  },
  "actions": {
    "add_task": {
      "description": "Add a task",
      "collection": "tasks", "effect": "append", "agents": true,
      "parameters": {
        "type": "object", "required": ["label"],
        "properties": {"label": {"type":"string","maxLength":100}}
      }
    }
  }
}
</script>
<script id="jigsmith-handlers">
globalThis.jigsmithActions = {
  add_task({label}, ctx) {
    label = label.trim();
    if (!label) throw new Error("Enter a task");
    return {append: {collection:"tasks", record:{id:ctx.id, label}}};
  }
};
</script>
```

Use lower snake case identifiers and closed, flat object schemas. Fields
support string (`maxLength`), number (`minimum`, `maximum`) and boolean types.
Pass dates explicitly. Core validates the declared input and result and
applies exactly one operation to its private copy of the document.

- `append` gets a new `ctx.id`. Return the complete record with that ID.
- `update` requires an `id` argument. The handler sees only that record in
  `ctx.record`. Return `{update:{collection:"tasks",record:{id:ctx.id,label}}}`.
- `remove` also takes an ID. Return `{remove:{collection:"tasks",id:ctx.id}}`.

Set `agents:true` only on operations that all selected agents may perform.
A handler cannot read other records, run a multi-record transaction, or
enforce a business rule that requires a scan of the collection. Avoid
exposing broad updates or removal when only app users need them. An approved
agent can still enter a plausible but incorrect value or intentionally make
several distinct authorized calls. A receipt does not provide undo.

Handlers run in both a standalone browser export and Jigsmith's restricted hosted
worker (QuickJS/Wasm). Use only ordinary synchronous ECMAScript on the arguments
and `ctx`. Do not use browser or Web APIs in a handler: no DOM (`window`,
`document`), `fetch`/`XMLHttpRequest`, timers (`setTimeout`, `setInterval`),
`localStorage`/`sessionStorage`, `crypto`, `TextEncoder`/`TextDecoder`,
`atob`/`btoa`, `URL`, `console`, or `Intl`; no network, storage, async functions
or Promises. Pass dates and other context explicitly instead of relying on the
local clock or time zone. Page code around the handler may use the DOM and
browser APIs.

In Jigsmith, await `window.jigsmith.actions.call(name, args)`. Redraw from
`localStorage` on the standard `storage` event. Keep drafts on failure and
surface the error. A refusal must never cause a fallback to direct writes.
If a sharing change redirects a recipient to different saved data, the
recipient must reload and review the destination before submitting again.
The bridge stops pending discovery at its 35-second deadline. A write already
sent can still commit, so check saved data before retrying an unconfirmed save.

An exported file has no bridge. It can invoke the same handler with a locally
generated ID and apply the effect to its own storage. The run tracker shows
both paths. Standalone storage has the usual browser concurrency behavior.

## Synchronous API

Use the artifact's normal authenticated routes. The agent tools take the
same fields, plus `artifact_id` for MCP. The iframe bridge supplies these
preconditions when the form calls it.

- `GET /api/artifacts/:id/actions` (`list_actions`) returns `hosted`, `actions`
  and a status of `legacy`, `disabled`, `approval_required` or `ready`.
  Only `ready` supplies an opaque `version`, a saved-data `revision` and a
  fresh `operation_id`. Listing never runs JavaScript.
- `POST /api/artifacts/:id/actions` (`call_action`) takes those three fields,
  `name` and `arguments`. Success returns HTTP 200 with `committed:true`,
  `operation_id`, `record_id` and the committed `revision`.
- `PUT /api/artifacts/:id/actions/approval` is owner-only. Send the saved
  `source_revision`, the current `approval` generation (empty initially),
  `modify` and a `grants` array of live grant IDs. Use `suspend:true` to
  pause. The Edit page supplies these values. A stale decision fails with 409.

A concurrent change before or during execution returns HTTP 409. The MCP
tool sets `isError` and returns the same data in structured content and text.
Modify passes the error through to the agent. The form promise rejects.

```json
{"code":"state_conflict","committed":false,"expected_revision":4,"current_revision":5,
 "error":"saved data changed; read the current data before retrying"}
```

The revision covers the interval from discovery to commit. If the operation
depends on existing records, list actions before reading them. The standard
form bridge obtains a revision when the form is submitted. It cannot detect
a change that happened earlier while somebody was composing a draft.
No automatic retry occurs. Read the latest data and reconsider the request.
A new decision uses a fresh operation ID. On a lost response the outcome is
unknown. Replay the identical request with its original operation ID to
recover the receipt while the approval and version still match. Changed
arguments under the same ID fail with `operation_reused`. Receipts persist
for the most recent 4,096 revision increments per artifact and principal.
Older replays carry a stale revision. Reconcile actual data if the version
changed or the receipt expired.

## Execution and cost

Core resolves the viewer, share, source and grant, reads the applicable
revision and record, then ends the transaction. The worker receives code,
the action name, arguments and at most one selected record. Core checks
the returned effect and rechecks the acting account, grants, version and
revision in a short transaction. A suspended recipient cannot finish a
pending write to the owner's shared data. Core commits data and receipt
together. Other keys and unrelated records remain intact. An imported or
restored value also changes the revision.

One lazy child per server process uses wazero to compile the bundled
QuickJS Wasm module. The child exits after five idle minutes. The next
invocation starts it again. It runs one invocation at a time with a fresh instance, no
preopened files, sockets, host application calls, credentials or environment.
The worker is a subprocess under the server's OS identity. The Wasm boundary
limits guest capabilities. The child has no separate OS account or hard
process RSS limit. A timeout or failed exchange cannot authorize a write.

The queue admits up to 16 calls including the active one. Waiting calls keep
only the request body. One call at a time loads the app and saved data,
checks the records, invokes the worker and commits the result. Waiting is
limited to five seconds and guest execution to two seconds, with separate
grace for cold compilation and transport. The guest has a 64 MiB linear memory ceiling,
32 MiB JS heap limit and 256 KiB stack limit. The request and proposal limits
are 64 KiB each. Declarations and handlers are limited to 64 and 128 KiB
respectively. Core parses and rewrites one JSON value up to 4 MiB, so the
cost on the core side still grows with the log. This design suits personal
apps with low write concurrency. It adds no action polling or open stream.
