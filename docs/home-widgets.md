# Home Screen protocol 1

A tool has an HTML body, an optional HTML gallery tile, and an independently
optional Home Screen document. Only the first two run in the renderer. The
server reads the Home Screen JSON, selects values from the same Web Storage
strings as the body and sends a finite display tree to a compiled native view.
A refresh never runs JavaScript, an agent or a connector.

See [device setup and credentials](mobile.md), the [closed JSON Schema](../internal/homewidget/schema.json),
[example documents](../internal/homewidget/examples) and an [exact signed projection
with synthetic test inputs](../internal/homewidget/testdata/water-projection.json).
Use the schema for shape and the preview endpoint for type, reference and data
checks. The fixtures and the renderer agree on `small`, `medium`, `large` and
`extraLarge`. An unavailable family cannot be installed on that device.

## Owner API

Use the ordinary authenticated app API, with the usual owner and CSRF checks.
The resource is `/api/artifacts/{artifactID}/home-widget`. All responses are
private and uncacheable. Neither a public link nor a recipient grants authoring.

| Method | Input and success response |
| --- | --- |
| GET | Returns `body` (a UTF-8 JSON **string**), `home_widget_revision`, `source_revision`, `head_seq` and `compatible`. Empty body has a real revision. `?version=3` reads owner history without running anything. |
| PUT | Send `body`, `expected_home_widget_revision` and `expected_source_revision`. The 200 response names the submitted content, even if someone else saves immediately afterwards. |
| DELETE | Send `{"expected_home_widget_revision":"…"}`. Returns the empty document. Removes device bindings but leaves the artifact, state, gallery tile and scheduled jobs. |
| POST to `/preview` | Send `body` and optionally `expected_source_revision`. Add `?zone=America%2FLos_Angeles` for local dates. Returns `projection` with inert controls and computed `access`. |

A missing precondition returns 428. A stale revision returns 409. Keep the
draft, fetch both current revisions, compare and submit a deliberate merge.
Ill-formed requests return 400. Invalid definitions and incompatible data
return 422. An absent tool or one outside the caller's authority returns 404.
A storage quota refusal is 413. The root `body` string preserves formatting,
duplicate keys and the exact submitted bytes for validation and identical saves.

### Templates and generation

The web editor has a separate **Home Screen** section. Its approximate
preview uses the same computed display tree as the phone. Saved text goes
through text nodes. The [native view](../ios/Shared/HomePanel.swift) is
authoritative for sizing, system appearances and accessibility.

- `GET /api/home-templates` returns `templates` with `kind`, `title`,
  `summary`, `styles`, optional `goal` and a suggested definition `body`.
  `POST` there with, for example, `{"kind":"daily","title":"Water","goal":8,"style":"ring"}`.
  The server validates the HTML starter's companion definition, reserves
  quota for both and creates a single first version. Success is 201 with
  `tool`. Kinds are `daily`, `checklist`, `reading` and `trend`. Omit
  unsupported options. Applying a layout in the editor changes only the
  draft, so check its keys against the existing tool.
- `POST /api/artifacts/{artifactID}/home-widget/generate` starts a paid or
  metered turn when available. The server supplies the prompt, artifact and
  limited tool set. A 202 supplies `session_id`, `stream_id` and an initial
  single-use `sse_ticket`. Use the existing [agent API](api.md) for a new
  ticket on every reconnect. On `jigsmith_home_widget_saved` fetch the current
  document. Preserve a dirty draft and compare it with the incoming copy.
  The gallery event remains `jigsmith_widget_saved`.
- In Pi or MCP read the current tool source and `get_home_widget` for
  that tool before `set_home_widget`. Read dependencies again after a
  conflict. A session cannot borrow another artifact's revisions. Pi stays
  on its one tool. MCP authoring is owner-only. Generation has no general
  source write or nested generation route. No agent can approve access,
  run an installed action, or confirm an unchanged definition against a
  changed source on behalf of the user.

