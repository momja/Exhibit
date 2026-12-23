/* Version history panel — the edit page's list of an artifact's earlier
 * versions, and the two things done with one: look at it, and restore it. Served
 * from the app origin at /assets/gallery/versions.js, after edit.js, and reads
 * the per-request global the page's inline bootstrap defines (ID) plus, through
 * api.js's apiFetch, this visitor's credential.
 *
 * The list is server-rendered and htmx refreshes its rows after source or
 * widget saves, preserving the editor's working copy and version preview.
 *
 * Looking is not script's business: a row's View button is an htmx swap of the
 * versionViewer fragment into the slot above the list (the markup carries the
 * whole request), and the frame in it is the render surface's version document,
 * which persists nothing. Script only owns what the fragment's buttons mean on
 * this page — Back to current empties the slot — and brings a viewer opened from
 * far down a long list into view.
 *
 * Restoring changes the artifact's code AND its saved data at once, and is the
 * one thing on this page that rewrites both together, so it asks first and says
 * so. It is not destructive in the sense the asset delete is: what it replaces
 * is kept as a version of its own. The prompt says that too, because "this will
 * overwrite your work" is the thing a person is actually afraid of here. The
 * restore button is on every row and also in the viewer, beside what is being
 * looked at — one listener on the panel serves both, since looking is how a
 * person decides and deciding is offered where they are looking.
 *
 * It reloads on success rather than patching the page, because the source and
 * widget editors above hold the text of the version it just replaced.
 */
import { msg } from './messages.js';
import { announceEditorNotice, lockEditorSave } from './editor-session.js';
import { focusAndReveal, mayRecoverFocus, recoverFocus } from './focus-reveal.js';

(function () {
  const panel = document.getElementById('versions-panel');
  if (!panel) return;
  const slot = document.getElementById('version-viewer-slot');
  const statusEl = document.getElementById('versions-status');

  function setStatus(text, isError) {
    statusEl.textContent = text || '';
    statusEl.classList.toggle('error', !!isError);
  }

  function failureMessage(res) {
    return res.json()
      .then(function (data) { return (data && data.error) || msg('versions.httpStatus', { status: res.status }); })
      .catch(function () { return msg('versions.httpStatus', { status: res.status }); });
  }

  // The slot's contents are swapped in by htmx, so an opened viewer may sit well
  // above the row whose View was pressed.
  let viewStarter = null;
  function viewerShown() {
    // Bring the preview itself into view (it swaps in above a long list)
    // and land focus on what it is, so looking starts at the version —
    // for the View press that started it. A person who has moved to
    // another control while the swap was in flight keeps theirs.
    if (!mayRecoverFocus(viewStarter)) return;
    if (slot.scrollIntoView) slot.scrollIntoView({ block: 'start' });
    recoverFocus(slot.querySelector('.version-viewer-what'), null, viewStarter);
  }
  slot.addEventListener('htmx:after:swap', viewerShown);
  // htmx 4 reports the swap on the triggering element, not the target:
  // hear it at the panel too, or a View pressed far down the list would
  // open its preview silently off-screen with focus left behind.
  panel.addEventListener('htmx:after:swap', function (event) {
    const target = event.detail?.target || event.detail?.ctx?.target;
    if (event.target === slot || target === slot || slot.contains(event.target)) viewerShown();
  });

  let viewedSeq = null;
  panel.addEventListener('click', function (e) {
    const viewBtn = e.target.closest('[data-action="view"]');
    if (viewBtn) { viewedSeq = viewBtn.dataset.seq; viewStarter = viewBtn; }
    if (e.target.closest('[data-action="close-version-viewer"]')) {
      slot.innerHTML = '';
      const back = viewedSeq && panel.querySelector(`[data-action="view"][data-seq="${viewedSeq}"]`);
      back?.scrollIntoView?.({ block: 'nearest' });
      (back || panel.querySelector('h2'))?.focus?.({ preventScroll: true });
      return;
    }

    const btn = e.target.closest('[data-action="restore"]');
    if (!btn) return;
    const seq = btn.dataset.seq;
    document.querySelectorAll('.versions-restore-failure').forEach(el => el.remove());

    if (!window.confirm(msg('versions.restore.confirm', { seq }))) return;

    // A confirmed restore rewrites code and saved data together and
    // then reloads: freeze the page for the whole flight so nothing
    // typed meanwhile is silently lost on that reload. The freeze
    // message rides the header notice (<main> is inert, silencing
    // the local status live region); the local line still shows it
    // for sighted readers. The lock is released on failure, then
    // focus is recovered; success reloads instead.
    const running = msg('versions.restoringVersion', { seq });
    const unlock = lockEditorSave({ freeze: running });
    btn.disabled = true;
    setStatus(running);
    return window.apiFetch(
      '/api/artifacts/' + encodeURIComponent(ID) + '/versions/' + encodeURIComponent(seq) + '/restore',
      { method: 'POST' }
    ).then(function (res) {
      if (res.ok) {
        document.body.dispatchEvent(new CustomEvent('exhibit:editor-exit'));
        window.location.reload();
        return;
      }
      return failureMessage(res).then(function (message) { throw new Error(message); });
    }).catch(function (err) {
      unlock();
      btn.disabled = false;
      const message = err instanceof TypeError
        ? msg('versions.restoreUnreachable')
        : msg('versions.restore.failed', { error: err.message });
      // Beside the row (or viewer) whose Restore was pressed, where
      // the button is: the end-of-list status can sit far below it.
      // The failure appears once: beside its button when the panel
      // is showing (the end-of-list line is cleared, not repeated —
      // at the last row the two sat in adjacent lines saying the
      // same thing), or in the header when the panel is hidden away
      // on the index, where the owner is, without taking focus.
      // Beside its own button, focus returns only for that button.
      const row = btn.closest('.version-row');
      const bar = btn.closest('.version-viewer-bar');
      const placed = row || bar;
      const panelVisible = !panel.hidden && (typeof panel.getClientRects !== 'function' || panel.getClientRects().length > 0);
      if (placed && panelVisible) {
        const note = document.createElement('div');
        note.className = 'versions-restore-failure text-sm';
        note.setAttribute('role', 'alert');
        note.textContent = message;
        placed.after(note);
        setStatus('');
        recoverFocus(btn, panel.querySelector('h2'), btn);
      } else {
        if (placed) {
          const note = document.createElement('div');
          note.className = 'versions-restore-failure text-sm';
          note.textContent = message;
          placed.after(note);
        }
        setStatus(message, true);
        announceEditorNotice(message);
      }
    });
  });
})();
