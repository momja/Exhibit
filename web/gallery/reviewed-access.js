function liveReview(frame) {
  return frame?.id === 'live-artifact-frame' ? document.getElementById('access-review') : null;
}

// A manual review has priority from the click through viewer verification
// and until the owner dismisses it.
export function reviewActive(dialog) {
  return Boolean(dialog?.open || dialog?.dataset?.opening);
}

// The review owns these decisions even after dismissal. This is only a UI
// rule. The server checks permission on every request.
export function reviewCovers(frame, kind, origin) {
  const review = liveReview(frame);
  if (!review) return false;
  const rows = [...review.querySelectorAll('[data-kind]')];
  if (kind === 'site') {
    // A running frame keeps its old CSP even after approval. The refresh
    // notice covers that case. Only new sites go to the network prompt.
    return rows.some(({ dataset }) => dataset.kind === 'site' && dataset.origin === origin);
  }
  return rows.some(({ dataset }) => dataset.kind === kind && dataset.status !== 'approved');
}

// AI and relay calls can retry. Site reports have their own queue so a
// one-time CSP violation survives dismissal.
export function reviewBlocks(frame, kind) {
  return reviewActive(liveReview(frame)) || reviewCovers(frame, kind);
}