### Reading and calculating

- Use a short identifier per binding, action and component. The schema has
  closed alternatives. Cycles, missing references, unreachable components,
  unused actions and mismatched types fail before evaluation.
- `key` names a saved string. Default encoding is JSON. Use `"encoding":"text"`
  with a string binding for unencoded text. Paths walk object members. `$day`
  in a path is the viewer's current Gregorian civil date, such as `2024-02-29`.
  Array indices are never write addresses.
- Leaves are `integer`, `number`, `boolean`, `string`, `date` or `instant`.
  A missing leaf is unavailable. A declared scalar `default` supplies a typed
  fallback and allows creation of that path and missing object parents on a tap.
  Reading a fallback writes nothing. An existing null, malformed document,
  duplicate object key, wrong type, bad date or unsafe number requires repair.
  Invalid data never triggers a reset. A bare zero is a real value.
- Each row needs a unique nonempty string `id`. Duplicates anywhere in the input
  reject the collection. `where` matches every named field exactly. `sort` is
  stable on uniformly numeric or text values, ascending unless `order` is
  `desc`. `select` chooses `only`, `first` or `last` and `field` selects a leaf.
  No match yields no value, multiple matches for `only` require repair.
  A `list` projects a bounded number of row ids, texts and optional booleans.
- `aggregate` supports `count`, `sum`, `days` (a date-to-number object) and
  `buckets` (dated rows with a numeric field). Missing daily buckets are zero.
  A `days` binding can declare `"default": {}` to draw an empty series
  before the first save. Without it a missing object hides the chart.
  This read-only default never changes stored data or replaces a malformed value.
  A rolling `week` is seven consecutive civil days ending today. The newest
  point is last. A window of 30 days includes today and the prior 29. Like
  Run Log, a future-dated entry counts in the newest bucket. Empty collections
  yield zeros. Day differences use civil coordinates independent of DST.
- Numeric `derive` supports `ratio` with an optional integer scale, `round`
  (ties away from zero, optional cap), `less` and `equal`. Division by zero
  hides the result. Derived values cannot be written. Inputs and intermediates
  must be finite within ±10¹². Increment targets use exact integer notation.
  Unchanged JSON numbers retain their lexical representation.
- `date` uses YYYY-MM-DD. `instant` requires RFC 3339 UTC ending in Z. The
  server clock decides now. The phone supplies an IANA zone, default UTC.
  The device formats numbers and dates in its locale. Units are literal text.
- Every layout is an ordered list of component names. Combine metrics, text,
  symbols, dates, countdowns, progress bars or rings, lists, bar or line
  charts, stacks, spacing, buttons and toggles. `if` names a boolean binding.
  A missing value hides the dependent component. An empty layout shows `empty`.
  Pick SF Symbols from the schema and supply a `description` for meaningful
  icons. If a system version lacks the symbol, the widget draws a filled
  circle and keeps the description for VoiceOver.
  The server expands the tree and strips selectors, paths and unrelated values.
  The client rejects unfamiliar schemas, operations and invalid display trees.
  Keep one primary fact and one action in a small layout. Use separate list
  limits for larger sizes. The native renderer measures the available height
  and can compact larger text. If a stack is still too tall, it shows an
  editing hint with no mutation controls. Test the actual placement too.

### Writing

`increment` adds a fixed nonzero integer step, positive or negative. Both the
old and new values must fit the inclusive bounds, optionally tightened by
`limitBy`. At the bound the control disappears. Reading List reaches the final
page but caps progress at 99% until the separate Mark finished action in the
tool. `setBoolean` binds the prior value, record digest, stable id and absolute
result. A reorder is harmless if the row is still eligible and unchanged.
`append` adds a fixed scalar entry to an existing list with a new operation id,
local `date` and UTC `at`. At capacity it refuses to append. It never evicts
history. There are no callbacks, arbitrary key writes or user-supplied URLs.

