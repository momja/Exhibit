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
  return !!el && el.isConnected !== false && typeof el.focus === 'function' &&
    !el.disabled && !el.hidden && hasRects(el);
}

function landed(target) {
  if (typeof document === 'undefined') return true;
  const active = document.activeElement;
  return active === target || target.focused === true ||
    (typeof target.contains === 'function' && !!active && target.contains(active));
}

function reveal(target, alsoVisible) {
  if (typeof target.getBoundingClientRect !== 'function' || typeof window === 'undefined' || typeof window.scrollBy !== 'function') return;
  scrollIntoView(target, alsoVisible);
  // A second pass for the target alone: if control plus message cannot
  // both fit, the focused control itself must still end up on screen.
  scrollIntoView(target, null);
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

// Put focus on `el` now that an operation has settled, or on `fallback`
// when the operation hid or disabled the element that had it (a Save
// button that just saved clean, a Discard that hid itself).
export function recoverFocus(el, fallback) {
  const usableEl = usable(el) ? el : usable(fallback) ? fallback : null;
  return usableEl ? focusAndReveal(usableEl) : false;
}
