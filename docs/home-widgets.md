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
  The server expands the tree and strips selectors, paths and unrelated values.
  The client rejects unfamiliar schemas, operations and invalid display trees.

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
The server generates verbs, quantities and targets. Presentation labels cannot
rename an action. A change to the data program, a change in ownership or data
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
a new tap. A control expires after at most one hour, sooner at local midnight
for a daily widget. Receipt lookup expires after 24 hours. Cleanup runs on
writes and startup. A binding has at most 4,096 outstanding receipts. The
server allows a burst of 24 attempts, replenishing one per second per device.

A 401 ends the enrollment. A 403 is a wrong audience or stopped write. A 404
means the binding or authorized resource is gone. A 409 can mean a stale
command or `review_required`. Drop obsolete controls before asking again.
A 429 carries `Retry-After`. Network faults and 5xx after submission are
uncertain. A successful refresh requests another after 30 minutes, marks data
stale in one hour and hides it at 24 hours or earlier expiry. `state_updated`
is the oldest contributing stored value's last successful write. It is zero
when there is none. `freshness` covers zone, applicable date and generations.

### Storage and lifecycle

Migration 060 extends the version history and blob reference view. New content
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
Before upgrading, back up the database and blob directory together. For
rollback restore both from before migration 060. Do not run a previous writer
against upgraded history.

### Browser concurrency

The frame host and saved-data editor send the original string as
`"expected":{"value":"…"}`, using null for a missing key. A conditional
DELETE includes `X-Exhibit-State-Match: 1` and this same body, or
`{"expected":{"all":{…}}}` for a complete clear. These preconditions apply
to browser writes on all tools. Owner API clients omitting them retain the
previous last-write-wins behavior. `X-Exhibit-Version` independently guards
against content replacement. The server checks both in one transaction.
A conflict returns 409 and the browser retains unsaved edits until a person
reloads. There is no automatic merge. Listen to `storage` and reread the key
when it changes. Defer refresh while the user is editing a field.
