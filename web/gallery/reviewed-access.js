// A declaration already handled by the owner’s review must not start a
// second prompt from page-load code. Unknown sites and undeclared capabilities
// keep their normal first-use flow. This is only a UI rule, never authority.
export function reviewBlocks(frame, kind, origin) {
  if (frame?.id !== 'live-artifact-frame') return false;
  const review = document.getElementById('access-review');
  if (!review) return false;
  if (review.open) return true;
  return [...review.querySelectorAll('[data-kind]')].some(({ dataset }) =>
    dataset.kind === kind && dataset.origin === origin && dataset.status !== 'approved');
}
