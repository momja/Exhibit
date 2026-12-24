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

import { msg, formatBytes } from './messages.js';
import { connectModifyVoice, dictationRecognition, REQUEST_TARGET } from './modify-voice.js';
import {
  MAX_ATTACHMENT_FILES, MAX_IMAGE_BYTES, MAX_IMAGE_TOTAL_BYTES, MAX_TEXT_BYTES,
  attachmentFileDescriptor, normalizeSummaries, isImageAttachment, isTextAttachment,
  createPreviewURL, releaseAttachmentFiles, fileArray
} from './modify-attachments.js';

const SEND_LABEL = msg("modify.composer.send");
const QUEUE_LABEL = msg("modify.composer.queueChange");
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
function elementById(id) {
  return typeof document !== 'undefined' && typeof document.getElementById === 'function'
    ? document.getElementById(id)
    : null;
}

function clearChildren(element) {
  if (!element) return;
  if (element.replaceChildren) element.replaceChildren();
  else {
    for (const child of [...(element.children || [])]) child.remove?.();
    element.textContent = '';
  }
}

function fileListFromClipboard(event) {
  const data = event?.clipboardData;
  if (!data) return [];
  const files = fileArray(data.files);
  if (files.length) return files;
  const items = data.items ? Array.from(data.items) : [];
  return items.filter(item => item?.kind === 'file').map(item => item.getAsFile?.()).filter(Boolean);
}

function fileListFromDrop(event) {
  const data = event?.dataTransfer;
  if (!data) return [];
  const files = fileArray(data.files);
  if (files.length) return files;
  const items = data.items ? Array.from(data.items) : [];
  return items.filter(item => item?.kind === 'file').map(item => item.getAsFile?.()).filter(Boolean);
}

