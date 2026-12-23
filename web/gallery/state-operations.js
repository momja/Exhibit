// A replacement must wait for every request in an inspector save, and the
// inspector must finish reloading before another mutation can start.
import { recoverFocus } from './focus-reveal.js';

let busy = false;
let currentOperation = null;

// The operation already in flight, if any: the shared Save waits for
// it (through the state section's idle()) instead of asking the
// inspector to save underneath its own local Save data.
export function waitForStateOperation() {
  return currentOperation || Promise.resolve();
}

export async function withStateOperation(operation, recoverTo = null, shared = false) {
  if (busy) return;
  busy = true;
  const controls = document.getElementById('state-controls');
  // Disabling the fieldset drops focus from the button that started the
  // operation to <body>. Remember it, and recover it (revealed) once the
  // operation has finished and controls hold their final state: if the
  // operation hid that button (a clean Save bar), land on the status
  // line in the sticky bar — which is already on screen where the user
  // was working — instead of scrolling away to the section heading.
  const active = typeof controls?.contains === 'function' && controls.contains(document.activeElement) ? document.activeElement : null;
  if (controls) controls.disabled = true;
  currentOperation = (async () => operation())();
  try {
    return await currentOperation;
  } finally {
    if (controls) controls.disabled = false;
    busy = false;
    currentOperation = null;
    // During a shared save only the session moves focus: recovering
    // it here would be taken for someone working in Saved data and
    // defer the session's own landing (Actions opening, say).
    if (!shared) {
      const status = document.getElementById('state-status');
      recoverFocus(recoverTo ?? active, status?.textContent ? status : document.getElementById('state-panel-title'), active ?? recoverTo);
    }
  }
}

export async function notifyStateImported() {
  const refreshes = [];
  document.body.dispatchEvent(new CustomEvent('exhibit:state-imported', {
    detail: { waitUntil: promise => refreshes.push(promise) },
  }));
  await Promise.all(refreshes);
}
