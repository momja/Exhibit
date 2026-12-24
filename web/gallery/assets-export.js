import { apiFetch } from './api-module.js';
import { downloadBlob } from './download.js';
import { msg } from './messages.js';
import { runTransfer, transferStatus } from './transfer-status.js';

const exportButton = document.getElementById('assets-export');
const status = document.getElementById('assets-export-status');

exportButton?.addEventListener('click', async () => {
  await runTransfer(exportButton, status, {
    working: msg('assetsExport.exporting'),
    failure: {
      unreachable: msg('assetsExport.unreachable'),
      failed: error => msg('assetsExport.failed', { error: error.message }),
    },
    run: async () => {
      const response = await apiFetch('/api/artifacts/' + encodeURIComponent(ID) + '/assets/export');
      if (!response.ok) throw new Error(msg('common.httpStatus', { status: response.status }));
      downloadBlob(await response.blob(), ID + '-assets.zip');
      transferStatus(status, '');
    },
  });
});
