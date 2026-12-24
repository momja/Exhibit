import { connectModifyMarks } from './modify-marks.js';
import { msg } from './messages.js';
import { connectModifyComposer } from './modify-composer.js';
import { connectModifySession } from './modify-session.js';
import { connectModifyOutcome } from './modify-outcome.js';
import { connectModifyPrivacy } from './modify-privacy.js';
import { readPreviewDiagnostics } from './modify-diagnostics.js';
import { releaseAttachmentFiles } from './modify-attachments.js';

/* Where Modify's four feature modules are wired to each other (Exh-64uv,
 * design §5). The shell connects first, so each module can be handed a
 * callback that points back at it; this is the only file that knows how the
 * pen, the composer, the agent session and the outcome toasts talk.
 *
 *   pen marks ──► shell ──► composer ──submit──► session ──beforeSend──► outcome
 *                    ▲                              │
 *                    └──────── run, questions ──────┘──onFinished──► outcome
 */

// A conversation link on an instance with no agent renders the transcript and
// nothing that would send (Exh-xj41): there is no process to prompt. The
// stylesheet hides the reply form, the composer's field and Send, and Stop; this
// is the refusal that holds if any of them is reachable another way, such as by
// a page script or a keyboard before the sheet has loaded.
export const NO_AGENT_REFUSAL = msg("modify.services.thisServerHasNoAgentSo");

// The refusal a send earns on a page with no agent behind it, or null when this
// page can send. `root` is #modify-mode, whose data-modify-history comes from the
// server's render.
export function noAgentRefusal(root) {
  return root?.dataset?.modifyHistory === 'true'
    ? { kind: 'rejected', message: NO_AGENT_REFUSAL }
    : null;
}

export function createModifyServices({ root, frame, artifactId, shell }) {
  let markCount = 0;
  const marks = connectModifyMarks({
    root,
    frame,
    onChange(snapshot) {
      if (snapshot.marks.length > markCount) {
        // A new mark is worth pointing at: the light pulses where it landed, and
        // a fine pointer is put in the field that will describe it. Nothing
        // focuses on touch, where the keyboard would cover the mark.
        shell.pulseMark();
        shell.openComposer();
      }
      markCount = snapshot.marks.length;
      shell.setMarks(snapshot);
    }
  });
  const outcome = connectModifyOutcome({
    root, frame, artifactId, marks,
    openConversation: options => shell.openConversation(options)
  });
  let composer = null;
  // History connects after the services (it needs the session), so the
  // callbacks below reach it through this slot; attachHistory fills it.
  let history = null;
  let session = null;
  let currentConversation = null;
  let attachmentsState = { attachments: [], revision: 0 };
  const onSessionChanged = event => {
    currentConversation = event?.detail?.sessionId || null;
  };
  document.addEventListener('jigsmith:agent-session-changed', onSessionChanged);
  const privacy = connectModifyPrivacy({ root, onChange: enabled => session?.setPrivate(enabled) });
  // A microphone left open behind a help tip could still send what it hears.
  const stopListening = () => composer?.cancelDictation();
  root.addEventListener('help-tip:opened', stopListening);
  session = connectModifySession({
    root,
    artifactId,
    privacy,
    readDiagnostics: since => readPreviewDiagnostics(frame, artifactId, since),
    beforeSend: draft => outcome.beforeSend(draft),
    onRun: run => shell.setRun(run),
    onFinished: result => outcome.showResult(result),
    onRestoreDraft: draft => composer?.restoreDraft(draft),
    onAttachments: state => {
      attachmentsState = state || { attachments: [], revision: 0 };
      composer?.setAttachments?.(attachmentsState);
    },
    hasConnection: () => composer?.hasConnection(),
    hasDraftAttachments: () => composer?.hasDraftAttachments?.(),
    // Bring a new suggestion into view only while the person is modifying
    // this artifact. Keep History and the person's current reply undisturbed.
    onConnectionReady() {
      if (root.dataset.intent === 'modify' && root.dataset.surface === 'artifact') {
        shell.openConversation({ source: 'connection' });
      }
    },
    // A question brings the current conversation forward first, even out of
    // History, so its focus lands on something visible.
    onQuestionReady: ready => {
      history?.showCurrent?.();
      shell.questionReady(ready);
    },
    // A watched run that ended leaves its saved conversation to read.
    onObserverEnded: sessionId => history?.showTranscript?.(sessionId),
    // A restore or a watched save moved the artifact under this page.
    onExternalChange: () => outcome.refreshExternalChange(),
    // A queued request keeps its marks in the pen while it waits, because a
    // marked send has to re-check them against the head before it goes. When it
    // leaves the queue — sent, or removed — it gives them up, and the composer
    // has already dropped their notes.
    onAdmitted: draft => {
      for (const mark of Array.isArray(draft?.marks) ? draft.marks : []) marks.remove?.(mark.id);
      releaseAttachmentFiles(draft?.attachments);
    }
  });
  composer = connectModifyComposer({
    root,
    marks,
    setPen: enabled => shell.setPen(enabled),
    submit: draft => {
      // Nothing is sent on a page with no agent behind it (Exh-xj41).
      const refused = noAgentRefusal(root);
      if (refused) return refused;
      return session.submit(draft);
    },
    // A chip names a mark so a sentence can point at it: the shell's light and
    // the chip's own gesture both say which one.
    pulseMark: () => shell.pulseMark(),
    // The field is always on screen; this is the shell pointing a fine pointer
    // at it, never a keyboard on a phone.
    openComposer: () => shell.openComposer()
  });
  composer.setAttachments?.(attachmentsState);

  /* Stable surface for the later History panel (and any other explicit file
   * action), with no separate History UI here:
   *
   *   currentConversationId() -> the live session id this page is in, or null.
   *   reuseAttachments(conversationId, summaryOrSummaries) -> boolean.
   *     Only in the same live conversation and only while uploads are enabled;
   *     it makes those saved summaries the next draft's explicit selection
   *     (local browser files already picked stay in the draft).
   *   reportAttachmentRemoval(ids) -> void. Authoritatively marks the ids
   *     unavailable in both the session's active set and the composer's draft,
   *     without revoking the active revision.
   */
  return {
    marks, composer, session, outcome, privacy,
    currentConversationId: () => currentConversation,
    reuseAttachments(conversationId, summaries) {
      if (!conversationId || currentConversation !== conversationId) return false;
      return composer?.reuseAttachments?.(summaries) ?? false;
    },
    reportAttachmentRemoval(ids) {
      session?.reportAttachmentRemoval?.(ids);
      composer?.markAttachmentsUnavailable?.(ids);
    },
    attachHistory(connected) { history = connected; },
    dispose() {
      document.removeEventListener('jigsmith:agent-session-changed', onSessionChanged);
      root.removeEventListener('help-tip:opened', stopListening);
      composer.dispose();
      privacy.dispose();
      session.dispose();
      outcome.dispose();
      marks.dispose();
    }
  };
}

