import { recoverFocus } from './focus-reveal.js';

// The one status line and button flight for transfer controls
// (export, import, delete): working text, a failure sentence (the
// unreachable sentence for a transport TypeError, the caller's
// failed sentence otherwise), the error class, and focus recovered
// to the button that flew. `run` throws a {shown} error when it has
// already written its own failure line.
export function transferStatus(el, text, failed = false) {
  if (!el) return;
  el.textContent = text;
  el.classList.toggle('error', failed);
}

export async function runTransfer(button, statusEl, { working, failure, run, focusHeading = null, focusAlways = false }) {
  if (button?.disabled) return false;
  if (button) button.disabled = true;
  transferStatus(statusEl, working);
  let failed = false;
  try {
    await run();
  } catch (error) {
    failed = true;
    if (!error.shown) {
      transferStatus(statusEl, error instanceof TypeError ? failure.unreachable : failure.failed(error), true);
    }
  } finally {
    if (button) button.disabled = false;
    if (failed || focusAlways) recoverFocus(button, focusHeading, button);
  }
  return !failed;
}
