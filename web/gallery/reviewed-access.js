function liveReview(frame) {
  return frame?.id === 'live-artifact-frame' ? document.getElementById('access-review') : null;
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

// Only a new prompt has to wait for an open dialog. Site reports have
// their own queue so a one-time CSP violation survives dismissal.
export function reviewBlocks(frame, kind, origin) {
  const review = liveReview(frame);
  if (kind !== 'site' && (review?.open || review?.dataset?.opening)) return true;
  return reviewCovers(frame, kind, origin);
}
