import { apiFetch } from './api-module.js';
import { checkPageSetup } from './reviewed-access.js';
import { applyPageTheme } from './page-theme.js';

// The host CSP pins the render origin and document path. A code edit changes
// only the host's API policy. A different private-data boundary needs a new
// top-level document and must never inherit this page's frame.
const REFRESH_TIMEOUT_MS = 10000;
let activeRefresh = null;

export function refreshPreview(frame, artifactId, canReplace, options = {}, applyApprovals = null) {
  const channel = frame?.dataset.artifactChannel;
  if (!channel || !frame.isConnected) return Promise.resolve('ignored');
  // A save can race a state banner or network approval. Both notices should
  // reflect the newest load, even if the first fetch finishes out of order.
  const request = { controller: new AbortController() };
  const result = loadPreview(frame, artifactId, channel, request.controller, canReplace, options, applyApprovals).then(answer => {
    if (activeRefresh === request) activeRefresh = null;
    return request.replacement ?? answer;
  });
  if (activeRefresh) {
    activeRefresh.replacement = result;
    activeRefresh.controller.abort();
  }
  activeRefresh = request;
  return result;
}

async function loadPreview(frame, artifactId, channel, controller, canReplace, options, applyApprovals) {
  const { signal } = controller;
  const timer = setTimeout(() => controller.abort(), REFRESH_TIMEOUT_MS);
  try {
    const response = await apiFetch('/api/artifacts/' + encodeURIComponent(artifactId) + '/preview', {
      headers: { 'X-Jigsmith-State-Channel': channel }, signal
    });
    if (!response.ok) return 'failed';
    const preview = await response.json();
    if (signal.aborted || !frame.isConnected) return 'ignored';
    if (!preview.policy || !preview.source_revision || !Number.isInteger(preview.version_seq)) return 'failed';
    // First-open review can outlive the render token. The original URL
    // pins the destination only. Never mount a newer source in its place.
    const held = frame.dataset.reviewSrc;
    if (held && preview.source_revision !== frame.dataset.sourceRevision) return 'new-tab-required';
    // Setup rows and first-use prompts belong to the surrounding owner
    // page. Never mount new code under a different or retired review.
    if (!checkPageSetup(frame, preview.setup_id)) return 'new-tab-required';
    // A library theme change that leaves this artifact's effective theme alone
    // has nothing to load and must not replace the frame. A successful
    // comparison confirms what this frame's document is showing.
    if (options?.existingTheme != null && preview.theme === options.existingTheme) {
      if (preview.theme) frame.dataset.renderedTheme = preview.theme;
      return 'unchanged';
    }
    const current = new URL(held || frame.dataset.relaySrc || frame.src);
    const next = new URL(preview.url);
    if (next.origin !== current.origin || next.pathname !== current.pathname) return 'new-tab-required';

    if (!canReplace()) return 'failed';

    // Until the replacement confirms, no theme can be attributed to the
    // frame's document: an unconfirmed load may already carry the new URL.
    frame.dataset.renderedTheme = '';
    // Assigning src on a connected iframe preserves its WindowProxy and
    // window.name. Retire that window *before* rotating authority, keeping the
    // element, its load listeners and the surrounding application intact.
    const parent = frame.parentNode;
    const sibling = frame.nextSibling;
    document.dispatchEvent(new CustomEvent('jigsmith:preview-replacing'));
    frame.remove();
    document.body.dataset.relayHostPolicyValue = preview.policy;
    frame.dataset.sourceRevision = preview.source_revision;
    // The old document has retired. Apply owner decisions before the new
    // one can send its first bridge request.
    if (preview.approvals) applyApprovals?.(preview.approvals);
    if (held) delete frame.dataset.reviewSrc;
    if (frame.dataset.relaySrc || (held && document.body.dataset.relayHostFrameSelectorValue)) {
      frame.dataset.relaySrc = next.href;
    }
    frame.src = next.href;
    // Conversation layout may hide the stage, even while a save waits for it.
    frame.loading = 'eager';
    const ready = waitForPreview(frame, artifactId, channel, preview.version_seq, signal);
    parent.insertBefore(frame, sibling);
    const answer = await ready;
    if (answer === 'requested') {
      frame.dataset.renderedVersion = String(preview.version_seq);
      if (preview.theme) frame.dataset.renderedTheme = preview.theme;
    }
    // Only the confirmed document can change the surrounding toolbar.
    if (answer === 'requested' && !signal.aborted && preview.theme) {
      applyPageTheme(preview.theme, { chromeLight: preview.chrome_light, chromeDark: preview.chrome_dark });
    }
    return answer;
  } catch {
    return 'failed';
  } finally {
    clearTimeout(timer);
    controller.abort();
  }
}

// A render error page also fires load. The shim confirms which version loaded.
// This acknowledgement controls the notice only and never confers authority.
function waitForPreview(frame, artifactId, channel, version, signal) {
  return new Promise(resolve => {
    function finish(answer) {
      frame.removeEventListener('load', check);
      window.removeEventListener('message', confirm);
      signal.removeEventListener('abort', abort);
      resolve(answer);
    }
    function abort() { finish('failed'); }
    function check() {
      window.addEventListener('message', confirm);
      frame.contentWindow?.postMessage({ __avPreviewCheck: true, artifactId }, '*');
    }
    function confirm(event) {
      const data = event.data;
      if (event.source !== frame.contentWindow || data?.__avPreviewReady !== true ||
          data.artifactId !== artifactId || data.channel !== channel) return;
      finish(data.version === version ? 'requested' : 'failed');
    }
    signal.addEventListener('abort', abort);
    frame.addEventListener('load', check);
  });
}
