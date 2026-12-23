/* Modify mode's shell (Exh-64uv): intent, surface, the edge light, the phone's
 * pull gesture and the layout of the live frame.
 *
 * The artifact page in Use is one full-window frame and a bar. Modify turns the
 * same frame into the thing being changed: it draws the Siri-style edge light,
 * swaps the bar's controls for the pill, and lets the conversation take the
 * screen with the artifact floating over it as a live picture, without ever moving,
 * re-parenting or reloading the frame. That last rule is the whole point of the
 * module's shape: every transition is a transform on the stage, so the artifact
 * keeps its browsing context — its scroll position, its half-typed input, its
 * running JavaScript — from one end of a change to the other.
 *
 * Four feature modules are injected, each owning one job (design §5):
 *   marks    B — the pen, capture and ink
 *   composer C — the request, its marks' notes and dictation
 *   session  D — runs, the transcript, questions and the queue
 *   outcome  E — progress, version checks, refresh and Undo
 * Nothing here reaches into the artifact's document, issues a session request or
 * reloads a preview: a layout transition is a transform and nothing else.
 *
 * The wiring module (modify-services.js) is what connects them, because each
 * wants a callback that points back at this shell — see attachServices.
 *
 * This module no longer reads the URL: how a page load arrived (Modify, a build
 * handoff, a conversation to read, a run to watch) is decided by
 * modify-shell-controller.js, which parses the query once, spends the transient
 * flags and calls the module that owns the destination. `parseModifyEntry` and
 * `modifyEntryURL` below are the whole contract for that (Exh-xj41).
 */

import { msg } from './messages.js';
import { showHelpTipOnce } from './help-tip.js';
import {
  DRAG_SLOP_PX, arrowMove, floatSize, parsePlacement, placementBox, pointerVelocity,
  releaseCorner, tuckEdgeAt, tuckFraction, untuck
} from './modify-float.js';

// 760px is where the window is wide: the conversation reads in a column there,
// and the floating picture grows to the margin beside it.
const WIDE_MIN_WIDTH_PX = 760;
// Inputs with no text of their own: a key pressed on one is not that field's.
const NON_TEXT_INPUTS = new Set(['button', 'checkbox', 'color', 'file', 'hidden', 'image', 'radio', 'range', 'reset', 'submit']);
// The bench of light around the artifact on a wide screen, in CSS pixels.
// Modify sets the artifact a little back from its edges at every width, so the
// light has a margin to sit in around it rather than across it.
const BENCH_INSET_PX = 12;
const PHONE_INSET_PX = 9;
// The artifact's corner while it is set back, at the size it is seen.
const STAGE_RADIUS_PX = 16;
// The light hugs the artifact's edge from outside, this far out.
const GLOW_GAP_PX = 2;
// Longest surface move (modify-shell.css --modify-surface-motion) plus a frame.
const SURFACE_SETTLE_MS = 500;
// The air between the artifact's bottom edge and Modify's bar.
const BAR_CLEARANCE_GAP_PX = 8;
// The floating picture's corner, and the air it keeps from the window's edges
// and from the conversation's header and reply row.
const THUMBNAIL_RADIUS_PX = 14;
const FLOAT_MARGIN_PX = 12;
const FLOAT_MARGIN_WIDE_PX = 16;
// The conversation's reading column on a wide window (modify-shell.css
// --modify-column): the picture is sized to the margin beside it.
const READING_COLUMN_PX = 640;
// Where the picture was last left, for this browser: a place someone chose is
// worth keeping between visits, and nothing about it is private.
const FLOAT_STORAGE_KEY = 'exhibit:modify-float';
const ABOVE_GAP_PX = 8;

// The phone pull (design §1, "Phone pull"). One set of thresholds, named so a
// device test can argue with a number rather than a literal.
const PULL_SLOP_PX = 10;          // travel before the gesture decides what it is
const PULL_UP_RATIO = 1.35;       // upward travel per unit of sideways travel
const PULL_COMMIT_PX = 96;        // a deliberate pull this far opens the surface
const PULL_FLICK_MIN_PX = 36;     // ...or this far, if it was fast
const PULL_FLICK_VELOCITY = 0.55; // px per ms upward, over the final window
const PULL_VELOCITY_WINDOW_MS = 80;
const CLICK_SUPPRESSION_MS = 400;

// The entrance (design §1): light rises from the bottom edge, meets at the top
// over roughly 450ms, and its swell settles shortly after.
const REVEAL_MS = 450;
const SETTLE_MS = 900;
const PULSE_MS = 600;

/* Where a page load goes, read once from the URL (Exh-xj41).
 *
 * The detail page is reachable at five addresses that mean "do something when
 * you open": ?modify=1 (enter Modify), ?modify=1&build=1 (send a build brief
 * stored in this tab), ?conversation=SID (read a saved conversation),
 * ?live=SID (watch a running one) and ?saved_session=SID (this page's own
 * conversation, recorded so a reload takes it back, Exh-f6ok). This function turns the query into one of
 * those decisions and nothing else — the controller is what calls the shell,
 * the history panel or the session with it, because those are the modules that
 * do the work.
 *
 * liveSession is the id the server put in data-modify-live-session after
 * checking it belongs to this owner and this artifact. A `live` in the URL
 * that the server did not confirm is not watched: it is read as the transcript
 * of the same name, which is what a link to a settled, expired or fabricated
 * run should fall back to. Canonical precedence: a confirmed live link wins
 * over `conversation`, which wins over entering Modify, which wins over
 * nothing.
 */
export function parseModifyEntry(search, { liveSession = '', reloadSession = false } = {}) {
  const params = new URLSearchParams(search || '');
  const requestedLive = params.get('live') || '';
  if (requestedLive && requestedLive === liveSession) return { kind: 'live', sessionId: requestedLive };
  const conversation = params.get('conversation') || requestedLive;
  if (conversation) return { kind: 'conversation', sessionId: conversation };
  // The address a page records for its own conversation (Exh-f6ok). A reload
  // takes it back when the server confirmed the process is still running;
  // otherwise what was kept of it is read, like any settled run.
  const saved = params.get('saved_session') || '';
  if (saved) {
    if (reloadSession && saved === liveSession) return { kind: 'reload', sessionId: saved };
    return { kind: 'conversation', sessionId: saved };
  }
  if (params.get('modify') !== '1') return { kind: 'none' };
  if (params.get('build') === '1') return { kind: 'build' };
  return { kind: 'modify' };
}

/* The address left after the transient entry flags are spent: `modify` and
 * `build` describe how this load arrived, so keeping them would make a reload
 * repeat the entry, while `conversation` and `live` name what is being read and
 * stay bookmarkable. */
export function modifyEntryURL(location, entry) {
  const params = new URLSearchParams(location?.search || '');
  params.delete('modify');
  params.delete('build');
  params.delete('connection');
  // A saved_session that is now only a transcript is named as one, so the
  // address keeps reading it and stops asking to reattach.
  if (entry?.kind === 'conversation' && params.get('saved_session') === entry.sessionId) {
    params.delete('saved_session');
    params.set('conversation', entry.sessionId);
  }
  const query = params.toString();
  const path = location?.pathname || '';
  const hash = location?.hash || '';
  return path + (query ? '?' + query : '') + hash;
}

