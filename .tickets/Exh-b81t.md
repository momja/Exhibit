---
id: Exh-b81t
status: in_progress
deps: []
links: []
created: 2026-12-24T06:11:20Z
type: epic
priority: 2
assignee: Max Omdal
tags: [modify, agent, history]
---
# Attach images and files to Modify conversations and keep them in History

Implement private conversation references, reliable live follow-ups and explicit reuse after resume. Existing pen screenshot limits and persistence bug are a separate task. Leave the existing pen path alone. The following plan applies to new uploads only. For mixed requests preserve existing mark behavior, reject combined overages and do not change the legacy mark path.

# Images and files in Modify

Implementation proposal · 23 December 2026

**Save each file once with the conversation. Record which messages used it. Decide separately what the next model request may see.**

Imagine sending “Match this layout” with a screenshot, then “Make the header smaller.” The agent can still see the screenshot. Send a CSV next and the screenshot stays on the first message while the CSV becomes the active reference. To compare them later, select both from History without finding the originals again.

## The History contract

| Action | Proposed behavior |
| --- | --- |
| Pick, paste, drop, queue or remove a draft | Keep files in browser memory until the change is actually sent. No upload during session preparation. |
| Send | Show the accepted files on the user message. Show what will accompany follow-ups in the composer, with a way to stop using it. |
| Follow up live | Carry only the latest active set. A new selection replaces it. Show the resulting set before sending. Clearing it leaves History intact. |
| Reload or watch a running turn | Recover the server's active set and original message IDs. Observing and reconnecting never resubmit files. |
| Browse History | Show ordered image previews and named file chips on their original messages. Fetch content lazily for the owner. No Pi session, inference or version change. |
| Continue a stopped conversation | Offer the last set for reuse, initially off. A new process can use a different provider. Load selected files for the model only on the next Send. |
| Restore and continue | Offer the same file choice. Restoring changes the artifact version and data under today's rules. It never rewinds or publishes conversation files. |
| Start fresh | Carry over nothing. “Use again” works within the original conversation only. |

**Recommended first release.** Owner Modify on an existing artifact, with a written or dictated request. Accept static PNG, JPEG and WebP, plus UTF-8 TXT, Markdown, CSV and JSON. Treat text as data without execution or remote fetching. Defer PDF, office documents, archives and other binary formats until each has a tested extraction or provider path. Keep New, background jobs, external agents and question replies unchanged. Hold an attached change when a question intervenes.

**Reference versus import.** A reference helps the agent understand a request. “Put this exact logo in the app” needs a separate, explicit import into versioned assets, with a clear explanation of who will see it. Never embed a private History URL in a shared artifact. Explain before sending that the agent can still quote or incorporate information from a reference into the output.

## Why the existing image path is insufficient

Modify already sends pen-mark rasters through `images` on the prompt endpoint. The API accepts up to eight images, 5 MiB each and 16 MiB combined, subject to the HTTP body ceiling. The live renderer echoes text. History counts images. Neither identifies an uploaded file.

Pi writes inline images to its JSONL session file, which Exhibit saves at settlement and restores verbatim on resume. A 16 MiB batch expands to about 21.3 MiB in base64. Three such batches exceed the 64 MiB persistence limit once JSON overhead is included. The live session can continue while History falls behind. Even one batch can exceed the 8 MiB limit on a single Pi event **before** Go can filter it.

### Runtime evidence

I ran a synthetic PNG and a text marker against a loopback mock provider on Pi Bolt 1.3.1 (Pi 1.6.0) and Pi 1.11.0.

- Inline image input appeared in JSONL and in `message_start`, `message_end` and `agent_end`.
- A small custom entry tied to Pi's user entry plus a `context` hook delivered one image and one tool-role text result per request, including a follow-up and a new process reading the saved session. Neither payload appeared in JSONL or RPC events. The probe supplied fixture bytes again at restart to demonstrate the mechanism. Production must authorize reuse.
- Throwing from the hook still let Pi send the incomplete request. An explicit `ctx.abort()` prevented provider requests in the probe. Pi still recorded the user message. Handle that failure visibly.

This tests runtime feasibility. Exhibit integration, provider-specific conversion, compaction and storage still need verification. Local main at `5b170cb0` and the available `origin/main` at `1b83826f` differ in runtime pin and privacy handling. Recheck both on the implementation base.

## Implementation order

### 1. Prove the round trip before building the picker

Extend `internal/agent/source_context_integration_test.go` with the shipping Pi runtime, mock provider, one small image and a CSV. Capture provider requests, RPC output, the settled prefix and the next process's inputs. Exercise source preparation, pen marks and guardrails together.

Follow the extension pattern in `internal/agent/ext/source-context.ts`. Keep Pi's own file resumable. Append a versioned custom entry with the accepted Pi user entry ID, server-created turn ID and ordered opaque attachment IDs. Bind pending input through a one-use host reference checked against this session's pending manifest. A lookalike string in user text grants nothing. Join by ID, never by filename, message text or “last row.” Keep technical notices out of titles, activity, version labels and displayed text.

Project images onto a copy of the user message and text into clearly labeled, untrusted tool results. Run after source matching so the existing content hash still matches. Preserve tool call/result pairing across tool loops. Never put file contents in system instructions.

**Exit test.** Two identical prompts with different files, interrupted and resumed, resolve to the right rows. Each provider request contains its intended files exactly once. Neither the stored session nor the event stream contains raw upload blocks.

### 2. Store private files and commit them with History

Use `internal/blob` through `internal/api/blobwrite.go`. Store a validated representation, including metadata removal for images. Use opaque IDs. Keep display names separate from storage keys and files outside the artifact asset list, render origin, exports, forks and version snapshots.

