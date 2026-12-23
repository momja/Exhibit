import { apiFetch } from './api-module.js';
import { withStateOperation, notifyStateImported } from './state-operations.js';
import { msg } from './messages.js';
import { recoverFocus } from './focus-reveal.js';

// Validate and check for existing data before prompting. Cancellation has
// changed nothing; a concurrent first write is checked in the transaction.
for (const kind of ['state', 'assets']) {
  const button = document.getElementById(kind + '-import');
  const input = document.getElementById(kind + '-import-file');
  const status = document.getElementById(kind + '-import-status');
  if (!button || !input) continue;
  button.addEventListener('click', () => { if (!button.disabled) input.click(); });
  input.addEventListener('change', () => {
    const file = input.files?.[0];
    input.value = '';
    if (!file || button.disabled) return;
    const upload = () => importFile(kind, file, button, input, status);
    return kind === 'state' ? withStateOperation(upload, button) : upload();
  });
}

// One outcome at a time beside a transfer group: a fresh "Imported."
// clears the stale "Deleted." (and export) messages sitting next to it.
function clearSiblingStatuses(kind, keep) {
  for (const id of [`${kind}-export-status`, `${kind}-import-status`, `${kind}-status`]) {
    const el = document.getElementById(id);
    if (el && el !== keep) el.textContent = '';
  }
}

async function importFile(kind, file, button, input, status) {
  button.disabled = true;
  input.disabled = true;
  clearSiblingStatuses(kind, status);
  status.textContent = msg('storageImport.importing');
  status.classList.remove('error');
  try {
    const url = '/api/artifacts/' + encodeURIComponent(ID) + '/' + kind + '/import';
    const options = { method: 'POST', body: file, headers: { 'Content-Type': kind === 'state' ? 'application/json' : 'application/zip' } };
    let response = await apiFetch(url, options);
    let failure = response.ok ? null : await response.json().catch(() => null);
    if (response.status === 409 && failure?.confirmation_required) {
      if (!window.confirm(msg(kind === 'state' ? 'storageImport.confirmState' : 'storageImport.confirmAssets'))) {
        status.textContent = msg('storageImport.cancelled');
        return;
      }
      response = await apiFetch(url + '?replace=true', options);
      failure = response.ok ? null : await response.json().catch(() => null);
    }
    if (!response.ok) throw new Error(failure?.error || msg('common.httpStatus', { status: response.status }));
    status.textContent = msg('storageImport.imported');
    if (kind === 'state') {
      await notifyStateImported();
    } else {
      document.body.dispatchEvent(new Event('exhibit:assets-imported'));
      document.body.dispatchEvent(new Event('exhibit:assets-changed'));
    }
  } catch (error) {
    status.textContent = error instanceof TypeError
      ? msg(kind === 'state' ? 'storageImport.unreachableState' : 'storageImport.unreachableAssets')
      : msg(kind === 'state' ? 'storageImport.failedState' : 'storageImport.failedAssets', { error: error.message });
    status.classList.add('error');
  } finally {
    input.value = '';
    input.disabled = false;
    button.disabled = false;
    // Either outcome drops focus when the button was disabled for the
    // flight (and a successful assets import swaps the rows in): recover
    // it for the Import button alone, never from typing elsewhere. For
    // saved data the fieldset is still disabled here and the wrapping
    // state operation recovers focus once it re-enables it, so it gets
    // no heading fallback to land on first.
    recoverFocus(button, kind === 'assets' ? document.getElementById('assets-panel-title') : null, button);
  }
}
