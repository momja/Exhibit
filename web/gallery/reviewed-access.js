// A declaration already handled by the owner’s review must not start a
// second prompt from page-load code. Unknown sites and undeclared capabilities
// keep their normal first-use flow. This is only a UI rule, never authority.
export function reviewBlocks(frame, kind, origin) {
  if (frame?.id !== 'live-artifact-frame') return false;
  const review = document.getElementById('access-review');
  if (!review) return false;
  // A running frame reports a blocked site only once. The network prompt
  // queues sites outside this review until it closes. AI and relay requests
  // can be retried by the caller.
  if (review.open && kind !== 'site') return true;
  return [...review.querySelectorAll('[data-kind]')].some(({ dataset }) =>
    dataset.kind === kind && dataset.origin === origin && (review.open || dataset.status !== 'approved'));
}