Access is derived from normalized binding and action specifications, including
filters, selectors, constants, limits and whether the value itself is shown.
The server generates verbs, quantities and targets. The review and button use
the same operation label. For example, a page limit can supply the unit for
**+1 page read** only when it selects the same book as the count. Presentation
labels cannot rename an action. A change to the data program, a change in ownership or data
mode, or a restore suspends approval. Cosmetic edits retain the binding.
Changing HTML carries the old validated source pointer forward and suspends
actions. Inspect the new contract. After validation, submit the same document
with current revisions and `"confirm_source":true`, or save a corrected
document. This does not reactivate any device. Each device must review again.

### Limits

A document and each complete projection are limited to 64 KiB. A document may
reference 12 state keys, 32 bindings, 12 actions and 64 components. Each layout
has at most 12 roots, 32 expanded components and depth six. A stack has eight
children, a list eight visible rows and a chart 32 points. Aggregate state
input is 256 KiB, with a parse depth of 24 and 32,000 nodes per document,
1,024 rows per collection, 8,192 row visits across bindings and at most 512
entries in an appendable log. Display strings are bounded by the schema and
saved text fields by 256 Unicode code points. Add schema and cost tests before
adding operations. Avoid accepting a field that only one renderer understands.

## Mobile API

Prefix the following paths with `/api/mobile/v1`. Send the indicated bearer
credential. Use the same `zone` query on review, approval, projection, action
and reconciliation. All times are Unix seconds. IDs and revisions are opaque.

| Method and path | Credential | Response or request |
| --- | --- | --- |
| GET `/library` | app | Paged metadata with `id`, `title`, `role` and `has_home_widget`. Request 50 at a time. Pass `next` as `?after=` until empty. |
| GET `/library/{artifactID}/review` | app | Inert `projection` and `review` with mode, access, revisions, compatibility and a five-minute `review_token` when installable. |
| POST `/bindings` | app | Send `artifact_id` and `review_token`. Returns `binding` with id, title, mode, artifact, active status and access generation. |
| GET `/bindings` | app | All bindings on this device, including paused ones. Limit 64. |
| POST `/bindings/{id}/pause` | app | 204. Invalidate the generation. A subsequent review keeps the id. |
| DELETE `/bindings/{id}` | app | 204. Remove the binding and its receipts. Next approval creates a different id. |
| GET `/picker` | widget | Only active, approved ids, titles, generation and active flags. |
| GET `/bindings/{id}/projection` | widget | `{"projection":{…}}` with all layouts, typed values, live references, refresh and expiry. |
| POST `/bindings/{id}/actions` | widget | Send the command below. Returns an applied `receipt` and fresh `projection`. |
| GET `/bindings/{id}/operations/{uuid}` | widget | Returns current `projection` and `receipt` with `status` of `applied` or `unknown`. Never writes state. |

```json
{
  "operation_id": "dab6781a-215c-4827-81b7-bfbb0b36dd48",
  "action_ref": "use the opaque action_ref supplied by the latest projection",
  "head_seq": 12,
  "access_generation": 4
}
```

An operation id is a lowercase random UUID v4 generated at the actual tap.
Receipt shape is `{"operation_id":"…","status":"applied","committed_generation":23}`.
A matching retry returns the original receipt and the current authorized
projection. Reusing the id for a different command returns 409. Preserve the
same operation id and command after an uncertain response. Never turn it into
a new tap. A control expires after at most one hour. A daily widget also
expires at the next change of civil date in its IANA time zone. The server
follows offset changes, including zones that skip midnight. A new day needs
a new projection. Receipt lookup expires after 24 hours. Cleanup runs on
writes and startup. A binding has at most 4,096 outstanding receipts. The
server allows a burst of 24 attempts, replenishing one per second per device.

