// The one place that decides where focus goes and makes sure it is
// visible. Operations finish by recovering focus through here, after
// their controls have their final enabled state: a control disabled or
// replaced mid-operation drops focus to <body>, and putting it back
// before the operation ends just loses it again.
//
// focusAndReveal focuses without the browser's own scrolling (which hid
// headings under the pinned header), then scrolls by hand so the control
// sits below the header and above the viewport foot. When a message
// speaks for the control (a failed Check and its explanation), pass it
// as `alsoVisible` so both land on screen together instead of scrolling
// the button to the very bottom edge and leaving its text below it.
//
// Landing is verified, not assumed: a hidden textarea behind
// CodeMirror, a control inside a hidden block, or a disabled button
// cannot take focus, and calling focus() on one anyway strands the
// keyboard on <body> while looking done. The candidates, in order, are
// the element itself when it can really take focus, the visible editor
// mounted over a hidden textarea, and the section heading — so every
// caller gets a real landing without knowing which case it is in.
export function focusAndReveal(el, alsoVisible) {
  for (const target of candidates(el)) {
    if (!usable(target)) continue;
    target.focus({ preventScroll: true });
    if (!landed(target)) continue;
    reveal(target, alsoVisible);
    return true;
  }
  return false;
}

function candidates(el) {
  const list = [];
  const add = candidate => { if (candidate && !list.includes(candidate)) list.push(candidate); };
  add(el);
  add(visibleEditor(el));
  const section = typeof el?.closest === 'function' ? el.closest('section') : null;
  add(typeof section?.querySelector === 'function' ? section.querySelector('h2') : null);
  return list;
}

// CodeMirror mounts beside its textarea and hides the textarea itself:
// the content element beside (or around) it is the visible editor.
function visibleEditor(el) {
  if (!el || typeof el !== 'object') return null;
  const sibling = el.nextElementSibling;
  const editor = sibling?.classList?.contains?.('cm-editor') ? sibling
    : (typeof el.closest === 'function' ? el.closest('.cm-editor') : null);
  if (!editor || typeof editor.querySelector !== 'function') return null;
  return editor.querySelector('.cm-content') || editor;
}

function hasRects(el) {
  return typeof el.getClientRects !== 'function' || el.getClientRects().length > 0;
}

function usable(el) {
  if (!el || el.isConnected === false || typeof el.focus !== 'function' ||
      el.disabled || el.hidden || !hasRects(el)) return false;
  // A control inside a disabled fieldset cannot take focus either
  // (its own `disabled` property stays false), except in the
  // fieldset's first legend.
  const fieldset = typeof el.closest === 'function' ? el.closest('fieldset[disabled]') : null;
  if (fieldset && fieldset.tagName === 'FIELDSET') {
    const legend = [...(fieldset.children || [])].find(child => child.tagName === 'LEGEND');
    if (!legend || !legend.contains?.(el)) return false;
  }
  return true;
}

function landed(target) {
  if (typeof document === 'undefined') return true;
  const active = document.activeElement;
  return active === target || target.focused === true ||
    (typeof target.contains === 'function' && !!active && target.contains(active));
}

function reveal(target, alsoVisible) {
  if (typeof target.getBoundingClientRect !== 'function' || typeof window === 'undefined' || typeof window.scrollBy !== 'function') return;
  // Measured here, after the caller has let any header message settle to
  // its final height: when control plus companion fit together below the
  // header, both stay fully on screen and no second pass moves either.
  const fits = !alsoVisible || combinedHeight(target, alsoVisible) <= window.innerHeight - headerOffset() - 16;
  scrollIntoView(target, alsoVisible);
  // A second pass for the target alone: if control plus message cannot
  // both fit, the focused control itself must still end up on screen.
  if (!fits) scrollIntoView(target, null);
}

function combinedHeight(target, alsoVisible) {
  const a = target.getBoundingClientRect();
  if (alsoVisible.isConnected === false || typeof alsoVisible.getBoundingClientRect !== 'function' || !hasRects(alsoVisible)) return a.bottom - a.top;
  const b = alsoVisible.getBoundingClientRect();
  return Math.max(a.bottom, b.bottom) - Math.min(a.top, b.top);
}

