# The portable artifact format (v1)

Companion to [portable-artifact-actions.md](portable-artifact-actions.md), which
says *why* artifacts declare actions and regions. This document is the contract:
the exact document anatomy, manifest schema, handler and region signatures, the
host bridge messages, and what "standalone" materialization inlines. Anything
implemented in `internal/portableactions`, `internal/render`,
`internal/export`, or authored in `dev/samples/run-tracker` follows this file;
code and doc change together.

A portable artifact is still **just a file**. It runs in the visitor's browser,
or in a sandboxed frame on the render origin, or from a `file://` URL with no
network at all. It never executes on the app origin.

## 1. Document anatomy

```html
<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <title>Run Log</title>
  <style>…</style>
</head>
<body>
  …markup, including region targets and htmx-bound forms…

  <script type="application/json" id="exhibit-portable-manifest">
  { "format": 1, … }
  </script>

  <script id="exhibit-portable-app">
  ExhibitPortable.define({
    actions:  { log_run(state, args, ctx) { … } },
    regions:  { history: { render(view) { … } } }
  });
  </script>
</body>
</html>
```

Three parts, all inside the artifact source, so the stored body, the render, the
export, a version view and a downloaded file all carry the same bytes:

| Part | Element | Who writes it | Who reads it |
| --- | --- | --- | --- |
| Manifest | `<script type="application/json" id="exhibit-portable-manifest">` | the author (or the agent) | runtime, render surface, export, headless worker |
| Handlers and region renderers | `<script id="exhibit-portable-app">` calling `ExhibitPortable.define` | the author | runtime (browser frame or standalone file) |
| Markup | the rest of the document | the author | browser |

The manifest is data: a host reads it without executing anything. The app script
is code, and it runs only where the artifact runs — the sandboxed render frame,
a headless worker, or the downloaded file. The render surface, the export path
and the app's own pages only ever *read* the manifest, parse it with an HTML
tokenizer, and never evaluate it.

`id` is what locates each part, so an author can order them freely and can move
the manifest above or below the markup. The runtime finds the app script by
watching for the `ExhibitPortable.define()` call, not by id: the document is
allowed more than one app script, and a later `define` merges into the earlier
one (see §4.4).

### 1.1 What is *not* in the document

- No action is "registered" through HTML attributes; the manifest names them.
- No schema is fetched. The manifest carries it.
- No network request is made by the runtime. Every action resolves in-process.
- No absolute URL, CDN reference, or `fetch` is required for the artifact to
  work, and a materialized standalone file has none (there is a test for it).

## 2. Manifest

JSON object. Unknown keys at any level are rejected (a typo in an action name
must fail loudly, not silently disable an agent surface). Keys:

| Key | Type | Required | Meaning |
| --- | --- | --- | --- |
| `format` | integer | yes | Format version. Currently `1`. A reader must refuse a version it does not know. |
| `name` | string | no | Human name for listings (≤ 80 chars). Falls back to the document `<title>`. |
| `state` | object | yes | The state document descriptor (§2.1). |
| `actions` | object | no | Map of action id → action declaration (§2.2). |
| `regions` | object | no | Map of region id → region declaration (§2.3). |
| `status` | string | no | Region id used for transient messages such as validation errors. Defaults to the region declared with `"role": "status"`. |
| `standalone` | object | no | Standalone-file affordances (§2.4). |

### 2.1 State descriptor

```json
"state": {
  "key": "exhibit.run-tracker.v1",
  "schema": { "type": "object", "properties": { "runs": { "type": "array" } }, "required": ["runs"] }
}
```

- `key` is the artifact's **state key**: the key the artifact has always used in
  `localStorage`, and the `artifact_state` row the host persists. Keeping it is
  what lets an existing artifact adopt the format without migrating data. A
  state key must match `^[A-Za-z0-9._:-]{1,120}$`.
- The value under that key is a JSON **object** — the *state document*. The
  runtime reads it with `JSON.parse(localStorage.getItem(key))`, applies
  `schema` for shape checking, and writes it back with `setItem`. An absent or
  unparseable value is treated as an empty object, never as an error page.
- `schema` is advisory for storage validation and is the shape an agent sees.
  Action argument validation uses each action's own `input` schema (§3.2).

State is the whole document, not a patch. Every commit replaces it. That is the
existing tracker contract (`{"runs":[…]}`), preserved deliberately: the exported
JSON of an artifact's state is still `{"runs":[…]}`.

### 2.2 Action declaration

