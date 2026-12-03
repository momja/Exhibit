// The Modify message field (design §1, §5 C). One field, always present in
// Modify: the words the person types or dictates, a chip per numbered mark, and
// the Mic and Send controls inside the same box.
//
// Marks are context, not a request. A chip is a token — its number in the same
// red circle the ink uses, and a removal control — and tapping the number writes
// that mark's name into the sentence at the caret ("make mark 2 green") and
// pulses the mark where it sits. A mark never needs a note of its own, and Send
// needs nothing but words, so nothing here can tell a person their draft is
// wrong before they have said anything.
//
// Everything here is a draft. The session module (D) decides whether a request
// is accepted, queued or held, and returns that decision from `submit`; this
// module freezes what was submitted, then clears only the words the send
// actually carried away and asks the mark service to drop the marks it took.
//
// Dictation lives in modify-voice.js: the browser's own recognition, whose audio
// may leave the device, so the first use says so once. The listening caption is
// the composer's and floats directly above the pill. The send gate, the run
// state and the pen handover are the shell's business, so all of that stays
// outside.

import { connectModifyVoice, dictationRecognition, REQUEST_TARGET } from './modify-voice.js';

const SEND_LABEL = 'Send';
const QUEUE_LABEL = 'Queue change';
// The field grows with its text up to about five lines, then scrolls: a phone
// keyboard leaves room for a message, not for a page.
const AUTO_GROW_MAX_PX = 132;
// Long enough to read "Sending…" and stop it, short enough not to feel stuck.
const SEND_WINDOW_MS = 1000;
const SPEECH_NOTICE_KEY = 'exhibit.modifySpeechNotice';

let draftSerial = 0;
const nextDraftId = () => 'draft-' + (++draftSerial);

