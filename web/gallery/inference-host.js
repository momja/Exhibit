import { modalFor } from './modal.js';
import { viewerFetch, apiFetch, responseHeader } from './api-module.js';
import { prepareCompletePayload, UNREADABLE } from './complete-payload.js';
import { msg } from './messages.js';
import { currentPermission, reviewBlocks, reviewCovers } from './reviewed-access.js';

/* Host half of window.jigsmith.ai (Exh-zue3).
 *
 * The artifact frame cannot reach the API: its preamble posts each AI call
 * here, pinned to the app origin. This module answers it with the page's own
 * credential, after the two consents the server also enforces:
 *
 *   - the owner allows the tool to use AI at all (inference_approved), which is
 *     also their agreement to spend their own allowance;
 *   - a named recipient of an allowed tool agrees to spend THEIR allowance.
 *
 * A recipient of a tool its owner never allowed is not asked anything: the
 * banner says only the owner can turn AI on. Every refusal settles the
 * artifact's promise with a stable code, so a tool can always degrade, and
 * so does anything that goes wrong here: a call is never left unanswered.
 *
 * A complete() call is checked here by the server's rules for its messages
 * and images, and its images are stripped of their metadata, before anything
 * leaves the device (complete-payload.js, Exh-v81w). A call the server would
 * refuse is refused here, in the server's words, and never sent.
 *
 * It listens to every iframe marked data-ai-frame: the artifact page's frame,
 * the agent preview and a version preview. The host checks both the frame's
 * window and the channel shared with its artifact document.
 *
 *   connectInferenceHost({ artifactId: () => id, title: () => text })
 */

const REFUSED = {
  unavailable: msg('inference.unavailable'),
  not_approved: msg('inference.notApproved'),
};