```json
"log_run": {
  "title": "Log a run",
  "description": "Record one run, in kilometres or miles.",
  "version": 1,
  "exposed": true,
  "retry": "replay",
  "input": { … §3.2 … },
  "result": { … §3.2 … },
  "handler": "log_run"
}
```

| Key | Type | Required | Meaning |
| --- | --- | --- | --- |
| `title` | string | no | Short label (≤ 60 chars). Defaults to the action id. |
| `description` | string | no | One sentence an agent reads to decide whether to call it. ≤ 280 chars. |
| `version` | integer ≥ 1 | yes | Bumped whenever behaviour, validation, or the result shape changes. A commit recorded against one version is never replayed as another (§6.4). |
| `exposed` | boolean | yes | Whether an agent surface may call it. `false` means "browser only" — used for imports and maintenance actions. Only `true` actions are discoverable through `list_actions`. |
| `retry` | `"replay"` \| `"none"` | yes | `replay` means the handler is idempotent under a repeated `operationId`, so the host may re-run it automatically after a conflict. `none` means the pending operation must be surfaced to the user instead. |
| `input` | schema | yes | Arguments schema. Always `"type": "object"`. |
| `result` | schema | yes | Success payload schema. |
| `handler` | string | no | Name in the `actions` map of `define()`. Defaults to the action id. |

An artifact may declare at most 32 actions, with ids matching `^[a-z][a-z0-9_]{0,63}$`.

### 2.3 Region declaration

```json
"history": {
  "target": "#history",
  "role": "primary",
  "swap": "innerHTML"
}
```

| Key | Type | Required | Meaning |
| --- | --- | --- | --- |
| `target` | CSS selector | yes | The single element whose content this region owns. Must be an id selector (`#name`) or an attribute selector, and must match exactly one element at runtime. |
| `role` | `"primary"` \| `"status"` | no | `status` marks the transient message region (validation errors). Otherwise informational. |
| `swap` | `"innerHTML"` \| `"outerHTML"` | no | Defaults to `innerHTML`. `outerHTML` lets a renderer replace its own host element. |

A region's renderer produces the *entire* content of the target. Anything the
user is typing must live outside every region: drafts, focus, filters and
half-typed notes survive because no region contains them.

### 2.4 Standalone descriptor

```json
"standalone": { "dataImport": true, "label": "Run Log — saved on this device", "importAction": "import_state" }
```

`dataImport` (default `false`) asks the runtime, **only when the artifact is a
materialized standalone file with no host frame**, to offer a small strip with
"Import data…" and "Export data" controls that move the state document in and
out as JSON. `importAction` names the action that performs an import (it must be
declared); without it the runtime replaces the state document directly. `label`
is the strip's text. A hosted render never shows the strip: the app already has
state import and export, and two controls for one job is how they drift apart.

Export writes Exhibit's own state-export shape — `{"<state key>": "<state
document JSON>"}` — so the file imports straight back into the app. Import
accepts that shape *and* a bare state document (`{"runs":[…]}`), because those
are the two files a reader can plausibly have.

## 3. Handlers

### 3.1 Signature and purity

```js
function handler(state, args, ctx) {
  // state: a deep copy of the current state document (never mutate it)
  // args:  validated arguments (§3.2)
  // ctx:   { operationId, today, date, actionVersion }
  return { state: nextState, result: resultValue };
}
```

A handler is a **pure function**. The runtime (and, for the headless surface, the
worker that reuses the same code) owns everything else:

