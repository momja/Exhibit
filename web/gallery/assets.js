import { apiFetch } from './api-module.js';
import { msg } from './messages.js';
import { transferStatus } from './transfer-status.js';

// Delegation keeps delete controls working after imports swap in fresh rows
// from the server-rendered asset panel partial.
document.getElementById('assets-panel')?.addEventListener('click', async event => {
  const button = event.target.closest('[data-delete-asset]');
  if (!button || button.disabled) return;
  if (!window.confirm(msg('assets.deleteConfirm', { sourceUrl: button.dataset.sourceUrl }))) return;
  const status = document.getElementById('assets-status');
  button.disabled = true;
  for (const id of ['assets-export-status', 'assets-import-status']) {
    const sibling = document.getElementById(id);
    if (sibling) sibling.textContent = '';
  }
  transferStatus(status, msg('assets.deleting'));
  try {
    const response = await apiFetch('/api/artifacts/' + encodeURIComponent(ID) + '/assets/' + encodeURIComponent(button.dataset.deleteAsset), { method: 'DELETE' });
    if (!response.ok) throw new Error(msg('common.httpStatus', { status: response.status }));
    transferStatus(status, msg('assets.deleted'));
    document.body.dispatchEvent(new Event('jigsmith:assets-changed'));
  } catch (error) {
    button.disabled = false;
    transferStatus(status, msg('assets.deleteFailed', { error: error instanceof TypeError ? msg('editorSession.unreachable') : error.message }), true);
  }
});

// With nothing stored there is nothing to export: the empty state is the
// notice plus Import. The rows partial decides, after every refresh.
function syncAssetTransfers() {
  const dying = !!document.querySelector('#assets-rows .assets-empty');
  const exportButton = document.getElementById('assets-export');
  const help = document.getElementById('assets-export-help');
  if (exportButton) exportButton.hidden = dying;
  if (help) help.hidden = dying;
}
document.getElementById('assets-rows')?.addEventListener('htmx:after:swap', syncAssetTransfers);
syncAssetTransfers();