A 401 ends the enrollment. A 403 is a wrong audience or stopped write. A 404
means the binding or authorized resource is gone. A 409 can mean a stale
command or `review_required`. Drop obsolete controls before asking again.
A 429 carries `Retry-After`. Network faults and 5xx after submission are
uncertain. A successful refresh requests another after 30 minutes, marks data
stale in one hour and hides it at 24 hours or earlier expiry. `state_updated`
is the oldest contributing stored value's last successful write. It is zero
when there is none. `freshness` covers zone, applicable date, generations
and scheduled source status.

### VoiceOver confirmation

When VoiceOver is active, widget controls open the native tool. Previously
rendered intents check the current accessibility setting before acting.
The foreground app offers only unexpired choices from a confirmed, visible,
approved projection matching the live preview. It uses the signed control
references from that projection. A link never selects a change. The person
chooses and confirms the named change while the app is active and the
app-private credential is accessible. The request still uses the widget
credential and the same receipt and recovery path as a direct tap.
[Simulator and device exercises](../ios/Testing.md#voiceover) cover both
settings transitions.

### Foreground authoring

The paths below use the same mobile prefix and require an app credential.
Owner checks, version fences and storage limits are shared with the web.
Reading a history, template or preview cannot start a model turn.

| Path | Behavior |
| --- | --- |
| `/templates` | GET and POST use the template format above. |
| `/library/{artifactID}/home-widget` | Owner GET, PUT and DELETE, plus POST to `/preview`. Use the same revision fields as the web. |
| `/library/{artifactID}/versions` | GET history. POST `/{seq}/restore` below it to restore a whole version. For a compatible widget-only restore, conditionally replace just the definition. |
| `/library/{artifactID}/transcripts` | GET the list, then GET `/{sessionID}` below it to inspect one conversation. |
| `/agent` | GET availability. Values are `ready`, `configuration`, `allowance` or `unavailable`. |
| `/sessions` | POST for a new or continued session. On `/{sessionID}` use GET `/events`, POST `/prompt`, `/answer` or `/abort`, and DELETE the session to close it. |
| `/library/{artifactID}/schedules` | GET the viewer's jobs. DELETE `/{scheduleID}` below it to stop one. |

Mobile chat uses bounded JSON long polling with an Authorization header,
stream id and revision cursor. The server checks the device and tool again
before delivery. The app keeps an unacknowledged request ID, checks the
server's last accepted request when reconnecting and asks before resending
an uncertain message. See [the client](../ios/App/ConversationAPI.swift)
and [handlers](../internal/api/mobile_agent.go). Only the browser SSE
transport needs a ticket.

To simulate, use a control's `preview` number and the matching `freshness`
as `?simulate=1&freshness=…` on a review or draft preview, preserving the
zone. The server reevaluates current state, modifies a temporary copy and
projects it without a signed action reference. A 409 requires a new
preview. A simulated response never carries a review token. Renew the
preview after a change in device access.

### Scheduled data

Configure and authorize the source on the web. A server schedule writes
the normal saved key with the existing provenance, grant and quota rules.
The projection includes only the requesting viewer's enabled sources for
contributing keys. `source.last_success` is the oldest successful save,
zero if any have yet to succeed. `source.failed` signals a failed attempt,
including after a successful save. The server can change freshness without
changing the last good value. A recipient reading shared data gets no
other viewer’s source metadata. Revoking source access stops future reads
under that grant. Saved values follow the tool's normal retention and
sharing rules. Stop a job separately from removing a placement or definition.
The extension has no relay endpoint, external URL or model credential.

### Storage and lifecycle

Migration 067 extends the version history and blob reference view. New content
uses the existing blob locks, quota projection, size ledger and deletion queue.
The definition revision identifies the immutable blob. The head sequence
orders content even on a restore to identical bytes. The access generation
orders approvals on one binding. The data generation orders writes for the
resolved state principal and survives clear. Triggered changes cover imports,
scheduled writes and restores. State changes notify only after commit. One tap
does not create a content version.

A version save snapshots outgoing owner state. Restore reinstates that state,
HTML, tile, assets and definition and preserves recipient-private rows and
current permissions. Duplication stages an independent definition without
authority. Standalone HTML and saved-data exports retain their existing
formats. Copy a definition separately through the owner API. Device grants,
approval records, placements and operation receipts never enter those exports.
Follow the [server rollout and rollback procedure](mobile.md#rollout-and-rollback)
before changing writer versions.

### Browser concurrency

The frame host and saved-data editor send the original string as
`"expected":{"value":"…"}`, using null for a missing key. A conditional
DELETE includes `X-Jigsmith-State-Match: 1` and this same body, or
`{"expected":{"all":{…}}}` for a complete clear. These preconditions apply
to browser writes on all tools. Owner API clients omitting them retain the
previous last-write-wins behavior. `X-Jigsmith-Version` independently guards
against content replacement. The server checks both in one transaction.
A conflict returns 409 and the browser retains unsaved edits until a person
reloads. For the frame host, a dropped connection, a server error or an
unanswered attempt is not a conflict: it sends the same named write again,
as the same user, and later writes wait behind it. It stops after a day,
well inside the week the server keeps write names, and holds the edits as for
a conflict. A write without `expected` is sent once. The saved-data editor
reports such a failure instead. There is no automatic merge. Listen to `storage` and reread the key
when it changes. Protect unsaved fields while refreshing other values.
For a daily tool, compare the date on screen with the current local date
at the time of the gesture. If the date changed while a tab was suspended,
refresh the count first and ask for a new tap. The
[Water starter](../internal/homewidget/starters/daily.html) demonstrates
this along with the date-change timer.

## Extending the schema

Start by expressing the new example with existing bindings, calculations,
layouts and actions. Put a small fictional definition and saved state in
the contract tests. Don’t add a client branch keyed on a template, an
artifact ID or a field name.

For a change to the vocabulary, work from these boundaries.

1. Decide which installed clients can read and safely act on it. Use a new
   schema number for incompatible shapes or meanings. Update discovery and
   both decoders before enabling authors. Continue serving existing saved
   versions and refuse unsupported capabilities without changing a document.
   Never interpret an unknown node as a control or fall back to HTML.
2. Extend the closed union and finite limits in `internal/homewidget/schema.json`.
   Check types, dependency cycles, stable IDs, cost and access in
   `definition.go`. Account for every selector, including derived values and
   fields used only for an action. Show it in the access review. A widened
   scope must invalidate prior approvals. Preserve the schema 1 field labels
   in the approval digest when improving how the same rules are displayed.
3. Implement the pure operation in `evaluate.go` and the minimal public
   result in `projection.go`. For a write, update `action.go` and exercise
   preview and real application against the same rules. Bind the reference
   to the reviewed action and the right row, day, version and device.
   Preserve unrelated values and exact numbers. Keep authorization,
   compare-and-set and receipt insertion together in the store.
4. Update `ios/Shared/HomeProjection.swift`, the shared `HomePanel`, the
   editor and the authoring tools. Test decoding and rendering in every
   family, preview without writes, accessibility, expired references and
   recovery with a pending operation. Version the cache if needed.
5. Add positive and negative cases in `contract_test.go`, `safety_test.go`
   and `ios/Tests/ContractTests.swift`. Include a private sentinel that must
   never appear in a projection or diagnostic. Keep the cross-language
   fixtures in `internal/homewidget/testdata`. Use real examples for the
   Pi and MCP tests and verify that neither can approve or execute a tap.

Run `go test ./internal/homewidget` first. Only to accept a deliberate
change to the Water fixture, run the following and review the JSON diff
including actions, freshness and access. The signing input is synthetic.

```sh
UPDATE_HOME_GOLDENS=1 go test ./internal/homewidget -run '^TestContract$' -count=1
git diff -- internal/homewidget/testdata/water-projection.json
```

Then run [the regression and simulator suites](../ios/Testing.md), including
`FuzzDefinition` and `FuzzSavedDocument`. Add new fixture files to the test
target in `ios/project.yml` and regenerate the project when needed.
