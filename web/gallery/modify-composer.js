// The compact Modify composer (design §5 C): the typed request, one chip per
// numbered mark with its note, and the dictation that can fill either.
//
// Everything here is a draft. The session module (D) decides whether a request
// is accepted, queued or held, and returns that decision from `submit`. This
// module freezes what was submitted, then clears only the parts of the draft
// that the send actually carried away — text and notes the person has edited
// since stay where they are, and a mark whose note changed stays on screen.
//
// Mark state is the mark service's (B), forwarded by the shell: `setMarks`
// takes the same snapshot `getState()` returns and emits on change. The chip
// for each mark shows its number and the first words of its note; tapping a
// chip focuses the note field for it, and its remove control asks the mark
// service to drop the mark rather than deleting anything itself.
//
// Dictation lives in modify-voice.js. This file decides where the words go,
// hides the microphone where the browser cannot dictate, and owns the
// listening caption, the one-second cancellable pause after "send it", and the
// one-time note that the browser's speech service may receive the audio.

import { connectModifyVoice, dictationRecognition, REQUEST_TARGET } from './modify-voice.js';

const SEND_LABEL = 'Send';
const QUEUE_LABEL = 'Queue change';
const NOTE_PREVIEW_LENGTH = 42;
// Long enough to read "Sending…" and stop it, short enough not to feel stuck.
const SEND_WINDOW_MS = 1000;
const SPEECH_NOTICE_KEY = 'exhibit.modifySpeechNotice';
const SPEECH_NOTICE = 'Your browser may send the audio to its speech service.';

let draftSerial = 0;
const nextDraftId = () => 'draft-' + (++draftSerial);

// The element that shows a control's words, so a button that also carries a
// Phosphor glyph keeps it: the labelled span if the markup names one, else the
// button's own span, else the button's text.
function labelTarget(control) {
  return control?.querySelector?.('[data-send-label]')
    ?? control?.querySelector?.('span')
    ?? control;
}