export function connectModifyComposer({ root, marks, setPen, submit, openComposer, pulseMark }) {
  const composer = document.getElementById('modify-compose');
  const request = document.getElementById('modify-request');
  const requestHint = request?.placeholder;
  const reply = document.getElementById('modify-reply-text');
  const replySend = root?.querySelector?.('#modify-reply button[type="submit"]');
  const connection = document.getElementById('modify-connection');
  const notesRegion = document.getElementById('modify-notes');
  const chipTemplate = document.getElementById('modify-mark-chip');
  const micButton = document.getElementById('modify-mic');
  const sendButton = document.getElementById('modify-send');
  const status = document.getElementById('modify-draft-status');
  const disclosure = document.getElementById('modify-voice-disclosure');
  const caption = document.getElementById('modify-listening');
  const listeningLabel = document.getElementById('modify-listening-idle');
  const captionWords = document.getElementById('modify-listening-text');
  const stopDictation = document.getElementById('modify-listening-stop');
  const cancelDictationSend = document.getElementById('modify-listening-cancel');
  const replyForm = elementById('modify-reply');
  const attachmentSurfaces = [
    {
      form: composer,
      bar: elementById('modify-attachments'),
      active: elementById('modify-active-attachments'),
      draft: elementById('modify-draft-attachments'),
      empty: elementById('modify-attachments-empty'),
      clear: elementById('modify-clear-attachments'),
      dropHint: elementById('modify-drop-hint'),
      attach: elementById('modify-attach'),
      input: elementById('modify-file-input'),
      dragging: false
    },
    {
      form: replyForm,
      bar: elementById('modify-reply-attachments'),
      active: elementById('modify-reply-active-attachments'),
      draft: elementById('modify-reply-draft-attachments'),
      empty: elementById('modify-reply-attachments-empty'),
      clear: elementById('modify-reply-clear-attachments'),
      dropHint: elementById('modify-reply-drop-hint'),
      attach: elementById('modify-reply-attach'),
      input: elementById('modify-reply-file-input'),
      dragging: false
    }
  ].filter(surface => surface.bar || surface.active || surface.draft || surface.attach || surface.input || surface.form);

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
  let attachmentIds;               // undefined inherits; [] clears; ids explicitly reuse
  let attachmentSummaries = [];    // display metadata for an explicit selection
  let attachmentSession = null;    // the conversation an explicit saved selection belongs to
  let autoCleared = false;         // picking files replaced an inherited set
  let activeAttachments = [];      // the server's active set for the next message
  let activeAttachmentRevision = 0;
  let draftFiles = [];             // browser-memory files waiting to be sent
  let draftFileSerial = 0;
  let attachmentRenderSignature = null;
  const knownAttachments = new Map();
  let connectionId = connection?.dataset.connectionId;
  let connectionField = null;
  let markState = { generation: null, versionSeq: null, resolving: false, marks: [] };
  let run = { phase: 'idle', queued: false, pending: [] };
  let layout = { intent: 'use', surface: 'artifact', pen: 'off' };
  let sending = false;
  let notice = '';
  let voiceNotice = '';
  let sendWindow = null;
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
  if (connection) {
    listen(connection, 'click', removeConnection);
    for (const field of [request, reply]) {
      listen(field, 'keydown', event => {
        if (field !== connectionField || event.key !== 'Backspace' || event.isComposing || event.keyCode === 229) return;
        if (field.selectionStart !== 0 || field.selectionEnd !== 0) return;
        event.preventDefault();
        removeConnection();
      });
    }
  }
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

  listen(stopDictation, 'click', () => voice.stop());
  listen(cancelDictationSend, 'click', () => cancelSendWindow(msg("modify.composer.keptNothingWasSent")));
  listen(document, 'exhibit:attachment-removed', event => {
    const detail = event?.detail || {};
    const artifact = root?.dataset?.artifactId || root?.closest?.('#modify-mode')?.dataset?.artifactId || '';
    if (detail.artifactId && artifact && detail.artifactId !== artifact) return;
    markRemovedAttachment(detail.attachmentId);
  });
  listen(document, 'exhibit:agent-session-changed', event => {
    const next = event?.detail?.sessionId || null;
    if (next === attachmentSession) return;
    attachmentSession = next;
    // Explicit saved-file choices belong to the conversation they were chosen
    // in. Moving to another conversation drops only that saved selection;
    // words and files picked for this draft stay with the person.
    if (attachmentIds !== undefined || attachmentSummaries.length) {
      attachmentIds = undefined;
      attachmentSummaries = [];
      autoCleared = false;
      renderAttachments();
      paint();
    }
  });

  // The words wrap anew when the field's width changes: the Private label
  // opening beside it, or the window. Its height is this module's own doing.
  if (request && typeof window.ResizeObserver === 'function') {
    let width;
    const observer = new window.ResizeObserver(() => {
      if (request.clientWidth === width) return;
      width = request.clientWidth;
      autoGrow();
    });
    observer.observe(request);
    cleanups.push(() => observer.disconnect());
  }

  setMarks(marks.getState?.() ?? null);
  autoGrow();
  paint();

  // -------------------------------------------------------- the attachments
  //
  // The draft's own files live only here until a send takes them. The saved
  // set is the conversation's active set, or an explicit selection of saved
  // IDs when the person stopped using some, cleared them all, or reused files
  // from History. Either way the composer shows the resulting set before Send.

  function attachmentsEnabled() {
    const modeRoot = root?.dataset?.attachmentsEnabled === 'true'
      ? root
      : root?.closest?.('#modify-mode') || elementById('modify-mode');
    return modeRoot?.dataset?.attachmentsEnabled === 'true';
  }

  function effectiveSaved(snapshot = null) {
    const ids = snapshot ? snapshot.attachmentIds : attachmentIds;
    const summaries = snapshot ? (snapshot.attachmentSummaries || []) : attachmentSummaries;
    if (ids === undefined) return activeAttachments;
    return ids.map(id => {
      const known = knownAttachments.get(id);
      if (known) return known;
      return summaries.find(item => item.id === id) || { id, name: id, mime_type: '', size: 0 };
    });
  }

  function attachmentProblem(snapshot = draft()) {
    const missing = effectiveSaved(snapshot).find(summary => summary.unavailable);
    return missing ? msg('modify.composer.attachmentUnavailable', { name: missing.name }) : '';
  }

  function setAttachments(state = {}) {
    const next = normalizeSummaries(Array.isArray(state) ? state : state?.attachments);
    activeAttachments = next;
    const revision = Number(state?.attachment_revision);
    if (Number.isFinite(revision)) activeAttachmentRevision = revision;
    for (const summary of next) {
      knownAttachments.set(summary.id, summary);
      const selected = attachmentSummaries.findIndex(item => item.id === summary.id);
      if (selected >= 0) {
        const merged = { ...attachmentSummaries[selected], ...summary };
        if (!summary.unavailable) delete merged.unavailable;
        attachmentSummaries[selected] = merged;
      }
    }
    renderAttachments();
    paint();
  }

  function reuseAttachments(summaries) {
    if (!attachmentsEnabled()) return false;
    const normalized = normalizeSummaries(summaries).filter(summary => !summary.unavailable);
    if (!normalized.length) return false;
    attachmentIds = normalized.map(summary => summary.id);
    attachmentSummaries = normalized;
    for (const summary of normalized) knownAttachments.set(summary.id, summary);
    autoCleared = false;
    notice = '';
    renderAttachments();
    paint();
    return true;
  }

  function hasDraftAttachments() {
    return draftFiles.length > 0 || attachmentIds !== undefined;
  }

  function markRemovedAttachment(attachmentId) {
    const id = String(attachmentId || '');
    if (!id) return false;
    let changed = false;
    const mark = summary => {
      if (!summary || summary.id !== id || summary.unavailable) return summary;
      changed = true;
      return { ...summary, unavailable: true };
    };
    activeAttachments = activeAttachments.map(mark);
    attachmentSummaries = attachmentSummaries.map(mark);
    const known = knownAttachments.get(id);
    if (known && !known.unavailable) {
      knownAttachments.set(id, { ...known, unavailable: true });
      changed = true;
    }
    if (Array.isArray(attachmentIds) && attachmentIds.includes(id)) {
      if (!attachmentSummaries.some(summary => summary.id === id) && !knownAttachments.has(id)) {
        knownAttachments.set(id, { id, name: id, mime_type: '', size: 0, unavailable: true });
      }
      changed = true;
    }
    if (!changed) return false;
    if (notice === msg('modify.attachments.unavailable')) notice = '';
    renderAttachments();
    paint();
    return true;
  }

  function addFiles(list) {
    if (disposed || sending || !attachmentsEnabled()) return false;
    const picked = fileArray(list);
    if (!picked.length) return false;
    let accepted = 0;
    let rejectedMessage = '';
    for (const raw of picked) {
      const descriptor = attachmentFileDescriptor(raw);
      if (!descriptor) {
        rejectedMessage = msg('modify.composer.unsupportedFile');
        continue;
      }
      const baseSaved = attachmentIds === undefined ? [] : effectiveSaved();
      if (baseSaved.length + draftFiles.length + 1 > MAX_ATTACHMENT_FILES) {
        rejectedMessage = msg('modify.composer.tooManyFiles', { count: MAX_ATTACHMENT_FILES });
        continue;
      }
      if (descriptor.kind === 'image') {
        if (descriptor.size > MAX_IMAGE_BYTES) {
          rejectedMessage = msg('modify.composer.imageTooLarge', { size: formatBytes(MAX_IMAGE_BYTES) });
          continue;
        }
        const imageBytes = draftFiles.filter(item => item.kind === 'image').reduce((sum, item) => sum + item.size, 0)
          + baseSaved.filter(isImageAttachment).reduce((sum, item) => sum + (Number(item.size) || 0), 0);
        if (imageBytes + descriptor.size > MAX_IMAGE_TOTAL_BYTES) {
          rejectedMessage = msg('modify.composer.totalTooLarge', { size: formatBytes(MAX_IMAGE_TOTAL_BYTES) });
          continue;
        }
      } else {
        const textBytes = draftFiles.filter(item => item.kind === 'text').reduce((sum, item) => sum + item.size, 0)
          + baseSaved.filter(isTextAttachment).reduce((sum, item) => sum + (Number(item.size) || 0), 0);
        if (textBytes + descriptor.size > MAX_TEXT_BYTES) {
          rejectedMessage = msg('modify.composer.textTooLarge', { size: formatBytes(MAX_TEXT_BYTES) });
          continue;
        }
      }
      if (accepted === 0 && attachmentIds === undefined) {
        attachmentIds = [];
        attachmentSummaries = [];
        autoCleared = true;
      }
      const item = {
        id: 'file-' + (++draftFileSerial),
        name: descriptor.name,
        mimeType: descriptor.mimeType,
        size: descriptor.size,
        kind: descriptor.kind,
        file: descriptor.file,
        previewUrl: descriptor.kind === 'image' ? createPreviewURL(descriptor.file) : ''
      };
      draftFiles.push(item);
      accepted++;
    }
    if (accepted > 0) notice = rejectedMessage;
    else if (rejectedMessage) notice = rejectedMessage;
    renderAttachments();
    paint();
    return accepted > 0;
  }

  function removeDraftFile(fileId) {
    if (sending) return false;
    const index = draftFiles.findIndex(item => item.id === fileId);
    if (index < 0) return false;
    const [removed] = draftFiles.splice(index, 1);
    releaseAttachmentFiles([removed]);
    if (!draftFiles.length && autoCleared && Array.isArray(attachmentIds) && attachmentIds.length === 0) {
      attachmentIds = undefined;
      attachmentSummaries = [];
      autoCleared = false;
    }
    notice = '';
    renderAttachments();
    paint();
    return true;
  }

  function removeSavedAttachment(attachmentId) {
    if (sending) return false;
    const remaining = effectiveSaved().filter(summary => summary.id !== attachmentId);
    attachmentIds = remaining.map(summary => summary.id);
    attachmentSummaries = remaining;
    autoCleared = false;
    notice = '';
    renderAttachments();
    paint();
    return true;
  }

  function clearAttachments() {
    if (sending) return false;
    releaseAttachmentFiles(draftFiles);
    draftFiles = [];
    if (attachmentIds !== undefined || activeAttachments.length) {
      attachmentIds = [];
      attachmentSummaries = [];
    }
    autoCleared = false;
    notice = '';
    renderAttachments();
    paint();
    return true;
  }

  function dropHintText(surface) {
    if (surface.dropHint) surface.dropHint.hidden = !(surface.dragging && attachmentsEnabled() && !sending);
    surface.form?.classList?.toggle?.('is-dragover', Boolean(surface.dragging && attachmentsEnabled() && !sending));
  }

  function renderSurface(surface, saved, enabled, sendingNow) {
    const clearButton = surface.clear;
    const empty = surface.empty;
    if (surface.active) {
      surface.active.setAttribute?.('aria-label', msg('modify.composer.activeFilesAria'));
      clearChildren(surface.active);
      for (const summary of saved) {
        const chip = document.createElement('span');
        chip.className = 'modify-active-attachment' + (summary.unavailable ? ' is-unavailable' : '');
        chip.setAttribute?.('data-active-attachment-id', summary.id);
        const icon = document.createElement('i');
        icon.className = 'ph ' + (summary.unavailable ? 'ph-warning-circle' : isImageAttachment(summary) ? 'ph-image' : 'ph-file-arrow-down');
        icon.setAttribute?.('aria-hidden', 'true');
        chip.appendChild(icon);
        const name = document.createElement('span');
        name.className = 'modify-attachment-name';
        name.textContent = summary.name;
        chip.appendChild(name);
        const size = document.createElement('span');
        size.className = 'modify-attachment-size';
        size.textContent = summary.unavailable ? msg('modify.attachments.unavailable') : formatBytes(summary.size);
        chip.appendChild(size);
        const remove = document.createElement('button');
        remove.type = 'button';
        remove.className = 'modify-attachment-remove';
        remove.setAttribute?.('data-active-attachment-remove', '');
        remove.setAttribute?.('aria-label', msg('modify.composer.stopUsing', { name: summary.name }));
        remove.disabled = sendingNow;
        const glyph = document.createElement('i');
        glyph.className = 'ph ph-x';
        glyph.setAttribute?.('aria-hidden', 'true');
        remove.appendChild(glyph);
        on(remove, 'click', event => {
          event.preventDefault?.();
          event.stopPropagation?.();
          removeSavedAttachment(summary.id);
        });
        chip.appendChild(remove);
        surface.active.appendChild(chip);
      }
    }
    if (surface.draft) {
      surface.draft.setAttribute?.('aria-label', msg('modify.composer.draftFilesAria'));
      clearChildren(surface.draft);
      for (const item of draftFiles) {
        const chip = document.createElement('span');
        chip.className = 'modify-draft-file' + (sendingNow ? ' is-sending' : '');
        chip.setAttribute?.('data-draft-file-id', item.id);
        if (item.kind === 'image' && item.previewUrl) {
          const image = document.createElement('img');
          image.className = 'modify-draft-thumb';
          image.src = item.previewUrl;
          image.alt = '';
          chip.appendChild(image);
        } else {
          const icon = document.createElement('i');
          icon.className = 'ph ' + (item.kind === 'image' ? 'ph-image' : 'ph-file-arrow-down');
          icon.setAttribute?.('aria-hidden', 'true');
          chip.appendChild(icon);
        }
        const name = document.createElement('span');
        name.className = 'modify-attachment-name';
        name.textContent = item.name;
        chip.appendChild(name);
        const size = document.createElement('span');
        size.className = 'modify-attachment-size';
        size.textContent = formatBytes(item.size);
        chip.appendChild(size);
        const remove = document.createElement('button');
        remove.type = 'button';
        remove.className = 'modify-attachment-remove';
        remove.setAttribute?.('data-draft-file-remove', '');
        remove.setAttribute?.('aria-label', msg('modify.composer.removeFile', { name: item.name }));
        remove.disabled = sendingNow;
        const glyph = document.createElement('i');
        glyph.className = 'ph ph-x';
        glyph.setAttribute?.('aria-hidden', 'true');
        remove.appendChild(glyph);
        on(remove, 'click', event => {
          event.preventDefault?.();
          event.stopPropagation?.();
          removeDraftFile(item.id);
        });
        chip.appendChild(remove);
        surface.draft.appendChild(chip);
      }
    }
    const cleared = saved.length === 0 && draftFiles.length === 0 && attachmentIds !== undefined && activeAttachments.length > 0;
    if (empty) {
      empty.hidden = !cleared;
      empty.textContent = cleared ? msg('modify.composer.filesCleared') : '';
    }
    if (clearButton) clearButton.hidden = sendingNow || (saved.length === 0 && draftFiles.length === 0);
    dropHintText(surface);
    if (surface.attach) {
      surface.attach.hidden = !enabled;
      surface.attach.disabled = !enabled || sendingNow;
    }
    if (surface.input) surface.input.disabled = !enabled || sendingNow;
  }

  function renderAttachments(force = false) {
    if (disposed) return;
    const enabled = attachmentsEnabled();
    const saved = effectiveSaved();
    const signature = JSON.stringify({
      enabled, sending, dragging: attachmentSurfaces.map(surface => Boolean(surface.dragging)),
      activeRevision: activeAttachmentRevision,
      saved: saved.map(summary => [summary.id, summary.name, summary.mime_type, summary.size, Boolean(summary.unavailable)]),
      selection: attachmentIds === undefined ? null : attachmentIds,
      files: draftFiles.map(item => [item.id, item.name, item.size, item.kind, item.previewUrl || ''])
    });
    if (!force && signature === attachmentRenderSignature) return;
    attachmentRenderSignature = signature;
    for (const surface of attachmentSurfaces) {
      const showBar = saved.length > 0 || draftFiles.length > 0 || (attachmentIds !== undefined && activeAttachments.length > 0);
      if (surface.bar) {
        surface.bar.hidden = !showBar;
        surface.bar.setAttribute?.('aria-busy', String(sending));
      }
      renderSurface(surface, saved, enabled, sending);
    }
  }

  function attachFileSurfaces() {
    for (const surface of attachmentSurfaces) {
      if (surface.attach && surface.input) {
        listen(surface.attach, 'click', event => {
          event.preventDefault?.();
          if (!attachmentsEnabled() || sending) return;
          surface.input.click?.();
        });
        listen(surface.input, 'change', () => {
          const files = fileArray(surface.input.files);
          if (files.length && attachmentsEnabled() && !sending) addFiles(files);
          try { surface.input.value = ''; } catch { /* not a real input */ }
        });
      }
      if (surface.clear) {
        listen(surface.clear, 'click', event => {
          event.preventDefault?.();
          clearAttachments();
        });
      }
      if (surface.form) {
        const setDragging = state => {
          if (surface.dragging === state) return;
          surface.dragging = state;
          renderAttachments();
        };
        listen(surface.form, 'dragenter', event => {
          if (!fileListFromDrop(event).length && !Array.from(event?.dataTransfer?.types || []).includes('Files')) return;
          if (attachmentsEnabled() && !sending) {
            event.preventDefault?.();
            setDragging(true);
          }
        });
        listen(surface.form, 'dragover', event => {
          if (!attachmentsEnabled() || sending) return;
          if (!fileListFromDrop(event).length && !Array.from(event?.dataTransfer?.types || []).includes('Files')) return;
          event.preventDefault?.();
          if (event.dataTransfer) { try { event.dataTransfer.dropEffect = 'copy'; } catch { /* read-only */ } }
          setDragging(true);
        });
        listen(surface.form, 'dragleave', event => {
          if (!surface.dragging) return;
          if (event?.relatedTarget && surface.form.contains?.(event.relatedTarget)) return;
          setDragging(false);
        });
        listen(surface.form, 'drop', event => {
          const files = fileListFromDrop(event);
          setDragging(false);
          if (!files.length) return;
          event.preventDefault?.();
          if (attachmentsEnabled() && !sending) addFiles(files);
        });
      }
    }
    const pasteFiles = event => {
      const files = fileListFromClipboard(event);
      if (!files.length || !attachmentsEnabled() || sending) return;
      event.preventDefault?.();
      addFiles(files);
    };
    listen(request, 'paste', pasteFiles);
    if (reply && reply !== request) listen(reply, 'paste', pasteFiles);
  }

  attachFileSurfaces();

  // --------------------------------------------------------------- the draft

  function draft() {
    const snapshot = {
      id: draftId,
      text: request ? request.value.trim() : '',
      ...(connectionId && { connectionId }),
      // A mark travels as context for the agent; it has no note of its own any
      // more, and the draft keeps the field the prompt contract expects.
      marks: currentMarks().map(mark => ({ ...mark, note: '' })),
      frameGeneration: markState.generation,
      frameVersionSeq: markState.versionSeq
    };
    if (draftFiles.length) snapshot.files = draftFiles;
    if (attachmentIds !== undefined) {
      snapshot.attachmentIds = [...attachmentIds];
      snapshot.attachmentSummaries = effectiveSaved().map(summary => ({ ...summary }));
    }
    return snapshot;
  }

  function currentMarks() {
    return Array.isArray(markState.marks) ? markState.marks : [];
  }

  function draftIsEmpty() {
    return !connectionId && draftFiles.length === 0 && attachmentIds === undefined &&
      (request ? String(request.value ?? '').trim() : '') === '';
  }

  // Words are the request. Marks are optional context, so their presence never
  // blocks a send and their absence never makes one.
  function sendable(snapshot = draft()) {
    if (disposed || sending) return false;
    if (snapshot.text === '') return false;
    if (run.phase === 'sending') return false;
    // The session (D) owns one queue slot; a second request waits for it.
    if (run.queued && run.phase !== 'idle') return false;
    if (attachmentProblem(snapshot)) return false;
    return true;
  }

  // Only what is worth a line: a missing attached file, or a mark that points
  // at a document that has gone.
  function hint(snapshot) {
    const unavailable = attachmentProblem(snapshot);
    if (unavailable) return unavailable;
    const stale = snapshot.marks.find(mark => mark.detached);
    return stale ? msg("modify.composer.markOutdated", { number: stale.number }) : '';
  }

  // --------------------------------------------------------------- sending

  // The answer is the admission decision, which every caller but Send itself
  // ignores. New's build hand-off is that caller: it submits the brief once and
  // has to know whether it was accepted, queued, held or refused (modify-build.js).
  async function sendDraft() {
    if (!sendable()) {
      paint();
      const unavailable = attachmentProblem();
      if (unavailable) return { kind: 'rejected', message: unavailable };
      return { kind: 'skipped', message: msg("modify.composer.thereIsNothingToSendYet") };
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
      result = { kind: 'rejected', message: msg("modify.sendFailed") };
    }
    if (disposed) return { kind: 'rejected', message: msg("modify.sendFailed") };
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
      // longer the person's next draft are cleared; the queued slot keeps the
      // file objects and their preview URLs alive until that request lands.
      clearDraftAttachments({ submitted, release: false });
      clearWords(submitted);
      draftId = nextDraftId();
      notice = '';   // the queue card over the bar says it is waiting
    } else {
      notice = result?.message || (result?.kind === 'held'
        ? msg("modify.composer.heldUntilYouReviewItYour")
        : msg("modify.sendFailed"));
    }
    paint();
    return result;
  }

  // Clear only what the send carried away: text that is still exactly what was
  // submitted, and — for an accepted send — the marks that went with it. Mark
  // state belongs to the pen, which is why a mark whose removal has not landed
  // yet simply stays on screen.
  function clearAccepted(submitted) {
    clearDraftAttachments({ submitted, release: true });
    clearWords(submitted);
    for (const mark of submitted.marks) marks.remove?.(mark.id);
  }

  function clearDraftAttachments({ submitted = null, release = false } = {}) {
    if (submitted?.files?.length) {
      const sent = new Set(submitted.files);
      const gone = draftFiles.filter(item => sent.has(item));
      draftFiles = draftFiles.filter(item => !sent.has(item));
      if (release) releaseAttachmentFiles(gone);
    } else if (release && draftFiles.length) {
      releaseAttachmentFiles(draftFiles);
      draftFiles = [];
    }
    if (submitted && submitted.attachmentIds !== undefined) {
      attachmentIds = undefined;
      attachmentSummaries = [];
      autoCleared = false;
    }
  }

  function clearWords(submitted) {
    if (submitted.connectionId === connectionId) connectionId = undefined;
    if (request && request.value.trim() === submitted.text) {
      request.value = '';
      autoGrow();
      // The conversation mirrors the draft through input events.
      if (typeof Event === 'function') request.dispatchEvent?.(new Event('input', { bubbles: true }));
    }
  }

  // ---------------------------------------------------------------- chips

  // Move one pill with the shared draft. A question uses the reply field for
  // its own answer, so the attachment stays with the pending change.
  function syncConnection() {
    if (!connection) return;
    // The request already has its copy while admission is in flight.
    connection.disabled = sending;
    const inChat = layout.surface === 'conversation';
    const visible = connectionId && !(inChat && run.phase === 'asking');
    const field = visible ? (inChat ? reply : request) : null;
    if (field === connectionField) return;
    connectionField?.removeAttribute('aria-describedby');
    connectionField = field;
    connection.hidden = !field;
    request.placeholder = field === request ? msg('modify.composer.askConnection') : requestHint;
    if (!field) return;
    if (connection.parentNode !== field.parentNode) field.before(connection);
    field.setAttribute('aria-describedby', 'modify-connection-name');
  }

  function removeConnection() {
    const field = connectionField;
    if (!field || sending) return;
    connectionId = undefined;
    paint();
    field.focus();
    field.dispatchEvent(new Event('input', { bubbles: true }));
  }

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
      label.setAttribute('aria-label', msg("modify.composer.markLabel", { number: mark.number }));
      label.setAttribute('title', msg("modify.composer.insertMarkLabel", { number: mark.number }));
      on(label, 'click', event => {
        event.preventDefault?.();
        pointAt(mark);
      });
    }
    const remove = chip.querySelector?.('[data-mark-remove]');
    if (remove) {
      remove.setAttribute('aria-label', msg("modify.composer.removeMark", { number: mark.number }));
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
    const phrase = msg("modify.composer.markReference", { number: mark.number });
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

  function captionText() {
    if (sendWindow !== null) return msg("modify.composer.sendingInASecondCancelTo");
    if (voiceNotice) return voiceNotice;
    return captionState.listening ? captionState.text : '';
  }

  function renderCaption() {
    if (!caption) return;
    const words = captionText();
    caption.hidden = disposed || (!captionState.listening && !words);
    caption.classList.toggle('is-listening', captionState.listening);
    stopDictation.hidden = !captionState.listening;
    cancelDictationSend.hidden = sendWindow === null;
    listeningLabel.hidden = !captionState.listening || Boolean(words);
    captionWords.textContent = words;
    caption.style?.setProperty?.('--modify-level', captionState.level.toFixed(2));
  }

  // --------------------------------------------------------------- painting

  function paint() {
    if (disposed) return;
    syncConnection();
    const snapshot = draft();
    const ready = sendable(snapshot);
    if (replySend) replySend.disabled = run.phase !== 'asking' && !ready;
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
    renderAttachments();
    // A live region: rewrite it only when the words change, or a screen reader
    // may read the same sentence again on every keystroke.
    const line = sending ? msg("modify.sending") : (notice || hint(snapshot));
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
      cancelDictation();
    }
    paint();
    if (inModifyArtifact && connectionId) autoGrow();
  }

  // Close the microphone and take back a spoken send. The words stay in the draft.
  function cancelDictation() {
    voice.cancel();
    voiceNotice = '';
    sendWindowCancelQuietly();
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
    connectionId = incoming.connectionId;
    draftId = incoming.id ?? nextDraftId();
    const incomingFiles = Array.isArray(incoming.files) ? incoming.files : [];
    const kept = new Set(incomingFiles);
    releaseAttachmentFiles(draftFiles.filter(item => !kept.has(item)));
    draftFiles = incomingFiles;
    attachmentIds = incoming.attachmentIds;
    attachmentSummaries = normalizeSummaries(incoming.attachmentSummaries);
    autoCleared = false;
    for (const summary of attachmentSummaries) {
      if (!knownAttachments.has(summary.id)) knownAttachments.set(summary.id, summary);
    }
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
    if (caption) caption.hidden = true;
    releaseAttachmentFiles(draftFiles);
    draftFiles = [];
  }

  return {
    setLayout, cancelDictation, setMarks, setRun, restoreDraft, sendDraft,
    setAttachments, reuseAttachments, hasDraftAttachments,
    hasConnection: () => !!connectionId, dispose
  };
}
