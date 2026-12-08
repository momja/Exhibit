import { msg } from './messages.js';

// Dictation for the Modify composer (design §3, "Dictation"). This module owns
// one browser speech-recognition session and remembers where each result
// belongs; the composer owns the draft and writes the words into it.
//
// A destination is either the request (REQUEST_TARGET) or a mark's note, by
// mark id. A result's destination is frozen the first time the browser reports
// it, so a phrase still being finalised when the person starts the next mark
// lands where it was said rather than where they moved on to.
//
// Two phrases are commands, never words: "send it" asks the composer to send
// (through its normal gate, after a cancellable pause) and "scratch that"
// drops the words dictated into the current destination. Neither one deletes a
// mark, touches a version or reaches the artifact: the microphone only edits
// the draft the keyboard would have edited.
//
// Recognition is the browser's own service (Chrome, Safari), so it only exists
// on a secure context and the audio may leave the device. The composer says so
// once before the first use and hides the control where it cannot work.

export const REQUEST_TARGET = 'request';

// Spoken on its own, between pauses, these drive the composer.
const SEND_PHRASE = /^(send|send it|go ahead|do it|that['’]?s it|that['’]?s all)[.!]?$/i;
const SCRATCH_PHRASE = /^(scratch that|never ?mind|delete (that|this)|undo)[.!]?$/i;

// `no-speech` (a pause) and `aborted` (our own stop) are not failures.
const QUIET_ERRORS = new Set(['no-speech', 'aborted']);
const ERROR_REASONS = {
  'not-allowed': msg("modify.voice.microphone_blocked_type_instead"),
  'service-not-allowed': msg("modify.voice.speech_recognition_is_not_allowed_here"),
  'audio-capture': msg("modify.voice.no_microphone_was_found_type_instead"),
  network: msg("modify.voice.speech_recognition_needs_a_connection_type")
};

// The level meter follows the recogniser's own events. A decay timer lets it
// fall back to rest without a second microphone stream (design §3 forbids one).
const LEVEL_FLOOR_MS = 90;
const LEVEL_FALL = 0.14;

// Whether this window can dictate at all, and the sentence that says why not.
// Pure, so the composer can hide the microphone without starting anything.
export function dictationRecognition(speech = window) {
  const Recognition = speech?.SpeechRecognition || speech?.webkitSpeechRecognition;
  if (speech?.isSecureContext === false) {
    return { recognition: null, reason: msg("modify.voice.voice_needs_https_open_the_https") };
  }
  if (typeof Recognition !== 'function') {
    return { recognition: null, reason: msg("modify.voice.this_browser_cannot_transcribe_speech_type") };
  }
  return { recognition: Recognition, reason: '' };
}

