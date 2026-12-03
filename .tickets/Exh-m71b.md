---
id: Exh-m71b
status: closed
deps: []
links: []
created: 2026-12-02T07:55:30Z
type: bug
priority: 1
assignee: Max Omdal
tags: [agent, ui, mobile]
---
# A reset agent session leaves stale streaming pointers, so the next reply overwrites the last one

After the page and the server lose the same session, the next assistant reply is written into the previous reply's bubble.

Observed at a phone viewport on a real exhibit-dev instance: send a prompt, switch away mid-turn (dispatch pagehide with persisted: true, then pageshow), then send a follow-up. Before the switch the assistant bubble read 'I've saved "Essay" - a single-column reading page with a serif setting...'. After the follow-up the same bubble read 'The "Rivers" heading is now blue...', sitting above the user message that asked for it. The first reply is gone and the transcript order is wrong.

Root cause: curAssistantEl, thinkingEl and toolChips are reset only in the observer branch of connectEvents (web/gallery/agent.js:385-392). resetSession (agent.js:326) and the exhibit_session_closed handler (agent.js:619) clear the session and the stream but leave those pointers on the old DOM, so the next session's first server-rendered snapshot swaps into the stale bubble (agent.js:447-460).

The same class of bug exists in resumeConversation, which replaces messagesEl.innerHTML with pastMarkup (agent.js:1030) while a live turn's curAssistantEl still points into the removed nodes: the in-flight text is written into a detached element and never seen.

## Design

Tie streaming display state to session identity. Reset curAssistantEl, thinkingEl and toolChips wherever the session changes (setSession, resetSession, the session_closed handler) and after any wholesale replacement of #messages children. A pointer into a previous session or into a removed subtree must never be able to receive a later session's text; the cheap invariant is that curAssistantEl is still contained by messagesEl before writing.

Keep the reset in one place so a new session-ending path cannot reintroduce the stale pointer; the observer branch's reset is the existing precedent.

## Acceptance Criteria

- After a mid-turn session reset (session_closed, key save/delete), the next reply appends a new bubble; the previous reply keeps its text and its position.
- A persisted BFCache restore resumes the same session with its existing rows and cursor. A non-persisted departure disposes of non-recoverable owned sessions and leaves recoverable and observed sessions running.
- No assistant text is written into a node that is no longer in #messages.
- Continuing a conversation from History while a turn is live neither loses nor reorders the in-flight text.
- Regression test in the agent page test harness (testdom) covering a reset followed by a fresh session's first snapshot.


## Notes

**2026-12-03T11:40:33Z**

Historical verification on the reconnect architecture (Exh-j8wc, base baca398c): setSession already centralized clearStreamRows. At that base, pagehide, session_closed, key save/delete and opening a different History session all dropped stale display pointers. The browser capture at 390×844 in `/tmp/exhibit-review/Exh-m71b/final` predates the BFCache and reload lifecycle fixes.

### Final lifecycle regression coverage

Verified against lifecycle base `d646810429893cfe4bebb4690a9b6e74c6e15d4d`. The tests check that session closure and key save/delete leave prior replies in place, remove the old spinner immediately, and prevent a new session's tool event from updating an old chip. Key deletion checks cleanup before saving a replacement key.

The History tests exercise both a same-process attach that retains the open reply and its cursor and a different-process rollback that replays the live reply after the installed baseline without writing into a detached bubble. Existing navigation cases check BFCache row identity, cursor and deduplication, preservation of recoverable sessions on non-persisted departure, and keepalive cleanup for a late prepared session.

After building the Gallery and Stimulus assets, all 70 agent preparation tests and 655 Gallery tests passed. Temporarily removing the existing `setSession` call to `clearStreamRows` from the generated Gallery asset caused four expected failures. Omitting just the assistant reference, spinner, or tool-chip cleanup caused four, three, and three expected failures, respectively. The generated asset was restored from source. Verification logs are in `/tmp/exhibit-review/Exh-m71b/lifecycle-regression`.
