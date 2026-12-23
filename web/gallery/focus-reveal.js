// The one place that decides where focus goes and makes sure it is
// visible, landing only on a control that can really take focus.
export function focusAndReveal(el, alsoVisible) {
  for (const { target, focus } of candidates(el)) {
    if (!usable(target)) continue;
    focus();
    if (!landed(target)) continue;
    reveal(target, alsoVisible);
    return true;
  }
  return false;
}

// Candidates are {target, focus}: a mounted editor is reached
// through its textarea's artifactEditor handle, never its DOM.
function candidates(el) {
  const list = [];
  const add = candidate => {
    if (candidate && !list.includes(candidate)) list.push(candidate);
  };
  if (el && typeof el === 'object') add({ target: el, focus: () => el.focus?.({ preventScroll: true }) });
  const handle = el?.artifactEditor;
  if (handle?.dom) add({ target: handle.dom, focus: () => handle.focus() });
  const section = typeof el?.closest === 'function' ? el.closest('section') : null;
  const heading = typeof section?.querySelector === 'function' ? section.querySelector('h2') : null;
  if (heading) add({ target: heading, focus: () => heading.focus?.({ preventScroll: true }) });
  return list;
}

function hasRects(el) {
  return typeof el.getClientRects !== 'function' || el.getClientRects().length > 0;
}

function usable(el) {
  if (!el || el.isConnected === false || typeof el.focus !== 'function' ||
      el.hidden || !hasRects(el)) return false;
  // :disabled covers a disabled fieldset natively; property fallback
  // where a DOM cannot answer matches().
  const disabled = typeof el.matches === 'function' ? el.matches(':disabled') : el.disabled;
  return !disabled;
}

function landed(target) {
  const active = document.activeElement;
  return active === target ||
    (typeof target.contains === 'function' && !!active && target.contains(active));
}

function reveal(target, alsoVisible) {
  if (typeof target.getBoundingClientRect !== 'function' || typeof window === 'undefined' || typeof window.scrollBy !== 'function') return;
  // Measured after the header message settles: control plus companion
  // stay on screen together when they fit below the header.
  const fits = !alsoVisible || combinedHeight(target, alsoVisible) <= window.innerHeight - headerOffset() - 16;
  scrollIntoView(target, alsoVisible);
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
  // Taller than the viewport: align its top, where the caret starts.
  if (bottom - top > window.innerHeight - topLimit - 16) window.scrollBy(0, top - topLimit);
  else if (top < topLimit) window.scrollBy(0, top - topLimit);
  else if (bottom > window.innerHeight - 16) window.scrollBy(0, bottom - (window.innerHeight - 16));
}

// Clearance below the pinned header for a section heading.
export function headerOffset() {
  const header = document.querySelector('.app-header')?.getBoundingClientRect().height || 0;
  const message = document.querySelector('.editor-save-message:not([hidden])');
  return header + (message ? message.getBoundingClientRect().height : 0) + 12;
}

// Text entry: typing holds a caret (CodeMirror content included);
// checkbox/radio/file/button inputs do not.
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

// May a finishing operation move focus? Only when nobody real
// holds it: <body>, the starter, or a stranded ghost. A focused
// text field is someone working, even as the recorded starter.
export function mayRecoverFocus(starter, target) {
  const active = document.activeElement;
  if (!active || active === document.body) return true;
  // Focus stranded on a no-longer-rendered element is nobody
  // working either: the browser drops it to <body> only lazily.
  if (typeof active.getClientRects === 'function' && active.getClientRects().length === 0) return true;
  if (isTextEntry(active)) return target === active || (typeof target?.contains === 'function' && target.contains(active));
  if (starter) {
    if (active === starter || (typeof starter.contains === 'function' && starter.contains(active))) return true;
    return false;
  }
  return false;
}

// Put focus on `el` (or the mounted editor over it), else on the
// caller's `fallback` — never focusAndReveal's heading fallback.
export function recoverFocus(el, fallback, starter, alsoVisible) {
  const handle = el?.artifactEditor;
  const direct = usable(el) ? el : handle?.dom;
  if (!mayRecoverFocus(starter ?? el, direct ?? fallback)) return false;
  if (direct && focusAndReveal(el, alsoVisible)) return true;
  return fallback ? focusAndReveal(fallback, alsoVisible) : false;
}
