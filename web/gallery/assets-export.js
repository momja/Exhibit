import { apiFetch } from './api-module.js';
import { downloadBlob } from './download.js';
import { msg } from './messages.js';
import { recoverFocus } from './focus-reveal.js';

const exportButton = document.getElementById('assets-export');
const status = document.getElementById('assets-export-status');

exportButton?.addEventListener('click', async () => {
  if (exportButton.disabled) return;
  exportButton.disabled = true;
  status.textContent = msg('assetsExport.exporting');
  status.classList.remove('error');
  let failed = false;
  try {
    const response = await apiFetch('/api/artifacts/' + encodeURIComponent(ID) + '/assets/export');
    if (!response.ok) throw new Error(msg('common.httpStatus', { status: response.status }));
    downloadBlob(await response.blob(), ID + '-assets.zip');
    status.textContent = '';
  } catch (error) {
    failed = true;
    status.textContent = error instanceof TypeError
      ? msg('assetsExport.unreachable')
      : msg('assetsExport.failed', { error: error.message });
    status.classList.add('error');
  } finally {
    exportButton.disabled = false;
    if (failed) recoverFocus(exportButton, null, exportButton);
  }
});
