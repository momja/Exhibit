import { apiFetch } from './api-module.js';
import { msg } from './messages.js';

// Delegation keeps delete controls working after imports swap in fresh rows
// from the server-rendered asset panel partial.
document.getElementById('assets-panel')?.addEventListener('click', async event => {
  const button = event.target.closest('[data-delete-asset]');
  if (!button || button.disabled) return;
  if (!window.confirm(msg('assets.deleteConfirm', { sourceUrl: button.dataset.sourceUrl }))) return;
  const status = document.getElementById('assets-status');
  button.disabled = true;
  status.textContent = msg('assets.deleting');
  status.classList.remove('error');
  try {
    const response = await apiFetch('/api/artifacts/' + encodeURIComponent(ID) + '/assets/' + encodeURIComponent(button.dataset.deleteAsset), { method: 'DELETE' });
    if (!response.ok) throw new Error(msg('common.httpStatus', { status: response.status }));
    status.textContent = msg('assets.deleted');
    document.body.dispatchEvent(new Event('jigsmith:assets-changed'));
  } catch (error) {
    button.disabled = false;
    status.textContent = msg('assets.deleteFailed', { error: error.message });
    status.classList.add('error');
  }
});