- No DOM access, no `window`, no `document`, no storage, no network.
- No ambient time: `today` (`YYYY-MM-DD`, the viewer's local date at *admission*)
  and `date` (the effective date for this command, defaulting to `today`) come
  in through `ctx`. Retries reuse the same values.
- No random ids: `ctx.operationId` is the command's stable identity, generated
  once per command and persisted with it. A handler that needs an id derives it
  from `ctx.operationId` (and, for sub-entities, from the operation id plus a
  local counter), so a replay produces exactly the same state.
- No mutation of `state` or `args`; return a new state.

The runtime exposes the same two entry points a headless worker uses, so a
worker never reimplements the contract:

```js
const definition = ExhibitPortable.definition();   // { actions, regions }
const checked = ExhibitPortable.validateInput(manifest.actions.log_run.input, args);
if (checked.ok) definition.actions.log_run(state, checked.args, ctx);
```

`validateInput` fills defaults, coerces form strings to declared types, and
enforces the schema; the browser's form path calls it too.

On invalid input the handler **throws** a `PortableActionError`:

```js
throw ExhibitPortable.error('Enter a distance greater than zero.', { field: 'km' });
```

The runtime turns that into a status-region message and a `field` to focus. A
thrown `PortableActionError` is a *user-facing* outcome and is not retried. Any
other exception is a bug: the runtime keeps the previous state, surfaces a
generic message, and the host must not commit anything.

### 3.2 Argument schemas

A deliberately small subset of JSON Schema, so the format can be validated by
the runtime, by Go, and by hand, and so an agent can be given an exact contract:

| Key | Applies to | Meaning |
| --- | --- | --- |
| `type` | any | `object` \| `array` \| `string` \| `number` \| `integer` \| `boolean` |
| `properties` | object | Named members. Not allowed on non-objects. |
| `required` | array of strings | Must be present. A member with a `default` and no value is filled, not rejected. |
| `additionalProperties` | boolean | Defaults to `false` — an unknown argument is an error, not a silent drop. |
| `items` | schema | Array element schema. |
| `default` | any | Applied when the member is absent, before `required` is checked. |
| `enum` | array | Value must be one of these. |
| `minimum` / `maximum` | number | Inclusive numeric bounds. |
| `minLength` / `maxLength` | integer | Inclusive string length bounds, measured after the handler's own trimming? No — on the raw value, so the schema and the handler can never disagree. |
| `pattern` | string (ECMA regex, `^…$` anchored by the author) | String shape. |
| `description` | string | Documentation for agents. |

Validation happens **before** the handler runs, in one implementation per side:
the runtime validates in the browser, Go validates arguments the host admits for
a headless invocation, and a fixture suite (§9) pins both to the same answers.
A schema that cannot be represented in this subset is rejected at parse time —
the format prefers a small total validator to a partial big one.

### 3.3 Result

`result` is a JSON value matching the action's `result` schema. It is what an
agent sees and what the host records next to the operation. The *state* decides
what the page shows; the result never feeds rendering. For `log_run`:

```json
{ "run": { "id": "…", "date": "2026-08-01", "km": 8.05, "note": "" },
  "totalKm": 123.4 }
```

## 4. Regions and the runtime

### 4.1 Renderer signature

```js
regions: {
  history: {
    render(view) { return '<li>…</li>'; },   // required, pure
    mount(el, view) { … }                    // optional, browser only
  }
}
```

- `render(view)` returns an HTML string for the region's target. It must escape
  user data (`view.h.escape`); the format's own examples build rows with an
  escaping helper, and there is a test that a note containing `<script>` renders
  as text.
- `mount(el, view)` runs after the markup is in the DOM, in a browser only. It
  attaches event listeners, observers and hover wiring. The headless worker
  never calls it, and a renderer is *renderable* without it — everything
  `mount` adds must be an enhancement over markup that already carries the same
  information (the tracker's chart is described in `aria-label` and its run list
  carries every value).
  `mount` runs after **every** swap that replaced its target, so it must be
  safe to run again; listeners attached to elements inside the region go away
  with those elements, listeners attached to the target itself (the runtime's
  own target element survives an `innerHTML` swap) must be guarded.
- `view` is:

```js
{
  state,        // reconciled state document
  ui: {         // runtime-owned, per-view, never persisted, never bridged
    today,      // YYYY-MM-DD
    lastAction, // { name, operationId, date } | null
    error,      // { message, field } | null — status region only
    regionWidth // measured px width of this region's target (0 before layout)
  },
  h: { escape(text), km(n) },  // shared formatting helpers
  repaint()                    // ask the runtime to re-render every region
}
```

`regionWidth` is how a renderer draws to fit without touching the DOM: the
tracker's chart renders at that width and its `mount` asks for a `repaint()`
when a `ResizeObserver` reports a new one. A headless render passes the same
number, so the chart it produces is the chart the browser shows.

### 4.2 Reconciliation and rendering

The runtime has one state document and one render pass:

1. Take the newest state it has (host snapshot, or its own local commit).
2. Re-apply any pending operations whose result is not yet acknowledged, in
   order, with their original `operationId` and `date`.
3. Render **every declared region** from that snapshot. The region the action
   targeted is swapped normally; the rest are delivered as `<hx-partial>`
   elements (§4.3) and swapped after it.
4. Call `mount` for each swapped region.

Rendering is total: a region that a view does not need still gets rendered, so
there is no "which regions does this action affect" declaration to keep in sync
with reality.

### 4.3 htmx transport, entirely local

The runtime registers one htmx 4 extension (`portable`, global — htmx hooks are
page-wide, so no `hx-ext` attribute is needed and none should be written) and
answers `htmx:before:request` by installing `ctx.fetch`. Any request whose
resolved path starts with `/portable/action/` is answered **without a network
request**:

- The form (or element) declares the binding, in markup, the way htmx always
  does: `hx-post="/portable/action/log_run" hx-target="#history"
  hx-swap="innerHTML"`. A row button passes its own argument with
  `hx-vals='{"runId":"…"}'`.
- htmx serializes the form, applies `hx-vals`, manages request indicators,
  focus and the swap. The runtime only supplies the response.
- The path names the action: `/portable/action/<action id>`. Fields are the
  action's argument names; the schema coerces `distance` from the form's string
  to a number and `note` stays a string.
- The response is a `Response` built in the frame: `text/html`, status `200`.
  On success the body is the primary region's markup followed by one
  `<hx-partial hx-target="…" hx-swap="…">` per other region. On a validation
  failure the body is the status region's markup and the response carries
  `HX-Retarget`/`HX-Reswap`, so the error appears in place and the target region
  is not touched.
- After a successful local action the runtime dispatches
  `exhibit:portable:applied` (`{action, result}`) on `document`. That is the
  artifact's cue for the things a handler may not do — the tracker clears its
  inputs and returns focus. A host snapshot never dispatches it: an agent's
  action must not clear someone's half-typed note.

Nothing about this is special-cased in the artifact: the same attributes would
work against a server. The format's difference is that the "server" is the
runtime, in the same document, with no sockets involved.

First paint and host snapshots use the same rendering path through
`htmx.swap`, so there is one render implementation rather than one for load and
one for changes.

### 4.4 `define()` and load order

`ExhibitPortable.define({actions, regions})` may be called by any number of app
scripts, before or after the runtime script (the runtime queues early calls).
Later definitions merge, and a duplicate action id or region id is an error
surfaced at startup rather than a silent override. The runtime starts when the
document is parsed and the manifest is present.

### 4.5 Failure to load

If the runtime script or the manifest is missing, the page is the static markup
it always was — the format adds nothing to the document that breaks without its
runtime. If the manifest is present but invalid, the runtime renders a single
status message in the status region (or `console.error` when there is none) and
does not touch the state or the other regions.

## 5. The host bridge

In a hosted render the document runs in an opaque-origin, sandboxed frame on the
render origin. The authenticated app page (the *host*, on the app origin) owns
state, revisions, and authorization. Code never executes on the app origin, and
the frame holds no credential.

The frame announces itself with a `postMessage` to `window.parent` at target
origin `API_ORIGIN`. The host answers with a `MessagePort`, and **everything
else** — both directions, every message that carries a commit, a report or a
state document — travels that port, the one exception being the stateless
`reconnect` prompt a load sends to ask the document to announce itself. A
WindowProxy survives navigation, so a message addressed to the window cannot be
assumed to reach the document that asked; §5.6 defines the handshake that makes
the port per-document and the rules for retiring it. Every message object
carries `__exhibitPortable: true`, the artifact id, and the handshake `epoch`, so
it cannot be confused with the legacy `__avState` shim traffic or with a
handshake that has since ended.

### 5.1 Frame → host

The first message travels the window; the rest travel the established port.

| `type` | Fields | Meaning |
| --- | --- | --- |
| `hello` | `artifactId`, `format`, `stateKey`, `hasActions`, `channel`, `sourceRevision` | Sent after the runtime has a manifest, over `postMessage` to `window.parent`, and re-sent with bounded backoff until a port is offered. Announces that this frame speaks the portable protocol and names the channel its bootstrap was rendered with. The host checks the channel and answers with a port; a host that does not answer leaves the frame in **local mode** (§5.4). `sourceRevision` is the one the document already knows, empty at boot. |
| `commit` | `operationId`, `action`, `actionVersion`, `actionHash`, `args`, `date`, `today`, `baseRevision`, `sourceRevision`, `stateKey`, `state`, `retry` | A command was applied locally and rendered optimistically. `state` is the JSON state document after the operation. The host commits it only if `baseRevision` and, when present, `sourceRevision` still match, and deduplicates on `operationId`. `date` and `today` are the command's own admission values and are reused by every rebase and every reload. `retry` (`replay` \| `none`) and `actionHash` (the action declaration plus its handler source, hashed) travel with the operation so the host can record what a receipt binds to and say whether a conflicted operation may be re-run without asking. Sent over the port; a commit presented over the window is ignored. |
| `held` | `operationId`, `code` | The frame decided a record the host handed it cannot be committed: the source or action version that produced it is gone, its arguments no longer validate, or the conflict it lost may not be replayed. The host copies the decision onto its durable record so the page can offer **recover** or **discard**. |
| `request` | `action`, `args`, `operationId`, `date`, `actionVersion` | The host asked the frame to execute an agent invocation and the frame has done so; this message carries the outcome instead of a commit. (`type: "result"` is the same message with `ok: true/false`.) |
| `ack` | `operationId`, `revision` | The frame has applied the host's `committed` snapshot; safe to drop the pending record. |
| `error` | `operationId`, `code`, `message` | The frame could not execute (`invalid_args`, `handler_threw`, `unknown_action`, `action_version_mismatch`). |
| `ready` | `epoch`, `channel`, `stateKey`, `sourceRevision`, `format` | The first message on a newly offered port and the frame's proof of identity (§5.6). No other message is accepted on that port until a correct `ready` arrives. |

`baseRevision` and `revision` are opaque: they are whatever the host's store
uses (the app's are strings), and the frame only ever compares them for
equality. `baseRevision` is `null` when the host has never spoken.

### 5.2 Host → frame

| `type` | Fields | Meaning |
| --- | --- | --- |
| `port` | `epoch` | The handshake's window message: an answer to `hello` that transfers one port. It carries no channel value and no state, so a document that merely receives it (a navigation raced the offer) learns nothing and cannot prove it is this page's frame. Sent at target origin `*` because the sandboxed frame's origin is opaque; the `ready` proof, not the target origin, admits it. |
| `snapshot` | `revision`, `sourceRevision`, `state`, `stateKey` | The authoritative state document at `revision`. Sent on `hello`, after every commit, and on reconnect. The frame applies it unless it is the revision already applied — ordering, coalescing and refetch-after-gap are the host's job, because only the host sees the sequence. Applying one twice is idempotent either way. `sourceRevision` is what a conflicted operation is compared against before it may be re-run (§5.3). |
| `pending` | `operations` | The host's durable queue, handed to the verified document after the authoritative snapshot. Each entry carries the command's original `operationId`, `action`, `actionVersion`, `args`, `date`, `today`, `baseRevision`, `sourceRevision`, `document`, `retry`, `actionHash` and status. Only the frame can run a handler, so a reloaded document is the only party that can rebase or re-offer the work; the host sends nothing of its own until the frame answers with a `commit`. |
| `committed` | `operationId`, `revision`, `state` | The commit for `operationId` succeeded and this is the resulting state. The frame drops the pending record for `operationId`, reconciles the operations behind it onto this state, and renders. |
| `conflict` | `operationId`, `revision`, `sourceRevision`, `state`, `retryable`, `reason` | The commit lost a revision race. `state` is the current authoritative snapshot. With `retryable: true` the action declares `retry: replay`, the operation was created by the action version still declared, and `sourceRevision` is the one the operation was pinned to, so the frame re-runs it against `state` with its original `operationId`, `date` and `today` and offers the rebased `commit`; the host sends it at `revision`. Anything else — `retryable: false`, a version bump, or a source that moved — keeps the pending operation, tells the frame why (`reason`), and waits for the person to recover or discard it. |
| `rejected` | `operationId`, `code`, `message` | The server refused this commit and retrying it unchanged cannot help. The record is kept, the frame holds the operation, and the page offers the person the decision. |
| `recover` | `operationIds` | The person chose to apply held work to the artifact as it is now. The frame re-runs each operation under the current declaration and source, with its original `operationId`, `date` and `today`, and offers the resulting `commit`. |
| `discarded` | `operationId` | The person chose to let held work go. The frame drops the record, reconciles what remains onto the authoritative state, and renders. |
| `invoke` | `operationId`, `action`, `actionVersion`, `args`, `date`, `revision` | An authorized agent (or another surface) asked for this action. The frame executes it **once**, reports `result`, and the host commits with the revision check. The frame does not commit on the agent's behalf. |
| `reconnect` | `revision` | The host's subscription was re-established, or a frame load retired the port; the frame may refetch by sending `hello` again. Sent over the port for a subscription, and over the window (with no revision, channel or state) after a load, because the document that receives it is what has to prove itself. |

### 5.3 Ordering, deduplication, and what the host must guarantee

- One queue owner per artifact and viewer; multiple open frames are views, not
  writers. The runtime keeps at most one in-flight `commit`, sends pending
  operations strictly in order, and never retries a `commit` under a new
  `operationId`. **Durability of a pending operation is the host's**: a frame's
  storage is in-memory by design, so the host persists the command it was told
  to commit before it answers. The frame owns execution, so "replaying the
  host's queue after a reload" means handing the records back over the verified
  port (`pending`) and letting the document re-offer them — not sending a state
  document the page cannot compute.
- An action entered before the first `snapshot` is held, not written. A hosted
  document has no revision to commit against, and writing the legacy key would
  save the change somewhere the shared board never reads. It is committed with
  its original id, date, version and source as soon as the snapshot arrives. A
  document whose host never answers falls back to local storage (§5.4) after the
  bounded `hello` attempts, and writes what it held in that one write.
- A pending operation is dropped only when it commits or when the person
  discards it. A conflict, a source or version change, a refused commit and an
  offline send all keep the record; the page reports it and offers **recover**
  (re-run it under the artifact as it is now) or **discard**. Nothing a person
  entered is removed because the server said no once.
- An acknowledgement rebases the queue: the operations behind it are recomputed
  onto the state the commit produced before the frame paints, so neither the
  person's later changes nor the committed one disappear for a round trip.
- The host commits an operation at most once. `(artifact, principal,
  operationId)` is the dedup key, recorded in the same transaction as the state
  write and the revision bump. A repeated `commit` for a known operation
  answers `committed` with the recorded revision and state.
- Notifications carry revisions only (never state) on the SSE channel; a
  reconnect reconciles against durable state. Applying a stale snapshot must be
  a no-op, and duplicate delivery must be harmless.
- A pending operation created under action `version: 1` is never executed as
  `version: 2`, and a commit receipt is bound to the operation id, the action
  version and the action hash. On a version mismatch the host holds the
  operation for review and tells the frame `error` with
  `action_version_mismatch`.
- Every browser `commit` pins the source its code came from, both in the
  document's bootstrap and on the commit itself. The store refuses a commit
  whose source moved, and the frame never auto-replays an operation across a
  source change: an explicit **recover** is the only path that may apply old
  work under new rules.

### 5.4 Local mode

If no `snapshot` arrives in response to `hello` (a legacy host, a share with no
principal, or a top-level open), the runtime falls back to **local mode**: it
reads and writes the state document through `localStorage`, exactly as the
artifact did before the format existed. In a hosted render that storage is
Exhibit's shim, so writes still reach the host through the existing `__avState`
path; in a standalone file it is the browser's own storage.

Local mode is what makes the format adoptable without a host-side change, and it
is what "keep legacy artifacts working" means in practice. It provides no
revision check, so an agent must not write an artifact whose host is still in
local mode (the design's rollout gate).

### 5.5 Standalone mode

A materialized standalone file has no parent frame. The runtime uses
`localStorage` (falling back to an in-memory object when storage is unavailable,
so a file opened in a context that denies it still works for the session), makes
no request of any kind, and shows the §2.4 strip when the manifest asks for it.

### 5.6 Frame identity and the port handshake

A WindowProxy outlives the document inside it. If the host posted a snapshot to
`iframe.contentWindow`, an artifact that navigated its own frame — a link, a
form, `location = ...` — would have that snapshot delivered to whatever
document replaced it, which is exactly the failure the sandbox and the opaque
origin are meant to prevent. The host therefore sends state only over a port
that belongs to one document, and only after that document has proved it is the
one the host rendered.

1. The runtime sends `hello` over the window. It carries the artifact channel
   the render wrote into its bootstrap (`window.ExhibitPortableBootstrap.channel`)
   — the same per-artifact, per-viewer MAC the legacy resync presents as
   `X-Exhibit-State-Channel`. The bootstrap also carries the artifact's
   `sourceRevision`, so every commit the document makes names the source its own
   code came from and cannot be applied under a source that replaced it. A
   render with no channel (anonymous, a public share, a standalone file) sends
   no hello and stays in local mode: no host can verify it.
2. If the channel matches the iframe's `data-artifact-channel`, the host opens a
   `MessageChannel`, transfers one end to the frame, keeps the other, and
   advances its **epoch** (a counter naming this handshake). The `port` message
   contains the epoch only — never the channel, never state.
3. The frame answers `ready` on the port with the epoch and its channel. The host
   accepts that document only if the epoch is the one it just offered, the
   channel equals the value it rendered, and `stateKey` is non-empty. Until then
   the port is unproven and the host reads no saved data, enqueues no commit and
   posts nothing. A wrong proof closes the port; the frame's next hello starts a
   clean handshake.
4. Every host→frame message on the port carries the epoch. Every frame→host
   message does too. A message whose epoch is not the port's is dropped, so a
   late answer to a handshake that has ended cannot be mistaken for current.
5. The host fetches the snapshot after the proof, with `X-Exhibit-State-Channel`
   (and `X-Exhibit-Relay-Policy` when the page has a navigation-policy token).
   The server's state-read guard refuses a channel or policy the page no longer
   holds, which is what makes a source or grant change reach the bridge as a
   refusal rather than as stale data.

The port and its outstanding work are retired when:

- **the frame navigates or reloads** — its `load` event drops the port, clears
  `stateKey`, and moves the epoch, so a snapshot, `committed` or `conflict`
  still on the wire is discarded instead of delivered. Because a child's
  `DOMContentLoaded` and the parent's iframe `load` are separate tasks, the host
  cannot tell the loaded document's own load from a navigation; it therefore
  posts a `reconnect` prompt into the frame (no channel, no state) asking
  whoever is there to announce itself. The document that holds the channel
  answers with one `hello` and a fresh handshake; a document that does not know
  the protocol, or does not hold the channel, answers nothing and the page stays
  on the legacy path;
- **the page's authority changes** — a `401`, `403` or `404` from the snapshot
  read or the commit route (a revoked grant, a deleted artifact, a stale channel
  or policy) retires the port and reports the data unavailable. The
  subscription's `revoke` event does the same before the page refetches;
- **the page tears the bridge down** — `stop()` closes the port, and every
  in-flight continuation checks the epoch before it posts.

A document that never proves the channel therefore receives nothing at all — no
snapshot, no committed state, no conflict report — and a document that proves it
loses the bridge the moment it is no longer the document in the frame.

## 6. Actions in the run tracker (the first supported artifact)

State (unchanged, pinned):

```json
{ "runs": [ { "id": "s1", "date": "2026-08-01", "km": 5.0, "note": "Easy loop" } ] }
```

`runs` is kept newest-first by `date`, then by `id` descending. `km` is a number
with at most two decimals. `note` is a trimmed string of at most 80 characters,
possibly empty.

### 6.1 `log_run` (v1, exposed, `replay`)

Input:

```json
{ "type": "object",
  "properties": {
    "distance": { "type": "number", "minimum": 0.0001, "maximum": 310.6856, "description": "Distance run. Miles are converted to km." },
    "unit": { "type": "string", "enum": ["km", "mi"], "default": "km" },
    "date": { "type": "string", "pattern": "^[0-9]{4}-[0-9]{2}-[0-9]{2}$" },
    "note": { "type": "string", "maxLength": 80, "default": "" }
  },
  "required": ["distance"], "additionalProperties": false }
```

Behaviour: converts miles to kilometres (`mi × 1.609344`), rounds the stored
distance to two decimals, rejects a distance above 500 km and a non-positive
one, defaults `date` to `ctx.date`, trims `note`, appends the run with
`id = ctx.operationId`, re-sorts, and returns the stored run plus the new total.

`id = ctx.operationId` is what makes a replay a no-op: the second execution
finds the same id already present, leaves the state untouched, and returns the
same result.

### 6.2 `remove_run` (v1, exposed, `replay`)

Input `{ "runId": { "type": "string" } }`, required. Removes the run; removing an
absent run is success with `"removed": false`. This is what lets a replay after a
delete still be recognised, and it is why the action is safe to re-run.

### 6.3 `import_state` (v1, **not** exposed, `none`)

Input `{ "runs": { "type": "array" } }`, required. Validates and normalises an
existing data JSON document (`{"runs":[…]}`) and replaces the state, minting new
ids for rows that lack them. Not exposed to agents: bulk data replacement is the
owner's action, performed through the app's import surface or the standalone
strip, and it has no automatic replay.

### 6.4 Versioning

An edit that changes an action's behaviour bumps `version`. Pending operations
record the version they were created under; a mismatch is held, never replayed.
`log_run` v1 and the tracker's stored state are what the parity fixtures pin.

## 7. Standalone materialization

`internal/export` produces the file; `internal/portableactions` supplies the
bytes (`Inline`). For a document with a manifest, materialization inserts, as
the first thing inside `<head>` — ahead of every script the artifact wrote, so
`define()` finds the global — in this order:

1. an HTML comment carrying htmx's version and Zero-Clause BSD licence,
2. htmx (`<script>` inline, the pinned vendored build),
3. the bootstrap: `<script>window.ExhibitPortableBootstrap=…;</script>` with
   `{"mode":"local","standalone":true}` (and `state`, only when a caller asked
   for a seeded export),
4. the portable runtime (`<script>` inline).

The hosted render (`internal/render`) writes the *same* three scripts from the
same embedded bytes, with `{"mode":"hosted","artifactId":…,"apiOrigin":…}`
plus `channel` when a host frame can verify the document (§5.6). It is inlined
rather than linked from a route because the render document is `no-store` and is
re-fetched on each preview iteration, and because inlining makes "the preview
and the download run the same bytes" true by construction. Neither path grows
the CSP: both are inline scripts, which the render policy already permits.

The artifact's own assets are still folded in as `data:` URIs by the export pass
(av-vnkt), and a materialized document contains no `http(s):` URL of its own.

The inserted block is fenced by an HTML comment pair, and each pass replaces the
previous fence before writing its own. Exporting a file that was imported after
being downloaded therefore re-establishes one copy of htmx, one bootstrap and one
runtime — with the mode the current pass needs (local for a file, hosted for a
render) — rather than stacking a second set. The fence is reserved: an artifact
that writes one asks for the text between its markers to be replaced.

State is **not** inlined by default: a clean HTML export carries no private
history. Importing the separately exported JSON is how a reader brings the data
(§2.4).

## 8. Security rules

- **Artifact code never runs on the app origin.** The app reads the manifest
  with an HTML tokenizer and never evaluates the app script, the handlers, or
  the renderers. The export path copies bytes.
- **Renderer output is escaped.** User data reaches HTML through `h.escape`.
  Attribute values the runtime builds are escaped the same way; a note
  containing `"` cannot break out of an `aria-label`.
- **No network.** The runtime makes no request: no CDN, no schema fetch, no
  action endpoint. The CSP need not grant the frame `connect-src` for it.
- **No `eval`, no `js:`.** The runtime is plain script; nothing it does requires
  `'unsafe-eval'`, and htmx's `js:` URL prefix is never used.
- **Escaping is the artifact's job; the frame's policy is Exhibit's.** The
  format does not weaken the CSP, the sandbox, the allowlist, or the approval
  gates. `hx-on` and `js:` attributes remain available to artifacts exactly as
  inline script always was, under the existing CSP.
- **Revisions, not last-write-wins.** A host that speaks §5 commits only with a
  matching `baseRevision`; the runtime never fabricates one.
- **Frame identity is proved, not assumed.** Saved data reaches a document only
  over a port that document earned by presenting the artifact channel its render
  inlined, and only for the handshake epoch the host offered (§5.6). A document
  that navigated the frame, a stale document, and a document that merely caught a
  transferred port all receive nothing. Commits travel the same port, so a
  document that cannot prove itself cannot enqueue work either.

## 9. Tests and fixtures

- `internal/portableactions/manifest.go` parses and validates the manifest;
  `manifest_test.go` covers the rejection cases (unknown format, unknown key,
  duplicate target, bad selector, schema outside the subset, unknown status
  region) and validates every fixture's arguments with the same messages the
  browser produces.
- `internal/portableactions/inline.go` materializes; `inline_test.go` asserts
  inline ordering, the licence, no external URL, seeded export only on request,
  and that legacy and unreadable-manifest documents come back byte-identical.
- `internal/export/portable_test.go` and `internal/render/portable_test.go` pin
  the two call sites: portable assets inlined after the asset pass, the runtime
  before the artifact's own `define()`, hosted mode with no seed state, and the
  channel pinned only on a render a host can verify.
- `web/gallery/portable-host.test.mjs` drives the shipped host module over a
  real `MessageChannel`: the handshake (a wrong channel or epoch earns no port
  and no read), commits only over the established port, a navigation or revoke
  retiring the port and its in-flight answers, and the durable queue at
  `web/gallery/state-queue.js` surviving a reload. `internal/api` runs it with
  the rest of the gallery suites.
- `dev/samples/run-tracker/portable.test.mjs` runs the sample's **own** handlers
  and renderers in Node against the real runtime: `log_run` in km and miles,
  rounding, date defaults, note trimming, the 500 km bound, replays under the
  same `operationId`, delete idempotence, schema refusals and HTML escaping.
  `TestSampleHandlersInNode` runs it from `go test`, so the client half is
  covered by the same command as the server half.
- `internal/portableactions/testdata/run-tracker-actions.json` is the one
  fixture list: state in, args and ctx in, expected state/result/error out. Go
  validates the arguments; Node executes the handlers. A headless worker's
  parity test is expected to execute the same list through `definition()` and
  `validateInput()`.