export function connectInferenceHost({ artifactId, title }) {
  const dialog = document.getElementById('ai-modal');
  const banner = document.getElementById('ai-banner');
  let states = new WeakMap(); // sending window -> { channel, source, pending }
  const decisions = new Map(); // fetched state -> Promise<boolean> while asking
  const bannered = new Set();
  // "Not now" holds for this page load: a tool that calls again at once, or in
  // a loop, is refused without raising the dialog again. Reloading the page,
  // or allowing it under Edit → Permissions or Settings, asks afresh.
  const declined = new Set();

  function stateFor(id, sender, headers, fresh = false) {
    // A preview can reuse the channel. A live edit can also reuse the
    // iframe element, with a new window or a different source revision.
    const channel = headers['X-Jigsmith-Inference-Channel'];
    const source = headers['X-Jigsmith-Source-Revision'];
    const cached = states.get(sender);
    if (fresh || !cached || cached.channel !== channel || cached.source !== source) {
      const pending = viewerFetch('/api/artifacts/' + encodeURIComponent(id) + '/inference', { headers })
        .then(async r => r.ok ? { ...await r.json(), promptRevision: responseHeader(r, 'X-Jigsmith-Prompt-Revision') } : {})
        .catch(() => ({}))
        .then(state => {
          // The first request can hit a worker that failed to start. Let the
          // next request retry without disturbing a newer refresh.
          if ((!state.enabled || state.reason === 'unavailable') && states.get(sender)?.pending === pending) {
            states.delete(sender);
          }
          return state;
        });
      states.set(sender, { channel, source, pending });
    }
    return states.get(sender).pending;
  }

  function frameFor(source) {
    for (const frame of document.querySelectorAll('iframe[data-ai-frame]')) {
      if (frame.contentWindow === source) return frame;
    }
    return null;
  }

  function showBanner(key, text, withKeyLink = false) {
    if (!banner || bannered.has(key)) return;
    bannered.add(key);
    document.getElementById('ai-banner-text').textContent = text;
    document.getElementById('ai-banner-action').hidden = !withKeyLink;
    banner.hidden = false;
  }
  document.getElementById('ai-banner-dismiss')?.addEventListener('click', () => { banner.hidden = true; });

  // Modify puts a version preview in a modal above the page's AI banner.
  // Edit uses the same status bar, without a live artifact or its review.
  function showReviewHint(frame) {
    const bar = frame.closest?.('.version-viewer')?.querySelector('.version-viewer-text');
    const text = msg('inference.reviewRequired');
    if (!bar) {
      if (frame.id === 'live-artifact-frame') showBanner('review', text);
      return;
    }
    if (bar.querySelector('[data-ai-review]')) return;
    const note = document.createElement('div');
    note.className = 'version-viewer-note';
    note.dataset.aiReview = '';
    note.textContent = text;
    bar.append(note);
  }

  // Only concurrent calls using the same snapshot can share an answer.
  // A replacement document must never join the previous prompt.
  function ask(id, channel, headers, st, frame) {
    if (decisions.has(st)) return decisions.get(st);
    if (decisions.size) return Promise.resolve(false);
    const decision = new Promise(resolve => {
      if (!dialog) { resolve(false); return; }
      const modal = modalFor(dialog);
      const allow = document.getElementById('ai-allow');
      const status = dialog.querySelector('[data-permission-status]');
      dialog.dataset.aiMode = st.owner ? 'owner' : 'recipient';
      for (const titleEl of dialog.querySelectorAll('[data-ai-artifact-title]')) {
        if (title) titleEl.textContent = title() || titleEl.textContent;
      }
      dialog.querySelector('[data-ai-payer]').textContent = st.payer === 'own_key'
        ? msg('inference.payerOwnKey')
        : (st.owner ? msg('inference.payerOwnerAllowance') : msg('inference.payerRecipientAllowance'));
      status.textContent = '';
      allow.disabled = false;
      let settled = false;
      const finish = value => {
        if (settled) return;
        settled = true;
        dialog.removeEventListener('modal:closed', onClosed);
        allow.removeEventListener('click', onAllow);
        resolve(value);
      };
      const onClosed = () => { if (!settled) declined.add(channel); finish(false); };
      const onAllow = async () => {
        allow.disabled = true;
        const path = '/api/artifacts/' + encodeURIComponent(id);
        const res = await (st.owner
          ? apiFetch(path, { method: 'PATCH',
              headers: { ...headers, 'X-Jigsmith-Prompt-Revision': st.promptRevision || '' },
              body: JSON.stringify({ inference_approved: true, expected_source_revision: headers['X-Jigsmith-Source-Revision'] }) })
          : viewerFetch(path + '/inference/consent', { method: 'PUT', headers })).catch(() => null);
        if (!res || !res.ok) {
          status.textContent = res?.status === 409 ? msg('accessReview.stalePrompt') : msg('inference.saveChoiceFailed');
          allow.disabled = res?.status === 409;
          return;
        }
        st.approved = true;
        st.consented = true;
        finish(true);
        modal.close();
        if (st.owner) document.body.dispatchEvent(new CustomEvent('jigsmith:capabilities-changed', { bubbles: true }));
      };
      dialog.addEventListener('modal:closed', onClosed);
      allow.addEventListener('click', onAllow);
      modal.show(frame);
    }).finally(() => decisions.delete(st));
    decisions.set(st, decision);
    return decision;
  }

  async function handle(frame, d, reply) {
    const { artifactId: id, channel } = d;
    // Recheck the page-load viewer on the server, even when the browser has
    // since switched accounts and now sends a different session cookie.
    const sender = frame.contentWindow;
    const source = frame.dataset.sourceRevision;
    const headers = { 'X-Jigsmith-Inference-Channel': channel };
    if (source) headers['X-Jigsmith-Source-Revision'] = source;
    // Skip the lookup for a declined or deferred request. Otherwise check
    // consent before suppressing a prompt: the review may open mid-lookup.
    const st = reviewCovers(frame, 'ai') ? null : await currentPermission(() => stateFor(id, sender, headers));
    const current = frame.isConnected !== false && frame.contentWindow === sender &&
      frame.dataset.artifactChannel === channel && frame.dataset.sourceRevision === source;
    const needsReview = st?.owner && !st.approved && st.review_required;
    if (!st || !current || needsReview || (!st.consented && reviewBlocks(frame, 'ai'))) {
      if (current && needsReview) showReviewHint(frame);
      if (d.op === 'available') reply({ ok: true, value: { complete: false, decide: false, images: false } });
      else reply({ ok: false, error: { code: 'not_approved', message: msg('inference.notAllowed') } });
      return;
    }
    const usable = st.enabled && (st.owner || st.approved);
    const notAllowed = st.enabled && !st.owner && !st.approved;
    const OWNER_NOTE = msg('inference.ownerNote');
    if (d.op === 'available') {
      // A tool that checks first never calls, so this is where a recipient
      // learns why its AI controls are off — in Jigsmith's chrome, once.
      if (notAllowed && (st.complete || st.decide || st.reason === 'no_key')) showBanner('owner', OWNER_NOTE);
      reply({ ok: true, value: {
        complete: Boolean(usable && st.complete),
        decide: Boolean(usable && st.decide),
        images: Boolean(usable && st.complete && st.images),
      } });
      return;
    }
    const fail = (code, message) => reply({ ok: false, error: { code, message: message || REFUSED[code] || msg('inference.failed') } });
    if (!st.enabled) { fail('unavailable'); return; }
    // Only the owner can change this, so it is said before anything the
    // viewer could fix, such as adding a key.
    if (notAllowed) {
      showBanner('owner', OWNER_NOTE);
      fail('not_approved');
      return;
    }
    if (!st.complete && !st.decide && st.reason === 'no_key') {
      showBanner('no_key', msg('inference.noKeyBanner'), true);
      fail('no_key', msg('inference.addKey'));
      return;
    }
    if (!st.consented) {
      if (declined.has(channel)) { fail('not_approved', msg('inference.notAllowed')); return; }
      if (!(await ask(id, channel, headers, st, frame))) { fail('not_approved', msg('inference.notAllowed')); return; }
    }
    let payload = d.payload ?? null;
    if (d.op === 'complete') {
      const checked = prepareCompletePayload(payload);
      if (!checked.ok) { fail('invalid_request', checked.message); return; }
      payload = checked.payload;
    }
    let requestBody;
    try {
      requestBody = JSON.stringify({ kind: d.op, payload });
    } catch {
      fail('invalid_request', UNREADABLE);
      return;
    }
    const res = await viewerFetch('/api/artifacts/' + encodeURIComponent(id) + '/inference', {
      method: 'POST', headers, body: requestBody,
    }).catch(() => null);
    if (!res) { fail('provider_error', msg('inference.notSent')); return; }
    // The body limit answers before the inference handler, in its own shape.
    // Over it, the request was too large to send at all: the artifact can fix
    // that, for instance by sending smaller images (Exh-v81w).
    if (res.status === 413) {
      fail('invalid_request', msg('inference.tooLarge'));
      return;
    }
    const body = await res.json().catch(() => ({}));
    if (res.ok) { reply({ ok: true, value: body.value }); return; }
    const err = body.error && typeof body.error === 'object' ? body.error : { code: 'provider_error' };
    if (err.code === 'limit_reached') showBanner('limit', err.message || msg('inference.limitReached'));
    if (err.code === 'no_key') showBanner('no_key', msg('inference.noKeyBanner'), true);
    if (err.code === 'not_approved') stateFor(id, sender, headers, true); // a decision changed elsewhere
    fail(err.code || 'provider_error', err.message);
  }

  function onMessage(e) {
    const d = e.data;
    if (d?.__avInference !== true || e.ports.length !== 1) return;
    const port = e.ports[0];
    const frame = frameFor(e.source);
    const id = artifactId();
    const channel = frame?.dataset.artifactChannel;
    // A replacement document shares the frame's window. The channel is
    // inlined only in the authorized artifact render for this viewer.
    if (!id || d.artifactId !== id || !channel || d.channel !== channel ||
        (d.op !== 'available' && d.op !== 'complete' && d.op !== 'decide')) {
      port.close();
      return;
    }
    // Reply through the requesting document's port, even if the frame has
    // since navigated. Only the readiness announcement uses the window. The
    // call is answered once, whatever happens in handle: if it throws, or
    // its answer cannot be posted, the artifact still hears a failure.
    let answered = false;
    const reply = result => { port.postMessage(result); answered = true; };
    handle(frame, d, reply).catch(() => {}).finally(() => {
      if (!answered) {
        try {
          reply({ ok: false, error: { code: 'provider_error', message: msg('inference.failed') } });
        } catch { /* the port is gone */ }
      }
      port.close();
    });
  }
  window.addEventListener('message', onMessage);
  // The frame holds its calls until this says it is listening, so a call made
  // before this module ran is not lost. Announced to every AI frame now, and
  // again on each frame load (a reload, or a version preview htmx inserts
  // later); the frame acts on the first and ignores the rest. targetOrigin is
  // '*' because the frame's origin is opaque; the frame checks it came from
  // the app origin.
  const announce = frame => frame.contentWindow?.postMessage({ __avAIHostReady: true }, '*');
  const onFrameLoad = e => { if (e.target?.tagName === 'IFRAME' && e.target.hasAttribute?.('data-ai-frame')) announce(e.target); };
  document.querySelectorAll('iframe[data-ai-frame]').forEach(announce);
  document.addEventListener('load', onFrameLoad, true);
  // A setup-only edit can change who prompts without changing the source.
  // Recheck it just like a permission change made on another page.
  const refresh = () => { states = new WeakMap(); };
  document.addEventListener('visibilitychange', refresh);
  document.addEventListener('jigsmith:setup-changed', refresh);
  document.body.addEventListener('jigsmith:capabilities-changed', refresh);
  return () => {
    window.removeEventListener('message', onMessage);
    document.removeEventListener('load', onFrameLoad, true);
    document.removeEventListener('visibilitychange', refresh);
    document.removeEventListener('jigsmith:setup-changed', refresh);
    document.body.removeEventListener('jigsmith:capabilities-changed', refresh);
  };
}
