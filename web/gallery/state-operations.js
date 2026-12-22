// A replacement must wait for every request in an inspector save, and the
// inspector must finish reloading before another mutation can start.
import { focusAndReveal } from './focus-reveal.js';

let busy = false;

export async function withStateOperation(operation) {
  if (busy) return;
  busy = true;
  const controls = document.getElementById('state-controls');
  // Disabling the fieldset drops focus from the button that started the
  // operation to <body>. Remember it, and put it back (revealed) after:
  // if the operation hid that button (a clean Save bar), land on the
  // section heading instead of nowhere.
  const active = typeof controls?.contains === 'function' && controls.contains(document.activeElement) ? document.activeElement : null;
  if (controls) controls.disabled = true;
  try {
    return await operation();
  } finally {
    if (controls) controls.disabled = false;
    busy = false;
    if (active?.isConnected && !active.disabled && !active.hidden && active.offsetParent !== null) focusAndReveal(active);
    else if (active) focusAndReveal(document.getElementById('state-panel-title'));
  }
}

export async function notifyStateImported() {
  const refreshes = [];
  document.body.dispatchEvent(new CustomEvent('exhibit:state-imported', {
    detail: { waitUntil: promise => refreshes.push(promise) },
  }));
  await Promise.all(refreshes);
}