export function connectModifyComposer({ root, marks, setPen, submit, openComposer }) {
  const composer = document.getElementById('modify-compose');
  const request = document.getElementById('modify-request');
  const notesRegion = document.getElementById('modify-notes');
  const chipTemplate = document.getElementById('modify-mark-chip');
  const typeButton = document.getElementById('modify-type');
  const micButton = document.getElementById('modify-mic');
  const sendButton = document.getElementById('modify-send');
  const status = document.getElementById('modify-draft-status');
  // A ships one reusable note field the selected chip edits. Resolved once,
  // before any chip exists, so a field that lives on the chips themselves (a
  // second shape the same markup contract allows) is not mistaken for it.
  const noteField = findNoteField(notesRegion, composer, request);

  const speech = dictationRecognition(window);
  const voice = connectModifyVoice({
    recognition: speech.recognition,
    getText: destinationText,
    setText: writeDestination,
    onCommand: spokenCommand,
    onState: applyDictationState,
    onNotice: showVoiceNotice
  });

  const cleanups = [];
  let disposed = false;

  // The draft. `notes` is the only source of truth for note text; the mark
  // service owns the marks themselves.
  let notes = new Map();
  let draftId = nextDraftId();
  let selectedMarkId = null;
  let focusTarget = REQUEST_TARGET;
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

  // Listeners on elements this module creates and drops (a chip, its remove
  // control) need only the disposed guard; only mounted elements are untied.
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
    focusTarget = REQUEST_TARGET;
    paint();
  });
  listen(request, 'focus', () => {
    focusTarget = REQUEST_TARGET;
  });
  listen(request, 'keydown', event => enterSends(event));
  listen(sendButton, 'click', () => void sendDraft());
  listen(typeButton, 'click', () => typeOpened());
  listen(micButton, 'click', () => toggleDictation());
  listen(noteField, 'focus', () => {
    if (!ensureSelection()) return;
    focusTarget = selectedMarkId;
    refreshChips();
  });
  listen(noteField, 'input', () => {
    if (!ensureSelection()) return;
    notice = '';
    voiceNotice = '';
    setNote(selectedMarkId, noteField.value);
    refreshChips();
    paint();
  });
  listen(noteField, 'keydown', event => enterSends(event));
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
  if (caption && composer) composer.appendChild(caption.root);
  listen(caption?.stop, 'click', () => voice.stop());
  listen(caption?.cancel, 'click', () => cancelSendWindow('Kept — nothing was sent.'));

  setMarks(marks.getState?.() ?? null);
  paint();

  // --------------------------------------------------------------- the draft

  function noteOf(markId) {
    return (notes.get(markId) ?? '').trim();
  }

  function draft() {
    return {
      id: draftId,
      text: request ? request.value.trim() : '',
      marks: currentMarks().map(mark => ({ ...mark, note: noteOf(mark.id) })),
      frameGeneration: markState.generation,
      frameVersionSeq: markState.versionSeq
    };
  }

  function currentMarks() {
    return Array.isArray(markState.marks) ? markState.marks : [];
  }

  function draftIsEmpty() {
    return draft().text === '' && [...notes.values()].every(note => note.trim() === '');
  }

  // A send needs something to say: the request, or at least one mark. Every
  // included mark needs its own note unless the request carries the words.
  function sendable(snapshot = draft()) {
    if (disposed || sending) return false;
    if (run.phase === 'sending') return false;
    // The session (D) owns one queue slot; a second request waits for it.
    if (run.queued && run.phase !== 'idle') return false;
    const hasText = snapshot.text !== '';
    if (!hasText && snapshot.marks.length === 0) return false;
    return hasText || snapshot.marks.every(mark => mark.note !== '');
  }

  function hint(snapshot) {
    const noteless = snapshot.marks.find(mark => mark.note === '');
    if (noteless) return 'Mark ' + noteless.number + ' needs a note or a request.';
    const stale = snapshot.marks.find(mark => mark.detached);
    if (stale) return 'Mark ' + stale.number + ' was marked on an older version — mark it again.';
    return '';
  }

  // --------------------------------------------------------------- sending

  async function sendDraft() {
    if (!sendable()) {
      paint();
      return;
    }
    cancelSendWindow('');
    // Freeze first, while the words are still where the person said them.
    voice.stop();
    const submitted = draft();
    sending = true;
    notice = '';
    paint();
    let result;
    try {
      result = await submit(submitted);
    } catch {
      result = { kind: 'rejected', message: 'Could not send — try again.' };
    }
    if (disposed) return;
    sending = false;
    if (result?.kind === 'accepted') {
      clearAccepted(submitted);
      draftId = nextDraftId();
      notice = '';
    } else if (result?.kind === 'queued') {
      // The queued request takes its marks with it when it is finally sent, so
      // they stay in the pen here: they are what the marks gate will check, and
      // a reloaded preview would make them stale. Only the words that are no
      // longer the person's next draft are cleared.
      clearQueued(submitted);
      draftId = nextDraftId();
      notice = 'Queued — it sends when this turn finishes.';
    } else {
      notice = result?.message || (result?.kind === 'held'
        ? 'Held until you review it — your draft is still here.'
        : 'Could not send — try again.');
    }
    paint();
  }

  // Clear only what the send carried away: text that is still exactly what was
  // submitted, and — for an accepted send — marks whose note has not been
  // edited since. Mark state itself belongs to the pen, which is why a mark
  // this send did not take stays on screen with its note.
  function clearAccepted(submitted) {
    clearWords(submitted);
    for (const mark of submitted.marks) {
      if (noteOf(mark.id) !== mark.note) continue;
      notes.delete(mark.id);
      marks.remove?.(mark.id);
    }
    refreshDraft();
  }

  // A queued request keeps its marks in the pen module (only the session can
  // remove them, when the request leaves the queue), so the words and notes the
  // composer would otherwise show as the *next* draft go, and the marks stay.
  function clearQueued(submitted) {
    clearWords(submitted);
    for (const mark of submitted.marks) {
      if (noteOf(mark.id) === mark.note) notes.delete(mark.id);
    }
    refreshDraft();
  }

  function clearWords(submitted) {
    if (request && request.value.trim() === submitted.text) request.value = '';
  }

  // What is left of the draft after a send took part of it away: the one note
  // field points at a mark that may still be there, and each chip shows the
  // note that mark still has.
  function refreshDraft() {
    if (noteField) {
      const selected = selectedMarkId && currentMarks().some(mark => mark.id === selectedMarkId);
      noteField.value = selected ? noteOf(selectedMarkId) : '';
    }
    refreshChips();
  }

  // --------------------------------------------------------------- notes

  function setNote(markId, text) {
    if (text.trim() === '') notes.delete(markId);
    else notes.set(markId, text);
  }

  function notePreview(markId) {
    const note = noteOf(markId);
    if (!note) return 'No note yet';
    return note.length > NOTE_PREVIEW_LENGTH ? note.slice(0, NOTE_PREVIEW_LENGTH - 1) + '…' : note;
  }

  // The one note field always edits a mark: with none in hand it takes the
  // first, so words typed into it are never dropped on the floor.
  function ensureSelection() {
    if (selectedMarkId) return true;
    const first = currentMarks()[0];
    if (!first) return false;
    selectedMarkId = first.id;
    if (noteField) noteField.value = noteOf(first.id);
    refreshChips();
    return true;
  }

  // Selecting a chip points the one note field at that mark, which is also what
  // the microphone talks into while it is in hand.
  function selectMark(markId) {
    selectedMarkId = markId;
    focusTarget = markId;
    // Words spoken after picking a mark belong to it, so the person can keep
    // talking while they move from one mark to the next.
    if (voice.listening) voice.listen(markId);
    if (noteField) {
      noteField.value = noteOf(markId);
      noteField.focus?.();
    }
    refreshChips();
    paint();
  }

  function refreshChips() {
    for (const chip of chipElements) {
      const markId = chip.dataset.markId;
      chip.classList.toggle('is-selected', markId === selectedMarkId);
      if (!noteField) continue;
      const preview = chip.querySelector?.('[data-mark-note]');
      if (!preview) continue;
      preview.textContent = notePreview(markId);
    }
  }

  // --------------------------------------------------------------- chips

  function syncChips() {
    const marksNow = currentMarks();
    const signature = marksNow
      .map(mark => [mark.id, mark.number, mark.detached ? 'stale' : 'live'].join(':'))
      .join('|');
    if (signature === chipSignature) {
      refreshChips();
      return;
    }
    chipSignature = signature;
    for (const chip of chipElements) chip.remove?.();
    chipElements = [];
    for (const mark of marksNow) {
      const chip = buildChip(mark);
      if (!chip) continue;
      chipElements.push(chip);
      // A chip sits beside the note field it points at, before it in reading
      // order, so the field needs no reordering in the sheet.
      const anchor = noteField && noteField.parentNode === notesRegion ? noteField : null;
      if (anchor && notesRegion?.insertBefore) notesRegion.insertBefore(chip, anchor);
      else notesRegion?.appendChild?.(chip);
    }
    refreshChips();
  }

  function buildChip(mark) {
    const chip = cloneChipTemplate();
    if (!chip) return null;
    chip.classList.add('modify-chip');
    chip.dataset.markId = mark.id;
    chip.classList.toggle('is-stale', Boolean(mark.detached));
    const label = chip.querySelector?.('[data-mark-label]');
    if (label) label.textContent = String(mark.number);
    const remove = chip.querySelector?.('[data-mark-remove]');
    if (remove) {
      remove.setAttribute('aria-label', 'Remove mark ' + mark.number);
      on(remove, 'click', event => {
        event.stopPropagation?.();
        marks.remove?.(mark.id);
      });
    }
    const note = chip.querySelector?.('[data-mark-note]');
    if (noteField) {
      // The chip carries a one-line preview of the note, not the field itself.
      if (note) note.textContent = notePreview(mark.id);
      on(chip, 'click', () => selectMark(mark.id));
    } else if (note) {
      // Markup whose chip carries the note field: bind it directly.
      note.value = notes.get(mark.id) ?? '';
      on(note, 'input', () => {
        notice = '';
        voiceNotice = '';
        setNote(mark.id, note.value);
        paint();
      });
    }
    return chip;
  }

  function cloneChipTemplate() {
    const template = chipTemplate?.content?.firstElementChild;
    if (template?.cloneNode) return template.cloneNode(true);
    return null;
  }

  // --------------------------------------------------------------- dictation

  function destinationText(target) {
    if (target === REQUEST_TARGET) return request ? request.value : '';
    return notes.get(target) ?? '';
  }

  function writeDestination(target, text) {
    if (target === REQUEST_TARGET) {
      if (request && request.value !== text) request.value = text;
    } else {
      setNote(target, text);
      if (noteField && selectedMarkId === target && noteField.value !== text) noteField.value = text;
      refreshChips();
    }
    paint();
  }

  function dictationTarget() {
    if (focusTarget === REQUEST_TARGET) return REQUEST_TARGET;
    return currentMarks().some(mark => mark.id === focusTarget) ? focusTarget : REQUEST_TARGET;
  }

  function toggleDictation() {
    if (!speech.recognition) {
      notice = speech.reason;
      paint();
      return;
    }
    if (voice.listening) {
      voice.stop();
      return;
    }
    notice = speechNotice();
    voiceNotice = '';
    // Talking does not need the pen, and the pen owns the artifact surface.
    setPen?.(false);
    // The listening caption lives in the composer, so a Mic press from the
    // closed pill opens it rather than dictating into nothing.
    openComposer?.();
    const target = dictationTarget();
    selectedMarkId = target === REQUEST_TARGET ? selectedMarkId : target;
    voice.listen(target);
    paint();
  }

  // The browser's speech service may receive the audio. Said once, with the
  // first use, and remembered on this device.
  function speechNotice() {
    try {
      if (window.localStorage?.getItem(SPEECH_NOTICE_KEY) === 'shown') return '';
      window.localStorage?.setItem(SPEECH_NOTICE_KEY, 'shown');
    } catch {
      // Storage can be unavailable; the notice is still shown this once.
    }
    return SPEECH_NOTICE;
  }

  // Type is the shell's toggle: it opens and closes the request box. Only the
  // opening half is this module's business, where typing means the pen has to
  // give the artifact surface back.
  function typeOpened() {
    if (!composer || composer.hidden) return;
    voice.stop();
    setPen?.(false);
    if (request) {
      request.focus?.();
      const end = request.value.length;
      request.setSelectionRange?.(end, end);
    }
    focusTarget = REQUEST_TARGET;
    paint();
  }

  function applyDictationState(state) {
    if (disposed) return;
    captionState = state;
    // The pill's Mic is pressed while it is listening, so the control and the
    // caption cannot disagree about whether the microphone is open.
    micButton?.setAttribute?.('aria-pressed', String(state.listening));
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
    return captionState.text ? captionState.text : 'Listening… say what should change.';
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
    if (sendButton) {
      const working = run.phase === 'working' || run.phase === 'asking';
      const label = labelTarget(sendButton);
      if (label) label.textContent = working ? QUEUE_LABEL : SEND_LABEL;
      sendButton.disabled = !ready;
      sendButton.setAttribute('aria-disabled', String(!ready));
    }
    if (status) status.textContent = sending ? 'Sending…' : (notice || hint(snapshot));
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
    if (selectedMarkId && !currentMarks().some(mark => mark.id === selectedMarkId)) {
      selectedMarkId = null;
      if (noteField) noteField.value = '';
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
    notes = new Map();
    for (const mark of incoming.marks ?? []) {
      if (mark?.id == null || !mark.note) continue;
      notes.set(mark.id, String(mark.note));
    }
    if (request) request.value = incoming.text ?? '';
    draftId = incoming.id ?? nextDraftId();
    // Only a mark that is still on screen can own the note field; notes for
    // marks from an older render stay in the map until the person marks again.
    selectedMarkId = [...notes.keys()].find(id => currentMarks().some(mark => mark.id === id)) ?? null;
    if (noteField) noteField.value = selectedMarkId ? noteOf(selectedMarkId) : '';
    notice = '';
    voiceNotice = '';
    chipSignature = '';
    syncChips();
    paint();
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

  return { setLayout, setMarks, setRun, restoreDraft, dispose };
}

// The one reusable note field: a textarea inside the notes region in the
// shipped markup. If the template instead puts the field inside each chip,
// there is none here and the chips bind their own.
function findNoteField(notesRegion, composer, request) {
  const scoped = [...(notesRegion?.querySelectorAll?.('textarea') ?? [])];
  if (scoped.length) return scoped[0];
  const nearby = [...(composer?.querySelectorAll?.('textarea') ?? [])];
  return nearby.find(field => field !== request) ?? null;
}
