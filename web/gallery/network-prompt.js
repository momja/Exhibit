/* The runtime network-permission prompt, shared by every surface that embeds an
 * artifact — served from the app origin at /assets/gallery/network-prompt.js
 * and loaded by detail.tmpl.
 *
 * One definition on purpose (av-kmwj, av-6xvs), for the reason state-api.js
 * gives: this began as ~90 lines inside detail.js, and while the artifact page
 * and the conversation both embed the same render document behind the same
 * sandbox on the same app origin, copying the block would have made two places
 * to fix the next queueing or dedupe bug in. The conversation moved onto the
 * artifact page (Exh-xj41), so there is one surface left, but the split is what
 * keeps the policy in one place.
 *
 * What it owns: the message listener, the report queue, the dialog wiring, the
 * host-ready handshake, the decision write, and the reload. What it does not
 * own is anything page-specific — the caller supplies those through the
 * options below:
 *
 *   frame()      - the artifact's iframe, resolved on each use: a caller that
 *                  ever replaces the frame must not hand over a cached node.
 *   artifactId() - the id, resolved on each use rather than captured, so a
 *                  caller whose artifact can change keeps working.
 *   reload()     - how to refetch the render document so a widened CSP applies.
 *                  A CSP is a response header fixed at load, so a new policy
 *                  needs a new document.
 *   readOnly()   - optional; true refuses the prompt outright.
 *   explain(o,d) - optional; where a refused report goes instead of the
 *                  dialog. A visitor who cannot record an answer is not asked,
 *                  but the block still has to be accounted for somewhere or
 *                  the artifact just quietly does nothing (av-awr4). Omitted,
 *                  a refused report is dropped, which suits the owner, whose
 *                  readOnly() can only mean the credential is gone.
 *
 * The dialog markup is the shared `networkPrompt` template partial, so the ids
 * below are the same wherever it renders. A page that omits the partial gets a
 * no-op install rather than a thrown error, which is what keeps this safe to
 * load from a page that has not adopted it yet.
 */
import { apiFetch } from './api-module.js';
import { modalFor } from './modal.js';
import { msg } from './messages.js';
import { reviewActive, reviewCovers } from './reviewed-access.js';


// Every dismissal path and every answer runs through one install, so a page
// that calls install() twice would get two listeners racing over one dialog.
let installed = false;

