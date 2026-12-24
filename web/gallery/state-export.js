import { apiFetch } from './api-module.js';
import { downloadBlob } from './download.js';
import { msg } from './messages.js';
import { runTransfer, transferStatus } from './transfer-status.js';

const exportButton = document.getElementById('state-export');
const status = document.getElementById('state-export-status');

exportButton?.addEventListener('click', async () => {
  await runTransfer(exportButton, status, {
    working: msg('stateExport.exporting'),
    failure: {
      unreachable: msg('stateExport.unreachable'),
      failed: error => msg('stateExport.failed', { error: error.message }),
    },
    run: async () => {
      // Fetch saved strings afresh: the inspector may contain unsaved edits,
      // and another tab or device may have changed state since it was opened.
      const response = await apiFetch(window.JigsmithState.url(ID));
      if (!response.ok) throw new Error(msg('common.httpStatus', { status: response.status }));
      let state;
      try {
        state = await response.json();
      } catch {
        transferStatus(status, msg('stateExport.unreadable'), true);
        throw Object.assign(new Error(msg('stateExport.unreadable')), { shown: true });
      }
      downloadBlob(new Blob(
        [JSON.stringify(state, null, 2) + '\n'], { type: 'application/json' }
      ), ID + '-localStorage.json');
      transferStatus(status, '');
    },
  });
});
