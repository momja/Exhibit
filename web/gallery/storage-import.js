import { apiFetch } from './api-module.js';
import { withStateOperation, notifyStateImported } from './state-operations.js';
import { msg } from './messages.js';
import { runTransfer, transferStatus } from './transfer-status.js';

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
  await runTransfer(button, status, {
    working: msg('storageImport.importing'),
    focusAlways: true,
    focusHeading: kind === 'assets' ? document.getElementById('assets-panel-title') : null,
    failure: {
      unreachable: msg(kind === 'state' ? 'storageImport.unreachableState' : 'storageImport.unreachableAssets'),
      failed: error => msg(kind === 'state' ? 'storageImport.failedState' : 'storageImport.failedAssets', { error: error.message }),
    },
    run: async () => {
      input.disabled = true;
      clearSiblingStatuses(kind, status);
      try {
        const url = '/api/artifacts/' + encodeURIComponent(ID) + '/' + kind + '/import';
        const options = { method: 'POST', body: file, headers: { 'Content-Type': kind === 'state' ? 'application/json' : 'application/zip' } };
        let response = await apiFetch(url, options);
        let failure = response.ok ? null : await response.json().catch(() => null);
        if (response.status === 409 && failure?.confirmation_required) {
          if (!window.confirm(msg(kind === 'state' ? 'storageImport.confirmState' : 'storageImport.confirmAssets'))) {
            transferStatus(status, msg('storageImport.cancelled'));
            return;
          }
          response = await apiFetch(url + '?replace=true', options);
          failure = response.ok ? null : await response.json().catch(() => null);
        }
        if (!response.ok) throw new Error(failure?.error || msg('common.httpStatus', { status: response.status }));
        transferStatus(status, msg('storageImport.imported'));
        if (kind === 'state') {
          await notifyStateImported();
        } else {
          document.body.dispatchEvent(new Event('jigsmith:assets-imported'));
          document.body.dispatchEvent(new Event('jigsmith:assets-changed'));
        }
      } finally {
        input.value = '';
        input.disabled = false;
      }
    },
  });
}