export const networkPrompt = {
  install: function (opts) {
    const modal = document.getElementById('net-modal');
    if (!modal || installed) return;
    installed = true;
    const prompt = modalFor(modal);

    const frame = opts.frame;
    const artifactId = opts.artifactId;
    const reload = opts.reload;
    const readOnly = opts.readOnly || function () { return false; };
    const explain = opts.explain || function () {};
    // Where progress and failure are reported. A function that takes text
    // rather than an element: the detail page has a status span, the agent
    // page writes into its transcript, and neither should have to pretend to
    // be the other. Omitted means the prompt reports nothing, which is worse
    // than either but never wrong.
    const report = opts.report || function () {};

    let pending = null;
    const queue = [];
    const review = document.getElementById('access-review');

    // Advances to the next queued report, or closes the dialog when the
    // queue is empty. Every dismissal path goes through here, so "next" and
    // "close" are one behaviour rather than two that can disagree.
    function close() {
      prompt.close();
    }
    function showNext() {
      if (reviewActive(review)) { pending = null; return; }
      pending = queue.shift() || null;
      // The review or its setup can change while a report waits in line.
      while (pending && (pending.frame !== frame() || pending.artifactID !== artifactId() ||
          reviewCovers(pending.frame, 'site', pending.origin))) pending = queue.shift() || null;
      if (!pending) { if (modal.open) close(); return; }
      document.getElementById('net-origin').textContent = pending.origin;
      document.getElementById('net-directive').textContent = pending.directive ? msg('networkPrompt.blockedBy', { directive: pending.directive }) : '';
      const warnings = document.getElementById('net-warning-list');
      if (warnings) {
        warnings.dataset.artifact = pending.artifactID;
        warnings.replaceChildren();
        document.body.dispatchEvent(new CustomEvent('jigsmith:network-origin-warning'));
      }
      document.getElementById('net-never').disabled = false;
      document.getElementById('net-allow').disabled = false;
      prompt.show(frame());
    }
    modal.addEventListener('modal:closed', showNext);
    modal.addEventListener('modal:disconnected', () => { pending = null; queue.length = 0; });
    // Verification can end without showing the review if the tab went
    // into the background or another dialog opened during the lookup.
    function resumeReports() {
      if (pending || !queue.length || document.visibilityState === 'hidden' || document.querySelector('dialog[open]')) return;
      showNext();
    }
    review?.addEventListener('modal:closed', resumeReports);
    review?.addEventListener('jigsmith:review-cancelled', resumeReports);
    document.addEventListener('visibilitychange', resumeReports);
    document.addEventListener('close', resumeReports, true);
    review?.addEventListener('modal:disconnected', () => { queue.length = 0; });
    document.addEventListener('jigsmith:preview-replacing', () => {
      pending = null;
      queue.length = 0;
      if (modal.open) close();
    });

    // Records one origin's decision through the per-origin route. Not PATCH:
    // neither page holds a working copy of the allowlist, and restating one
    // would overwrite decisions made on the edit page since it loaded.
    async function decide(req, decision) {
      if (req.writing || req !== pending || req.frame !== frame() || req.artifactID !== artifactId()) return false;
      req.writing = true;
      document.getElementById('net-never').disabled = true;
      document.getElementById('net-allow').disabled = true;
      const id = req.artifactID;
      const origin = req.origin;
      const r = await apiFetch('/api/artifacts/' + encodeURIComponent(id) + '/origins', {
        method: 'POST',
        body: JSON.stringify({ origin, decision, source: 'runtime',
          expected_source_revision: req.sourceRevision, expected_setup_id: req.setupID })
      }).catch(function () { return null; });
      req.writing = false;
      if (req !== pending || req.frame !== frame() || req.artifactID !== artifactId()) return false;
      document.getElementById('net-never').disabled = false;
      document.getElementById('net-allow').disabled = false;
      if (r?.status === 409) {
        document.getElementById('net-never').disabled = true;
        document.getElementById('net-allow').disabled = true;
        document.getElementById('net-directive').textContent = msg('networkPrompt.stale');
        return false;
      }
      if (!r || !r.ok) { report(msg('networkPrompt.saveFailed', { origin: origin })); return false; }
      return true;
    }

    window.addEventListener('message', function (e) {
      const d = e.data;
      if (!modal.isConnected || !d || d.__avNetwork !== true) return;
      const id = artifactId();
      if (!id || d.artifactId !== id) return;
      const f = frame();
      if (!f || e.source !== f.contentWindow) return;
      // A read-only visitor cannot record either answer — apiFetch would
      // refuse the write — so prompting them would be asking a question with
      // no answer. The render preamble already stays silent for an anonymous
      // render; this is the same fact on the side that owns the dialog.
      //
      // Refused is not the same as unmentioned. A recipient's artifact is
      // frozen at whatever its owner approved (av-awr4), and if that set is
      // missing an origin the tool needs, the tool fails with the reason
      // available nowhere the visitor will look. So the report is handed to
      // the page's explanation instead of the queue — never both, since the
      // whole claim is that this session asks nothing and writes nothing.
      if (readOnly()) {
        explain(String(d.origin || ''), String(d.directive || ''));
        return;
      }
      queue.push({ origin: String(d.origin || ''), directive: String(d.directive || ''), frame: f, artifactID: id,
        sourceRevision: f.dataset.sourceRevision, setupID: document.body.dataset.accessReviewSetupValue });
      if (!pending && queue.length === 1) showNext();
    });

    document.getElementById('net-never').addEventListener('click', async function () {
      const req = pending;
      if (!req) return;
      // A failed write leaves the prompt up rather than pretending the origin
      // was refused: the next load would ask again, having said it would not.
      if (!(await decide(req, 'block'))) return;
      // Escape, the backdrop and Block once stay live while that write is in
      // flight, and each one promotes the next queued report. Advancing again
      // here would drop the promoted origin without ever showing it, and the
      // preamble reports each origin only once per load, so it would be gone
      // for good. Only this request's own dismissal is ours to make.
      if (pending === req) close();
    });

    document.getElementById('net-allow').addEventListener('click', async function () {
      const req = pending;
      if (!req) return;
      if (!(await decide(req, 'allow'))) return;
      pending = null;
      // The reload re-runs the artifact under the new CSP, so anything still
      // blocked reports itself again. Drop the queue rather than ask twice
      // about origins the fresh load is about to raise on its own.
      queue.length = 0;
      close();
      report(msg('networkPrompt.applying'));
      // The artifact's posture just changed, and the toolbar's capability
      // badge still describes the allowlist as it was at page load
      // (av-mf1x). Fire before the reload so the fragment re-fetch runs
      // while the frame refetches. A surface with no capability-cluster
      // target hears nothing, which is correct: there is no badge to refresh.
      document.body.dispatchEvent(new CustomEvent('jigsmith:capabilities-changed'));
      await reload();
    });
  },

  // Tells a frame the host is listening, so the preamble flushes whatever it
  // buffered — CSP-violation reports and the capability diagnostic both fire
  // at frame load, before a page has attached its listeners, and a one-shot
  // postMessage there is simply lost.
  //
  // Announced twice, and both are needed. On every `load`, for frames that
  // load after this runs. And once immediately, because a frame that finished
  // loading *before* this ran has already fired its `load` event and will not
  // fire another — that ordering decides whether a prompt appears at all, and
  // it varies with cache state. A duplicate ping is harmless: the preamble
  // flushes its queue once.
  //
  // targetOrigin is '*' because the frame's origin is opaque; the preamble
  // validates the ping came from our app origin.
  announceTo: function (frame) {
    if (!frame) return;
    function announce() {
      if (frame.contentWindow) frame.contentWindow.postMessage({ __avHostReady: true }, '*');
    }
    frame.addEventListener('load', announce);
    announce();
  }
};
