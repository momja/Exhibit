import { apiFetch } from './api-module.js';
import { withStateOperation, notifyStateImported } from './state-operations.js';
import { msg } from './messages.js';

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
    return kind === 'state' ? withStateOperation(upload) : upload();
  });
}

async function importFile(kind, file, button, input, status) {
  button.disabled = true;
  input.disabled = true;
  status.textContent = msg('storageImport.importing');
  status.classList.remove('error');
  try {
    const url = '/api/artifacts/' + encodeURIComponent(ID) + '/' + kind + '/import';
    const options = { method: 'POST', body: file, headers: { 'Content-Type': kind === 'state' ? 'application/json' : 'application/zip' } };
    let response = await apiFetch(url, options);
    let failure = response.ok ? null : await response.json().catch(() => null);
    if (response.status === 409 && failure?.confirmation_required) {
      const description = kind === 'state' ? msg('storageImport.savedData') : msg('storageImport.storedAssets');
      if (!window.confirm(
        msg('storageImport.confirm', { description }) +
        (kind === 'state' ? msg('storageImport.confirmStateSuffix') : '')
      )) {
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
    status.textContent = msg('storageImport.failed', {
      kind: kind === 'state' ? msg('storageImport.savedData') : msg('storageImport.assets'),
      error: error.message,
    });
    status.classList.add('error');
  } finally {
    input.value = '';
    input.disabled = false;
    button.disabled = false;
  }
}
