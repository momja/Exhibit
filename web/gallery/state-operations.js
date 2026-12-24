// A replacement waits for every in-flight inspector request.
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
  // Disabling drops focus to <body>: remember the starter and
  // recover it (revealed) once controls hold their final state.
  const active = typeof controls?.contains === 'function' && controls.contains(document.activeElement) ? document.activeElement : null;
  if (controls) controls.disabled = true;
  currentOperation = (async () => operation())();
  try {
    return await currentOperation;
  } finally {
    if (controls) controls.disabled = false;
    busy = false;
    currentOperation = null;
    // During a shared save only the session moves focus.
    if (!shared) {
      const status = document.getElementById('state-status');
      recoverFocus(recoverTo ?? active, status?.textContent ? status : document.getElementById('state-panel-title'), active ?? recoverTo);
    }
  }
}

export async function notifyStateImported() {
  const refreshes = [];
  document.body.dispatchEvent(new CustomEvent('jigsmith:state-imported', {
    detail: { waitUntil: promise => refreshes.push(promise) },
  }));
  await Promise.all(refreshes);
}
