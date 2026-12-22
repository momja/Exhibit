// One place that puts focus on an element and makes sure it is actually
// visible: below the pinned header (and the header's save message when it
// is showing), and above the bottom of the viewport. Focus calls that used
// preventScroll left headings off-screen; calls without it landed under
// the fixed header. Both are the same bug, so both go through here.
export function focusAndReveal(el) {
  if (!el || el.isConnected === false || typeof el.focus !== 'function') return false;
  el.focus({ preventScroll: true });
  if (typeof el.getBoundingClientRect !== 'function' || typeof window === 'undefined') return true;
  const header = document.querySelector('.app-header')?.getBoundingClientRect().height || 0;
  const message = document.querySelector('.editor-save-message:not([hidden])');
  const messageHeight = message ? message.getBoundingClientRect().height : 0;
  const topLimit = header + messageHeight + 12;
  const rect = el.getBoundingClientRect();
  if (rect.top < topLimit) window.scrollBy(0, rect.top - topLimit);
  else if (rect.bottom > window.innerHeight - 16) window.scrollBy(0, rect.bottom - (window.innerHeight - 16));
  return true;
}

// How far below the viewport top a section heading must sit to clear the
// pinned chrome. The settings navigation aligns sections with this.
export function headerOffset() {
  const header = document.querySelector('.app-header')?.getBoundingClientRect().height || 0;
  const message = document.querySelector('.editor-save-message:not([hidden])');
  return header + (message ? message.getBoundingClientRect().height : 0) + 12;
}