// getText(target) is the text already in that destination; setText(target,
// text) replaces it. onCommand receives {kind: 'send'|'scratch', target},
// onState {listening, target, text, level} for the caption, and onNotice a
// sentence to show (a failure, or that a phrase was scratched).
export function connectModifyVoice({
  recognition: Recognition,
  getText,
  setText,
  onCommand = () => {},
  onState = () => {},
  onNotice = () => {}
}) {
  const supported = typeof Recognition === 'function';
  // One live session. Its generation makes late events from a stopped or
  // replaced recogniser harmless.
  let current = null;
  let level = 0;
  let decay = null;
  let disposed = false;

  function report() {
    onState({
      listening: current !== null,
      target: current?.target ?? null,
      text: current ? textFor(current.target) : '',
      level
    });
  }

  // The destination's own words: what was there before dictating, then every
  // result this session owns, in the browser's index order.
  function textFor(target) {
    const spoken = current.results
      .filter(result => result && result.owner === target && !result.command && !result.dropped)
      .map(result => result.text.trim())
      .filter(Boolean);
    return [current.bases.get(target) ?? '', ...spoken].join(' ').replace(/\s+/g, ' ').trim();
  }

  function owners() {
    return new Set(current.results.filter(Boolean).map(result => result.owner));
  }

  // Write everything this session has heard into the destinations that own it,
  // so a late final lands in a field the person has already left.
  function writeAll() {
    if (!current) return;
    for (const owner of owners()) setText(owner, textFor(owner));
  }

  function write(owner) {
    if (!current) return;
    setText(owner, textFor(owner));
  }

  function pulse() {
    level = 1;
    if (decay === null) decay = setTimeout(fadeLevel, LEVEL_FLOOR_MS);
  }

  function fadeLevel() {
    decay = null;
    level = Math.max(0, level - LEVEL_FALL);
    report();
    if (current && level > 0) decay = setTimeout(fadeLevel, LEVEL_FLOOR_MS);
  }

  function stopLevel() {
    if (decay !== null) clearTimeout(decay);
    decay = null;
    level = 0;
  }

  function start(target) {
    let recognition;
    try {
      recognition = new Recognition();
    } catch {
      onNotice(msg("modify.voice.voice_did_not_start_type_instead"));
      return;
    }
    const session = {
      recognition,
      target,
      results: [],
      bases: new Map([[target, getText(target) ?? '']]),
      wanted: true
    };
    recognition.continuous = true;
    recognition.interimResults = true;
    recognition.lang = window.navigator?.language || 'en-US';
    recognition.onresult = event => onResult(session, event);
    recognition.onerror = event => onError(session, event);
    recognition.onend = () => onEnd(session);
    recognition.onsoundstart = () => pulse();
    current = session;
    try {
      recognition.start();
    } catch {
      current = null;
      onNotice(msg("modify.voice.voice_did_not_start_type_instead"));
      return;
    }
    report();
  }

  function onResult(session, event) {
    if (session !== current) return;
    for (let index = event.resultIndex ?? 0; index < event.results.length; index++) {
      const reported = event.results[index];
      // Index ownership is frozen on first sight: a final arriving later keeps
      // the destination it was spoken into.
      const result = session.results[index] ??= { owner: session.target, text: '', final: false };
      result.text = reported?.[0]?.transcript ?? '';
      result.final = Boolean(reported?.isFinal);
      if (result.final && result.owner === session.target) readCommand(result);
      // A command may have stopped the session mid-result; nothing more to do.
      if (session !== current) return;
    }
    pulse();
    writeAll();
    report();
  }

  function readCommand(result) {
    const said = result.text.trim();
    if (SEND_PHRASE.test(said)) {
      result.command = true;
      // Stop first so the words just before "send it" are final when the
      // composer freezes them, then let the composer's pause run.
      onCommand({ kind: 'send', target: result.owner });
      stop();
      return;
    }
    if (SCRATCH_PHRASE.test(said)) {
      result.command = true;
      // Drop only what dictation added here: the typed text stays. The result
      // keeps its slot so a revision of the same index cannot resurrect it.
      for (const other of current.results) {
        if (other?.owner === result.owner) other.dropped = true;
      }
      write(result.owner);
      report();
      onNotice(msg("modify.voice.scratched_only_what_you_typed_is"));
    }
  }

  function onError(session, event) {
    if (session !== current) return;
    const code = event?.error;
    if (QUIET_ERRORS.has(code)) return;
    fail(ERROR_REASONS[code] ?? msg("modify.voice.voice_stopped_type_instead"));
  }

  function onEnd(session) {
    if (session !== current) return;
    // Keep whatever was half-heard; it is the person's own wording.
    writeAll();
    const target = session.target;
    current = null;
    // A browser may end a continuous session on its own. Carry on if the
    // person has not asked to stop.
    if (session.wanted && !disposed) {
      start(target);
      return;
    }
    stopLevel();
    report();
  }

  // Stop listening, letting the last words land where they belong.
  function stop() {
    const session = current;
    if (!session) return;
    session.wanted = false;
    writeAll();
    try {
      session.recognition.stop();
    } catch {
      onEnd(session);
    }
  }

  // Stop now, keeping what is already in the fields and ignoring anything the
  // recogniser reports afterwards.
  function cancel() {
    const session = current;
    current = null;
    stopLevel();
    if (session) {
      session.wanted = false;
      try {
        session.recognition.abort();
      } catch { /* Already gone. */ }
    }
    report();
  }

  // A refusal or a failure: keep the words that were heard, stop listening,
  // and say why so the person can type instead.
  function fail(reason) {
    if (current) writeAll();
    cancel();
    onNotice(reason);
  }

  // Talk into `target`: continue this session if one is running, otherwise
  // start one. Returns whether dictation is available at all.
  function listen(target) {
    if (disposed) return false;
    if (!supported) {
      onNotice(msg("modify.voice.this_browser_cannot_transcribe_speech_type"));
      return false;
    }
    if (current) {
      writeAll();
      current.target = target;
      if (!current.bases.has(target)) current.bases.set(target, getText(target) ?? '');
      report();
      return true;
    }
    start(target);
    return true;
  }

  function dispose() {
    if (disposed) return;
    disposed = true;
    cancel();
  }

  return {
    listen,
    stop,
    cancel,
    dispose,
    get supported() { return supported; },
    get listening() { return current !== null; }
  };
}