/* Where a page load's entry goes (Exh-xj41).
 *
 * The old agent workspace was one page per job: /agent built, /agent?artifact=
 * changed, /agent?...&conversation= read. Every one of those is now an address
 * on the artifact page, and the difference between them is what happens once
 * the page is up. The controller parses the query with parseModifyEntry and
 * passes the result here, so the four destinations are decided in one place
 * and tested without a browser.
 *
 * Two rules run through it:
 *   - Reading and watching never prepare a session. `shell.enter({prepare:
 *     false})` is how the shell enters Modify without the bounded startup that
 *     writing needs, and a build handoff is prepared by its own send.
 *   - Nothing here invents a session. A live link the server has not confirmed
 *     is a transcript, and a failed attach falls back to reading what the run
 *     left behind rather than starting a replacement.
 *
 * `build` is package A's startModifyBuild, injected rather than imported so this
 * module stays testable with a stub and knows nothing about the storage key or
 * the record shape the handoff uses.
 */
export async function enterModifyFromEntry({ root, artifactId, shell, services, history, build, entry }) {
  const kind = entry?.kind || 'none';
  if (kind === 'none') return;
  if (kind === 'live' || kind === 'reload') {
    shell.enter({ prepare: false });
    const attached = await services.session?.attachExisting?.(entry.sessionId, { reloaded: kind === 'reload' });
    if (attached?.cancelled) return;
    if (attached?.kind === 'attached') {
      shell.openConversation({ source: 'live' });
      return;
    }
    // Settled, expired, or refused: the run's record is still worth reading.
    history?.showTranscript?.(entry.sessionId);
    return;
  }
  if (kind === 'conversation') {
    shell.enter({ prepare: false });
    history?.showTranscript?.(entry.sessionId);
    return;
  }
  if (kind === 'build') {
    // The brief's own send is what claims a session, so nothing prepares here.
    shell.enter({ prepare: false });
    await build?.({ root, artifactId, shell, composer: services.composer, build: true });
    return;
  }
  // A linked app is context for the next change. Keep the artifact in view
  // and wait for the person to write before starting a session.
  if (root?.querySelector?.('#modify-connection')) {
    shell.enter({ prepare: false, focusTarget: root.querySelector('#modify-request') });
    return;
  }
  // Bare ?modify=1 keeps its one bounded preparation: the person came to write.
  shell.enter();
}
