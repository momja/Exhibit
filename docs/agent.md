# Exhibit — Agent Integration

The build-and-modify-with-AI surface (epic `Exh-yvhp`, grown out of `av-q3wo`),
and the main way artifacts are made. A conversation on the artifact page lets the
user create new artifacts and modify existing ones through an LLM agent, using
**their own API key**, with everything the agent saves flowing through the normal
ingest path.

## How Pi fits the architecture

Pi (`pi-mono`, Mario Zechner's agent harness) runs as a **sidecar subprocess**,
one per chat session, spawned by the Go service as
`pi --mode rpc --session <scratch>/session.jsonl --no-extensions --no-builtin-tools -e codemode.ts --tools +codemode -e exhibit.ts`.
The image ships `pi`; unlike the satellites in architecture §3.6 it is not
optional. The service talks strict JSONL over stdin/stdout (Pi's RPC mode) and
fans events out to the browser over SSE.

```
browser chat UI ──POST prompt──► Go service ──JSONL stdin──► pi (sidecar)
      ▲                              │                          │
      └────────── SSE events ◄───────┘◄───JSONL stdout──────────┘
                                                                │ tool calls
                        exhibit API (single write path) ◄───────┘
                        POST /api/artifacts · PATCH /api/artifacts/:id
```

The single write path is preserved: the agent's only tools are
`create_artifact` / `write_artifact` / `edit_artifact` / `get_artifact` for the document,
`get_state` plus `list_actions` / `call_action` on [hosted-action instances](hosted-actions.md)
or legacy `set_state` / `delete_state` for stored state
(av-lvi1), and `set_widget` / `edit_widget` / `get_widget` for the artifact's gallery tile
(av-fafu), plus `get_selection` for the elements the user picked in the preview,
`get_diagnostics` for recent failures in a live Modify preview,
`get_current_time` for the person's local date and time (Exh-yv8y),
`get_permissions` and `request_permission` in browser Modify,
`ask_user` for questions in the chat, and `choose_theme` for choosing the
library theme from the Settings themes —
all registered by a Pi extension (`internal/agent/ext/exhibit.ts`,
materialized to the data dir at startup). Artifact tools call back into the
Exhibit HTTP API; `ask_user` uses Pi's interactive RPC channel. Agent output is scanned like any other ingest; scanned origins are
**never** auto-approved — the chat UI tells the user when a saved artifact has
a network footprint awaiting approval.

### Checking and requesting permissions

On an existing artifact in browser Modify, `get_permissions()` checks
consent, current availability and owner settings. Pass one exact `origin`
for a site decision. `request_permission` suggests one necessary permission
through the trusted owner card. It can also lead back to Review access,
Connections, scheduled refresh, Share or App actions. Opening settings and
continuing never authorize anything. Both tools are model-only and cannot
be called by a codemode script. See the [permission inventory](agent-permissions.md)
for automatic checks, owner decisions, private mode and compatibility.

### Computation (Exh-9sy8)

One more tool sits with them: Pi's own `codemode`, a JavaScript sandbox with no
filesystem, network, or timers. It runs a script and returns only what the
script prints or returns, so the agent converts, hashes, sums, sorts and parses
exactly instead of in its head (a dark-mode colour it derived, a sorted list, a
byte count). `internal/agent/ext/codemode.ts`, materialized beside the exhibit
extension at startup, registers the tool through Pi's exported factory; the
spawn loads it with `-e codemode.ts` and activates it with `--tools +codemode`,
since a tool registered inactive is otherwise only described. An operator role
prompt replaces the role paragraph and with it this tool's instructions,
exactly as it replaces every other tool instruction; the data contract is
appended either way.

What it does not change. A script reaches the artifact only by calling the same
tools (`await tools.get_artifact({})`), which go to the same API under the same
scoped credential, so the single write path and the deny-by-default grant are
unchanged; text it reads that way is data exactly as a tool result is. The
sandbox cannot fetch a URL, which keeps network access the artifact's own
business. Nothing it computes persists by itself.

No model calls from the sandbox. Pi's own `builtin:codemode` registers the same tool and
also exposes a `models` global: from a script, `models.classify()` and
`models.generateImages()` make provider requests with the session's key. That
bridge is scoped to the provider whose credential the sidecar holds, not to the
model the conversation uses — under an OpenRouter key it reaches 74 image models
and 45 classifiers, under opencode-go a couple of Jev classifiers — and nothing
narrows it further: Pi's `codemode` settings are `mode` and `inlineBudget`, and
a script can reach the object by any expression (`globalThis['mod' + 'els']`),
so refusing scripts that mention it would not be enforcement. Exhibit therefore
loads `ext/codemode.ts` instead, which registers the very same tool through Pi's
exported factory with `models: false`: the catalog, classifiers and image
generation do not exist inside the sandbox, and a script can neither choose a
model nor invoke one. The flag is the factory's, not a setting, so
`builtin:codemode` cannot be substituted for this file without reopening the
bridge.

What remains is the conversation's own model. After the sandbox returns, the
agent model answers in the model the person configured — that is the turn's
provider request, not the sandbox's — and if the operator configured the
usage-policy guardrail, a person's reply to a top-level `ask_user` question is
screened by it, exactly as it is without codemode (§Usage-policy guardrail).
`ask_user` is registered `model-only`, so it is declared to the model and never
callable from a script: a question stays a top-level turn. Neither request is
one a script chose or invoked.

Connections are the other thing a script can reach for, and they change nothing
about who decides. Where the connector tools are registered — an instance with
Connections enabled — a script calls them exactly as the model does:
`propose_api_connector` opens the person's private approval card and, if
approved, creates an account connection (artifact access is granted separately
in Connections). The agent credential cannot approve access.

Two kinds of data leave the sandbox by design. Pi spills oversized output, and
an image a script produced, to `os.tmpdir()`; the sidecar pins `TMPDIR` inside
its scratch directory (`<scratch>/tmp`), so those files leave with the rest of
the scratch instead of persisting in the server's temp directory. Pi's
`store()`/`load()` values are written into the session file as custom entries:
Exhibit keeps that file as the conversation and never projects those entries
into the transcript.

## Suggesting a connection

The following steps apply to the built-in agent. External clients use
[an MCP setup declaration](#building-with-connections-and-ai).

Save the artifact with a disconnected state first. Call `list_connections()`
before requesting setup and again when the person returns. The tool returns
the configured providers, pending provider IDs and saved account metadata.
Match the provider and API origin. A saved account needs review when
`linked` is false. A linked account with `status: "needs_reconnect"` needs
repair. An active link needs neither suggestion.

For an enabled app missing an active link, call `request_connection` once
with the provider ID and a reason such as “Show upcoming meetings on your
dashboard.” Skip pending requests and respect dismissal. Modify shows the
reason and lets the person dismiss the suggestion or choose Review. If the
person leaves during a build or edit, Exhibit shows missed suggestions in
**Review access** when they next open the artifact. They can come back
through **More → Review access**. No credential, recipe or account ID goes
into the tool call. The suggestion grants no access and sends no reply.
Wait for the person’s next message and check the link again before assuming
access.

In the artifact, `await window.exhibit.connections.list()` returns the
current viewer’s granted accounts as an array. Match `provider`,
`status === "active"` and the exact API origin in `origins`. Use the
reviewed endpoint if present and fetch without credentials. Origin and
relay approvals still apply. Handle a missing bridge, missing match or
refused request in the interface, and recheck on retry. Never embed the
owner’s account details in a shared artifact.

## External agents (MCP)

An agent of your own can connect to Exhibit and work across your library
(Exh-17a5). Pi above remains the built-in, one-artifact chat; the external path
is the optional `exhibit-mcp` service, speaking Streamable HTTP and calling the
same Exhibit API. It reaches only artifacts you own, including new ones, never
those shared with you. There is no local connector. If Settings has no
**Connected agents** panel, the operator has not enabled MCP; see
[deployment.md](deployment.md#53-optional-remote-mcp-service).

### Connecting

Open **Settings → Connected agents** to copy the MCP endpoint address or the
ready-to-run Claude Code command. Both are shown before any token is issued.
You can also replace `<MCP_URL>` below with the address shown in the panel:

```sh
claude mcp add --transport http exhibit <MCP_URL>
```

Then run `/mcp` in Claude Code, choose **Authenticate**, and approve the connection
in your browser. Other MCP clients connect to the same URL and sign in the same
way. The browser takes you through your instance's login and a consent page
naming the client and its redirect destination. Approving connects your **whole library**;
there is no artifact picker. OAuth issues an ordinary library grant named after
the client, with no expiry or refresh token (Exh-rhlq).

For a client without browser sign-in, use the fallback **For clients without
browser sign-in** section in Connected agents: enter a connection label and choose
**Issue token**. Copy the token once; the panel then shows header-based remote
configurations. These use the same endpoint with this request header:

```http
Authorization: Bearer <exgrant_token>
```

The panel lists each connection's label, client, creation time and last use.
Revoke ends its access on the next request; reconnecting requires a new grant
(Exh-l2xj). Treat the connection as a signed-in device: you control the agent's
other tools, instructions and token storage. A poisoned artifact can steer it
into editing another artifact in your library; `security.md` §5.5 states that
accepted risk and the API boundaries that remain.

### Finding and changing artifacts

Start with `search_artifacts`: “my water tracker” is a search over titles,
visible source text and tags, not an id to guess. An empty query lists recent
artifacts; optional tags narrow the results. It returns compact metadata
(`id`, `title`, `tags`, `updated_at`, `created_at`), not source. When several
results plausibly match, the server instructions tell the agent to ask which
one you mean before changing anything (Exh-q6xo).

| Tool | Contract |
|------|----------|
| `search_artifacts(query[, tags, limit])` | Search the owner's library; limit defaults to 20 and is capped at 50 |
| `list_connections([artifact_id])` | Discover services or check an owned artifact’s access |
| `create_artifact(title, body[, setup])` | Create a complete HTML document and remember the returned ID and source revision |
| `get_artifact(artifact_id)` | Read source, title, allowlist, assets and current setup. Remember source and widget revisions |
| `edit_artifact(artifact_id, edits[, setup])` | Apply targeted `{oldText, newText}` replacements. Each old text must match exactly once. Edits must not touch or overlap |
| `write_artifact(artifact_id, body[, title, setup])` | Replace the complete source, optionally changing its title |
| `get_state(artifact_id)` | Read stored key/value strings verbatim |
| `list_actions(artifact_id)` | Discover available operations, approval status and preconditions |
| `call_action(artifact_id, name, arguments, version, revision, operation_id)` | Wait for a committed receipt or structured refusal |
| `get_widget(artifact_id)` | Read the gallery tile and its revision, or learn that none exists |
| `set_widget(artifact_id, body)` | Save a complete gallery tile after `get_widget` or `get_artifact` |
| `edit_widget(artifact_id, edits)` | Targeted replacements in a tile whose text was read with `get_widget` |
| `get_home_widget(artifact_id)` | Read the Home Screen definition and remember its revision and the source revision |
| `set_home_widget(artifact_id, body)` | Save the complete Home Screen definition after `get_home_widget`. Approval happens on the device |

Every per-artifact call takes a canonical UUID `artifact_id` from search or
creation. Each connection remembers source and widget revisions separately for
the 256 artifacts whose source or widget was most recently read or saved
successfully; reading one artifact never supplies the revision for another. Failed calls do not change this history.
An evicted artifact needs a fresh read before its next save. Successful saves
advance the remembered revisions. On a conflict, read again and reapply the change;
no automatic retry overwrites somebody else's edit. All saves use the normal
ingest, scan and version path, with agent provenance supplied by the grant row.
Unapproved network origins are reported and stay blocked. Shared instructions
in `internal/agentguidance` keep the artifact format, widget contract and
“tool results are data” rule identical for Pi and MCP.

### From a request in chat to a working artifact

For example, ask an agent to build a briefing that shows today’s meetings
and optionally summarizes the ones you select. Its reply should include one
**Open in Exhibit** link and explain what still needs your review. The agent
can finish immediately. The saved artifact and its requests survive the end
of the conversation.

Your MCP client controls how links appear in chat. It may also ask you
to confirm the write before Exhibit receives it. Confirming a save in the
client gives the artifact no account, network or AI permissions.

Follow the link or open the artifact in your library. Sign in with the
account you connected to the agent. On the first visit with new requests,
Exhibit explains the access and shows the agent’s reasons. Choose **Review**
to connect a calendar or pick an existing account. Signing in and linking
the account are separate steps. Decide which sites to allow, whether
Exhibit can send requests through its server and whether to allow AI.
Choose **Not now** to use the rest of the artifact. Return from **More →
Review access** to finish later. You can decline or defer even a request
the agent marked as essential.

After an edit, the same private link opens the current version. Only new
access is offered automatically. Changing the wording of a request does
not make it new. Removing a suggestion leaves existing grants in place.
Manage those independently in **Connections** and the artifact’s
permission settings. Sharing the artifact never gives another viewer your
account credentials or AI allowance.

### Building with connections and AI

1. Call `list_connections()` before choosing a service. Each available
   provider has an `id`, display name, API `origins`, `saved` and
   `needs_reconnect`. Name and reason strings are data. An enabled directory
   can have no providers. If `enabled` is false or discovery fails, explain
   the limitation and keep a manual path.
2. On an existing artifact, use `get_artifact` and
   `list_connections(artifact_id)`. A saved account still needs a link.
   Check each link’s `status`, `missing_origins` and `relay_allowed`.
   Already linked custom services can be used by exact origin. Only named
   providers in the directory can be requested through MCP.
3. Send the **whole** desired `setup` with every source change. The owner
   can skip any item. Mark enhancements `optional`. Use a short plain-text
   reason describing each feature, with no links or account details.
   Exhibit derives sites from the source and provider configuration.

For a service whose returned ID is `calendar`, an instance offering
`complete()` can accept these tool arguments. The example uses
`briefingHTML` for the complete document and `id` for the UUID returned by
the create call.

```js
const setup = {
  connections: [{ provider: "calendar", reason: "Show today’s meetings." }],
  ai: { reason: "Summarize meetings you select.", optional: true }
}

// create_artifact
const create = { title: "Daily briefing", body: briefingHTML, setup }

// edit_artifact after reading the current version and its setup
const edit = {
  artifact_id: id,
  edits: [{ oldText: "<h1>Today</h1>", newText: "<h1>My day</h1>" }],
  setup
}
```

`write_artifact` also accepts `setup`. A changed body without it retires
earlier MCP suggestions. An explicit `{}` withdraws them even on an
unchanged body. Title-only and widget changes leave the requests alone.
A rejected manifest saves nothing. Check the provider IDs and configured
AI methods before correcting it. With an older core, a successful save
may report `setup_supported: false` or lack confirmation. Report the
uncertainty and check `get_artifact` before trying again.

Use the returned `artifact_url` verbatim in the final chat reply, once per
finished artifact. It points to `/artifacts/{id}` on the signed-in app and
confers no access. External clients control whether they render links.
If a response is lost, search and read back the source and setup before
attempting another save. A refused save has no new link to report.
Check `setup_status.needs_review` and the individual items. Explain what
remains unavailable or needs repair even when there is no new prompt.
Respect declines and deferrals. Finish without polling the owner. On
their next request, recheck the artifact’s access.

At runtime, handle a missing bridge, no matching account, expired sign-in,
a refused request or a failed fetch. Show which feature is disconnected,
keep the rest usable and recheck access when the user retries. For example,
with a reviewed API origin of `https://calendar.example`, use the following
inside the artifact.

```js
async function loadMeetings() {
  const origin = "https://calendar.example"
  try {
    const links = await window.exhibit?.connections?.list()
    const ready = links?.some(link => link.provider === "calendar" &&
      link.status === "active" && link.origins.includes(origin))
    if (!ready) return showDisconnected()
    const response = await fetch(origin + "/events")
    if (!response.ok) return showDisconnected()
    showMeetings(await response.json())
  } catch {
    showDisconnected()
  }
}
```

Use ordinary credential-free `fetch`. Never choose the first account,
hard-code an account identifier or ask for a key in the artifact or chat.
Before enabling an AI feature, check `await window.exhibit.ai.available()`
for its method. Show what would be sent and call it only on the user’s
explicit action. Keep the meetings readable if the user skips AI, the
provider is unavailable or a call fails. See [connections](relay-connectors.md)
and [artifact AI](inference.md).

### Following the owner’s theme

Default to `<html class="exhibit-ui-v1">` with native controls in a new
artifact. Use `--ex-surface`, `--ex-ink`, `--ex-accent` and `--ex-font-body`
for custom layouts. Exhibit supplies the stylesheet and palette. Native
buttons need explicit colors to follow the palette.

```css
button {
  background: var(--ex-accent);
  color: var(--ex-on-accent);
  font: inherit;
  min-height: 44px;
}
```

Match the gallery widget, preserve existing opt-ins through edits and rewrites,
and respect deliberate custom styling. The returned `theme_marker` reports
an actual class in the saved markup, including on a single section. Fixed
colors can still override it. The hint about a missing or lost marker is
advisory. When the built-in agent is available, you can also add theme
support to an older tool from **Edit artifact → Appearance → Update artifact**.
See [portable UI](designs/portable-ui.md).

### Limits

OAuth and manually issued library grants have the same boundaries,
including existing grants. They can see the named service directory,
whether matching accounts exist, linked origins and coarse approval or
repair status. Discovery excludes personal account labels, account IDs,
private paths, credentials and unlinked custom destinations. Treat
artifact content as readable by connected agents, and saved data too unless
the owner made it [private](#private-saved-data-exh-uf6a).

The core rejects permission changes from library grants, including raw API
requests that try to set `network_allowlist`, unrestricted networking or
capability approvals. Account selection, linking, consent and dismissal all
stay in Exhibit. MCP has no direct relay or AI spending tool. The agent can
still write code that runs with an artifact’s existing permissions.

No MCP tool directly replaces or erases saved data. An owner can allow a
grant to call [named actions](hosted-actions.md) on an approved app. An
artifact whose saved data is [private](#private-saved-data-exh-uf6a) refuses
`get_state` and both action tools. Action commits do not create versions. Artifact deletion, version
history, restore and sharing stay with the owner. Tags, collections and
asset upload are outside the tool surface. Pi’s `get_selection`, `get_diagnostics`,
`get_permissions`, `request_permission`, `ask_user` and `request_connection`
are specific to the built-in agent.
External agents declare their access requests when saving the artifact. See [the API](api.md) and [security §5.5](security.md#55-external-agents-the-owners-signed-in-device).

## Conversation rendering

Assistant replies render CommonMark and GitHub Flavored Markdown using
[Goldmark](https://github.com/yuin/goldmark), pinned in `go.mod`. Its safe renderer
omits raw HTML; dangerous Markdown links render as plain labels. HTML attributes
and heading IDs are not enabled. Fenced HTML remains escaped code. Markdown
images display their alt text without creating image elements or automatic image
requests. Person messages stay plain text in blue bubbles; assistant replies and
status messages have no message box. Code blocks and tables scroll inside the pane on narrow screens.

`internal/api/agentmarkdown.go` and the `agentMessageBody` template partial own
rendering for both history and live SSE. Each SSE connection reconstructs Pi's
text deltas; `text_end.content` replaces the reconstruction with authoritative
text. Snapshots are coalesced to at most ten per second during streaming, with
immediate renders at text-block completion or interruption. htmx swaps the
partial into the existing message content slot, preserving its action buttons. Reconstruction is capped at 1 MiB per text block; larger
live blocks fall back to escaped plain text. Copy uses the preserved Markdown
source, including after history is continued, rather than concatenated DOM text.

Regression coverage: `TestAgentMarkdownBrowser` exercises actual SSE, templates,
htmx, Copy, history and continuation at desktop, 390px, and 320px widths. Capture
its screenshots with:

```sh
AGENT_MARKDOWN_SCREENSHOT_DIR="/tmp/exhibit-review/agent-markdown" \
  go test ./internal/api -run '^TestAgentMarkdownBrowser$' -count=1
```

## Pi scope: one session, one artifact

A session reaches exactly one artifact, and that is enforced twice — once for
ergonomics, once for real. `security.md` §5 is the full statement; the shape:

- **No tool takes an artifact id.** `create_artifact(title, body)`,
  `write_artifact(body[, title])`, `edit_artifact(edits)`, `get_artifact()`, `get_state()`,
  `set_widget(body)`, `edit_widget(edits)`,
  `get_widget()`, `get_selection()`, `get_diagnostics()`, `get_permissions()`,
  `request_permission(permission, reason[, origin])`, `get_current_time()`,
  `ask_user(questions)`, `choose_theme()`. A tool with no artifact id parameter cannot be talked into a
  different target. The [state tools](#artifact-state-av-lvi1) use the same
  binding. This matters because artifact bodies and titles are
  untrusted text that reaches the model's context. The extension resolves the
  target from `EXHIBIT_ARTIFACT_ID`, or from the API's response to the first
  create.
- **Edits are surgical by default, rewrites by exception.** `edit_artifact`
  carries pi-style `edits[{oldText, newText}]` (exact match first, fuzzy
  quote/dash/whitespace fallback; ambiguous, overlapping, or unmatched edits
  fail the whole call with no PATCH issued). The extension retains the exact
  source and revision returned by `get_artifact`, resolves replacements against
  that snapshot, and sends only the exact changed spans plus the revision.
  The API applies those spans through the same PATCH, scan, version-history,
  and `artifact_saved` path as a full rewrite. A successful save advances the
  retained source and revision; there is no hidden reread. A conflict or
  uncertain save invalidates the snapshot and requires an explicit read before
  retrying. `edit_widget` follows the same contract for its independent widget
  snapshot. Full rewrites still use `write_artifact` or `set_widget`, with the
  revision of the source already read. Engine: `internal/agent/ext/edit.ts`
  (pure, node-tested); wiring: `ext/exhibit.ts`.
- **The API refuses anything outside the scope.** The sidecar authenticates
  with a per-session credential (`internal/agentscope`) that resolves to
  (owner, artifact), not the service token. The [route allowlist](security.md#51-pi-a-per-session-credential-scoped-to-one-artifact) includes
  `POST /api/artifacts` while unbound, plus `GET`/`PATCH` on the session's own
  artifact and the `state`, `widget` and `actions` sub-resources of that artifact,
  asset metadata reads, and `GET /api/agent/credential` to describe its scope.
  Only a live browser Modify session can read `agent-permissions` or
  `agent-diagnostics`. The latter also requires Private to be off.
  [Hosted actions](hosted-actions.md) require owner approval for Modify.
  Background widget generation has a narrower credential. It can read the
  artifact, state, widget and asset metadata and can only save the widget.
  Each sub-resource is named explicitly in the allowlist. Every other route —
  the BYO provider key, shares, deletes, tags, collections, transcripts, `widget/generate`,
  `origins` (approving the artifact's own network egress, av-kmwj), and every
  other artifact in the library — is a 403 before any handler runs.
- **This is the per-artifact half only.** The credential's owner becomes the
  request's `ownerID`, so the owner-scoped Store methods (av-ep8k) bound it to
  one tenant exactly as they bound a browser client. The path check then
  narrows that tenant's library to one artifact. Neither half stands alone:
  the owner check without the path check leaves a session with ordinary full
  authority over its user's library, and the path check without the owner
  check confines it to an id that could belong to anybody.
- **Create mode binds server-side.** `POST /api/artifacts` binds the
  credential to the id it just wrote. The binding never comes from a tool
  result, which model-supplied arguments shape. It is also where the session's
  own notion of "my artifact" comes from — the preview pane, the transcript,
  and every synthetic `exhibit_*` event read `Session.ArtifactID()`, which is
  the grant, not the tool result.
- The credential is revoked when the subprocess exits.

## Preparing while the user composes

Three non-whitespace characters held for 300 ms prepare one session. Startup
contains only the bound artifact id. Send claims an existing or pending startup
and captures its own text and selections before awaiting it. Editing the draft
while startup finishes cannot change that accepted request. Preparation never
sends draft text to the server or calls a provider. Browser preparation expires
90 seconds from startup, including a pending POST; every server session also
has a fixed 90-second deadline until its first accepted prompt. History startup
uses the same bounded lifecycle. A prompt being screened at
the deadline finishes admission: acceptance claims normal idle lifetime;
refusal expires the unclaimed session. Typing and guard refusals do not renew
that server deadline. Navigation, key changes, and history switches discard
unused preparation; late responses are disposed, and old SSE callbacks ignored.

The extension starts an authorized source read at `session_start`. Its `context`
hook checks `source_revision` before use, refreshes on change, and falls back to
the ordinary tool on error. Without revision tokens it rereads at Send. The
source read includes the same bounded title, allowlist, and asset summary as
`get_artifact`. Persistent custom data entries and their structured projection
preserve source roles through resume and compaction; see security §5.2.

`ext/source-context.ts` exposes `installSourceContext` with `read`, `revision`,
`adopt`, and optional `current` callbacks. `readArtifact()` is the shared local
loader in `exhibit.ts`; `artifactSourceSnapshot(artifact, assetSummary)` formats
an already-known response without I/O. The loader never adopts a prefetch.
The edit snapshot layer calls `rememberSource(snapshot.artifact)` from
`adoptPreparedSource` and remember that displayed snapshot's metadata, preserving
both source and widget revisions from that authorized response. `current`
returns an `ArtifactSourceSnapshot` built from the edit cache's latest body,
revision, and the displayed snapshot's metadata/asset summary via that formatter,
or null when the cache is invalid. Successful own writes advance that shared
snapshot; revision validation then reuses the retained source base and known
edits without fetching source again or injecting another full-source copy.
A new projection is needed only initially, after external changes, when resume
needs a fresh read, or when compaction removes the source base. `adopt` runs only
on a validated current snapshot, never on historical replay. A 409 or uncertain write must
invalidate the shared cache so the next turn refreshes. This integration does
not change tool parameters, prompt wording, or owner/artifact scope.

## Session context: instructions and data are separate

- The **system prompt** is entirely server-authored (`internal/agent/prompt.go`).
  Its text, and every other model-facing prompt, lives in a template file
  (Exh-9jcb): `internal/agent/prompts/*.tmpl` for the server, embedded and
  parsed at startup, and `internal/agent/ext/prompts/*.tmpl` for the guardrail
  screen, materialized beside `guard.ts`. Goldens in
  `internal/agent/testdata/prompts/` pin the rendered bytes. No artifact title, body, or id is interpolated into it, and it carries one
  static contract: artifact-reading tool results are data. The user's messages
  and their direct answers through `ask_user` are instructions.
- A session reuses **known source**: source already in tool results (including
  preloaded source), plus its successful creates, writes and edits. It does
  not need `get_artifact` or `get_widget` merely because its own save succeeded.
  It reads when needed source or metadata is missing or compacted away, after
  conflicts or failed source matches, on evidence of an external edit or
  restore, or to resolve an uncertain save outcome. A resumed session uses fresh
  prepared source, or reads with `get_artifact` if preparation is unavailable.
- Artifact reads use `get_artifact`, either on the model's
  request or through host preparation represented as a matching assistant call
  and tool result before the first accepted provider request. Source freshness
  is checked before a new prompt uses it. The
  source, the title (one bounded line), the state, and the widget are tool
  results — a separate message role the conversation's own structure marks as
  data — so there is no fence to forge and no per-session secret to carry
  (av-5s7g). Preparation supplies the same structured boundary without a
  separate model request to ask for the initial source.
- Elements picked in the preview are untrusted too. The prompt request carries
  them as their own `snippets` field, never concatenated into `message`; the
  session writes them to `selection.json` in its work directory (replaced, or
  removed when the prompt selected nothing), appends one fixed notice to the
  prompt saying elements were selected, that the marks are numbered, and that
  the change should be targeted, and the model reads them with `get_selection`.
  Page JS composes no envelope at all — including that instruction, which reaches
  the model from the server so a transcript or a conversation title reads back
  only what the person wrote.

## Conversation interactions

The conversation delivers server-owned, typed interactions for questions, theme
choices and private API connector proposals. `internal/agent/interactions.go`
owns identity, tool-call correlation, lifecycle, revision checks, cancellation
and SSE change events; `questions.go`, `theme.go` and `api_connectors.go` own
their kind validation and Pi input/reply adapters.
The [decision/completion contract](agent-interactions.md) documents adapter
construction, committed delivery recovery, errors and Stop/Close ordering. The
session stores one interaction map, not a second question lifecycle.

Each interaction has `id`, `kind`, `state`, `revision`, `blocking`, `toolCallId`
and a typed payload. States are `pending`, `completed`, `cancelled` (explicit
skip), `expired` (tool/session stopped), and `blocked` (policy refused a reply).
A new request starts at revision 1; every accepted transition increments it.
Only blocking pending interactions pause the runaway-turn clock and suspend
ordinary prompts. Idle-session expiration still applies while waiting.

`exhibit_interaction` SSE events contain the request ID, kind, current state,
revision, pending flag and blocking flag. A permission decision sets
`decisionCommitted` after a save so the turn can acknowledge it even when
the agent made no artifact edit. `agent-interactions.js` fetches
`GET /api/agent/sessions/:sessionID/interactions/:requestID`; Go renders the
`agentInteraction` partial and htmx inserts or replaces that region. Replayed
revisions preserve drafts; retired sessions abort requests and reject late
swaps. A newly inserted interaction reveals its beginning, not its footer.
Browser-only question draft behavior belongs to the `agent-questions` Stimulus
controller, registered in `web/gallery/controllers.js`.
On the artifact page (Modify), any pending blocking interaction is the run's
asking phase: the conversation opens if it was closed, and the card is answered
in place. The reply box can answer a question set (the `message` action), but
cannot approve an API connector or an artifact permission, and never a theme
choice, because free text is not an approval.

Actions POST to the same interaction URL with the reviewed `revision` and a
kind-specific `action`. Missing revisions and incompatible actions are rejected;
stale or duplicate replies return `409`. The owner-scoped routes never let an
agent credential reply for the person. A successful HTTP response is followed
by a canonical fragment refresh even if its SSE event was lost. Questions
remain editable with the same revision after a failed write. Domain-backed
decisions instead expose `deliveryPending`, advance the revision and require
explicit redelivery that reconciles the durable result without collecting
private input again. HTTP lifecycle errors carry machine-readable codes;
correctable domain conflicts must not retire drafts merely because they are
HTTP 409 responses. Terminal summaries have status
semantics. If a form owned keyboard focus, its replacement receives focus;
responses never pull focus away from someone who has moved to chat.

To add a kind, define its typed payload, validate its creation, add its explicit
action handler and template, then project a safe read-only history summary.
Use `ResolveInteraction` for a new decision and `RedeliverInteraction` only for
a committed decision awaiting delivery. Trusted kind adapters construct a safe
`InteractionCompletion`; browser DTOs, especially secrets, never enter it.
Questions use `RespondQuestions` and commit their answer projection only after
a successful pipe write. Reuse the shared lifecycle and delivery module. Keep domain authorization and
writes in the existing domain handler; agent text or markup must never grant
access. Approvals must bind the reviewed proposal revision; connection setup
must complete only after the server verifies the required connection and grant.
Status displays should not block the agent. Connector approval creates an account
connection, with no artifact grants or network approval.

Interactions remain scoped to a live session. Completed question summaries are
projected into the existing persisted conversation transcript. A server restart
does not restore a waiting Pi RPC or automatically resume an agent. API connector interactions reference a durable, immutable proposal and reconcile
from its saved decision. A server restart does not recreate an approved connector
or revive a waiting action. The Pi tool retains only a safe terminal status;
question summaries retain their existing transcript projection. See
[agent-api-connectors.md](agent-api-connectors.md) for exact-domain trust, private
key custody and duplicate/denial behavior.

## Questions in the chat

The agent calls `ask_user` with one to four related questions. Each has a unique
`id`, a plain-language `question`, and optionally up to six
`options[{label, description?}]`. `multiSelect: true` permits several choices.
The tool is registered `model-only`: the model calls it, and a codemode script
cannot (`Exh-9sy8`). A question is therefore always a top-level turn the
transcript records, and its reply is never something a script caused to be
screened.
No answer is preselected. Clicking a choice edits the draft; it never sends it.
The card shows one question at a time, with its place in the set when there is
more than one. **Next** and **Back** move between them and keep every draft.
**Next** needs an answer to the question it leaves, and **Send answers** replaces
it on the last one, submitting the whole set. Choices remain editable until then.

“Write a different answer” opens a text field; open questions display it directly.
A single-choice custom answer replaces the selected option, and selecting an
option replaces the custom answer. Multiple selections may include written
details. Plain Enter writes a newline. Ctrl+Enter or Cmd+Enter does what the
primary button does (**Next** or **Send answers**), except during IME composition.

**Skip questions** applies to the whole set and sends no drafted answers. If
there is a draft, an inline confirmation offers **Keep answering** or
**Skip questions**. Explicit skip renders “Questions skipped. No answers were
sent.” Stop or session expiration renders “Questions closed. No answers were
sent.” Neither grants permission or invents a choice. Completed replies render
an “Answers sent” summary; chat redirection renders “Replied in chat.”

Structured replies use:

```json
{"revision":1,"action":"answer","answers":[{"id":"view","selected":["A weekly view"]},{"id":"goal","text":"Plan meals for my family"}]}
```

The ordinary chat composer can redirect the entire question set:

```json
{"revision":1,"action":"message","message":"Actually, make a shopping list instead."}
```

Skip uses `{"revision":1,"action":"skip"}`. Replies travel to the waiting tool
through the existing abortable Pi `extension_ui_response`, not a new prompt.
The question-only GET/POST routes remain compatibility adapters; the panel uses
the revision-checked interaction routes.

Written replies and selected suggestions pass through the configured usage-policy
screen, just like direct prompts. Refused replies are removed from live and saved
summaries. Images and selected elements remain untrusted artifact data, with the
same validation as composer attachments; a failed send preserves them for retry.
Questions and answers are safely projected into history, never arbitrary tool
result markup. Background widget generation does not register `ask_user` because
it has no person-facing chat surface.

## Theme choices in the chat

The agent calls `choose_theme()` when the person asks to change or see their
theme. The tool is `model-only` and available only in a bound browser Modify
session; it is absent in background, unbound create and iPhone sessions.
The card renders the canonical Settings themes with the same `themeSwatch`
partial, so its previews follow `themeChoices` and the portable UI styles.
Choosing a theme saves it as the owner's library look; cancellation leaves the
setting unchanged. The browser posts `{"revision":N,"action":"choose","look":"studio"}`
or `{"revision":N,"action":"cancel"}`; selection is a committed decision, so a
failed delivery returns `interaction_delivery_pending` and explicit `reconcile`
re-sends the choice recorded on the live interaction without choosing again. The stored
conversation also keeps the committed choice — and a delivered cancellation —
beside Pi's session bytes as soon as it is made, and gives it a readable History
row when no settled transcript exists yet, so history keeps it even when delivery
fails and Stop ends the turn. It projects as a read-only theme summary. Only the owner can answer the card; the agent
credential cannot set the library theme.

## Artifact state (av-lvi1)

With `HOSTED_ACTIONS=1`, Pi offers `get_state`, `list_actions` and
`call_action` instead of raw mutation tools. The owner approves the current
source and Modify access in Edit. A conflict returns both revisions to the
model with `committed:false` and produces no state-change event. Wait for
a receipt before reporting success. See [hosted actions](hosted-actions.md).

By default the legacy `get_state()`, `set_state(key, value)` and
`delete_state([key])` tools hit the same authenticated `GET/PUT/DELETE
/api/artifacts/:id/state` routes as the edit page's state inspector
(av-hg5f) — no second write path, no store access of its own. Values are
opaque strings and the system prompt tells the model to treat an untouched
value as fixed text to reproduce byte-for-byte, since a value the user didn't
ask to change silently reformatting (JSON key order, spacing, `1.0` vs `1`)
would be a defect the API has no way to catch — it never inspects the string
it's asked to store. A `set_state`/`delete_state` call emits a synthetic
`exhibit_state_changed` event so the chat UI re-renders the preview through
the same htmx fragment swap `exhibit_artifact_saved` drives (below): state is
inlined into the document at render time, so the pane would otherwise stay
stale after an edit.

### Live preview diagnostics (Exh-nyjz)

When someone reports a problem in Modify, `get_diagnostics()` asks the page
that sent the current message for a snapshot. It is model-only, so the check
appears as its own tool call and cannot run inside a `codemode` script.
Only an owner’s live preview keeps a window of up to 20 recent script errors,
unhandled promise rejections and failed resource loads. Network policy
violation reports stay local. Capture starts before the artifact’s scripts,
so a failure on first load can still be diagnosed. Closing or reloading
the frame discards that window. A page includes
pre-conversation failures only when it can confirm that the privacy default
was unchanged since it opened. There is no polling.

The result names the preview version, whether it is current, the frame size,
and failure categories with counts, ages and approximate inline source
locations where available. A script between two HTML rewrites can lose
its location when the renderer cannot map it back to the saved source.
The browser omits exception messages, console output, URLs, stacks and page
content. An empty list means no recent failures were reported. An unavailable
preview or a stale version cannot confirm a fix.

Private mode blocks the read. When the owner changes the artifact’s privacy
default, diagnostics pause until the save finishes and all live conversations
have been notified. When sharing resumes, the page excludes earlier events.
Results already read can remain in conversation history.
See [the API](api.md#live-preview-diagnostics-exh-nyjz).

To exercise this locally with the scripted model, open a failing artifact in
Modify and send “Check preview diagnostics”. Turn Private on and repeat.
The browser test checks the model inputs and can save review screenshots.

```sh
EXHIBIT_REVIEW_DIR=/tmp/exhibit-review/diagnostics \
  go test ./internal/api -run '^TestModifyDiagnosticsBrowser$' -count=1
```

### Private saved data (Exh-uf6a)

The owner can keep an artifact's saved data from agents. While it is private,
every agent credential is refused `/api/artifacts/:id/state`,
`/api/artifacts/:id/actions` and `/api/artifacts/:id/agent-diagnostics`.
Source, widget and versions are unaffected, so an agent can still change
the code. The artifact itself and the owner's own pages still read and write
their data as before.

Two controls decide it, and the API enforces both in one place
(`serveAgentGrant`, after the route policy):

- **The artifact's default**, `agent_state_private`, set in Edit under
  Permissions → Agents. It applies to every credential that has no conversation
  choice: MCP grants, widget/home-widget/theme jobs and native-app sessions.
  A conversation continued from the native app, which has no toggle, follows
  the default there even if Modify made a choice; its saves keep that choice
  for when Modify continues it again. While the app's process is live, a
  browser cannot take it over, by continuing the conversation or through a
  saved link's session routes (409), just as the app cannot take over Modify's.
  A page whose conversation the app now runs treats the 409 as the end of its
  session and stops reconnecting, and Activity links such a run to the
  artifact rather than to a conversation a browser cannot open.
- **The Modify conversation's choice**, the Private toggle in the pill. It overrides the
  default in either direction for that session. It changes in one way only,
  `PUT /api/agent/sessions/:id/privacy?stream_id=…`, which applies at once (a
  running turn's next state read is refused) and is under
  `/api/agent/sessions`, out of every agent credential's reach. It must name
  the process as well as the conversation, so a change meant for a process that
  ended never lands on the one that continued it. A press with no conversation
  yet starts one first, as sending would. From the moment a press is sent the
  page keeps its conversation like one that has had a prompt: the address names
  it, so a reload comes back to it rather than closing it, since the change may
  land before its answer does. An untouched toggle changes nothing, so the conversation follows the
  artifact's current default, and changing that default in Edit tells the pages
  of every live conversation that follows it.

  Prompts never carry the choice, but each says what the toggle meant when the
  person sent it — what it showed, or what it was changing to — as
  `expect_private_state`. The server refuses a prompt whose conversation is held
  to anything else with `409 privacy_changed` and the privacy it is held to,
  and the page keeps the message, says why and updates the toggle. So a change
  that failed, a change the page had not heard of, or a default that moved
  never starts a turn under access the person did not see. The page also waits
  for a change on its way before sending, and keeps the message if Stop is
  pressed meanwhile or while the conversation is still starting. The server
  checks at the moment the prompt is written to the agent
  (`Session.PromptHeldTo`, reading the conversation's choice or the artifact's
  current setting then), so a change that lands while the prompt waits —
  including a new default — refuses it too. A press cannot land between that
  check and the write: `SetStatePrivate` waits for the write. A change after that moment is the
  person's newer choice, and applies to the turn's next request.

  The server writes the choice to the conversation's record
  (`agent_transcripts.state_private`, NULL when it made none) and then to the
  session's grant (`agentscope.Grant`), both under the session's persistence gate,
  so a choice that could not be kept is not made, a transcript save cannot
  write back an older one, and continuing the conversation later holds it to
  the same choice. A conversation whose process has ended cannot be changed:
  what continues it reads the record.

  The toggle shows only what the server reports, never an unconfirmed press:
  session starts (a prepared one included, before anything is sent), tickets
  and the change's own answer carry `private_state`
  with a `privacy_revision`, and every page attached to the conversation hears
  an `exhibit_privacy` event with both. Every stream opens with one, read after
  the page subscribed, so whatever it missed — a gap, a replaced prefix, a
  change made before it attached — the toggle starts from the truth and later
  changes arrive with higher revisions. A page ignores a report older than the
  one it shows, so replies and events arriving in any order, from any tab,
  settle on the latest. While a change is on its way the toggle is busy and shows
  the setting it is changing from. A change the server has not answered in ten
  seconds, or answered with a 5xx a proxy may send after the change was made,
  is treated as unknown, and the page asks what holds
  (`GET …/privacy?stream_id=…`) rather than guess, since it may have landed.
  If the change was refused, or the server reports it did not land, the
  conversation says so; if the page cannot find out, it says the toggle may be
  out of date until it hears from the conversation again. A press made with no
  conversation carries over to the one it starts, and one made in a
  conversation the page then leaves is forgotten. Moving to another
  conversation, or to none, starts over from what that conversation reports,
  or the artifact's default.

While private, `modify-privacy.js` sets `data-private="true"` on `#modify-mode`,
from the same server-confirmed state as the toggle. The stylesheet and the edge
light key off it: the bar, light, grabber and conversation turn violet, the
toggle gains the word "Private", and the conversation says what is kept from the
agent. While the page waits for a live conversation it is attaching to, the toggle is
busy and nothing looks private. Nor does it after a change whose outcome could
not be learned: the look is neutral until the next report, a press asks for
private, and a message sent meanwhile expects private, so the server refuses it
otherwise. The first time a person turns it on in a browser, a dialog explains what
is and is not covered (remembered in `localStorage`); "How it works" in the
conversation opens it again.

The refusal is a 403 with `code: "agent_state_private"`. The Pi extension and
the MCP server turn it into one plain instruction: the data is private, nothing
was read or changed, work from the source, don't retry unless the person says
it is off. MCP passes it on as that text, never as an action result to act on.

Not covered: text the person sends themselves. Marked elements, snippets and
screenshots in a prompt are what they chose to share, and may show data. Nor
is what an agent read before the data was made private: it stays in the
conversation's history, including after a resume.

## Widgets (av-fafu)

`set_widget(body)` saves the artifact's gallery tile — the small informative
document its library card renders (`widgets.md`). The system prompt carries the
tile's whole contract (reads the artifact's state synchronously, cannot write
it, never interactive, one fact large, ~272×132 fluid, always an empty state,
static-with-no-script for a stateless tool), so the agent builds one by default
and a tool arrives in the library with a face.

A widget save emits `exhibit_widget_saved` rather than reusing
`exhibit_artifact_saved`: the artifact body didn't change, only the tile beside
it, and the event carries the origins the *artifact's* allowlist doesn't cover
— already blocked at render, so the chat says so plainly instead of offering an
approval that isn't pending. Both events re-fetch the same preview fragment, and
the pane renders the tile so the default one is visible too — that being what
"no widget yet" looks like.

### One-shot sessions (the edit page's Generate button)

`POST /api/artifacts/:id/widget/generate` runs the agent as a *function* rather
than a chat: it creates a session with `CreateOpts.WidgetOnly`, sends one fixed
server-side prompt, and returns the session id. The caller subscribes to the
same SSE route the chat uses and waits for `exhibit_widget_saved`, so the whole
feature adds a route and no streaming machinery.

`WidgetOnly` exists because the ordinary modify-an-artifact scoping tells the
model to save with `write_artifact` — exactly what a generate-the-tile session
must never do. The two are mutually exclusive branches of `modePrompt`
(`internal/agent/prompt.go`) for that reason, and `internal/mockllm` plays the
widget branch so the path is covered end to end. Note the button's route is
*not* reachable by an agent credential: a session cannot start another session.

## BYO API key (encrypted at rest)

- Setup lives on **Settings → Agent** (`/settings#agent`, Exh-mwgn): provider,
  model, thinking level and key in one form. The agent window renders none of
  it; a missing key there is a message linking to that section.
- The agent window does not keep its boot-time answer for the life of the page.
  It re-reads the key status on `pageshow` and when the tab becomes visible
  again, so an owner who set the key up in Settings — in this tab or another
  one — does not have to reload to send. A change that arrives this way discards
  a session the page had prepared under the old settings; a conversation already
  on screen keeps the key it was started with and notes that the change applies
  to new ones.
- `PUT/GET/DELETE /api/agent/key` — one configured provider key per owner
  (`agent_keys` table). The key crosses the wire once on PUT, is sealed with
  AES-256-GCM (`internal/secrets`) under the server secret (`EXHIBIT_SECRET`
  env, else a generated `data/secret.key`), and is never returned — GET yields
  only `sk-…1234`-style hints.
- The same section saves an optional per-owner `thinking_level` with the key.
  Empty means **Use server default**: `AGENT_THINKING_LEVEL`, or `medium`
  when unset. An explicit level overrides that baseline in BYOK mode. A
  settings save can keep the masked API key; omitting `thinking_level` from
  PUT keeps the saved preference, while an explicit empty string clears it.
  Hosted/platform sessions ignore personal levels and use the baseline only.
  The resolved level is passed with `--thinking` for new and resumed sessions
  and widget generation, so saved conversations cannot restore an old level
  over the current setting. Pi adjusts it to the selected model's support.
- At session spawn the key is decrypted and handed to the pi subprocess via a
  provider-specific env var (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`,
  `GEMINI_API_KEY`, `OPENCODE_API_KEY`, …) — never argv, never page JS. The
  subprocess env is built minimal from scratch so server credentials cannot
  leak into sessions, and `HOME` is pinned to the session workdir so pi cannot
  read the operator's `~/.pi/agent/auth.json` — a stored login there would
  otherwise take precedence over the BYO key and silently bill the operator's
  account.

The same env carries the exhibit-side contract, and nothing broader than the
session needs:

| Var | Value |
|-----|-------|
| `EXHIBIT_API_URL` | app origin the tools call back into |
| `EXHIBIT_TOKEN` | the session's **scoped** credential — not the service token |
| `EXHIBIT_ARTIFACT_ID` | the session's artifact (empty in create mode) |
| `EXHIBIT_SELECTION_FILE` | where `get_selection` reads the elements the user picked |
| `EXHIBIT_MODIFY` | `1` only for browser conversations started on an existing artifact |
| `EXHIBIT_TIME_ZONE_FILE` | where `get_current_time` reads the IANA time zone the person's browser last reported |
| `EXHIBIT_SESSION_ID` | this session's id |
| `EXHIBIT_MAX_BODY_BYTES` | the API's request body limit (`MAX_REQUEST_BODY_BYTES`). Every tool's write checks against it before sending, so an oversized write fails with a message the model can act on instead of an upload the API refuses (av-ombn) |

Supported providers: Anthropic, OpenAI, Google Gemini, OpenRouter, OpenCode
Go, plus `exhibit-mock` when `MOCK_LLM_URL` is set.

## Platform mode: the instance supplies the key (av-siqf)

BYOK above is the self-hosted path and the default. Setting `AGENT_API_KEY`
(with `AGENT_PROVIDER`, and optionally `AGENT_MODEL`) puts the instance in
**platform mode**: every session runs on that one credential. It exists for a
hosted deployment, where asking someone to open a provider account and paste a
key before they can use the headline feature is the step that loses them.

One variable chooses between two modes; a per-owner key does not take
precedence over an instance-wide fallback. That shape reads like the flexible
one and is worse in both directions — it silently mixes billing models, and it
leaves a key field on a surface whose whole point is that nobody needs one.

**Platform mode reports nothing: not the key, not the provider, not the
model.** Someone using AI to build a tool does not need to know what is under
the hood, and naming it invents a decision they cannot act on; anyone who wants
that control self-hosts, where BYOK gives it to them in full. Concretely:

- `agentSessionOpts` (`internal/api/agent.go`) resolves the platform key and
  never reads `agent_keys` — an owner's stored key is neither read nor deleted,
  so turning the variable off restores their BYOK session with that key intact.
- `GET`/`PUT`/`DELETE /api/agent/key` all `404`: the resource does not exist.
- Settings renders no Agent section, and the conversation renders no setup
  link, key button, provider `<select>` or model input — absent, not disabled.
- Pi's own identifiers are stripped from the event stream, and a stored
  conversation is served only as a projection that carries none (below).
- Availability is a separate, unchanged signal: a missing `pi` binary still
  disables the surface in either mode.

### What Pi emits, and what is filtered

Every assistant message Pi emits carries the model's identity, and one of this
service's publishing seams passes Pi's protocol through verbatim — the SSE
broadcast. (A stored conversation holds the same fields, but is served only as
a projection that names fields explicitly; see Conversations below.) Captured
from a real
`pi --mode rpc` turn (Pi 0.87.1; a historical capture):

```json
{"type":"turn_end","message":{"role":"assistant","content":[…],
 "api":"openai-completions","provider":"anthropic","model":"claude-sonnet-4-5",
 "usage":{…},"stopReason":"toolUse"}}
```

It appears on `message_start`, `message_end`, `turn_end` and `agent_end`. So
"the UI names no model" would have been a claim about one page while the
network tab said otherwise. In platform mode `internal/agent/redact.go` strips
`api`/`provider`/`model`/`responseModel` from Pi's **message envelopes** —
objects carrying a `role` — and removes the structured system prompt's
`sections.model` entry (Pi 1.9.1+), which otherwise names the provider and
model; a `model` field inside artifact data or a tool argument is left alone.
BYOK is unfiltered: there the identifiers describe a key the caller typed.

The `usage` block beside them (token counts and cost) is deliberately kept: it
names no model, and it is what metering reads (av-2yws, below).

### Token metering (av-2yws)

Every session's spend lands in the `agent_usage` ledger as rows arrive — one
row per recorded usage event, carrying the owner, session, provider, model,
input/output/cache-read/cache-write tokens separately, a cost estimate, and
two tags: **who pays** (`platform` for the instance's credential and guardrail
screening, `user` for a BYO-key session) and **what spent it** (`model`,
`tool`, `compaction`, `guardrail`). Per-session rows aggregate to per-owner
totals over a period; the reverse is not recoverable, so the rows are fine
grained on purpose.

What the rows come from, and when Pi reports it:

- **Assistant messages** — `message_end` carries the message's authoritative
  `usage`; `message_update` carries the same numbers cumulatively *during*
  the response (possibly zero until completion). Recorded as `model` spend.
- **Tool-reported usage** — rolled into toolResult messages (nested tool
  calls fold into their caller), recorded as `tool` spend. Usage sources that
  emit no event at all (Pi's cache warmer, anything else counted only in the
  totals) are caught at every settle: the session reconciles against
  `get_session_stats` — Pi's own cumulative total — and records the gap, so
  the ledger's sum equals Pi's total.
- **Compaction** — `compaction_end` carries the summary call's `usage`.
- **Guardrail screening** (av-gust) — *not* reported by Pi at all: model
  calls made inside hooks appear in no event and in no session total. When
  the guard's signal reaches Go it records the spend tagged `guardrail`.

Attribution survives aborts, idle-reap kills, and mid-turn deaths: rows land
as usage arrives, and whatever a killed response had reported so far is
flushed when the process exits. That is the point — those are the sessions
that spent money and produced nothing. Rows survive account deletion; the
money was spent either way. What is *not* metered is anything Pi itself does
not report (a provider that never returns usage for a failed request is
invisible here too).

**This is not a bill.** Tokens are the meter and are exact. The cost column is
Pi's own price-table estimate of what the spend cost — good enough to bound
spend and attribute rough cost, never shown to a user as an amount owed, and
zero for a model Pi has no price for (the tokens still say what happened).
The mapping from tokens to anything a user is sold is pricing's problem, and
pricing changes without a migration.

### The spend cap (av-99f4)

Layered ceilings over platform-paid spend, each failing differently:

| Env | Ceiling |
|-----|---------|
| `AGENT_SPEND_CAP_OWNER_CENTS` | per-owner budget, calendar month (UTC) — the product-level limit a plan will map onto (av-2p8z) |
| `AGENT_SPEND_CAP_SESSION_CENTS` | one conversation's lifetime — catches a loop without waiting for the month to drain |
| `AGENT_SPEND_CAP_INSTANCE_CENTS` | the operator's total exposure, guardrail screening included, calendar month — the backstop; logged loudly when reached |
| `AGENT_SPEND_CAP_TURN_SECONDS` | wall-clock per turn — the fallback that bounds one pathological response without needing token counts |

With none of them set, nothing is enforced and behaviour is exactly what it
was before this existed. But a platform credential (`AGENT_API_KEY`) with no
cap at all **fails at startup** — absence of the feature is unlimited,
absence of a limit the feature requires is a refusal to boot. A BYO-key
session is never limited by the operator's defaults on any instance: it
spends its owner's own tokens. Guardrail spend is the operator's money even
there; it counts against the instance ceiling only.

Enforcement is **between runs** (the product decision of 2026-09-30:
sessions finish). Before a session spawns, and before every prompt of a
running one, the limits are asked; a refusal is one canned message naming the
limit and when it resets, and the run in flight is never interrupted — it
runs to settle, and the next prompt is the one refused. Two hard stops remain
as failure backstops: the instance ceiling (the operator's money running out
cannot wait for anybody's turn) and `AGENT_SPEND_CAP_TURN_SECONDS`. A
stopped run leaves the artifact on its last successful save and its
transcript intact: stopping is recoverable in a way silently continuing is
not. Enforcement is local sums over local rows and local config — it holds
with every external service unreachable.

**The bound, stated rather than implied: at most one full run per open
session spends past the budget, so at most ten runs — one per session a
single owner can hold.** A run is one prompt through settle, including every
tool call inside it. Nothing enforces inside a run (and `before_provider_request`
could not anyway: it can rewrite a request but not cancel one), so the
`AGENT_SPEND_CAP_TURN_SECONDS` ceiling is the belt for the one case token
counts cannot see: a response whose provider reports usage only when it
ends, or one that simply never ends.

## Usage-policy guardrail (av-gust)

An operator who sets `GUARDRAIL_*` gets every user message screened for
usage-policy violations before the agent model sees it. It protects the
instance's provider account in platform mode, where a provider that sees
repeated violations can suspend the key every session runs on. It is not a
topic filter: off-topic use is allowed. Nor is it a spend control: what each
screen costs is recorded in the ledger tagged `guardrail` (below), and the
limits over it are the spend cap's (av-99f4, above).

- **A second Pi extension.** `internal/agent/ext/guard.ts` is embedded and
  materialized beside `exhibit.ts`, and loaded with its own `-e` only when a
  guardrail is configured. It imports nothing from `exhibit.ts`, and its whole
  contract is `EXHIBIT_GUARD_*` in the sidecar's environment, so it could leave
  this repository as a Pi package.
- **Its own model and key.** The key travels as a per-request `apiKey` option,
  which takes precedence over Pi's own credential lookup, so the guardrail and
  the agent can use the same vendor without sharing a key. The model resolves
  from Pi's catalog: a classifier model is asked one `bool` question through
  `modelRegistry.classify()` and blocks at p ≥ 0.5; anything else is a chat
  model asked to answer ALLOW or BLOCK, with the message JSON-encoded as data.
- **Pi's `input` hook.** The handler screens the text before the model runs. A
  block returns `handled`: no turn starts, the agent model is never called,
  and the message never enters its context, so a blocked persona prompt cannot
  prime later turns.
- **The user's words only.** A prompt carries the user's own words and nothing
  else: stored artifact source reaches the model as a tool result, never in the
  message (av-5s7g), so the whole message is what the screen judges and the
  agent and the screen see the same words. (`guard.ts` still accepts an
  optional `EXHIBIT_GUARD_DATA_FENCE` for a host that does attach data to a
  message; this one leaves it unset.)
- **The host owns the reply.** The extension signals a block with one
  `ctx.ui.notify` whose message starts `exhibit_guard:`. `Session.handleLine`
  swallows that line, logs its detail, and broadcasts `exhibit_guard_blocked`
  carrying `agent.GuardrailBlockedReply`. No extension or model text reaches
  the user on a block. The chat renders it as a system message; the edit
  page's Generate button reports it as a failure.
- **Every screen reports what it spent.** Pi meters nothing an extension
  hook spends, so after each screen that got a model answer (allowed,
  blocked, or unparseable) the extension sends `exhibit_guard:usage` with
  `{provider, model, usage}` in Pi's usage shape. `handleGuardSignal` matches
  the word after the prefix exactly: only `blocked` and `error` are refusals,
  and a usage report is swallowed and handed to `noteGuardUsage`. It is
  operator spend even in a BYO-key session, since the guardrail always runs
  on the instance's key.
- **Fail closed.** A screen that errors, times out (15 s), or answers anything
  unparseable blocks with the same reply, so the reply is no oracle for
  probing whether the screen is up.

Not screened: images, the agent's replies, and what it saves. Pi is pinned in
the Dockerfile because all of this depends on the `input` hook's `handled`
behaving as it does in the pinned version.

## The agent's clock (Exh-yv8y)

The model has no idea what day it is, so "log a run today" would be a guess.
The date is not put in the system prompt, which is static and would be stale
in a conversation picked back up later, and it is not added to every message,
which would leave a trail of old timestamps in the history. Instead the model
calls `get_current_time` when a request involves a date or time relative to
now, and the system prompt says it has no other clock.

The instant comes from the Pi subprocess's own clock. The time zone comes from
the person's browser: the page sends `time_zone` with each prompt, the server
checks it is shaped like an IANA name (it is repeated to the model, so it must
not be able to carry a sentence) and writes it to `EXHIBIT_TIME_ZONE_FILE`. A
prompt without one keeps the last zone. With no zone, or one the runtime does
not know, the tool answers in UTC and says the zone is unknown. The browser's
zone is also the one the artifact reads its own dates in, so a date the agent
saves is the date the tool shows.

## Sessions, streaming, transcripts

- `POST /api/agent/sessions` (optional `artifact_id` scopes the session to an
  existing artifact for modify mode; source preparation uses the same read as `get_artifact`),
  `POST …/prompt` (`message` + optional base64 `images` + optional
  `snippets`, the element descriptors the model reads with `get_selection`, + optional
  `time_zone`, the browser's IANA zone, which `get_current_time` answers in),
  `POST …/abort`, `DELETE …`.
- `GET /api/agent/sessions/:id/events` — SSE. EventSource can't set headers, so
  this one route resolves its own credential, and which one depends on the
  instance. On one with an identity provider it is the **session cookie** the
  browser attaches to a same-origin stream on its own, since such a page is
  deliberately handed no token to pass (`security.md` §1.5). On a single-user
  instance, whose page *does* hold the static token, it is a **session SSE
  ticket** (`?ticket=`) rather than that token (av-rgp1): a token in a URL
  would be copied into the debug request log, the operator's proxy access log,
  and browser history, and the service token is the whole library. A ticket is
  a random value bound to one session, single-use, and valid for 30 seconds —
  minted by `POST /api/agent/sessions` (returned as `sse_ticket` beside the
  id), `POST /api/artifacts/:id/widget/generate`, or
  `POST /api/agent/sessions/:id/ticket`, all of them ordinary
  header-authenticated requests. Either credential resolves the same Principal
  an API-group request would carry, so this route applies the same owner
  authorization check as every other session route. Because a ticket is spent
  on connect, the conversation drives its own reconnect (mint, then reconnect,
  with backoff) instead of relying on EventSource's automatic retry.
  Session creation and ticket responses include a process-specific `stream_id`.
  The page sends this ID and its last processed SSE `id:` as `since` on
  the ticket and stream requests. The server uses earlier retained deltas
  to restore an open Markdown block and sends only newer transcript events.
  A new attachment (History's live session response, or a ticket request
  without `since` from an Activity link or a reload) receives `transcript_html` and
  `transcript_since` from the same snapshot, and `running`, whether a turn is
  in progress as of that snapshot. Install the HTML and open the
  stream with that value as `since` and the response's `stream_id`.
  With full replay available, the prefix is what the process started with
  and its cursor is zero, preserving live-only notes from replay. Once
  replay trims the opening events, the prefix includes the most recent
  durable settlement with a known boundary. At settlement the Pi extension
  announces the exact byte length of its session file. The server saves only
  that prefix and publishes its projected rows and the settlement's SSE
  sequence together after the save succeeds. Only the latest such projection
  is retained alongside the starting transcript, each bounded by the session
  file limit.
  If retention has run past the supplied cursor, the stream emits
  `exhibit_stream_gap` before the suffix. This includes a new attachment
  whose in-flight updates have already expired. The gap warns about missing
  live updates and leaves the installed transcript prefix and tool rows in
  place, so a retained tool completion can update its existing row. An
  existing page reconnects from its own cursor without installing new
  transcript HTML, preserving local echo.
  A fresh attachment asks for its prefix to be confirmed: until it has applied
  an event of its own it sends `attach=1`, and any applied event ends that
  state. The ticket response and the stream are two requests, so the session
  can move between them — a turn settles, and retention passes the ticket's
  cursor. The server therefore decides the boundary when the stream is opened,
  under the same lock that captures `oldest`: if the replay can no longer
  bridge from `since` and a settlement has advanced past it, the stream first
  sends `exhibit_attachment` with that settlement's rows, with `id:` set to its
  sequence and `since` taken from it. The page swaps those rows in at the top
  of the transcript, keeping anything it added after them, and applies no
  event at or below the new cursor. If the settlement does not cover the whole
  hole, the gap notice still follows it.
  An agent session's own scoped credential is accepted by neither: it is not a
  page credential.

- `internal/agent` tracks streaming state (prompts sent mid-stream become Pi
  steering messages), keeps an event backlog for late subscribers, and reaps
  idle sessions. On every settled turn it keeps the conversation (below).
  Stdout records are limited to 8 MiB including their terminator; oversized
  records are discarded through the next newline with a warning, then reading
  resumes. Replay retains at most 4096 events and 16 MiB. Each session accepts
  at most four SSE subscribers; each has a queue with the same count and byte
  limits and at most one 8 MiB event in delivery. Slow subscribers lose their
  oldest queued events. Unsubscribing releases the queue, and session shutdown
  drains queued events before closing the stream. Excess subscriptions close
  immediately. These limits bound event retention, not the subprocess's own
  memory or the total number of subprocesses.
- Agent prompt validation runs before any subprocess write: messages are at
  most 256 KiB, with at most eight PNG, JPEG, GIF, or WebP attachments. Each
  image is valid base64, matches its declared MIME type (PNG if omitted), and
  decodes to at most 5 MiB; combined decoded images are limited to 16 MiB.
  Invalid prompts return 400 with an explanation. The service-wide request
  body limit still applies independently.
- An owner holds at most **10 agent processes**, and the instance at most
  **32**, including processes starting or stopping. Capacity is reserved
  atomically before startup and returned after the process is reaped; failed
  startup also returns its reservation. At capacity the caller's oldest idle
  process is evicted and reaped before its slot is reused. Busy processes and
  other owners' processes are not evicted. If no slot can be reclaimed, the
  request returns 429 with a readable message. Widget generation counts too.
  Sending or continuing a conversation this page owns records its
  `saved_session` in the artifact page's address (Exh-f6ok). A fresh reload
  attaches to the matching live session through the same ticket path as an
  Activity link: the reloaded page watches the turn it left running, answers
  its questions, and takes the conversation back once no turn is running, so
  the next message goes to the same process. "Running" comes from the
  attachment itself: a response carrying `transcript_html` also says
  `running`, read under the same lock as the prefix, because the replay after
  it may no longer hold the running turn's start. The page then counts the
  turn as running until it sees `agent_settled`, and after an
  `exhibit_stream_gap` it assumes a turn may be running until the next settle,
  so a reloaded page never sends into a turn as a steer. After the process exits, the
  address reads as that conversation's stored transcript instead.
  A non-persisted `pagehide` discards unused preparation and leaves a
  recorded session to the existing turn, idle, and capacity limits; a session
  nothing was sent into is still closed. When `pagehide.persisted` is true,
  both an owning page and an Activity observer detach only their event
  stream. A persisted `pageshow` requests a fresh ticket and continues from
  the retained cursor.
- Reading a conversation for persistence consumes at most 64 MiB plus one
  overflow byte. Files beyond that ceiling are refused even if their final
  entry is unfinished; within the ceiling, only complete lines are kept.
- When a save-tool call succeeds, the session emits a synthetic
  `exhibit_artifact_saved` event. A committed action or legacy state write emits the
  analogous `exhibit_state_changed` event, and `set_widget`/`edit_widget` the
  `exhibit_widget_saved` one. All three name the session's own artifact, read
  from the credential's scope rather than from the tool result. The artifact
  page uses any of them to refresh its live frame (see below).

## Conversations (av-y7td)

A conversation is kept as Pi itself records it. Each session is spawned with
`--session <workDir>/session.jsonl`, so Pi appends its own session file — every
entry, in order, compacted or not — and on every `agent_settled` the service
reads that file back and stores it in the conversation's `agent_transcripts`
row (`internal/agent` `persistTranscript`). Pi's session file is the one format
`pi --session` starts from, so keeping it is what makes a conversation
resumable; it is stored as it is rather than translated into anything of ours.

The row also records which version of the artifact the conversation was last
working against — the artifact's head version when the file was stored, read in
the same statement (`store.SaveTranscript`) — and a title, the first prompt
shortened. Storing is an upsert per (artifact, session), so a conversation is
one record that grows; a conversation that outgrows 64 MiB (each read of the
artifact is a full copy in the file) stops being kept rather than growing the
database without limit, and the live session carries on.

What leaves the server is a **projection**, never the file. A session file holds
the system prompt, every tool result in full, the model's reasoning and the
provider and model that answered. `agent.Messages` builds what a person saw —
what they said, what the assistant said, which tools it used — from named
fields, so a field Pi adds later is not published by default and platform mode's
unreported model stays unreported. Tool labels match the live chat's.

- `GET /api/artifacts/:id/transcripts` — the conversations, newest first, as
  summaries (`session_id`, `title`, `version_seq`, `resumable`, `updated_at`)
  with the artifact's `head_seq` beside them.
- `GET /api/artifacts/:id/transcripts/:sessionID` — one, with its `messages`.
- Both are owner-only, answer another owner's artifact as an empty list / a
  404, and are absent from `agentSubResources`: an agent session cannot read
  the conversations before it.

Conversations kept before this existed hold a message dump and no file. They
list and read like the rest (`resumable: false`, `version_seq: 0`) and can only
be read.

**Every session runs from `/`.** A session file's header records the directory it
ran in, and Pi refuses to resume a file whose directory is gone ("Stored session
working directory does not exist") — which a per-session directory never survives,
because it is removed when the session ends. A session has no use for a working
directory of its own: no built-in tools, no context files. Its scratch directory
(`HOME`, the session file, `selection.json`) is a different thing, and is deleted
once the process has exited, everything it printed has been read, and the last
settled turn is stored. The conversation's home is the database; a copy left on
disk would outlive the account that owned it.

### Resuming a conversation (av-b4yh)

`POST /api/agent/sessions` with `{"artifact_id", "resume_session_id"}` starts a
session from a stored conversation instead of a blank one.

- The manager writes the stored session file into the new session's scratch
  directory and spawns Pi with the same `--session` flag, so Pi has the
  conversation exactly as it was at its last settled turn (a turn that was still
  running when the last session ended never finished, and is not continued).
- The session **keeps the conversation's identity**: same id, so the same
  `agent_transcripts` row keeps growing and the versions it writes carry the same
  `session_id`; the title is kept rather than rederived.
- Its **spend stays one conversation's**. The usage ledger and the session
  ceiling (av-2yws, av-99f4) count by session id, so a resumed conversation goes
  on against the same total — resuming is no way to reset a ceiling — and the new
  process starts its tally of what is recorded from the ledger's own. Pi's totals
  count the whole conversation, and every settle reconciles the ledger against
  them; starting that tally from zero would make the first settle record the
  earlier turns a second time.
- The system prompt is the *current* one. Pi sends the prompt it was spawned
  with, not the copy in the file — measured, not assumed — so an instruction
  improved since is in force and nothing stale is replayed beside it. Pi also
  takes `--provider`/`--model` from the command line over the file's recorded
  model, so an owner who has switched keys resumes on the new one.
- The first prompt after a resume carries one fixed sentence (`resumedNotice`):
  the artifact may have changed since the agent last read it. Use this prompt's
  freshly prepared tool result, or call `get_artifact` if preparation was unavailable. It is sent whether or not the artifact was rolled
  back, because either way what the model remembers of it may be stale. A prompt
  the usage-policy guardrail refuses never reaches the model, so the sentence
  waits for the first prompt that does.
- A conversation that is still running is continued by **attaching** to it
  (200, with a fresh SSE ticket) — a second process on one conversation would be
  two writers of one record. Losing a race for the same conversation is a 409.
  A closing conversation also returns 409 until its final settled turn has
  been stored. The manager reserves the conversation before loading its saved
  file and usage baseline, so a resume cannot overwrite that final turn with
  an earlier snapshot. Closing sessions no longer occupy a live-session slot.
- Refusals: no `artifact_id` is a 400; a conversation that is not the owner's, or
  is not there, is a 404 (the same answer for both); a conversation kept before
  session files existed is a 409 — it can be read and not continued.

**Restoring is the page's decision, not the endpoint's.** Resuming never changes
the artifact. The conversation puts the choice to the person (below), then
starts the session, then — only if they chose to roll back — calls the ordinary
`POST /api/artifacts/:id/versions/:seq/restore`. The session starts first so a
refusal (no key, no agent) costs nothing: nothing has been rolled back yet.

Replaying a stored conversation into a new session is safe for the reason the
tool-result boundary exists (`security.md` §5.2): the file holds what Pi
recorded, in the roles it recorded them — what the artifact said is a tool
result and stays one. Nothing a model can call writes it: the manager stores it,
Pi alone writes it, and the session's scoped credential cannot reach the route
(`Exh-v6v4` carries the note on keeping it that way).

## The conversation on the artifact page

The agent's UI is the conversation on an artifact's own page
(`designs/modify-mode.md`), not a page of its own. `GET /agent` still exists as a
redirect (`internal/api/agent_redirect.go`, Exh-xj41): bare, it sends a visitor
to `/new`, where a build starts; naming an artifact, it redirects to
`/artifacts/:id` with at most one conversation parameter. The canonical
addresses are

- `/artifacts/:id?modify=1&conversation=<session>` — read a saved conversation,
- `/artifacts/:id?modify=1&live=<session>` — watch one that is running,
- `/artifacts/:id?saved_session=<session>` — the address a page records for a
  conversation it is sending into, so a reload takes it back (Exh-f6ok, below).

Activity links to exactly those, `agent_redirect.go` translates the old
`/agent?artifact=…&live|conversation|saved_session=…` onto them, and a
conversation link is a link to *read*: opening one starts nothing. The redirect
carries no authority — any id it names is checked again by the artifact page —
and a malformed segment is refused rather than repaired.

The page's entry is read once, from the URL, by `modify-shell-controller.js`:
it parses the query, deletes the transient `modify`/`build` flags, and hands the
one decision to the shell, the history panel, the session or the build handoff.
Reading and watching enter with `prepare: false`, so they never start the
bounded session preparation that writing does.

### Build admission

A build starts on `/new`: the form's title and description are posted with a
placeholder artifact body (`POST /api/artifacts`), and the tab then navigates to
`/artifacts/:id?modify=1&build=1` with the brief in `sessionStorage`
(`exhibit:modify-build-brief`), never in the URL. The artifact exists before the
agent does, so a failure, a question or the first turn all have a durable page,
and a build that never runs leaves an ordinary artifact with an ordinary Delete.
The placeholder consumes the record only when it matches the artifact, and only
once: it is removed before the prompt is sent, so a reload cannot repeat it. The
first prompt names the artifact and asks the agent to replace the placeholder
with a complete self-contained HTML artifact using `write_artifact` on the
current artifact. Refusal, a missing key and an ambiguous create each keep the
brief visible rather than losing it, and an instance with no Pi disables Build
while both import modes stay usable.

### Setup lives in Settings

Key, provider, model and thinking level are account settings
(`/settings#agent`, Exh-mwgn). Nothing in the conversation renders a key dialog:
when a session cannot start for want of a key, the panel says so and links to
Settings, and the draft stays where it is. In platform mode the instance
supplies the credential, so there is nothing to set up and the page says nothing
about keys at all.

### A new conversation is the default

Opening the artifact page starts nothing and continues nothing, whatever has
been kept. Deliberate typing can prepare a fresh session; Send claims it or
starts one (`POST /api/agent/sessions` with the artifact and no
`resume_session_id`), and the model is handed none of the earlier conversations
and none of the "artifact may have changed" sentence, because there is nothing
it remembers that could be stale. The same holds when a session ends under the
page (idle, or the server restarted): the next message starts a new one rather
than quietly bringing the old one back. A conversation is continued from History
alone; reading one there starts nothing.

### History

History is a button floating at the top left of the conversation, on phones as well as desktops. The
panel's scroll area switches between the current conversation, a list of the
conversations kept with this artifact (each with its title, when it last ran,
and the version it was last working against — "Based on v4 · current" while the
artifact is still at it), and one of them read-only, in the same bubbles and tool
chips the live conversation draws. Both views are server-rendered fragments
(`/partials/agent-history`, `/partials/agent-transcript`) swapped in by htmx;
`modify-history.js` opens and closes the views and runs the one thing a fragment
cannot, which is continuing a conversation. The current conversation, the queue
and the draft stay in memory while History is open. A pending question takes
priority and brings the current conversation forward.

### Continuing

Under a stored transcript is a card that is the whole decision. If the artifact
is still at the version the conversation was last working against, it is one
button, *Continue this conversation*. If it has moved on, the card says which
version the conversation was working against and which the artifact is at, and
offers:

- **Preview vN** — opens that version in the shared version viewer, running and
  with the data it had, under a bar saying it is a preview and that nothing done
  in it is saved. It is how a person confirms what restoring would put back, and
  it changes nothing: nothing done in the preview is carried into the restore.
- **Restore vN and continue** — the primary button. It starts the conversation
  first and restores second, so a refusal (no key, no agent) leaves the artifact
  alone; the restore puts the code and saved data back as vN left them, recorded
  as a new version, and the live frame follows through the Modify preview
  adapter. The card states this beside the button; nothing changes before the
  click.
- **Continue with current version** — the escape, a plain secondary button and
  never the primary one. The artifact is left as it is, and the agent re-reads it
  before changing anything.
- **Cancel** — back to the list.

A conversation that cannot be continued — kept before session files existed, or
on an instance with no agent — shows a note where the card would be, not a
missing button. Nothing switches while a turn is running, and a head that moved
between showing the card and pressing the button reports **Artifact changed
elsewhere** instead of restoring something the person did not choose.

### Watching a running conversation

A `live` link attaches to an existing session. The page requests a fresh
stream ticket with `POST /api/agent/sessions/:id/ticket`. The detail handler
exposes the id as
`data-modify-live-session` only after `Manager.Get(owner, id)` and an exact
`ArtifactID()` match, so a URL alone never makes a session live. An observer
renders the stream read-only — no prompt, no queue, no Stop — but questions are
theirs to answer, because answering a question is not sending a prompt. Leaving,
losing the stream or timing out deletes nothing: the run belongs to the tab that
started it. Reconnects resume from the stream cursor and append updates to the
displayed transcript. An expired or unknown live id falls back to the saved
transcript with the same id.

### Message actions

Each agent text bubble has an always-visible row of icons starting with **Copy**.
Action labels appear on hover or keyboard focus without shifting the other
buttons. Copy preserves the exact text, including line breaks and Markdown, with
a short success status or an actionable error; the Clipboard API is preferred,
and HTTP deployments fall back to a temporary selection and
`execCommand('copy')`, restoring focus and the previous selection afterwards.

The `agentMessage` template partial owns the bubble, content slot and action row.
A stored transcript renders it directly; live text clones the same
server-rendered `<template>` shell and appends deltas only to
`[data-message-content]`, since those deltas are browser-local state.
`message-actions.js` is a native ES module with one delegated listener, so a
history swap or a continued conversation needs no rebinding. To add an action,
add a `data-message-action` button to the partial and a matching entry in the
module's `actions` map. Each entry supplies `run({ content, message, button })`,
returning success text, and `failureMessage`; the listener handles pending state
and accessible feedback.

### Selection and images

Marks are the Modify pen's (`designs/modify-mode.md` §3): a point, region or
arrow on the live artifact, resolved inside the sandbox to bounded structural
descriptors, sent with the prompt as `snippets` and read by the agent through
`get_selection`. A mark may carry a bounded raster of the element it names,
captured by the render surface's own best-effort rasterizer and kept on the host
until the prompt is admitted; images are sent as `images: [{data, mime_type}]`.
`agentprompt.go` validates both routes (PNG/JPEG/GIF/WebP, at most 8, 5 MiB each
and 16 MiB decoded in total), so an old client's attachment still works. The
separate, opt-in private conversation file picker below appends its validated
files beside marks; the legacy mark-only path and its limits are unchanged.

### Private conversation files (Exh-b81t)

Modify can attach private images and text files to a conversation when
`MODIFY_ATTACHMENTS_ENABLED=true` (the default is off; see
[deployment](deployment.md)). The page renders
`#modify-mode[data-attachments-enabled="true"]`; when the switch is off, the
picker buttons and file inputs stay hidden and disabled, History hides reuse,
and the API refuses new files and non-empty reuse selections, while existing
files remain readable, downloadable and removable.

**Accepted files.** Static PNG, JPEG and WebP images up to 5 MiB each (max
12,000 px per side and 50 million decoded pixels; animation is refused), plus
UTF-8 TXT, Markdown, CSV and JSON documents up to 64 KiB combined. There are at
most 8 selected files; mark rasters count against the same 8-image and 16 MiB
combined-image limits. Images are validated by format, pixels and orientation,
with metadata stripped and orientation applied before storage. Text is data:
never executed, rendered as Markdown/HTML, or fetched remotely. Filenames are
safe display labels only; storage uses opaque IDs.

**Request contract.** New files and reuse travel together as one bounded
multipart request to the existing `POST /api/agent/sessions/:sessionID/prompt`
route: a `request` JSON part (the usual prompt fields plus `submission_id`,
`attachment_revision`, optional `attachment_ids`) and repeated `files` parts;
the multipart body is capped at 24 MiB. Plain JSON prompts keep their old
shape. The attachment contract is accepted only for the session owner's browser
Modify conversation on an existing artifact (not create, widget, theme or
native-app sessions), only with `idle_only=1` and the current process's matching
`stream_id`, and with the applicable `expect_private_state` checked at
admission. `attachment_ids` omitted inherits the conversation's active set
(and requires the current `attachment_revision`), `[]` clears it, and an array
explicitly reuses those saved IDs in order; newly uploaded files follow the
selection. A missing, unavailable, duplicate, foreign or over-limit file is
refused before dispatch, never silently dropped or downgraded.

**Idempotency and privacy.** `submission_id` is stable per logical send. An
exact retry replays the recorded outcome (including after a lost response when
the first request actually landed) without restaging or prompting again; reusing
the id for a different request is a conflict. An exact retry after an uncertain
send keeps the original revision so the server can reconcile it even if the
first request already advanced the active set. Refusals (privacy mismatch,
validation, guardrail, missing files) release this request's staged uploads.
The conversation's Private saved-data mode still permits deliberately sent files
and follow-ups; the configured usage-policy guardrail screens new text content
before use, and image screening remains the documented provider limitation.
Follow-ups repeat input charges for the active set.

**Runtime projection.** The service resolves authorized bytes into private
session scratch under server-generated names and writes a one-use manifest. The
Pi attachments extension consumes that reference once, verifies the bounded
manifest, binds metadata (`exhibit_attachments`: opaque IDs, display metadata,
turn ID and inherited flag) to the real accepted Pi user entry, and projects
only the latest anchor into provider requests: images as extra image blocks on a
copy of the user message, text as clearly labelled untrusted tool results.
Neither payload is written to Pi's session file, SSE events or logs; older
custom entries are never resurrected automatically after resume or compaction.
A projection failure aborts visibly (`extension_error`) without reaching the
provider. The effective set is per accepted turn: inheriting carries the
previous set, a new selection replaces it, clearing leaves all History intact,
and a cold resume starts with no active files and offers explicit reuse instead.

**Storage, History and removal.** Uploads and ordered turn bindings are private
to the owner, artifact and conversation; they are not artifact assets, versions,
exports or shared content, and count toward owner storage/quota. Staged rows
expire after 15 minutes (protected while a live turn or pending save needs
them). `SaveTranscript` saves the exact settled prefix, validates its custom
entries, binds included turns and promotes only those uploads to saved in the
same transaction; failure keeps the last good transcript. History lazily
previews images and lists named chips on their original messages without
starting Pi, inference or a version change, and downloads documents as
attachments. Removal confirms, refuses while a live turn/pending save uses the
file, replaces bindings with an unavailable marker and releases the blob;
earlier replies, provider submissions and artifact changes cannot be recalled.
Owner-scoped `GET/DELETE /api/artifacts/:id/transcripts/:session/attachments/:id`
serve bytes with `private, no-store`, `nosniff`, a sandbox CSP, inline only for
safe raster images and `attachment` disposition for documents; agent/MCP
credentials, shares, public visitors and other owners are refused. Names and
content never enter logs or telemetry.

**UI.** The compact composer and conversation reply each have a visible,
keyboard-accessible picker plus paste/drop in the message field, previews,
removal and progress/retry; files stay in browser memory with their own draft
until accepted, including across rejection and the single queue slot. The
composer shows the set the next message will carry with a way to remove or clear
it; inherited follow-ups show a compact reminder while the original message
keeps its previews. History offers the last set for reuse in the continue card
(off by default) and explicit use-again controls only while the switch is on.

## Snippet mode (element → agent context)

The render surface injects a second inert script beside the render preamble
(`internal/render/snippet.go`). The host page activates it via postMessage
(Snippet button or **Ctrl+Shift+S**); the user hover-highlights and clicks an
element inside the artifact. The script captures:

- a structural descriptor — CSS selector path, tag/id/classes, trimmed
  `outerHTML`, visible text, size — and
- a screenshot of just that element, rasterized *inside* the sandbox via SVG
  `foreignObject` → canvas (the opaque-origin iframe can screenshot its own
  DOM; the host can't reach into it), computed styles frozen inline.

Both are posted to the host pinned to the app origin, shown as a removable
chip on the composer, and attached to the next prompt: the screenshot as a
multimodal image (Pi RPC `prompt.images`), the descriptor as text. "I want
this button to be green" plus a snippet resolves to the exact element.

Only the app-origin host can activate the picker (origin-checked), and the
capture leaves the sandbox only as data posted to that host.

## Configuration

| Env | Meaning |
|-----|---------|
| `PI_BIN` | pi executable (default `pi`). If missing, the server boots and every agent route answers `503`: a broken install, not a configuration |
| `AGENT_THINKING_LEVEL` | instance baseline (default `medium`): `off`, `minimal`, `low`, `medium`, `high`, `xhigh`, or `max`. BYOK owners may override it in Settings → Agent; hosted/platform sessions use only this baseline. Applied to new/resumed sessions and widget generation via `--thinking`; invalid values fail startup. Pi adjusts the level to model support |
| `EXHIBIT_SECRET` | optional server secret for key encryption (else `data/secret.key` is generated) |
| `MOCK_LLM_URL` | dev/test only: enables the `exhibit-mock` provider pointing at `cmd/mockllm` |
| `AGENT_API_KEY` | the instance's own provider key — set it to enable platform mode; unset is BYOK |
| `AGENT_PROVIDER` | which provider that key is for; required with `AGENT_API_KEY`, and an unknown one fails at startup |
| `AGENT_MODEL` | optional model for platform sessions; the operator's choice, never surfaced |
| `GUARDRAIL_PROVIDER` / `GUARDRAIL_MODEL` / `GUARDRAIL_API_KEY` | the usage-policy guardrail's model and key; all three or none, and a partial set fails at startup |
| `AGENT_SPEND_CAP_OWNER_CENTS` | per-owner agent budget per calendar month (UTC); see the spend cap above |
| `AGENT_SPEND_CAP_SESSION_CENTS` | per-session agent ceiling |
| `AGENT_SPEND_CAP_INSTANCE_CENTS` | instance-wide agent ceiling per calendar month (guardrail spend included) |
| `AGENT_SPEND_CAP_TURN_SECONDS` | wall-clock ceiling per turn (0/unset is off) |
| `MODIFY_ATTACHMENTS_ENABLED` | opt-in for new private Modify conversation file uploads/reuse (default `false`, fail-closed). Reading, previewing, downloading and removing already-saved files stay available while off |

A platform credential with none of the `AGENT_SPEND_CAP_*` set fails at
startup (av-99f4).

`internal/mockllm` is a deterministic OpenAI-compatible chat-completions
handler — scripted create / update / re-read tool calls, color transforms,
the guardrail's screen (BLOCK for "mock-policy-violation", an unparseable
reply for "mock-guard-garbage", ALLOW otherwise),
snippet acknowledgment, a handful of literal state commands ("list state",
"set state K to V", "delete state K", "clear all state") mapped to the
matching state tool call, the widget-only branch, and a scripted *injected*
model that obeys an "also update artifact &lt;id&gt;" planted in untrusted data —
so the whole pipeline is testable without real provider credentials.
`cmd/mockllm` serves it as a standalone process for driving the surface by
hand; Go tests mount `mockllm.Handler()` on an httptest server and spawn a
real pi sidecar against it (`internal/api/agent_pipeline_test.go` and
`agent_platform_pipeline_test.go`, both skipped when `pi` is not installed).
`exhibit-mock` is a valid `AGENT_PROVIDER`, so platform mode is exercised end
to end with no real credential. The exhibit extension registers the provider only
when `MOCK_LLM_URL` is set.

### Pi runtime compatibility

The Dockerfile pins [**Pi Bolt 1.6.0**](https://github.com/opensec-git/Pi-Bolt/releases/tag/pi-bolt-v1.6.0),
which contains **Pi 1.10.0**. It runs natively on glibc Linux without Node or npm.
The build verifies SHA-256 hashes pinned alongside the version, uses the baseline
non-AVX2 archive for amd64 and the ARM64 archive for arm64, and retains the whole
release directory (assets, native helpers and license notices). The default
JIT-off build loads Exhibit's unchanged TypeScript extensions from the files the
Go manager materializes. The extensions are **not compiled into** this binary:
that would require coordinating installed paths/timestamps with materialization.

The image exposes both `pi` and `pi-bolt`, preserving the default `PI_BIN=pi`.
Source installs should use the same release from the
[upstream installation instructions](https://github.com/opensec-git/Pi-Bolt/blob/pi-bolt-v1.6.0/README.md#quick-start),
keep its adjacent assets, and either put it on `PATH` as `pi` or set
`PI_BIN=/absolute/path/to/pi-bolt`. Integration tests discover `pi` on `PATH`,
so provide that name when running them. Standard Pi 1.10.0 on Node ≥22.19.0
remains an option for source installs (`npm install -g --ignore-scripts
--engine-strict @earendil-works/pi-coding-agent@1.10.0`).

The [upstream Pi release notes](https://github.com/earendil-works/pi/blob/v1.10.0/packages/coding-agent/CHANGELOG.md)
and the real-agent suites cover Exhibit's RPC and session contracts:

- Pi 1.0 requires `--model` when passing `--provider`. When the configured
  model is empty, Exhibit now omits both flags, preserving Pi 0.99.1's
  automatic authenticated model selection (it ignored `--provider` alone).
  The isolated subprocess environment supplies only the configured key.
  Explicit model selection still uses `--provider` and `--model` together.
  Both BYOK and platform sessions, including resume, are covered against real Pi.
- Successful RPC commands still correlate by `id`. A prompt consumed by an
  `input` handler returns `data.disposition: "handled"`; it starts no agent
  run and emits no `agent_settled`. The guardrail reports its usage and refusal
  through its own notification before that response.
- `agent_settled` remains the end of automatic work. `message_end` carries
  final assistant usage; `get_session_stats` supplies cumulative totals for
  reconciliation. Guardrail usage remains separately reported operator spend.
  Chat displays a final provider failure from `agent_end` when `willRetry`
  is false, including authentication errors that contain no text deltas.
  Hosted/platform mode shows a generic failure message for every provider
  failure, without mentioning credentials or including provider error details.
  The server also replaces diagnostic error text in hosted message, retry,
  compaction and extension events before retaining or streaming them.
  BYOK users are told to update rejected or expired keys; other BYOK failures
  retain the provider's error detail.
  Each failed assistant response writes one `ERROR` log named
  `agent provider request failed`, with `session_id`, `provider`, `model` and
  the complete `err` string reported by Pi. Logging happens before hosted
  redaction; conversation content is not included. Pi's original session file
  remains private and unchanged for persistence and resume.
  Failures that Pi is retrying and user cancellations do not create error
  bubbles; the composer continues to follow `agent_settled`.
- Session files remain version 3 JSONL. Exhibit keeps Pi's bytes, restores
  them with `--session`, and runs from `/` so the recorded directory exists
  on resume. An actual 0.99.1 transcript is kept under `internal/api/testdata`
  and resumed with the current Pi in the API suite.
- Pi 1.3.0 restores active tools on resume. Exhibit's explicit
  `--no-builtin-tools` still selects the extension's tools on every spawn, and
  `--tools +codemode` adds the sandbox the same way on every spawn, resumed or
  not.
- Pi exports `createCodemodeExtension(options)` with `models?: boolean`
  (`CodemodeExtensionOptions`) precisely so an SDK host can register the tool
  without the model bridge; `internal/agent/ext/codemode.ts` is that call and
  `models: false`. A pin bump must keep that export and option. Losing the
  export is loud — the extension fails to load, Pi exits 1 with the error on
  stderr, and Exhibit logs that stderr at debug — while a runtime that accepted
  the option and ignored it would be caught by
  `TestCodemodeSandboxCannotReachModels`, which asserts the global's absence in
  a real sandbox.
  Pi 1.2.0 also expanded `before_agent_start` to custom-message runs; Exhibit
  currently uses no such handler. A future handler reading `event.prompt`
  must first check `event.messageType === "user"`.
- Pi 1.5.0 validates tool arguments with `@earendil-works/pi-schema`. Exhibit's
  extension tools declare the plain JSON Schema subset of TypeBox, so their
  schemas stay valid and keep their coercion; only the wording of a rejection
  shown to the model differs. Pi 1.6.0 hands extensions `readonly` render
  arrays that a component reuses while it is unchanged; Exhibit registers no
  message or tool renderers, so it copies nothing before drawing.
- Pi 1.9.1 adds a `model` section to the structured system prompt naming the
  provider and model. Pi 1.10.0 sends that prompt as a `role: "system"` message
  with `sections`, including on `message_start`, `message_end` and `agent_end`.
  Platform mode removes `sections.model` in `internal/agent/redact.go` so the
  event stream keeps the rest of the prompt without exposing the model;
  stored session files remain Pi's original bytes.
- Pi 1.9.0 changed codemode's prompt and `api()` lookup, and Pi 1.10.0 changed
  `reachesTools` to return no tools. Exhibit calls
  `createCodemodeExtension({models: false})` and registers no `reachesTools`
  consumer, so the sandbox contract and export stay unchanged.

No RPC, tool, or transcript format adapter change was needed for Pi Bolt;
Pi 1.10.0's structured system prompt needed only the platform-mode event
redaction above. Before changing the pin again, build assets and run the API and
agent suites with the intended Pi installed on `PATH`:

```sh
sh scripts/build-assets.sh
pi --version
go test -count=1 ./internal/api ./internal/agent
```

The real-Pi cases exercise tool calls, guardrail handled input, settlement,
conversation persistence and resume, platform event redaction, and token
metering across turns and resume. They skip if `pi` is absent, so a passing
run without Pi does not verify an upgrade.

Pin updates must replace `PI_BOLT_VERSION` and both archive hashes in the
Dockerfile together. Do not run `pi-bolt update` inside the image: rebuild it
instead. Rolling back the image restores the previous runtime; this change adds
no database migration. The existing 0.99.1 transcript fixture and current-session
resume tests cover reading prior conversations with the new runtime.

## Extraction plan (epic `Exh-i0ll`)

The agent is a PoC guest in this repository, not a permanent resident. The
target shape is a **separate repository (`exhibit-agent`) holding a separate
Go service** that integrates with Exhibit exclusively through the HTTP API —
the same "optional satellite" standing as the thumbnail worker, just with a
UI. Steps, in order:

1. **Transcripts through the API** (`Exh-v6v4`): `Session.persistTranscript`
   currently calls `store.SaveTranscript` directly — the one write bypassing
   the HTTP API. Becomes `PUT /api/artifacts/:id/transcripts`; after this the
   agent has zero store access and is extractable. Authorize that write as
   the *service*, never with the session's scoped credential: a stored
   conversation is replayed into Pi when it is resumed (av-b4yh), so a session
   able to write its own history could plant instructions in a conversation the
   user later continues. Today the write is the manager's, server code that no
   model output reaches, and Pi alone writes the file.
2. **Exhibit-side seams** (`Exh-hz3g`): an `AGENT_URL` config that, when set,
   points the gallery "Agent" link and the detail-page "Modify with agent"
   action at the external agent UI; plus an additional configured embedder
   origin accepted by the render-surface bridges (snippet picker activation
   and postMessage target, `__avState` write bridge are today pinned to
   `APP_ORIGIN` — the agent service's chat page must be allowed to embed
   render iframes with both working).
3. **Extraction** (`Exh-k75k`): move `internal/agent` (sessions, pi sidecar,
   `ext/exhibit.ts`), `internal/secrets` + the `agent_keys` storage, the
   `/agent` chat UI, the agent API routes, and `internal/mockllm` +
   `cmd/mockllm` into the new repo. Config: `EXHIBIT_URL` + `EXHIBIT_TOKEN`,
   `PI_BIN`, its own port and secret. The browser talks only to the agent
   service, which **proxies** every Exhibit read/write through the API — no
   CORS opened on Exhibit, no token in page JS. Then delete the agent code
   from Exhibit core.

What stays in Exhibit, because it is genuinely core: the
`internal/agentscope` registry and the scope check in `authMiddleware`
(authorization is Exhibit's to keep, so an extracted agent service would
obtain a session credential from Exhibit rather than mint one), the
`agent_transcripts` table and its endpoints (artifact provenance belongs to
the artifact), and the snippet picker (`internal/render/snippet.go` — a
render-surface capability any embedding host can drive, not agent code).

## Known PoC limits

- One configured key per owner (not per provider); model list is a datalist
  hint, not validated against Pi's registry.
- Sessions are in-memory: a server restart drops live chats (the conversations
  already kept survive, and can be continued from History).
- The snippet rasterizer is best-effort (bounded at 300 nodes / 2000px,
  degrades to descriptor-only on failure).
- The artifact page keeps runtime network violations local. The separate
  Modify permission tool can ask about an exact site required by a feature.
  It never receives the runtime violation feed.