- Create upload records scoped to owner via artifact, session and upload ID, with verified type, safe display name, size, blob reference, status and staging expiry. Add ordered bindings from turns to uploads. Reuse creates a binding to the same object. Distinguish explicitly attached files from inherited context.
- Staging can precede the first transcript row. Scope staged records to the existing artifact and session. In one transaction, extend `SaveTranscript` to save the exact settled prefix with its version stamp, bind only included entries and promote their uploads. Never include a later in-flight prompt by reading to EOF. Preserve the last good snapshot on failure and tell the owner when newer work is unsaved.
- Count staged and saved references in `blob_references` and `blobReferenceCount`. Follow owner quota and blob lock ordering. Check migration reservations, upgrade tests and the account deletion table inventory. Collect IDs before cascades and use the existing deletion queue.
- Release unaccepted files after refusal or cancellation. Expire abandoned staging after crashes while protecting live turns and pending saves. Preserve files on stopped or failed turns when their accepted user row settles. HTTP success alone cannot establish acceptance.
- Retain files until owner removal or artifact/account deletion. Offer confirmed removal across uses in this conversation. Block removal while in use, invalidate stale queued references, replace bindings with an unavailable marker and release the blob. Explain that prior replies, provider submissions and artifact changes cannot be recalled.

### 3. Admit a change and build its context

Extend the existing session prompt route with bounded multipart input containing the current request JSON and ordered binary parts. Accept scoped IDs for reuse. Preserve JSON callers. Require Modify's idle-only admission, matching stream and owner, and applicable privacy expectation. Scope a stable client request ID to the session. Return the existing outcome on exact retry, reject conflicting reuse and reconcile uncertain sends before retrying.

- Stream with hard part, total and HTTP limits. Start with eight selected files, 5 MiB per image and 16 MiB combined. Count mark rasters against image limits. Reserve space for explicit files and keep the existing optional mark fallback. Preserve existing mark handling, order and descriptors. The separate screenshot issue is excluded.
- Verify actual format, image dimensions, decoded pixels, animation and UTF-8. Extract shared helpers and fixtures from `internal/inference/imagemeta.go`. Check phone photo orientation. Start with 64 KiB combined text content and a separate model input budget including source, tools, marks and prior context. Reject unsupported types and overflow before dispatch. Never silently truncate, omit a file or downgrade to text-only.
- Preserve spending limits and usage accounting. Screen new text data under the configured policy before use. Document the existing image-screening limitation and make hosted enablement conditional on an explicit policy decision. Explain that Private saved-data mode still permits deliberately sent files and follow-ups can incur repeated input charges.
- Resolve authorized bytes in Go. Materialize only the active set in private session scratch under server-generated names. Give the extension a bounded manifest without library access or a general file reader. Clean up scratch on replacement and shutdown. Prepare before dispatch, bind after guard acceptance and explicitly abort on projection failure. Show a failed turn if Pi already recorded it.
- Anchor the effective set to each accepted follow-up. Inject once per provider request at the latest applicable user entry, including tool loops. If compaction drops the current anchor mid-turn, use a tested current-turn projection or stop with a visible retry. Never resurrect old sets from summaries. The next live follow-up gets a fresh anchor.
- Expose the active set with a revision across tabs. Freeze a queued change's intended selection. If another tab changes it, hold the send for review. A missing file stays visible as unavailable. Require replacement or explicit removal before sending a request that depends on it.

### 4. Make live chat and History agree

Extend `TranscriptMessage` in `internal/agent/transcript.go` with safe ordered summaries. Use the same projection for live user echoes, ticket baselines, trimmed replay replacement, transcript JSON and server-rendered rows. Emit accepted metadata keyed by turn ID. Reconcile either event order without adding a second user bubble. Preserve the existing sequence boundary, legacy image counts, dump-only transcripts and inline sessions. Avoid a bulk rewrite.

Serve owner previews and downloads through a route scoped to artifact, conversation and attachment. Check membership on every read. Use safe raster previews, download disposition for documents, private non-cacheable responses and no MIME sniffing. Never render uploaded Markdown or HTML. Deny shares, unrelated owners, other sessions, Pi credentials and MCP. Keep names and content out of logs and telemetry.

In `web/gallery/modify-composer.js` and `modify-session.js`, add keyboard-accessible picking, paste and drop, previews, removal, progress and retry. Preserve ordinary text paste. Keep files with their own draft on rejection and queue edit. Include them in discard warnings and revoke object URLs on release. Respect pending questions, Stop and the single waiting change. Use catalogued copy. Wire `modify-conversation.js`, `modify-history.js` and `internal/api/templates/agent-conversation.tmpl` to display and reuse the same files.

### 5. Verify and roll out

1. **History fidelity.** Send a screenshot and CSV, follow up, replace them, reload mid-turn, force replay trimming, restart the server and use both continuation choices. Verify exact provider payloads and one correct row per turn. Browsing History makes zero provider calls.
2. **Failure recovery.** Exercise guard refusal, unsupported model, missing blob, oversized input, quota race, lost response, abort, stalled save and a transcript near 64 MiB. Check for phantom uploads, duplicate turns and silent loss.
3. **Privacy and lifetime.** Test a second owner, shared and exported artifacts, duplicate filenames, malformed files, metadata fixtures, expired staging, removal, account deletion and shared blob reuse. Verify bytes survive only while referenced.
4. **UI.** Exercise desktop, 390 px and 320 px with keyboard, touch, paste, queue and questions. Check legacy History, changed provider, compaction, clearing and stale tabs.
5. **Rollout.** Start with an opt-in switch for new sends. Keep reading and removal available when disabled. Measure sizes, projection failures, unsaved turns, orphan cleanup and usage without payloads. Update `docs/agent.md` and the Modify design. Enable by default after the lifecycle tests pass for each supported provider path.