function scrollIntoView(target, alsoVisible) {
  const topLimit = headerOffset();
  let { top, bottom } = target.getBoundingClientRect();
  if (alsoVisible && alsoVisible.isConnected !== false && typeof alsoVisible.getBoundingClientRect === 'function' && hasRects(alsoVisible)) {
    const other = alsoVisible.getBoundingClientRect();
    top = Math.min(top, other.top);
    bottom = Math.max(bottom, other.bottom);
  }
  // Taller than the space under the header (a code editor): align its
  // top with the header limit, where its caret starts, instead of
  // scrolling its far bottom edge into view and hiding the top.
  if (bottom - top > window.innerHeight - topLimit - 16) window.scrollBy(0, top - topLimit);
  else if (top < topLimit) window.scrollBy(0, top - topLimit);
  else if (bottom > window.innerHeight - 16) window.scrollBy(0, bottom - (window.innerHeight - 16));
}

// How far below the viewport top a section heading must sit to clear the
// pinned chrome. The settings navigation aligns sections with this.
export function headerOffset() {
  const header = document.querySelector('.app-header')?.getBoundingClientRect().height || 0;
  const message = document.querySelector('.editor-save-message:not([hidden])');
  return header + (message ? message.getBoundingClientRect().height : 0) + 12;
}

// Is this a control a person types into? CodeMirror's content is
// contenteditable inside its .cm-editor; hidden textareas behind it are
// not the active element while editing. Checkbox, radio, file and
// button inputs are not text entry: they hold no caret to lose.
function isTextEntry(el) {
  if (!el || typeof el !== 'object') return false;
  if (el.isContentEditable) return true;
  if (typeof el.closest === 'function' && el.closest('.cm-editor')) return true;
  if (el.tagName === 'TEXTAREA' || el.tagName === 'SELECT') return true;
  if (el.tagName === 'INPUT') {
    const type = String(el.type || 'text').toLowerCase();
    return !['checkbox', 'radio', 'file', 'button', 'submit', 'reset', 'image', 'hidden'].includes(type);
  }
  return false;
}

// May a finishing operation move focus at all? Only when nobody real
// holds it: the keyboard is on <body> (the control that had it was
// disabled or removed mid-flight), on the control that started the
// operation, or on something inside that control. A person typing
// anywhere else through the end of a generation keeps their place —
// stealing their focus to a button makes the next Space press that
// button again.
//
// A focused text-entry control is always someone working, even when it
// is the recorded starter: on Safari/iOS tapping a button never focuses
// it, so the field being typed in is still active at the press and
// would otherwise be recorded as the starter. Completion may land back
// on that same field (`target`), never steal from it. If the operation
// removed or disabled the field, focus is on <body> (or stranded without
// rects on the hidden element) and recovery works as usual.
export function mayRecoverFocus(starter, target) {
  if (typeof document === 'undefined') return true;
  const active = document.activeElement;
  if (!active || active === document.body) return true;
  // Focus stranded on an element that is no longer rendered (its section
  // was hidden by a swap/navigation cascade) is nobody working either:
  // the browser drops it to <body> only lazily, and a recovery landing
  // must not be blocked by the ghost of the control it replaces.
  if (typeof active.getClientRects === 'function' && active.getClientRects().length === 0) return true;
  if (isTextEntry(active)) return target === active;
  if (starter) {
    if (active === starter || (typeof starter.contains === 'function' && starter.contains(active))) return true;
    return false;
  }
  return false;
}

// Put focus on `el` now that an operation has settled, or on `fallback`
// when the operation hid or disabled the element that had it (a Save
// button that just saved clean, a Discard that hid itself) — subject
// to mayRecoverFocus for the control that started the operation
// (`starter`, defaulting to `el`): a finishing operation never takes
// focus from a person working somewhere else.
export function recoverFocus(el, fallback, starter, alsoVisible) {
  // The target itself or the visible editor mounted over it — never
  // focusAndReveal's heading fallback behind the caller's back: the
  // caller's own `fallback` is the only other landing allowed.
  const direct = usable(el) ? el : visibleEditor(el);
  if (!mayRecoverFocus(starter ?? el, direct ?? fallback)) return false;
  if (direct && focusAndReveal(direct, alsoVisible)) return true;
  return fallback ? focusAndReveal(fallback, alsoVisible) : false;
}
