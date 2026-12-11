# Run tracker

The portable-format reference artifact (mct-ioe4): the first real artifact whose
**actions and regions** live in the document instead of in imperative DOM code,
and the one the format's tests pin.

Read [the format spec](../../../docs/designs/portable-format.md) before editing
it. The short version of what changed here:

- The body markup only declares **region targets** (`#summary`, `#plot`,
  `#stats`, `#history`, `#formErr`). It does not build rows, cards or charts.
- `<script type="application/json" id="exhibit-portable-manifest">` declares the
  state key, three actions (`log_run`, `remove_run`, `import_state`) and the
  regions.
- The app script defines **pure handlers** and **region renderers** through
  `ExhibitPortable.define()`. No storage, no `new Date()`, no random ids inside a
  handler: `ctx` carries the operation id, today's date and the effective date.
- The form submits with `hx-post="/portable/action/log_run"`. htmx serializes it
  and swaps the response; the runtime answers the request in the page, so there
  is no request on the wire and no server to run.
- `state.json` and `widget.html` are unchanged: the data contract
  (`{"runs":[{id,date,km,note}]}` under `exhibit.run-tracker.v1`) is pinned, and
  so are the historical ids.

## Running its tests

```
node --test dev/samples/run-tracker/portable.test.mjs   # handlers + renderers
go test ./internal/portableactions/                     # manifest, inline, fixtures
```

The fixture list the two share is
`internal/portableactions/testdata/run-tracker-actions.json`: state in, arguments
and context in, expected state/result/error out. A headless worker is expected to
run the same cases through `ExhibitPortable.definition()` and
`ExhibitPortable.validateInput()`.

## Checking a downloaded copy

Exporting the artifact from Exhibit produces a standalone file with the runtime,
htmx and its licence inlined. Open it directly (`file://` is fine) with the
network blocked; the "saved on this device" strip imports and exports data as
Exhibit's own state-export JSON.