// pulseMark points the person's eye at the mark in the artifact (the shell's
// light); marks.highlight asks the pen to outline it in the frame.
export function connectModifyComposer({ root, marks, setPen, submit, openComposer, pulseMark }) {
  const composer = document.getElementById('modify-compose');
  const request = document.getElementById('modify-request');
  const notesRegion = document.getElementById('modify-notes');
  const chipTemplate = document.getElementById('modify-mark-chip');
  const micButton = document.getElementById('modify-mic');
  const sendButton = document.getElementById('modify-send');
  const status = document.getElementById('modify-draft-status');
  const disclosure = document.getElementById('modify-voice-disclosure');
  // The caption belongs above the pill, on the same line as the status and the
  // queued request, rather than inside the field's own flow.
  const above = document.getElementById('modify-draft') ?? composer;

  const speech = dictationRecognition(window);
  const voice = connectModifyVoice({
    recognition: speech.recognition,
    getText: () => (request ? request.value : ''),
    setText: (target, text) => writeRequest(text),
    onCommand: spokenCommand,
    onState: applyDictationState,
    onNotice: showVoiceNotice
  });

  const cleanups = [];
  let disposed = false;

  // The draft: the words and the run's identity. The marks themselves belong to
  // the mark service; this module only shows them.
  let draftId = nextDraftId();
  let markState = { generation: null, versionSeq: null, resolving: false, marks: [] };
  let run = { phase: 'idle', queued: false, pending: [] };
  let layout = { intent: 'use', surface: 'artifact', pen: 'off' };
  let sending = false;
  let notice = '';
  let voiceNotice = '';
  let sendWindow = null;
  let caption = null;
  let captionState = { listening: false, target: null, text: '', level: 0 };
  let chipSignature = '';
  let chipElements = [];

  // --------------------------------------------------------------- wiring

  function listen(target, type, handler) {
    if (!target?.addEventListener) return;
    const guarded = event => {
      if (!disposed) return handler(event);
    };
    target.addEventListener(type, guarded);
    cleanups.push(() => target.removeEventListener(type, guarded));
  }

  // Listeners on elements this module creates and drops (a chip, its two
  // buttons) need only the disposed guard; only mounted elements are untied.
  function on(target, type, handler) {
    target?.addEventListener?.(type, event => {
      if (!disposed) return handler(event);
    });
  }

  listen(composer, 'submit', event => {
    event.preventDefault?.();
    void sendDraft();
  });
  listen(request, 'input', () => {
    notice = '';
    voiceNotice = '';
    autoGrow();
    paint();
  });
  listen(request, 'keydown', event => enterSends(event));
  listen(micButton, 'click', () => toggleDictation());
  // A backgrounded visit must not keep a microphone open, and Chrome ends a
  // continuous session when the tab is hidden.
  listen(document, 'visibilitychange', () => {
    if (document.visibilityState !== 'visible') voice.cancel();
  });
  listen(window, 'pagehide', () => voice.cancel());

  if (speech.recognition) {
    if (micButton) {
      micButton.hidden = false;
      micButton.disabled = false;
    }
  } else if (micButton) {
    // Hidden controls are inert too: nothing can focus or press this one.
    micButton.hidden = true;
    micButton.disabled = true;
    micButton.setAttribute('aria-hidden', 'true');
    micButton.setAttribute('title', speech.reason);
  }

  caption = buildCaption();
  if (caption && above) above.appendChild(caption.root);
  listen(caption?.stop, 'click', () => voice.stop());
  listen(caption?.cancel, 'click', () => cancelSendWindow('Kept — nothing was sent.'));

  setMarks(marks.getState?.() ?? null);
  autoGrow();
  paint();

  // --------------------------------------------------------------- the draft

  function draft() {
    return {
      id: draftId,
      text: request ? request.value.trim() : '',
      // A mark travels as context for the agent; it has no note of its own any
      // more, and the draft keeps the field the prompt contract expects.
      marks: currentMarks().map(mark => ({ ...mark, note: '' })),
      frameGeneration: markState.generation,
      frameVersionSeq: markState.versionSeq
    };
  }

  function currentMarks() {
    return Array.isArray(markState.marks) ? markState.marks : [];
  }

  function draftIsEmpty() {
    return draft().text === '';
  }

  // Words are the request. Marks are optional context, so their presence never
  // blocks a send and their absence never makes one.
  function sendable(snapshot = draft()) {
    if (disposed || sending) return false;
    if (snapshot.text === '') return false;
    if (run.phase === 'sending') return false;
    // The session (D) owns one queue slot; a second request waits for it.
    if (run.queued && run.phase !== 'idle') return false;
    return true;
  }

  // Only what is worth a line: a mark that points at a document that has gone.
  function hint(snapshot) {
    const stale = snapshot.marks.find(mark => mark.detached);
    return stale ? 'Mark ' + stale.number + ' was marked on an older version — mark it again.' : '';
  }

  // --------------------------------------------------------------- sending

  // The answer is the admission decision, which every caller but Send itself
  // ignores. New's build hand-off is that caller: it submits the brief once and
  // has to know whether it was accepted, queued, held or refused (modify-build.js).
  async function sendDraft() {
    if (!sendable()) {
      paint();
      return { kind: 'skipped', message: 'There is nothing to send yet.' };
    }
    cancelSendWindow('');
    // Freeze first, while the words are still where the person said them.
    voice.stop();
    const submitted = draft();
    // The marks belong to this send until it says otherwise, so undo cannot take
    // one back from under a request that is already carrying it.
    const carried = submitted.marks.map(mark => mark.id);
    marks.hold?.(carried);
    sending = true;
    notice = '';
    paint();
    let result;
    try {
      result = await submit(submitted);
    } catch {
      result = { kind: 'rejected', message: 'Could not send — try again.' };
    }
    if (disposed) return { kind: 'rejected', message: 'Could not send — try again.' };
    sending = false;
    // A queued request keeps holding its marks until it leaves the queue (the
    // session gives them up then); a refused or held one hands them back.
    if (result?.kind !== 'accepted' && result?.kind !== 'queued') marks.release?.(carried);
    if (result?.kind === 'accepted') {
      clearAccepted(submitted);
      draftId = nextDraftId();
      notice = '';
    } else if (result?.kind === 'queued') {
      // The queued request takes its marks with it when it is finally sent, so
      // they stay in the pen here: they are what the marks gate will check, and
      // a reloaded preview would make them stale. Only the words that are no
      // longer the person's next draft are cleared.
      clearWords(submitted);
      draftId = nextDraftId();
      notice = '';   // the queue card over the bar says it is waiting
    } else {
      notice = result?.message || (result?.kind === 'held'
        ? 'Held until you review it — your draft is still here.'
        : 'Could not send — try again.');
    }
    paint();
    return result;
  }

  // Clear only what the send carried away: text that is still exactly what was
  // submitted, and — for an accepted send — the marks that went with it. Mark
  // state belongs to the pen, which is why a mark whose removal has not landed
  // yet simply stays on screen.
  function clearAccepted(submitted) {
    clearWords(submitted);
    for (const mark of submitted.marks) marks.remove?.(mark.id);
  }

  function clearWords(submitted) {
    if (request && request.value.trim() === submitted.text) {
      request.value = '';
      autoGrow();
    }
  }

  // ---------------------------------------------------------------- chips

  function syncChips() {
    const marksNow = currentMarks();
    if (notesRegion) notesRegion.hidden = marksNow.length === 0;
    const signature = marksNow
      .map(mark => [mark.id, mark.number, mark.detached ? 'stale' : 'live'].join(':'))
      .join('|');
    if (signature === chipSignature) return;
    chipSignature = signature;
    for (const chip of chipElements) chip.remove?.();
    chipElements = [];
    for (const mark of marksNow) {
      const chip = buildChip(mark);
      if (!chip) continue;
      chipElements.push(chip);
      notesRegion?.appendChild?.(chip);
    }
  }

  function buildChip(mark) {
    const chip = cloneChipTemplate();
    if (!chip) return null;
    chip.dataset.markId = mark.id;
    chip.classList.toggle('is-stale', Boolean(mark.detached));
    const label = chip.querySelector?.('[data-mark-label]');
    if (label) {
      label.textContent = String(mark.number);
      label.setAttribute('aria-label', 'Mark ' + mark.number);
      label.setAttribute('title', 'Write “mark ' + mark.number + '” in the change');
      on(label, 'click', event => {
        event.preventDefault?.();
        pointAt(mark);
      });
    }
    const remove = chip.querySelector?.('[data-mark-remove]');
    if (remove) {
      remove.setAttribute('aria-label', 'Remove mark ' + mark.number);
      on(remove, 'click', event => {
        event.preventDefault?.();
        event.stopPropagation?.();
        marks.remove?.(mark.id);
      });
    }
    return chip;
  }

  function cloneChipTemplate() {
    const template = chipTemplate?.content?.firstElementChild;
    if (template?.cloneNode) return template.cloneNode(true);
    return null;
  }

  // A chip is the fast way to say which mark a sentence is about: it pulses the
  // mark where it is drawn and writes the phrase the agent can be expected to
  // read ("mark 2"), once.
  function pointAt(mark) {
    pulseMark?.(mark.id);
    marks.highlight?.(mark.id);
    insertReference(mark);
    paint();
  }

  function insertReference(mark) {
    if (!request) return;
    const phrase = 'mark ' + mark.number;
    const text = String(request.value ?? '');
    const named = new RegExp('\\b' + phrase.replace(/ /g, '\\s+') + '\\b', 'i');
    if (named.test(text)) return;
    const caret = Number.isFinite(request.selectionStart) ? request.selectionStart : text.length;
    const before = text.slice(0, caret);
    const after = text.slice(caret);
    const lead = before && !/\s$/.test(before) ? ' ' : '';
    const insertion = lead + phrase + ' ';
    request.value = before + insertion + after;
    const at = before.length + insertion.length;
    request.setSelectionRange?.(at, at);
    autoGrow();
  }

  // --------------------------------------------------------------- size

  // One line until the words need more, five lines at most: the pill grows
  // upward rather than covering the artifact, and then the field scrolls.
  function autoGrow() {
    if (!request?.style) return;
    // Measure from the natural height, not the last one set, or a field that
    // was emptied would keep the height of the message that left it.
    request.style.height = 'auto';
    const height = request.scrollHeight;
    if (!Number.isFinite(height) || height <= 0) return;
    const wanted = Math.min(height, AUTO_GROW_MAX_PX);
    request.style.height = wanted + 'px';
    request.style.overflowY = height > AUTO_GROW_MAX_PX ? 'auto' : 'hidden';
  }

  // --------------------------------------------------------------- dictation

  function writeRequest(text) {
    if (request && request.value !== text) request.value = text;
    autoGrow();
    paint();
  }

  function toggleDictation() {
    if (!speech.recognition) {
      notice = speech.reason;
      paint();
      return;
    }
    if (voice.listening) {
      voice.stop();
      if (disclosure) disclosure.hidden = true;
      return;
    }
    // The browser's speech service may receive the audio: said once, with the
    // first use, and remembered on this device. It is the only reason the
    // speech line is ever shown.
    if (disclosure) disclosure.hidden = !speechNotice();
    notice = '';
    voiceNotice = '';
    // Talking does not need the pen, and the pen owns the artifact surface.
    setPen?.(false);
    // Dictation goes into the field, so it is the thing to point the person at
    // where the pointer has no keyboard to raise.
    openComposer?.();
    voice.listen(REQUEST_TARGET);
    paint();
  }

  // Whether this is the first dictation on this device, remembered so the
  // disclosure is shown once rather than every time.
  function speechNotice() {
    try {
      if (window.localStorage?.getItem(SPEECH_NOTICE_KEY) === 'shown') return false;
      window.localStorage?.setItem(SPEECH_NOTICE_KEY, 'shown');
    } catch {
      // Storage can be unavailable; the notice is still shown this once.
    }
    return true;
  }

  function applyDictationState(state) {
    if (disposed) return;
    captionState = state;
    // The pill's Mic is pressed while it is listening, so the control and the
    // caption cannot disagree about whether the microphone is open.
    micButton?.setAttribute?.('aria-pressed', String(state.listening));
    // The speech notice belongs to the microphone being open: it goes when it
    // closes, and whether it appears again on the next press is the once-per-
    // device rule below.
    if (disclosure && !state.listening) disclosure.hidden = true;
    renderCaption();
  }

  function showVoiceNotice(message) {
    if (disposed) return;
    voiceNotice = message;
    renderCaption();
  }

  function spokenCommand({ kind }) {
    if (kind === 'send') startSendWindow();
  }

  // "send it" waits one second, visibly, so a misheard phrase cannot send a
  // request the person did not mean.
  function startSendWindow() {
    cancelSendWindow('');
    sendWindow = setTimeout(() => {
      sendWindow = null;
      renderCaption();
      void sendDraft();
    }, SEND_WINDOW_MS);
    renderCaption();
  }

  function cancelSendWindow(message) {
    if (sendWindow !== null) clearTimeout(sendWindow);
    sendWindow = null;
    if (message) notice = message;
    renderCaption();
    paint();
  }

  function sendWindowCancelQuietly() {
    if (sendWindow === null) return;
    clearTimeout(sendWindow);
    sendWindow = null;
    renderCaption();
  }

  // --------------------------------------------------------------- caption

  function buildCaption() {
    if (typeof document.createElement !== 'function') return null;
    const root = document.createElement('div');
    root.id = 'modify-listening';
    root.className = 'modify-listening';
    root.setAttribute('role', 'status');
    root.setAttribute('aria-live', 'polite');
    root.hidden = true;
    const bars = document.createElement('span');
    bars.className = 'modify-listening-bars';
    bars.setAttribute('aria-hidden', 'true');
    for (let index = 0; index < 5; index++) bars.appendChild(document.createElement('i'));
    const text = document.createElement('span');
    text.className = 'modify-listening-text';
    const stop = document.createElement('button');
    stop.type = 'button';
    stop.className = 'modify-listening-stop';
    stop.textContent = 'Stop';
    stop.hidden = true;
    const cancel = document.createElement('button');
    cancel.type = 'button';
    cancel.className = 'modify-listening-cancel';
    cancel.textContent = 'Cancel';
    cancel.hidden = true;
    root.appendChild(bars);
    root.appendChild(text);
    root.appendChild(stop);
    root.appendChild(cancel);
    return { root, bars, text, stop, cancel };
  }

  function captionText() {
    if (sendWindow !== null) return 'Sending in a second — Cancel to keep it.';
    if (voiceNotice) return voiceNotice;
    if (!captionState.listening) return '';
    return captionState.text ? captionState.text : 'Listening';
  }

  function renderCaption() {
    if (!caption) return;
    const words = captionText();
    const visible = captionState.listening || sendWindow !== null || words !== '';
    caption.root.hidden = !visible;
    caption.root.classList.toggle('is-listening', captionState.listening);
    caption.stop.hidden = !captionState.listening;
    caption.cancel.hidden = sendWindow === null;
    if (!visible) return;
    caption.text.textContent = words;
    caption.root.style?.setProperty?.('--modify-level', captionState.level.toFixed(2));
  }

  // --------------------------------------------------------------- painting

  function paint() {
    if (disposed) return;
    const snapshot = draft();
    const ready = sendable(snapshot);
    const working = run.phase === 'working' || run.phase === 'asking';
    if (sendButton) {
      // Send has no visible word, so the label lives where an icon-only control
      // is read: its accessible name, its tooltip and the queue dot that says
      // the press would queue rather than send.
      const label = working ? QUEUE_LABEL : SEND_LABEL;
      sendButton.setAttribute('aria-label', label);
      sendButton.setAttribute('title', label);
      sendButton.classList.toggle('is-queued', working);
      sendButton.disabled = !ready;
      sendButton.setAttribute('aria-disabled', String(!ready));
    }
    // A live region: rewrite it only when the words change, or a screen reader
    // may read the same sentence again on every keystroke.
    const line = sending ? 'Sending…' : (notice || hint(snapshot));
    if (status && status.textContent !== line) status.textContent = line;
    renderCaption();
  }

  // --------------------------------------------------------------- service

  function setLayout(next = {}) {
    layout = { ...layout, ...next };
    const inModifyArtifact = layout.intent === 'modify' && layout.surface === 'artifact';
    if (!inModifyArtifact) {
      // Leaving Modify, or opening the conversation, ends dictation rather than
      // leaving a microphone open behind another surface.
      voice.cancel();
      voiceNotice = '';
      sendWindowCancelQuietly();
    }
    paint();
  }

  function setMarks(state) {
    if (state) {
      markState = {
        generation: state.generation ?? null,
        versionSeq: state.versionSeq ?? null,
        resolving: Boolean(state.resolving),
        marks: Array.isArray(state.marks) ? state.marks : []
      };
    }
    syncChips();
    paint();
  }

  function setRun(next = {}) {
    run = {
      phase: next.phase ?? 'idle',
      queued: Boolean(next.queued),
      pending: Array.isArray(next.pending) ? next.pending : []
    };
    if (run.phase === 'asking') voice.stop();
    paint();
  }

  function restoreDraft(incoming) {
    if (!incoming || typeof incoming !== 'object') return false;
    // Never overwrite a draft the person is writing; restoring is for a draft
    // this composer itself lost (a held request, a failure, a surface swap).
    if (!draftIsEmpty() && incoming.id !== draftId) return false;
    voice.cancel();
    // The draft is the person's again, and so are the marks it was holding.
    marks.release?.((Array.isArray(incoming.marks) ? incoming.marks : []).map(mark => mark?.id));
    if (request) request.value = incoming.text ?? '';
    draftId = incoming.id ?? nextDraftId();
    notice = '';
    voiceNotice = '';
    autoGrow();
    paint();
    // The conversation's reply is the same draft (Exh-xj41) and follows the
    // field's input events, so a restore is announced the way typing is.
    if (typeof Event === 'function') request?.dispatchEvent?.(new Event('input', { bubbles: true }));
    return true;
  }

  function enterSends(event) {
    if (event.key !== 'Enter' || event.shiftKey) return;
    // Never take Enter away from an input method that is composing.
    if (event.isComposing || event.keyCode === 229) return;
    event.preventDefault?.();
    void sendDraft();
  }

  function dispose() {
    if (disposed) return;
    disposed = true;
    sendWindowCancelQuietly();
    voice.dispose();
    for (const cleanup of cleanups.splice(0)) cleanup();
    for (const chip of chipElements) chip.remove?.();
    chipElements = [];
    caption?.root.remove?.();
  }

  return { setLayout, setMarks, setRun, restoreDraft, sendDraft, dispose };
}