export function connectModifyShell({ root, services: initialServices = null }) {
  let services = initialServices || {};
  let history = null;
  const state = { intent: 'use', surface: 'artifact', run: 'idle', pen: 'off' };

  const listeners = [];
  function listen(target, type, handler, options) {
    if (!target?.addEventListener) return;
    target.addEventListener(type, handler, options);
    listeners.push(() => target.removeEventListener(type, handler, options));
  }
  const byId = (id) => root.querySelector?.(id) || null;
  const viewport = () => ({ width: window.innerWidth || 0, height: window.innerHeight || 0 });
  const clock = () => (typeof performance !== 'undefined' && typeof performance.now === 'function' ? performance.now() : Date.now());
  const stampOf = (event) => (Number.isFinite(event?.timeStamp) ? event.timeStamp : Date.now());
  const clamp = (value, low, high) => Math.min(high, Math.max(low, value));
  const lerp = (from, to, progress) => from + (to - from) * progress;
  const round = (value) => Math.round(value * 100) / 100;

  const elements = {
    bar: byId('#pip'),
    above: byId('#modify-draft'),
    stage: byId('#modify-stage'),
    glow: byId('#modify-glow'),
    conversation: byId('#modify-conversation'),
    conversationHead: byId('.modify-conversation-head'),
    conversationFoot: byId('.modify-conversation-foot'),
    conversationHeading: byId('#modify-conversation-heading'),
    conversationStatus: byId('#modify-conversation-status'),
    conversationOpen: byId('#modify-conversation-open'),
    conversationClose: byId('#modify-conversation-close'),
    float: byId('#modify-float'),
    transcript: byId('.modify-transcript'),
    currentConversation: byId('#modify-current-conversation'),
    reply: byId('#modify-reply-text'),
    replyForm: byId('#modify-reply'),
    replyStatus: byId('#modify-reply-status'),
    replyLabel: byId('#modify-reply-label'),
    messages: byId('#messages'),
    draftCarry: byId('#modify-draft-carry'),
    draftCarryText: byId('#modify-draft-carry-text'),
    draftCarryReturn: byId('#modify-draft-carry-return'),
    grabber: byId('#modify-grabber'),
    done: byId('#modify-done'),
    penToggle: byId('#modify-pen-toggle'),
    penHelp: byId('#modify-pen-help'),
    request: byId('#modify-request'),
    enterTriggers: Array.from(root.querySelectorAll?.('[data-modify-enter]') || []),
    questionLoadError: byId('#interaction-load-error'),
    questionRetry: byId('#interaction-retry'),
    status: byId('#modify-status')
  };

  function focus(target) {
    target?.focus?.({ preventScroll: true });
  }

  // A question's heading is a <legend>, and a legend is a caption rather than a
  // control: focus() on it does nothing until it is made programmatically
  // focusable. A real control keeps the tab order it already has.
  const TAB_CONTROLS = ['A', 'BUTTON', 'INPUT', 'SELECT', 'SUMMARY', 'TEXTAREA'];
  function focusReadingTarget(element) {
    const tag = element?.tagName?.toUpperCase?.() || '';
    if (!TAB_CONTROLS.includes(tag) && element?.getAttribute?.('tabindex') == null) {
      element?.setAttribute?.('tabindex', '-1');
    }
    focus(element);
  }

  // -------------------------------------------------------------- the state
  //
  // Three independent values (design §1) written to the root's data attributes,
  // which is what the stylesheet keys off. Only this module writes them.
  let laidOutSurface = null;
  let lastKeyboardInset = 0;
  function applyState() {
    // Whatever takes the conversation away mid-drag (a question settling, a
    // close) takes the drag with it: the picture it was moving is gone.
    if (state.surface !== 'conversation') {
      dropFloatDrag();
      peek = false;
      peekHold = null;
    }
    // A change of surface moves the artifact; its light waits until it lands.
    if (laidOutSurface !== null && laidOutSurface !== state.surface) glow.settle();
    laidOutSurface = state.surface;
    root.dataset.intent = state.intent;
    root.dataset.surface = state.surface;
    root.dataset.run = state.run;
    root.dataset.pen = state.pen;
    if (forcedByAgent) root.dataset.forced = 'true';
    else delete root.dataset.forced;
    lockBar(state.intent === 'modify' || state.surface === 'conversation');
    layout();
    applyKeyboardInset();
    applyServices();
  }

  function applyServices() {
    // Capture is armed only for Modify, on the artifact, with the pen down: a
    // tap in a tool has to stay a tap, and the conversation covers the frame.
    const capturing = state.intent === 'modify' && state.surface === 'artifact' && state.pen === 'on';
    services.marks?.setEnabled?.(capturing);
    services.marks?.setVisible?.(state.intent === 'modify' && state.surface === 'artifact');
    services.composer?.setLayout?.({ intent: state.intent, surface: state.surface, pen: state.pen });
    forwardMarks();
  }

  // B emits snapshots through its own onChange, which the wiring module may
  // point at composer.setMarks directly. These life-cycle forwards are what
  // keeps the composer right even when it does not, and setMarks on the handle
  // is where a wiring module can route B's callback instead.
  function forwardMarks() {
    const snapshot = services.marks?.getState?.();
    if (snapshot) services.composer?.setMarks?.(snapshot);
  }

  // While Modify (or the conversation) owns the page, pip.js holds the bar's
  // reservation and compaction still: the pill is a different control set in
  // the same place, and re-measuring would resize the artifact under the
  // person's hands mid-mark.
  let barLocked = false;
  function lockBar(locked) {
    if (locked === barLocked) return;
    barLocked = locked;
    document.dispatchEvent(new CustomEvent('jigsmith:modify-bar-lock', { detail: { locked } }));
  }

  // ------------------------------------------------------------- the layout
  //
  // A box is where the artifact is *drawn*: {x, y, width, height} in viewport
  // pixels. The stage's layout size never changes, so no resize handler inside
  // the artifact fires and its logical viewport stays what it was.
  function stageSize() {
    const stage = elements.stage;
    const size = viewport();
    return {
      width: stage?.offsetWidth || size.width || 1,
      height: stage?.offsetHeight || size.height || 1
    };
  }

  // Whether the artifact sits in the bar's band (the default) rather than
  // running under the bar (the jigsmith-bar overlay opt-in).
  function inBand() {
    return document.body?.classList?.contains?.('pip-inset') !== false;
  }

  // Where Modify's bar begins, measured from the stage's top, at rest: taken
  // while the field holds one line, so a longer message growing the bar does
  // not resize the artifact under the person's hands.
  let restingClearance = null;
  function measureClearance() {
    if (state.intent !== 'modify' || (elements.request && elements.request.value !== '')) return;
    const bar = elements.bar?.getBoundingClientRect?.();
    if (!bar || !bar.height) return;
    restingClearance = Math.round(bar.top - stageFrame().top - BAR_CLEARANCE_GAP_PX);
  }

  // An overlay artifact keeps the bar's height in var(--jigsmith-bar) to keep
  // its own controls clear. In Modify the bar is taller and the artifact is set
  // back, so it is told how much of it the bar covers now, in its own pixels.
  let reportedCover = null;
  function reportBarCover(box, size) {
    let cover = null;
    if (state.intent === 'modify' && state.surface === 'artifact' && !inBand()) {
      const bar = elements.bar?.getBoundingClientRect?.();
      const scale = size.width > 0 ? box.width / size.width : 1;
      if (bar && bar.height && scale > 0) {
        const barTop = bar.top - stageFrame().top;
        cover = Math.max(0, Math.round((box.y + box.height - barTop + BAR_CLEARANCE_GAP_PX) / scale));
      }
    }
    if (cover === reportedCover) return;
    reportedCover = cover;
    document.dispatchEvent(new CustomEvent('jigsmith:modify-bar-cover', { detail: { height: cover } }));
  }

  // The light stops drawing while the stylesheet has it faded out for a
  // tucked or dragged picture, and starts again where it left off.
  function syncGlowSeen() {
    glow.setUnseen(isTucked() || Boolean(root.classList?.contains?.('modify-float-dragging')));
  }

  // The stage's own box, before any transform: the light is laid over the same
  // area, outside it in the page, and the artifact's box is relative to it.
  function stageFrame() {
    const stage = elements.stage;
    const size = stageSize();
    return { left: stage?.offsetLeft || 0, top: stage?.offsetTop || 0, width: size.width, height: size.height };
  }

  // The light's canvas runs from the stage's corner to the window's foot: the
  // floating picture can sit lower than the stage's own area reaches.
  function lightFrame() {
    const frame = stageFrame();
    return { ...frame, height: Math.max(frame.height, viewport().height - frame.top) };
  }

  function fitInto(space, size) {
    const scale = Math.min(space.width / size.width, space.height / size.height);
    const width = size.width * scale;
    const height = size.height * scale;
    return {
      x: space.x + (space.width - width) / 2,
      y: space.y + (space.height - height) / 2,
      width,
      height
    };
  }

  // ------------------------------------------------------ the floating picture
  //
  // While the conversation is open it owns the window, and the artifact floats
  // over it as a live picture: docked in a corner, or tucked against a side
  // with a sliver showing (modify-float.js holds the rules). The picture keeps
  // to the area the conversation leaves free, below its header and above its
  // reply row, so it never sits on the controls that run the conversation.
  let placement = loadPlacement();
  let floatDrag = null;

  function loadPlacement() {
    try {
      return parsePlacement(JSON.parse(window.localStorage?.getItem?.(FLOAT_STORAGE_KEY) || 'null'));
    } catch {
      return parsePlacement(null);
    }
  }

  function savePlacement() {
    try { window.localStorage?.setItem?.(FLOAT_STORAGE_KEY, JSON.stringify(placement)); } catch { /* private mode */ }
  }

  function floatArea() {
    const size = viewport();
    const margin = size.width >= WIDE_MIN_WIDTH_PX ? FLOAT_MARGIN_WIDE_PX : FLOAT_MARGIN_PX;
    const head = elements.conversationHead?.getBoundingClientRect?.();
    const foot = elements.conversationFoot?.getBoundingClientRect?.();
    const top = (head && head.height ? head.bottom : 0) + margin;
    const bottom = (foot && foot.height ? foot.top : size.height) - margin;
    return { x: margin, y: top, width: Math.max(1, size.width - 2 * margin), height: Math.max(1, bottom - top) };
  }

  function floatBox(size, shown = shownPlacement()) {
    const area = floatArea();
    const picture = floatSize(size, viewport(), READING_COLUMN_PX, area);
    return placementBox(shown, picture, area, viewport());
  }

  // While the agent waits on an answer, the question arrives just above the
  // reply row, which is where a bottom corner is: the picture rises to the top
  // corner on its side until the question is settled, without forgetting
  // where it was put. It stays in view (the question is about the artifact),
  // and a tucked picture stays tucked.
  //
  // And whenever something to read or press is under the picture's corner,
  // it steps aside to a peeking tab on its side (see `peek`), coming back as
  // soon as the corner is clear. It is never left sitting on the words.
  function shownPlacement({ peeking = peek } = {}) {
    if (placement.mode !== 'corner') return placement;
    let corner = placement.corner;
    if (state.run === 'asking' && corner[0] === 'b') corner = 't' + corner[1];
    if (peeking) return { mode: 'tucked', edge: corner[1] === 'l' ? 'left' : 'right', yFraction: corner[0] === 't' ? 0 : 1 };
    return { mode: 'corner', corner };
  }

  // ----------------------------------------------------------- stepping aside
  //
  // `peek` is true while the transcript has text or a control under the
  // picture's corner. It is never stored: the corner the person chose is still
  // the corner, and the picture returns to it on its own. A tap on the peeking
  // tab brings it back over the words on purpose, and that holds until the
  // person next scrolls the transcript a little way.
  let peek = false;
  let peekHold = null;            // the scrollTop the person brought it back at
  const PEEK_HOLD_SCROLL_PX = 48;
  const PEEK_RETURN_SETTLE_MS = 260;
  const PEEK_MOTION_MS = 200;     // modify-shell.css .modify-float-quick
  let lastTranscriptScroll = -Infinity;
  let peekReturnTimer = 0;
  let quickTimer = 0;

  // Whether a box reaches over the reading column's span.
  function overColumn(box) {
    const width = viewport().width;
    const columnLeft = Math.max(FLOAT_MARGIN_PX, (width - READING_COLUMN_PX) / 2);
    return box.x < width - columnLeft && box.x + box.width > columnLeft;
  }

  // Where the picture would be if nothing were under it.
  function cornerBox() {
    return floatBox(stageSize(), shownPlacement({ peeking: false }));
  }

  function evaluatePeek() {
    let next = false;
    if (state.surface === 'conversation' && !floatDrag && placement.mode === 'corner' && peekHold === null) {
      next = contentUnder(cornerBox());
    }
    if (next === peek) return;
    // It steps aside at once, but comes back only once the reading has
    // settled, so a picture never pops in and out under a moving page.
    if (!next && Date.now() - lastTranscriptScroll < PEEK_RETURN_SETTLE_MS) {
      clearTimeout(peekReturnTimer);
      peekReturnTimer = setTimeout(schedulePeek, PEEK_RETURN_SETTLE_MS);
      return;
    }
    setPeek(next);
  }

  // Stepping aside is quicker than opening the conversation: it is getting out
  // of the way of the reading, not a change of surface.
  //
  // Only for moves made while reading: the conversation's own opening keeps
  // its 440ms even if words are under the corner as it arrives.
  function setPeek(next, { quick = Date.now() - lastTranscriptScroll < PEEK_RETURN_SETTLE_MS * 2 } = {}) {
    peek = next;
    if (state.surface !== 'conversation') return;
    if (quick) {
      root.classList?.add('modify-float-quick');
      clearTimeout(quickTimer);
      quickTimer = setTimeout(() => root.classList?.remove('modify-float-quick'), PEEK_MOTION_MS + 60);
    }
    layout();
  }

  // Reading resumes: the picture steps aside before the words reach it, and
  // the corner is looked at again once the scrolling stops.
  //
  // That includes a picture the person brought back over the words: they
  // looked, and reading again is them saying they are done looking.
  function readingResumed() {
    if (peek || placement.mode !== 'corner' || state.surface !== 'conversation' || floatDrag) return;
    peekHold = null;
    // A picture in the margin beside the column can never meet the words:
    // it stays put rather than moving for nothing.
    if (!overColumn(cornerBox())) return;
    const scroller = elements.transcript;
    if (!scroller || (scroller.scrollHeight ?? 0) <= (scroller.clientHeight ?? 0)) return;
    lastTranscriptScroll = Date.now();
    setPeek(true, { quick: true });
    // A gesture that moves nothing (at the end of the transcript) is followed
    // by no scroll, so the corner is looked at again once it would have settled.
    clearTimeout(peekReturnTimer);
    peekReturnTimer = setTimeout(schedulePeek, PEEK_RETURN_SETTLE_MS);
  }

  // Whether anything the person reads or presses in the transcript lies under
  // `box`: a line of text or a control, measured where the browser drew it.
  // Empty space, the column's own padding and its wrappers do not count. A
  // branch that lies wholly above or below the box is skipped unread, so a
  // long conversation costs the few messages near the picture, not all of it.
  // Keep a permission disclosure together, including the space between
  // the version, warning and controls when a revised card replaces it.
  const READABLE_OR_PRESSABLE = 'button, a[href], input, select, textarea, img, svg, canvas, video, [role="button"], form[data-permission]';
  function contentUnder(box) {
    const scroller = elements.transcript;
    const view = scroller?.getBoundingClientRect?.();
    if (!view || !view.height || typeof document.createTreeWalker !== 'function') return false;
    const area = {
      left: Math.max(box.x, view.left),
      top: Math.max(box.y, view.top),
      right: Math.min(box.x + box.width, view.right),
      bottom: Math.min(box.y + box.height, view.bottom)
    };
    if (area.right <= area.left || area.bottom <= area.top) return false;
    const overlaps = (rect) => rect.width > 0 && rect.height > 0
      && rect.left < area.right && rect.right > area.left && rect.top < area.bottom && rect.bottom > area.top;
    const ELEMENT = 1;
    const walker = document.createTreeWalker(scroller, 1 | 4 /* SHOW_ELEMENT | SHOW_TEXT */, {
      acceptNode(node) {
        if (node.nodeType !== ELEMENT) return 1;                      // FILTER_ACCEPT
        const rect = node.getBoundingClientRect();
        // Only a box that holds everything inside it says where its children
        // are: one with no size (display: contents) or whose content spills
        // past it (a wrapper shorter than its view) is never a reason to skip.
        const contained = (rect.width > 0 || rect.height > 0) && (node.scrollHeight ?? 0) <= rect.height + 1;
        return contained && (rect.bottom <= area.top || rect.top >= area.bottom) ? 2 : 1;  // REJECT : ACCEPT
      }
    });
    const range = document.createRange();
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      if (node.nodeType === ELEMENT) {
        if (node.matches?.(READABLE_OR_PRESSABLE) && overlaps(node.getBoundingClientRect())) return true;
        continue;
      }
      if (!node.nodeValue.trim()) continue;
      range.selectNodeContents(node);
      for (const rect of range.getClientRects()) if (overlaps(rect)) return true;
    }
    return false;
  }

  // Scrolling and streaming are frequent; the question is asked once a frame.
  let peekFrame = 0;
  function schedulePeek() {
    if (peekFrame) return;
    if (typeof window.requestAnimationFrame !== 'function') { evaluatePeek(); return; }
    let ran = false;
    const frame = window.requestAnimationFrame(() => {
      ran = true;
      peekFrame = 0;
      evaluatePeek();
    });
    if (!ran) peekFrame = frame;
  }

  function holdPicture() {
    peek = false;
    peekHold = elements.transcript?.scrollTop ?? 0;
    layout();
  }

  // Where the artifact is drawn on the conversation surface: its picture, or
  // wherever a drag is carrying it.
  function conversationBox(size) {
    return floatDrag?.box || floatBox(size);
  }

  // The conversation's header and reply row cannot be measured while it is
  // display:none, and a pull needs the picture's corner before the surface
  // opens. Showing the (still invisible) conversation for the length of one
  // measurement is the honest way to learn it: no layout of the artifact is
  // involved, only the host chrome's.
  function measurableConversationBox(size) {
    if (state.surface === 'conversation' || !elements.conversation) return conversationBox(size);
    root.classList?.add('modify-measuring');
    const box = conversationBox(size);
    root.classList?.remove('modify-measuring');
    return box;
  }

  function artifactBox(size) {
    const wide = viewport().width >= WIDE_MIN_WIDTH_PX;
    // The conversation draws the artifact as its floating picture.
    if (state.surface === 'conversation') return conversationBox(size);
    // Modifying, the artifact is set back a little on every side.
    if (state.intent === 'modify') {
      const inset = wide ? BENCH_INSET_PX : PHONE_INSET_PX;
      const { width, height } = size;
      // An artifact in the bar's band ends above it; Modify's bar is taller, so
      // the artifact is fitted above that instead and nothing of it is covered.
      // An overlay artifact runs under the bar by design and is told how much
      // of it the bar covers (barCover) rather than being shrunk to clear it.
      let bottom = height - inset;
      if (state.intent === 'modify' && state.surface === 'artifact' && inBand() && restingClearance !== null) {
        bottom = Math.min(bottom, restingClearance);
      }
      return fitInto({
        x: inset,
        y: inset,
        width: Math.max(1, width - 2 * inset),
        height: Math.max(1, bottom - inset)
      }, size);
    }
    return { x: 0, y: 0, width: size.width, height: size.height };
  }

  function isThumbnail() {
    return state.surface === 'conversation';
  }

  function isTucked() {
    return isThumbnail() && !floatDrag && shownPlacement().mode === 'tucked';
  }

  function drawStage(box, size) {
    const stage = elements.stage;
    if (!stage) return;
    const scale = size.width > 0 ? box.width / size.width : 1;
    const identity = Math.abs(scale - 1) < 0.001 && Math.abs(box.x) < 0.5 && Math.abs(box.y) < 0.5;
    if (stage.style) {
      stage.style.transformOrigin = '0 0';
      stage.style.transform = identity ? '' : `translate(${round(box.x)}px, ${round(box.y)}px) scale(${scale.toFixed(4)})`;
    }
    // The thumbnail is a picture of the artifact, not a second copy of it: it is
    // out of the tab order and inert, and the handle laid over it is the way back.
    setInert(stage, isThumbnail());
    stage.classList?.toggle('modify-thumbnail', isThumbnail());
    // The stage is scaled, so its corners are drawn at the size they will be seen.
    const corner = isThumbnail() ? THUMBNAIL_RADIUS_PX : STAGE_RADIUS_PX;
    if (stage.style) {
      stage.style.borderRadius = identity ? '' : `${round(corner / scale)}px`;
      stage.style.overflow = identity ? '' : 'hidden';
    }
    placeHandle(box);
  }

  // The handle is laid exactly over the picture, so pressing what you see is
  // pressing the button; tucked, it says it brings the artifact back. It moves
  // the way the picture does, by transform on the same curve, so the two
  // travel as one in a drag and a snap alike.
  function placeHandle(box) {
    const handle = elements.float;
    if (!handle?.style) return;
    const shown = isThumbnail();
    handle.style.transform = shown ? `translate(${round(box.x)}px, ${round(box.y)}px)` : '';
    handle.style.width = shown ? `${round(box.width)}px` : '';
    handle.style.height = shown ? `${round(box.height)}px` : '';
    const tucked = isTucked();
    if (tucked) handle.dataset.tucked = shownPlacement().edge;
    else delete handle.dataset.tucked;
    // The picture's side of a narrow transcript keeps a gutter for its tab,
    // whether it is showing, peeking or tucked, so stepping aside never
    // rewraps the words being read; only moving it across changes the side.
    if (shown) root.dataset.floatSide = sideOf(shownPlacement());
    else delete root.dataset.floatSide;
    const label = tucked ? handle.dataset.labelTucked : handle.dataset.labelOpen;
    if (label) handle.setAttribute('aria-label', label);
  }

  function sideOf(shownAt) {
    return shownAt.mode === 'tucked' ? shownAt.edge : shownAt.corner[1] === 'l' ? 'left' : 'right';
  }

  const KEYBOARD_SETTLE_MS = 350;   // quiet after the last resize: it has landed
  const KEYBOARD_FOLLOW_MS = 1500;  // the longest a keyboard takes to arrive
  let stopFollowing = null;
  // Into view now, and again on every step of the on-screen keyboard's
  // arrival (it can resize the visual viewport more than once), with a last
  // look once it has been still for a moment: the question with its field
  // when they fit together, and a question too tall to fit above the
  // keyboard gives way to its field, which is where the person is typing.
  // Following stops when the field loses focus, the card closes, another
  // question takes over, or the keyboard has had all the time it needs.
  function keepInView(element, field = null) {
    stopFollowing?.();
    const bring = () => {
      // The floating controls cover the top of the transcript's box.
      const covered = elements.conversationHead?.getBoundingClientRect?.()?.height ?? 0;
      const room = (elements.transcript?.clientHeight ?? Infinity) - covered;
      const tall = field && (element?.getBoundingClientRect?.()?.height ?? 0) > room;
      (tall ? field : element)?.scrollIntoView?.({ block: 'nearest' });
    };
    window.requestAnimationFrame?.(bring);
    const visual = window.visualViewport;
    if (!visual?.addEventListener) return;
    let settle = 0;
    let resized = false;
    const onResize = () => {
      resized = true;
      bring();
      clearTimeout(settle);
      settle = setTimeout(() => { bring(); stop(); }, KEYBOARD_SETTLE_MS);
    };
    const stop = () => {
      visual.removeEventListener('resize', onResize);
      field?.removeEventListener?.('blur', stop);
      clearTimeout(settle);
      clearTimeout(limit);
      if (stopFollowing === stop) stopFollowing = null;
    };
    // Where no keyboard ever resized anything (a desktop), the limit only lets
    // go: the person may have scrolled away since, and is not pulled back.
    const limit = setTimeout(() => { if (resized) bring(); stop(); }, KEYBOARD_FOLLOW_MS);
    visual.addEventListener('resize', onResize);
    field?.addEventListener?.('blur', stop);
    stopFollowing = stop;
  }

  function setNoticeActionsInert(inert) {
    const actions = document.querySelector?.('#modify-notice .modify-notice-actions');
    if (actions) setInert(actions, inert);
  }

  function sameBox(a, b) {
    return Math.abs(a.x - b.x) < 0.5 && Math.abs(a.y - b.y) < 0.5
      && Math.abs(a.width - b.width) < 0.5 && Math.abs(a.height - b.height) < 0.5;
  }

  function setInert(element, inert) {
    if (inert) element.setAttribute('inert', '');
    else element.removeAttribute('inert');
  }

  let lastPictureBox = null;
  function layout() {
    if (!elements.stage) return;
    const size = stageSize();
    measureClearance();
    const box = artifactBox(size);
    // The picture can move without a change of surface (a question lifts it,
    // the keyboard or a growing reply row pushes it): its light steps aside
    // for the move and comes back when the stage lands, as for any other.
    if (isThumbnail() && !floatDrag) {
      if (lastPictureBox && !sameBox(lastPictureBox, box)) glow.settle();
      lastPictureBox = box;
    } else {
      lastPictureBox = null;
    }
    // The conversation covers the page's notice. Its words go on announcing
    // (it is the page's one live region, so the notice itself is never made
    // inert), but its buttons must not take focus where nobody can see them.
    setNoticeActionsInert(isThumbnail());
    drawStage(box, size);
    reportBarCover(box, size);
    syncGlowSeen();
    glow.surround(lightFrame(), box, isThumbnail() ? THUMBNAIL_RADIUS_PX : STAGE_RADIUS_PX);
    elements.glow?.classList?.toggle('modify-glow-tucked', isTucked());
    measureBar();
  }

  // The queue row floats over the bar rather than inside it (the conversation
  // shows it too, and the conversation hides the bar), so it needs the bar's
  // height to sit on top of it — including while the field is growing.
  // The bar, and the lines that float directly over it (status, speech notice,
  // listening caption), are measured so the queue card can sit above both
  // rather than on top of whichever is showing.
  function measureBar() {
    setMeasured('--modify-bar-height', elements.bar, 0);
    // With something showing over the bar, the card also keeps a gap above it.
    setMeasured('--modify-above-height', elements.above, ABOVE_GAP_PX);
    // In the conversation the card sits over the foot: its note and reply row.
    setMeasured('--modify-foot-height', elements.conversationFoot, 0);
  }

  function setMeasured(property, element, gap) {
    const height = Math.round(element?.getBoundingClientRect?.()?.height ?? 0);
    if (height > 0) root.style?.setProperty?.(property, (height + gap) + 'px');
    else root.style?.removeProperty?.(property);
  }

  // --------------------------------------------------------------- the glow
  //
  // The Siri-style edge light: a thin line just outside the artifact's edge,
  // with a little light bleeding outward from it (two faint, wider strokes
  // under it, which fall off like a blur without a filter, and never cross
  // inward over the artifact). All three share one conic gradient that runs
  // around the edge the whole time Modify is lit, faster while the agent works,
  // its stops wandering and its brightness travelling so the colour flows. It
  // enters from the bottom edge up both sides to meet at the top.
  //
  // Under prefers-reduced-motion it is the same light in the same place, held
  // still and drawn only when the layout changes: motion supplements the words
  // and controls, it is never the only way to know what happened.
  const glow = createEdgeGlow();

  function createEdgeGlow() {
    const container = byId('#modify-glow');
    const names = ['wide', 'mid', 'line'];
    const canvases = names.map((name) => container?.querySelector?.('.modify-glow-' + name) || null);
    const contexts = canvases.map((canvas) => {
      try { return canvas?.getContext?.('2d') || null; } catch { return null; }
    });
    const draws = contexts.every(Boolean) && typeof window.requestAnimationFrame === 'function';
    const motion = window.matchMedia?.('(prefers-reduced-motion: reduce)');
    const still = () => Boolean(motion?.matches);

    // Pastels wash out over an artifact; the same hues, deeper.
    const palette = ['150,90,240', '236,110,200', '96,120,255', '255,72,110', '255,150,64', '170,96,255'];
    // A private conversation's light is one violet all the way round: the
    // colours going out is the difference seen from across the artifact.
    const privatePalette = ['112,84,224'];
    // Widths straddle the line, which runs GLOW_GAP_PX outside the artifact, so
    // the visible bleed is about half of each beyond it: a few pixels at most.
    const layers = [
      { width: 9, alpha: 0.16 },
      { width: 4.5, alpha: 0.38 },
      { width: 1.5, alpha: 1 }
    ];
    // One lap of the colour around the edge every RUN_LAP_S seconds.
    const RUN_LAP_S = 6;
    let lit = false;
    let working = false;
    let hidden = false;
    // Lit but not seen: the picture is tucked away or being dragged, and the
    // stylesheet has faded the light out. Nothing is drawn until it is back.
    let unseen = false;
    let enteredAt = 0;
    let pulsedAt = -Infinity;
    let frame = 0;
    // How far the colour has run, in seconds at the idle pace. It accumulates,
    // so a change of pace (the agent starting or finishing) changes the speed
    // from where the colour is instead of jumping it to wherever the new speed
    // times the clock would put it.
    let run = 0;
    let lastTick = 0;
    let lastDraw = -Infinity;
    let settleTimer = 0;
    // Idle, the light is a slow drift that 30 frames a second draws as well as
    // 120; the entrance, a pulse and a working agent get every frame.
    const IDLE_FRAME_MS = 30;

    // The light's canvas covers an area of the page and draws around the
    // artifact's box (target, relative to the area's corner).
    let extent = null;
    const bounds = () => extent || stageSize();
    let target = null;
    let corner = 16;
    function surround(area, box, radius) {
      extent = area;
      target = box;
      corner = radius;
      if (container?.style && area) {
        container.style.left = round(area.left) + 'px';
        container.style.top = round(area.top) + 'px';
        container.style.width = round(area.width) + 'px';
        container.style.height = round(area.height) + 'px';
      }
      measure();
    }

    function measure() {
      const size = bounds();
      if (!draws || !size.width) return;
      const ratio = Math.min(2, window.devicePixelRatio || 1);
      canvases.forEach((canvas) => {
        canvas.width = Math.round(size.width * ratio);
        canvas.height = Math.round(size.height * ratio);
      });
      contexts.forEach((context) => context.setTransform?.(ratio, 0, 0, ratio, 0, 0));
      // Resizing a canvas blanks it; redraw at once rather than leave a blank frame.
      if (lit && !hidden && !unseen) draw(clock());
    }

    // From the bottom centre outwards, leftward first or rightward first, so the
    // light grows up both sides and meets at the top.
    function perimeter(context, rect, radius, leftFirst) {
      const { x, y } = rect;
      const right = x + rect.width;
      const bottom = y + rect.height;
      const centre = x + rect.width / 2;
      context.beginPath();
      context.moveTo(centre, bottom);
      if (leftFirst) {
        context.lineTo(x + radius, bottom);
        context.arcTo(x, bottom, x, bottom - radius, radius);
        context.lineTo(x, y + radius);
        context.arcTo(x, y, x + radius, y, radius);
        context.lineTo(right - radius, y);
        context.arcTo(right, y, right, y + radius, radius);
        context.lineTo(right, bottom - radius);
        context.arcTo(right, bottom, right - radius, bottom, radius);
      } else {
        context.lineTo(right - radius, bottom);
        context.arcTo(right, bottom, right, bottom - radius, radius);
        context.lineTo(right, y + radius);
        context.arcTo(right, y, right - radius, y, radius);
        context.lineTo(x + radius, y);
        context.arcTo(x, y, x, y + radius, radius);
        context.lineTo(x, bottom - radius);
        context.arcTo(x, bottom, x + radius, bottom, radius);
      }
      context.lineTo(centre, bottom);
    }

    // Everything but the artifact: the light may bloom outward, never inward
    // across what the person is looking at.
    function clipOutside(context, size, rect, radius) {
      context.beginPath();
      context.rect(0, 0, size.width, size.height);
      context.moveTo(rect.x + radius, rect.y);
      context.arcTo(rect.x + rect.width, rect.y, rect.x + rect.width, rect.y + rect.height, radius);
      context.arcTo(rect.x + rect.width, rect.y + rect.height, rect.x, rect.y + rect.height, radius);
      context.arcTo(rect.x, rect.y + rect.height, rect.x, rect.y, radius);
      context.arcTo(rect.x, rect.y, rect.x + rect.width, rect.y, radius);
      context.closePath();
      context.clip?.('evenodd');
    }

    function draw(now) {
      const size = bounds();
      const box = target || { x: 0, y: 0, width: size.width, height: size.height };
      // The line runs just outside the artifact's edge, its corners following
      // the artifact's own.
      const rect = { x: box.x - GLOW_GAP_PX, y: box.y - GLOW_GAP_PX,
        width: box.width + 2 * GLOW_GAP_PX, height: box.height + 2 * GLOW_GAP_PX };
      const radius = Math.min(corner + GLOW_GAP_PX, rect.width / 2, rect.height / 2);
      const perimeterLength = 2 * (rect.width + rect.height) - 8 * radius + 2 * Math.PI * radius;
      const held = still();
      const elapsed = enteredAt && !held ? now - enteredAt : SETTLE_MS;
      const reveal = 1 - Math.pow(1 - clamp(elapsed / REVEAL_MS, 0, 1), 3);
      // A capture's pulse is the same swell the entrance uses, briefly, so a
      // mark registers in the light as well as in the ink.
      const pulse = Math.max(0, 1 - (now - pulsedAt) / PULSE_MS);
      const swell = held ? 1 : 1 + 0.3 * Math.max(0, 1 - elapsed / SETTLE_MS) + 0.35 * pulse + (working ? 0.15 : 0);
      layers.forEach((layer, index) => {
        const context = contexts[index];
        if (!context) return;
        // Clear the whole backing store: a stage that just shrank would otherwise
        // leave the last frame's edge behind outside the new size.
        context.save?.();
        context.setTransform?.(1, 0, 0, 1, 0, 0);
        context.clearRect(0, 0, canvases[index].width || size.width, canvases[index].height || size.height);
        context.restore?.();
        context.save?.();
        clipOutside(context, size, box, Math.max(0, radius - GLOW_GAP_PX));
        // A browser without conic gradients gets one of the hues all round.
        const gradient = context.createConicGradient?.(
          (run / RUN_LAP_S) * Math.PI * 2,
          rect.x + rect.width / 2,
          rect.y + rect.height / 2
        );
        const stops = palette.length;
        const hues = root.dataset.private === 'true' ? privatePalette : palette;
        for (let stop = 0; gradient && stop <= stops; stop++) {
          const jitter = stop > 0 && stop < stops ? (0.35 / stops) * Math.sin(run * (0.5 + 0.13 * stop) + stop * 1.9) : 0;
          // The last stop is the first one again, so the gradient has no seam.
          // A still light is even: a dim stretch would never brighten.
          const alpha = held ? 1 : 0.55 + 0.45 * Math.sin(run * 0.8 + (stop % stops) * 1.7);
          gradient.addColorStop(clamp(stop / stops + jitter, 0, 1), `rgba(${hues[stop % stops % hues.length]},${alpha.toFixed(3)})`);
        }
        context.strokeStyle = gradient || `rgb(${hues[0]})`;
        context.globalAlpha = layer.alpha;
        context.lineCap = 'round';
        context.lineJoin = 'round';
        context.lineWidth = layer.width * swell;
        if (reveal < 1) {
          context.setLineDash([Math.max(0.1, (reveal * perimeterLength) / 2), perimeterLength]);
          perimeter(context, rect, radius, true);
          context.stroke();
          perimeter(context, rect, radius, false);
          context.stroke();
          context.setLineDash([]);
        } else {
          perimeter(context, rect, radius, true);
          context.stroke();
        }
        context.restore?.();
      });
    }

    function clear() {
      const size = bounds();
      contexts.forEach((context) => context?.clearRect?.(0, 0, size.width, size.height));
    }

    function tick(now) {
      frame = 0;
      // A long gap (the first frame, a page coming back) counts as one short
      // step, so the colour carries on rather than leaping ahead.
      const step = lastTick ? Math.min(now - lastTick, 100) : 0;
      lastTick = now;
      run += (step / 1000) * (working ? 2.2 : 1);
      const busy = working || now - pulsedAt < PULSE_MS || (enteredAt && now - enteredAt < SETTLE_MS);
      if (busy || now - lastDraw >= IDLE_FRAME_MS) {
        lastDraw = now;
        draw(now);
      }
      // The light runs for as long as Modify is lit and it can be seen. A
      // hidden page animates nothing, and neither does reduced motion.
      if (lit && !hidden && !unseen && !still()) frame = window.requestAnimationFrame(tick);
      else lastTick = 0;
    }

    function schedule() {
      if (!draws || frame || !lit || hidden || unseen) return;
      if (still()) draw(clock());
      else frame = window.requestAnimationFrame(tick);
    }

    function stop() {
      if (frame) window.cancelAnimationFrame?.(frame);
      frame = 0;
      lastTick = 0;
    }

    // Out of sight while the artifact moves under it.
    function settle() {
      // Under reduced motion the artifact is already where it is going.
      if (still()) return;
      container?.classList?.add('modify-glow-settling');
      clearTimeout(settleTimer);
      // The stage's transitionend lays out again and shows the light; this is
      // the fallback for a move that ends without one (no change).
      settleTimer = setTimeout(show, SURFACE_SETTLE_MS);
    }

    function show() {
      clearTimeout(settleTimer);
      container?.classList?.remove('modify-glow-settling');
    }

    // The setting can change while Modify is open.
    listen(motion, 'change', () => {
      // Turning it on cancels a move in flight, so nothing else shows the light.
      if (still()) show();
      stop();
      schedule();
    });

    // A still light is drawn only when something changes, and private mode
    // changes its colour.
    if (typeof window.MutationObserver === 'function') {
      const recolour = new window.MutationObserver(() => schedule());
      recolour.observe(root, { attributes: true, attributeFilter: ['data-private'] });
      listeners.push(() => recolour.disconnect?.());
    }

    return {
      measure,
      surround,
      settle,
      show,
      enter() {
        lit = true;
        enteredAt = clock();
        measure();
        schedule();
      },
      exit() {
        lit = false;
        enteredAt = 0;
        stop();
        clear();
      },
      setWorking(next) {
        if (next === working) return;
        working = next;
        schedule();
      },
      pulse() {
        if (!draws || !lit || hidden || still()) return;
        pulsedAt = clock();
        schedule();
      },
      setHidden(next) {
        hidden = next;
        if (hidden) stop();
        else schedule();
      },
      setUnseen(next) {
        if (next === unseen) return;
        unseen = next;
        if (unseen) stop();
        else schedule();
      },
      isRunning: () => Boolean(frame)
    };
  }

  // ---------------------------------------------------------------- intent
  let returnFocus = null;

  // Entering lands on the pen, the first thing Modify is for; the field would
  // raise a phone's keyboard over the artifact, and the exit is not a start.
  //
  // `prepare` is false for the entries that are about reading or watching: a
  // conversation link, a live observation, and a build handoff (whose send is
  // what claims a session). Starting a session is a bounded, visible cost, and
  // none of those three asked for one (Exh-xj41).
  function enterModify({ focusTarget = 'pen', prepare = true } = {}) {
    if (state.intent === 'modify') return;
    const active = document.activeElement;
    returnFocus = active && active !== document.body ? active : null;
    state.intent = 'modify';
    applyState();
    glow.enter();
    // One bounded preparation, coalesced with the first mark, draft or Send.
    if (prepare) services.session?.prepare?.();
    focus(focusTarget === 'pen' ? elements.penToggle : focusTarget);
  }

  function exitModify() {
    if (state.intent !== 'modify' && state.surface !== 'conversation') return;
    state.intent = 'use';
    state.pen = 'off';
    syncPenPressed();
    if (state.surface === 'conversation') {
      leaveHistory();
      state.surface = 'artifact';
      forcedByAgent = false;
      forcedReturnFocus = null;
      syncSurfaceExpanded();
    }
    applyState();
    glow.exit();
    const target = returnFocus?.isConnected === false ? null : returnFocus;
    returnFocus = null;
    focus(target || elements.enterTriggers[0] || elements.grabber);
  }

  function setPen(enabled) {
    const next = enabled && state.intent === 'modify' && state.surface === 'artifact' ? 'on' : 'off';
    if (next === state.pen) return;
    state.pen = next;
    syncPenPressed();
    applyState();
  }

  function syncPenPressed() {
    elements.penToggle?.setAttribute('aria-pressed', String(state.pen === 'on'));
  }

  // --------------------------------------------------------------- surface
  //
  // Opening and closing the conversation never navigates and never touches the
  // frame's node: the stage is drawn as the floating picture, and
  // the frame goes on running where it is.
  let forcedByAgent = false;
  // The host control the person was on when a question took the surface, so the
  // surface can hand focus back to it when it closes itself.
  let forcedReturnFocus = null;

  function openConversation({ source = 'manual', focusTarget = null, anchor = null } = {}) {
    if (!elements.conversation) return;
    if (state.surface === 'conversation') {
      scrollToAnchor(anchor);
      focus(focusTarget);
      return;
    }
    forcedByAgent = source === 'question';
    state.surface = 'conversation';
    // The expanded state and the reply row's own lines first, so the layout
    // measures the reply row at the height it opens with.
    copyDraftToReply();
    syncSurfaceExpanded();
    applyState();
    // Measured once it is on screen: a hidden field has no height to fit.
    fitReply();
    followTranscript();
    evaluatePeek();
    // "See what changed" names the turn it is about; the conversation opens at
    // it rather than at the newest message the person has not read yet.
    scrollToAnchor(anchor);
    focus(focusTarget || elements.conversationHeading || elements.conversationClose);
  }

  // The live conversation and History share one scroller. Follow the live
  // content only if the reader was at its previous end, or just sent a reply.
  // Measure after layout so replay, streamed Markdown and a growing reply field
  // all use the final height. A question positions its own card.
  let previousTranscriptEnd = 0;
  function followTranscript({ sent = false } = {}) {
    const area = elements.transcript;
    if (!area || !elements.currentConversation?.clientHeight) return;
    const atEnd = Math.abs(area.scrollTop - previousTranscriptEnd) <= 1;
    previousTranscriptEnd = area.scrollHeight - area.clientHeight;
    if ((sent || atEnd) && state.run !== 'asking') area.scrollTop = previousTranscriptEnd;
  }

  function scrollToAnchor(anchor) {
    if (typeof anchor !== 'string' || !anchor) return;
    const target = document.getElementById?.(anchor) || root.querySelector?.('#' + anchor);
    target?.scrollIntoView?.({ block: 'start' });
  }

  // Reading History is somewhere inside the conversation, not a place the page
  // stays: leaving the panel leaves it too, or the pill's Send and the draft it
  // holds inert would still be inert out on the artifact.
  function leaveHistory() {
    history?.showCurrent?.();
  }

  function closeConversation({ restoreFocus = true } = {}) {
    if (state.surface !== 'conversation') return;
    leaveHistory();
    state.surface = 'artifact';
    forcedByAgent = false;
    applyState();
    syncSurfaceExpanded();
    if (restoreFocus) focus(surfaceOpener());
  }

  // The control that opens the conversation at this width, which is where
  // focus goes back to: the grabber on a phone, the pill's labelled button on
  // a wide window (the grabber is not shown there). Out of Modify, whatever the
  // person was on when they came in.
  function surfaceOpener() {
    const wide = viewport().width >= WIDE_MIN_WIDTH_PX;
    if (state.intent === 'modify') return wide ? elements.conversationOpen || elements.grabber : elements.grabber;
    return returnFocus || (wide ? null : elements.grabber) || elements.enterTriggers[0];
  }

  function syncSurfaceExpanded() {
    const open = state.surface === 'conversation';
    for (const control of [elements.conversationOpen, elements.grabber]) {
      control?.setAttribute('aria-expanded', String(open));
    }
    syncReplyPrompt();
  }

  // The reply field asks for what it is for at this moment: the first change,
  // a follow-up, or an answer to the agent's question.
  //
  // Outside a question it is the same draft as the artifact's own field: one
  // change, typed in either place, carried both ways, and sent with whatever
  // marks it has from either place. A question has its own answer: the draft
  // steps out of the field while the agent waits, so a follow-up typed before
  // the question can never be sent as its answer, and comes back after.
  let answering = false;
  // The draft as last carried between the two fields. A draft that has moved
  // since without passing through here (restored from the queue, cleared by a
  // send) is the newer one, and is carried over before anything is copied
  // back on top of it.
  let carriedDraft = '';
  function syncReplyPrompt() {
    const reply = elements.reply;
    const asking = state.run === 'asking';
    if (reply) {
      if (asking !== answering) {
        answering = asking;
        reply.value = asking ? '' : (carriedDraft = sharedDraft());
        fitReply();
      }
      const started = (elements.messages?.children?.length ?? 0) > 0;
      const prompt = asking ? msg("modify.shell.typeYourAnswer") : started ? msg("modify.shell.reply") : msg("modify.shell.describeTheChange");
      reply.setAttribute?.('placeholder', prompt);
    }
    // A question that has its card on screen is answered there, with the
    // card's own choices, field and Send: one place to answer, not two. The
    // reply row steps out of the way until it is settled (modify-shell.css),
    // and stays the way to answer only if the card could not be shown.
    if (asking && questionCardOpen()) {
      // Anything the reply row last said is about the reply row, now gone.
      if (root.dataset.answerIn !== 'card') setReplyStatus('');
      root.dataset.answerIn = 'card';
    } else {
      delete root.dataset.answerIn;
    }
    // Shown only while answering (modify-shell.css): an answer keeps its name
    // once its placeholder has gone, and says whose question it answers.
    if (elements.replyLabel) elements.replyLabel.textContent = asking ? msg("modify.shell.yourAnswerToJigsmith") : msg("modify.shell.replyToJigsmith");
    const marks = services.marks?.getState?.()?.marks?.length ?? 0;
    const carry = state.surface === 'conversation' && !asking && marks > 0 && sharesDraft();
    if (elements.draftCarry) elements.draftCarry.hidden = !carry;
    if (carry && elements.draftCarryText) {
      elements.draftCarryText.textContent = msg('modify.shell.draftCarry', { count: marks });
    }
  }

  function questionCardOpen() {
    return Boolean(elements.transcript?.querySelector?.('[data-interaction-id][data-pending="true"] form'));
  }

  // The conversation shares the artifact's draft wherever there is one to
  // share: a page with an agent, and the composer that sends it.
  function sharesDraft() {
    return Boolean(elements.request && typeof services.composer?.sendDraft === 'function');
  }

  function sharedDraft() {
    return sharesDraft() ? String(elements.request.value ?? '') : '';
  }

  function copyReplyToDraft() {
    if (answering || !sharesDraft() || !elements.reply) return;
    if (sharedDraft() !== carriedDraft) {
      copyDraftToReply();
      return;
    }
    if (sharedDraft() === elements.reply.value) return;
    elements.request.value = carriedDraft = elements.reply.value;
    if (typeof Event === 'function') elements.request.dispatchEvent?.(new Event('input', { bubbles: true }));
  }

  function copyDraftToReply() {
    if (answering || !sharesDraft() || !elements.reply) return;
    elements.reply.value = carriedDraft = sharedDraft();
    fitReply();
  }

  // The reply grows with what is in it, up to a few lines (its max-height),
  // so a change can be read over before it is sent.
  function fitReply() {
    const reply = elements.reply;
    if (!reply?.style || typeof reply.scrollHeight !== 'number') return;
    reply.style.height = 'auto';
    reply.style.height = `${reply.scrollHeight + 2}px`;
  }

  // A change sent from the conversation goes the way a change sent from the
  // artifact does — the composer's send, with its marks, its queue slot and
  // its admission answer — so the two places can never send different things.
  let replySending = false;
  async function sendSharedDraft() {
    if (replySending) return;
    copyReplyToDraft();
    replySending = true;
    setReplyStatus('');
    let result;
    try {
      result = await services.composer.sendDraft();
    } catch {
      result = { kind: 'rejected', message: msg("modify.sendFailed") };
    } finally {
      replySending = false;
    }
    copyDraftToReply();
    syncReplyPrompt();
    if (!result || result.kind === 'queued') return;
    if (result.kind === 'accepted') {
      followTranscript({ sent: true });
      return;
    }
    if (result.kind === 'skipped') {
      // Skipped with words to send means the one slot is taken or a send is
      // still in flight: the composer's own line saying so is on the artifact.
      if (sharedDraft().trim() === '') return;
      setReplyStatus(runQueued && state.run !== 'idle'
        ? msg("modify.session.oneChangeIsAlreadyWaitingRemove")
        : msg("modify.shell.stillSendingTheLastChangeTry"));
      return;
    }
    setReplyStatus(result.message || msg("modify.sendFailed"));
  }

  // Always present and only ever empty or not, so its words are announced.
  function setReplyStatus(text) {
    if (elements.replyStatus) elements.replyStatus.textContent = text;
  }

  function replyGoesToComposer() {
    return !answering && state.run !== 'asking' && sharesDraft();
  }

  // ------------------------------------------------------------- the field
  //
  // Modify has one message field and it is always there, so there is nothing to
  // open or close. `openComposer` is kept for the two modules that call it (a
  // new mark and a Mic press): it points the person at the field on a machine
  // with a fine pointer, and does nothing on touch, where focusing it would
  // raise the keyboard over the thing that was just marked.
  function finePointer() {
    return window.matchMedia?.('(pointer: fine)')?.matches === true;
  }

  function openComposer() {
    if (!finePointer()) return;
    focus(elements.request);
  }

  // ------------------------------------------------------------ the pull
  //
  // One pointer, a slop, and a decision: upward and steep enough wins, anything
  // else cancels. The stage interpolates between where the artifact is and its
  // floating picture on every move, and the release either commits (distance or a flick)
  // or springs back.
  let pull = null;
  let suppressClickUntil = 0;

  function cancelPull() {
    if (!pull) return;
    const released = pull;
    pull = null;
    root.classList?.remove('modify-pulling');
    releaseCapture(released.id);
    layout();
  }

  function capturePull() {
    try { elements.grabber?.setPointerCapture?.(pull.id); } catch { /* the pointer is already gone */ }
    pull.captured = true;
  }

  function releaseCapture(id) {
    try { elements.grabber?.releasePointerCapture?.(id); } catch { /* never captured */ }
  }

  function pullLayout(progress) {
    const size = pull.size;
    const from = pull.from;
    const to = pull.to;
    drawStage({
      x: lerp(from.x, to.x, progress),
      y: lerp(from.y, to.y, progress),
      width: lerp(from.width, to.width, progress),
      height: lerp(from.height, to.height, progress)
    }, size);
  }

  // Upward velocity over the final window before release, in px/ms.
  function releaseVelocity(gesture) {
    const samples = gesture.samples;
    const last = samples[samples.length - 1];
    const since = last.at - PULL_VELOCITY_WINDOW_MS;
    let first = samples[0];
    for (const sample of samples) if (sample.at >= since) { first = sample; break; }
    const elapsed = last.at - first.at;
    if (elapsed <= 0) return 0;
    return (first.y - last.y) / elapsed;
  }

  function startPull(event) {
    // A second finger abandons the gesture rather than fighting over it.
    if (pull) {
      if (event.pointerId !== pull.id) cancelPull();
      return;
    }
    if (event.button > 0 || state.surface === 'conversation' || openDialog()) return;
    pull = {
      id: event.pointerId,
      x0: event.clientX,
      y0: event.clientY,
      phase: 'undecided',
      captured: false,
      samples: [{ at: stampOf(event), y: event.clientY }]
    };
  }

  function movePull(event) {
    if (!pull || event.pointerId !== pull.id) return;
    const dx = event.clientX - pull.x0;
    const dy = event.clientY - pull.y0;
    pull.samples.push({ at: stampOf(event), y: event.clientY });
    if (pull.samples.length > 16) pull.samples.shift();

    if (pull.phase === 'undecided') {
      if (Math.hypot(dx, dy) < PULL_SLOP_PX) return;
      const upward = -dy;
      if (upward <= 0 || upward < PULL_UP_RATIO * Math.abs(dx)) {
        // Sideways, downward or diagonal: the artifact's own scrolling and the
        // system's back gesture are not ours to take.
        cancelPull();
        return;
      }
      pull.phase = 'pulling';
      capturePull();
      const size = stageSize();
      pull.size = size;
      pull.from = artifactBox(size);
      pull.to = measurableConversationBox(size);
      root.classList?.add('modify-pulling');
    }

    if (pull.phase !== 'pulling') return;
    event.preventDefault?.();
    pullLayout(clamp(-dy / PULL_COMMIT_PX, 0, 1));
  }

  function endPull(event) {
    if (!pull || event.pointerId !== pull.id) return;
    const gesture = pull;
    pull = null;
    root.classList?.remove('modify-pulling');
    releaseCapture(gesture.id);

    if (gesture.phase !== 'pulling') {
      // A press that never became a pull is a tap, and the click that follows
      // opens the conversation as it always does.
      layout();
      return;
    }

    const last = gesture.samples[gesture.samples.length - 1];
    const distance = -((Number.isFinite(event.clientY) ? event.clientY : last.y) - gesture.y0);
    const velocity = releaseVelocity(gesture);
    // A drag is not a click, whatever the browser decides to synthesise.
    suppressClickUntil = Date.now() + CLICK_SUPPRESSION_MS;
    if (distance >= PULL_COMMIT_PX || (distance >= PULL_FLICK_MIN_PX && velocity >= PULL_FLICK_VELOCITY)) {
      openConversation({ source: 'pull' });
    } else {
      layout();
    }
  }

  // ------------------------------------------------------- moving the picture
  //
  // A press that travels past the slop is a drag: the picture follows the
  // finger, and the release throws it into a corner or, against a side, tucks
  // it away. A press that does not travel is a tap, which the click handles.
  // Where the person puts it is where it stays, words under it or not, until
  // they next scroll.
  function setPlacement(next) {
    placement = next;
    peek = false;
    peekHold = elements.transcript?.scrollTop ?? 0;
    savePlacement();
    if (state.surface === 'conversation') {
      glow.settle();
      layout();
    }
  }

  function startFloatDrag(event) {
    // A press that a lost pointerup left behind is replaced, never obeyed, and
    // without the click guard a cancel sets: this press may well be a tap.
    if (floatDrag) dropFloatDrag();
    if (event.button > 0 || state.surface !== 'conversation') return;
    const size = stageSize();
    const box = floatBox(size);
    floatDrag = {
      id: event.pointerId,
      x0: event.clientX,
      y0: event.clientY,
      start: box,
      box: null,
      size,
      samples: [{ t: stampOf(event), x: event.clientX, y: event.clientY }]
    };
    // Captured from the press, not from the slop: a mouse that leaves the
    // picture before it has travelled far must still deliver its release here.
    // A capture on the button itself still lets its click fire.
    try { elements.float?.setPointerCapture?.(event.pointerId); } catch { /* already gone */ }
  }

  function moveFloatDrag(event) {
    const drag = floatDrag;
    if (!drag || event.pointerId !== drag.id) return;
    const dx = event.clientX - drag.x0;
    const dy = event.clientY - drag.y0;
    drag.samples.push({ t: stampOf(event), x: event.clientX, y: event.clientY });
    if (drag.samples.length > 16) drag.samples.shift();
    if (!drag.box) {
      if (Math.hypot(dx, dy) < DRAG_SLOP_PX) return;
      root.classList?.add('modify-float-dragging');
      syncGlowSeen();
      glow.settle();
    }
    event.preventDefault?.();
    drag.box = { ...drag.start, x: drag.start.x + dx, y: drag.start.y + dy };
    drawStage(drag.box, drag.size);
  }

  function endFloatDrag(event) {
    const drag = floatDrag;
    if (!drag || event.pointerId !== drag.id) return;
    floatDrag = null;
    root.classList?.remove('modify-float-dragging');
    syncGlowSeen();
    try { elements.float?.releasePointerCapture?.(drag.id); } catch { /* never captured */ }
    if (!drag.box) return;                         // a tap: the click decides
    suppressClickUntil = Date.now() + CLICK_SUPPRESSION_MS;
    const area = floatArea();
    const edge = tuckEdgeAt(Number.isFinite(event.clientX) ? event.clientX : drag.x0, viewport().width);
    const velocity = pointerVelocity(drag.samples, stampOf(event));
    setPlacement(edge
      ? { mode: 'tucked', edge, yFraction: tuckFraction(drag.box.y, drag.box, area) }
      : { mode: 'corner', corner: releaseCorner(drag.box, drag.box, velocity, area) });
  }

  // A cancel (pointercancel, lost capture, a resize) puts the picture back
  // where it was. A release has already cleared the drag, so a capture lost
  // after one finds nothing to cancel.
  function cancelFloatDrag(event) {
    const drag = floatDrag;
    if (!drag || (event && event.pointerId !== undefined && event.pointerId !== drag.id)) return;
    dropFloatDrag();
    if (drag.box) {
      // The release that follows a cancelled drag is not a tap either, and the
      // light waits for the picture to land back in its corner.
      suppressClickUntil = Date.now() + CLICK_SUPPRESSION_MS;
      glow.settle();
      layout();
    }
  }

  function dropFloatDrag() {
    const drag = floatDrag;
    if (!drag) return;
    floatDrag = null;
    root.classList?.remove('modify-float-dragging');
    syncGlowSeen();
    try { elements.float?.releasePointerCapture?.(drag.id); } catch { /* never captured */ }
  }

  function openDialog() {
    return document.querySelector?.('dialog[open]') || null;
  }

  // -------------------------------------------------------------- run state
  //
  // D's onRun is the one source of this: the shell owns the layout and the
  // light, and passes the state on to C and E unchanged.
  let runQueued = false;
  function setRun(next = {}) {
    const phase = next.phase || 'idle';
    runQueued = Boolean(next.queued);
    state.run = phase;
    root.dataset.run = phase;
    glow.setWorking(phase === 'working' || phase === 'sending' || phase === 'asking');
    services.composer?.setRun?.({ phase, queued: next.queued, pending: next.pending });
    services.outcome?.setRun?.(next);
    if (elements.conversationStatus) elements.conversationStatus.textContent = conversationStatusFor(phase, next.stageLabel);
    if (phase === 'asking') forceConversationForQuestion();
    else if (forcedByAgent) releaseForcedConversation();
    syncReplyPrompt();
    // The picture keeps clear of a question while there is one (shownPlacement).
    if (state.surface === 'conversation' && !floatDrag) {
      layout();
      schedulePeek();
    }
  }

  // The conversation's header shows what the agent is doing, for the eye. The
  // notice stays the one live region, even where the phone sheet covers it.
  function conversationStatusFor(phase, stageLabel) {
    if (phase === 'asking') return stageLabel || msg("modify.shell.answerNeeded");
    if (phase === 'sending') return msg("modify.sending");
    if (phase === 'working') return stageLabel || msg("modify.working");
    return '';
  }

  // The agent needs an answer: the surface opens itself, the gesture in flight
  // is abandoned, and no field keeps the keyboard up over the question.
  function forceConversationForQuestion() {
    if (state.surface === 'conversation') return;
    const active = document.activeElement;
    forcedReturnFocus = active && active !== document.body ? active : null;
    cancelPull();
    openConversation({ source: 'question' });
    // Why the page moved is announced by the outcome notice, the page's one
    // live region (modify-outcome.js presents it for the asking phase).
  }

  // Only a surface the agent opened closes itself again. A conversation the
  // person opened is theirs to keep.
  function releaseForcedConversation() {
    forcedByAgent = false;
    closeConversation({ restoreFocus: false });
    const back = forcedReturnFocus?.isConnected === false ? null : forcedReturnFocus;
    forcedReturnFocus = null;
    // Where the person was, else where Modify started: the way back in.
    focus(back || surfaceOpener() || elements.enterTriggers[0]);
  }

  // Called by D once the question's form (or its retry control) has mounted.
  function questionReady(request = {}) {
    if (state.surface !== 'conversation') return;
    const dialog = openDialog();
    if (dialog) {
      // A native permission modal is on top: it keeps the focus it has, and the
      // question is focused when it closes.
      const once = () => {
        dialog.removeEventListener?.('close', once);
        focusQuestion(request);
      };
      dialog.addEventListener?.('close', once);
      return;
    }
    focusQuestion(request);
  }

  function focusQuestion(request) {
    const asked = typeof request.focusTarget === 'string'
      ? (document.getElementById?.(request.focusTarget) || root.querySelector?.(request.focusTarget))
      : request.focusTarget;
    if (asked) {
      // The question, its choices and its answer are brought into view whole
      // where they fit: focus alone does not scroll (it is asked not to, so the
      // page itself never jumps), and the transcript is where it was.
      const card = asked.closest?.('[data-question-form]') || asked;
      card.scrollIntoView?.({ block: 'nearest' });
      focusReadingTarget(asked);
      return;
    }
    // A form that failed to load offers its retry control instead; with neither,
    // the conversation's heading announces what the surface is for.
    const failed = elements.questionLoadError && !elements.questionLoadError.hidden;
    focus(failed ? elements.questionRetry : elements.conversationHeading);
  }

  // Which the person did last, drawing or typing, decides what Ctrl/Cmd+Z in
  // the message field takes back: the field is focused once a mark lands, so
  // the key is pressed there after drawing as often as after typing. Typing
  // keeps the pen's stroke reading of that moment, and undo there takes only
  // drawing newer than it; once that is gone, the field's own undo is next.
  let strokesSeen = 0;
  let strokesAtTyping = -Infinity;
  function setMarks(snapshot) {
    if (Number.isFinite(snapshot?.drawnStrokes)) strokesSeen = snapshot.drawnStrokes;
    services.composer?.setMarks?.(snapshot);
  }



  // -------------------------------------------------------------- wire up
  for (const trigger of elements.enterTriggers) {
    listen(trigger, 'click', (event) => {
      // Same-page activation is ours; a modified click keeps the browser's own
      // behaviour, so the anchor's href still opens the page in another tab,
      // query and all.
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
      event.preventDefault?.();
      enterModify();
    });
  }
  listen(elements.done, 'click', () => exitModify());
  listen(elements.penToggle, 'click', () => {
    setPen(state.pen !== 'on');
    if (state.pen === 'on') showHelpTipOnce(elements.penHelp, elements.penToggle);
  });
  // A mark or a connection arriving behind the pen's help can hide the icon
  // that opened it. Focus then stays by the pen, or in the conversation.
  listen(elements.penHelp, 'modal:closed', () => {
    // Until the next frame, focus can still read as inside the closed dialog.
    const focused = document.activeElement;
    if (focused !== document.body && focused?.getClientRects?.().length) return;
    focus(state.surface === 'conversation' ? elements.conversationHeading : elements.penToggle);
  });
  listen(elements.conversationOpen, 'click', () => openConversation({ source: 'manual' }));
  // The conversation's X is Done, not a way back to the artifact: the picture
  // is that, and one X meaning two things in two places was a trap.
  listen(elements.conversationClose, 'click', () => exitModify());
  listen(elements.float, 'pointerdown', startFloatDrag);
  listen(elements.float, 'pointermove', moveFloatDrag);
  listen(elements.float, 'pointerup', endFloatDrag);
  listen(elements.float, 'pointercancel', cancelFloatDrag);
  listen(elements.float, 'lostpointercapture', cancelFloatDrag);
  listen(elements.float, 'click', (event) => {
    if (Date.now() < suppressClickUntil) {
      event.preventDefault?.();
      event.stopPropagation?.();
      return;
    }
    // Tucked, a press brings the picture back; docked, it brings the artifact.
    if (placement.mode === 'tucked') setPlacement(untuck(placement));
    else if (peek) holdPicture();
    else closeConversation();
  });
  // A hold lasts until the person scrolls; a transcript scrolling itself (to
  // follow a stream, or to a turn) is not them, so only a scroll that follows
  // their own wheel, touch or key releases it.
  let scrolledByPersonAt = -Infinity;
  const SCROLL_KEYS = ['PageDown', 'PageUp', 'ArrowDown', 'ArrowUp', 'Home', 'End', ' '];
  function scrollKey(event) {
    if (event.defaultPrevented || !SCROLL_KEYS.includes(event.key)) return false;
    const target = event.target;
    if (target?.closest?.('input, textarea, select, [contenteditable]')) return false;
    if (event.key === ' ' && target?.closest?.('button, a[href], summary')) return false;
    return true;
  }
  for (const type of ['wheel', 'touchmove', 'keydown', 'pointerdown']) {
    listen(elements.transcript, type, (event) => {
      scrolledByPersonAt = Date.now();
      // A wheel, a swipe or a scrolling key is reading; a press is not, and
      // neither is a key typed into a question's field or pressed on a control.
      if (type === 'wheel' || type === 'touchmove' || (type === 'keydown' && scrollKey(event))) readingResumed();
    }, { passive: true });
  }
  listen(elements.transcript, 'scroll', () => {
    lastTranscriptScroll = Date.now();
    const moved = Math.abs((elements.transcript?.scrollTop ?? 0) - (peekHold ?? 0));
    if (peekHold !== null && moved > PEEK_HOLD_SCROLL_PX && Date.now() - scrolledByPersonAt < 1000) peekHold = null;
    schedulePeek();
  });
  // Writing an answer of one's own: on a narrow window the preset choices
  // fold away (modify-shell.css), and once the keyboard has resized the page
  // the question and its field are brought into view together, so the person
  // can read what they are answering while they type it.
  listen(elements.transcript, 'toggle', (event) => {
    const other = event.target;
    if (!other?.matches?.('details.question-other')) return;
    if (!other.open) { stopFollowing?.(); return; }
    keepInView(other.closest?.('fieldset') || other, other.querySelector?.('textarea'));
  }, true);
  // A question asked as words alone has no "Something else" to open: its
  // field taking focus (and so the keyboard) is the same moment.
  listen(elements.transcript, 'focusin', (event) => {
    const field = event.target;
    if (!field?.matches?.('.agent-questions textarea')) return;
    keepInView(field.closest?.('fieldset') || field, field);
  });
  listen(elements.float, 'keydown', (event) => {
    // Page keys on the picture are reading: they scroll the transcript, and
    // focus goes with them so the next one does too. Arrows stay its own.
    if (event.key === 'PageDown' || event.key === 'PageUp') {
      const scroller = elements.transcript;
      if (!scroller) return;
      event.preventDefault?.();
      if (!scroller.hasAttribute?.('tabindex')) scroller.setAttribute?.('tabindex', '-1');
      focus(scroller);
      readingResumed();
      const page = Math.max(40, (scroller.clientHeight ?? 0) * 0.9);
      scroller.scrollBy?.({ top: event.key === 'PageDown' ? page : -page });
      return;
    }
    // The keys move the picture from where it is drawn, which while a question
    // is up may be above where it was put.
    const next = arrowMove(shownPlacement(), event.key);
    if (!next) return;
    event.preventDefault?.();
    // Out of a peek, the key that brings it back holds it over the words.
    if (peek && next.mode === 'corner') holdPicture();
    else setPlacement(next);
  });

  listen(elements.grabber, 'pointerdown', startPull);
  listen(elements.grabber, 'pointermove', movePull);
  listen(elements.grabber, 'pointerup', endPull);
  listen(elements.grabber, 'pointercancel', cancelPull);
  listen(elements.grabber, 'lostpointercapture', cancelPull);
  listen(elements.grabber, 'click', (event) => {
    if (Date.now() < suppressClickUntil) {
      event.preventDefault?.();
      event.stopPropagation?.();
      return;
    }
    // It opens the conversation; open, the grabber is gone and the picture is
    // the way back.
    openConversation({ source: 'manual' });
  });
  listen(elements.draftCarryReturn, 'click', () => {
    closeConversation({ restoreFocus: false });
    // Back to the marks: the pen, where they are made and removed.
    focus(elements.penToggle || elements.grabber);
  });
  listen(elements.reply, 'input', () => {
    copyReplyToDraft();
    setReplyStatus('');
    fitReply();
  });
  // And the other way: a draft restored from the queue, or typed on the
  // artifact, shows in the reply while the conversation is open.
  listen(elements.request, 'input', () => {
    if (state.surface === 'conversation') copyDraftToReply();
  });
  // Ahead of the session's own reply handlers (capture on their form): outside
  // a question, the reply is the shared draft and goes through the composer.
  listen(elements.replyForm, 'submit', (event) => {
    if (!replyGoesToComposer()) return;
    event.preventDefault?.();
    event.stopImmediatePropagation?.();
    sendSharedDraft();
  }, true);
  listen(elements.replyForm, 'keydown', (event) => {
    if (event.target !== elements.reply || event.key !== 'Enter' || event.shiftKey || event.isComposing || event.keyCode === 229) return;
    if (!replyGoesToComposer()) return;
    event.preventDefault?.();
    event.stopImmediatePropagation?.();
    sendSharedDraft();
  }, true);
  listen(elements.replyForm, 'click', (event) => {
    const button = event.target?.closest?.('button');
    if (!button || button.type !== 'submit' || !replyGoesToComposer()) return;
    event.preventDefault?.();
    event.stopImmediatePropagation?.();
    sendSharedDraft();
  }, true);
  // A tap, Enter or Space all arrive here as a click; the grabber keeps its
  // native button semantics so none of them needs re-implementing.

  // Ctrl/Cmd+Z takes back the last mark while the marks are showing. In the
  // message field it does so only when drawing was the last thing done there;
  // after typing, and in every other text field, the field keeps its own undo.
  // Shift (redo) is left to the browser.
  listen(elements.request, 'input', () => { strokesAtTyping = strokesSeen; });
  listen(document, 'keydown', (event) => {
    if (event.defaultPrevented || event.shiftKey || event.altKey) return;
    if (!(event.ctrlKey || event.metaKey) || !isUndoKey(event)) return;
    // An input method mid-composition owns its keys.
    if (event.isComposing || event.keyCode === 229) return;
    if (state.intent !== 'modify' || state.surface !== 'artifact' || openDialog()) return;
    const inRequest = event.target === elements.request;
    if (!inRequest && isTextField(event.target)) return;
    // In the message field, only drawing newer than the last typing; with no
    // typing yet, anything drawn.
    const options = inRequest ? { after: strokesAtTyping } : undefined;
    if (services.marks?.undo?.(options)) event.preventDefault?.();
  });

  listen(document, 'keydown', (event) => {
    if (event.key !== 'Escape' || event.defaultPrevented) return;
    // Escape mid-drag cancels the drag, and only the drag.
    if (floatDrag) {
      event.preventDefault?.();
      cancelFloatDrag();
      return;
    }
    if (state.intent !== 'modify' && state.surface !== 'conversation') return;
    if (openDialog()) return;                      // the dialog owns its Escape
    if (state.run === 'asking') return;            // the question stays
    if (event.target === elements.request) {
      // The message field is always there, so Escape in it is the way out of
      // the keyboard: words in it are the person's to keep, and blurring keeps
      // them. An empty field has nothing to keep, and Escape exits Modify.
      if (String(elements.request?.value ?? '').trim() !== '') {
        elements.request.blur?.();
        return;
      }
    } else if (isTextField(event.target)) {
      return;                                      // a field's own Escape
    }
    if (state.surface === 'conversation') { closeConversation(); return; }
    exitModify();
  });

  listen(window, 'resize', () => {
    cancelPull();
    cancelFloatDrag();
    layout();
  });
  // The stage moves by transition; the glow measures again once it has landed.
  listen(elements.stage, 'transitionend', (event) => {
    if (event.target !== elements.stage) return;
    layout();
    glow.show();
  });
  listen(document, 'visibilitychange', () => {
    const hidden = document.visibilityState === 'hidden';
    glow.setHidden(hidden);
    if (!hidden) layout();
  });
  listen(window.visualViewport, 'resize', applyKeyboardInset);
  // The lift is only for the field that is open in front of the keyboard, so a
  // focus change has to re-measure as much as a viewport change does.
  listen(elements.request, 'focus', applyKeyboardInset);
  listen(elements.request, 'blur', applyKeyboardInset);
  // Typing makes the field taller, which moves the queue row with it.
  listen(elements.request, 'input', measureBar);
  // The first message turns "Describe the change" into "Reply", and anything
  // that changes what the transcript shows (a message, streamed words, a
  // History view) may put words under the picture or take them away.
  if (typeof window.MutationObserver === 'function' && elements.transcript) {
    const watcher = new window.MutationObserver(() => {
      syncReplyPrompt();
      schedulePeek();
    });
    watcher.observe(elements.transcript, { childList: true, subtree: true, characterData: true });
    listeners.push(() => watcher.disconnect?.());
  }
  if (typeof window.ResizeObserver === 'function') {
    const transcript = new window.ResizeObserver(() => followTranscript());
    if (elements.transcript) transcript.observe(elements.transcript);
    if (elements.currentConversation) transcript.observe(elements.currentConversation);
    listeners.push(() => transcript.disconnect());

    const observer = new window.ResizeObserver(() => measureBar());
    if (elements.bar) observer.observe(elements.bar);
    if (elements.above) observer.observe(elements.above);
    listeners.push(() => observer.disconnect?.());
    // The picture's free area is bounded by the conversation's header and reply
    // row, which other modules grow and shrink (a build status, a draft note,
    // a reply that wraps): the picture follows them.
    const bounds = new window.ResizeObserver(() => {
      if (state.surface === 'conversation' && !floatDrag) {
        layout();
        schedulePeek();
      }
    });
    if (elements.conversationHead) bounds.observe(elements.conversationHead);
    if (elements.conversationFoot) bounds.observe(elements.conversationFoot);
    listeners.push(() => bounds.disconnect?.());
  }

  // The letter Z where the layout has one, wherever it sits (AZERTY, Dvorak);
  // the Z key's place when it types a letter that is not Latin (Cyrillic,
  // Greek), which is where those layouts' own shortcuts put undo. Dvorak's
  // punctuation on that key is not undo.
  function isUndoKey(event) {
    const key = String(event.key ?? '');
    if (key.toLowerCase() === 'z') return true;
    return event.code === 'KeyZ' && /^\p{L}$/u.test(key) && !/[a-z]/i.test(key);
  }

  function isTextField(target) {
    const tag = target?.tagName?.toLowerCase?.() || '';
    if (tag === 'input') return !NON_TEXT_INPUTS.has(String(target.type || 'text').toLowerCase());
    return tag === 'textarea' || target?.isContentEditable === true;
  }

  // The on-screen keyboard shrinks the visual viewport, not the layout one. The
  // pill rides above it — the whole bar, because the field is the pill now —
  // while the field is the thing being typed into. --modify-keyboard stays the
  // measured height for the conversation's reply row, which needs it whether or
  // not the compact field has focus.
  function applyKeyboardInset() {
    const visual = window.visualViewport;
    if (!visual) return;
    const inset = Math.max(0, Math.round((window.innerHeight || 0) - visual.height - (visual.offsetTop || 0)));
    root.style?.setProperty?.('--modify-keyboard', inset + 'px');
    const typing = document.activeElement === elements.request
      && state.intent === 'modify' && state.surface === 'artifact';
    root.style?.setProperty?.('--modify-keyboard-lift', (typing ? inset : 0) + 'px');
    // The reply row rises with the keyboard, and the picture's free area with it.
    if (inset !== lastKeyboardInset) {
      lastKeyboardInset = inset;
      if (state.surface === 'conversation' && !floatDrag) layout();
    }
  }

  function scoreboard() {
    syncPenPressed();
    syncSurfaceExpanded();
    applyState();
    applyKeyboardInset();
  }

  scoreboard();

  const shell = {
    // History arrives last, wanting the shell to open the panel for it.
    attachHistory(next) {
      history = next || null;
      return shell;
    },
    // The four modules arrive after this shell, because each wants a callback
    // that points back at it (modify-services.js is what wires them).
    attachServices(next) {
      services = next || {};
      scoreboard();
      // Entry orchestration runs after this, so the light is normally lit by
      // enter() itself; this keeps any other order honest without preparing a
      // session that the entry did not ask for.
      if (state.intent === 'modify') glow.enter();
      return shell;
    },
    setRun,
    openComposer,
    setMarks,
    // A brief swell where the light already is: B calls it on capture, so a mark
    // registers in the chrome as well as in the ink.
    pulseMark: () => glow.pulse(),
    questionReady,
    setPen,
    enter: enterModify,
    exit: exitModify,
    openConversation,
    closeConversation,
    getState: () => ({ ...state, forcedByAgent, barLocked }),
    dispose
  };

  return shell;

  function dispose() {
    for (const remove of listeners) remove();
    glow.exit();
    cancelPull();
    dropFloatDrag();
    glow.show();
    setNoticeActionsInert(false);
    if (peekFrame) window.cancelAnimationFrame?.(peekFrame);
    stopFollowing?.();
    clearTimeout(peekReturnTimer);
    clearTimeout(quickTimer);
    root.classList?.remove('modify-float-quick');
    const wasLocked = barLocked;
    barLocked = false;
    if (wasLocked) document.dispatchEvent(new CustomEvent('jigsmith:modify-bar-lock', { detail: { locked: false } }));
    for (const key of ['intent', 'surface', 'run', 'pen', 'floatSide', 'answerIn', 'forced']) delete root.dataset[key];
  }
}
