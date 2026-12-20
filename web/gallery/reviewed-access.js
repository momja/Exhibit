// A declaration already handled by the owner’s review must not start a
// second prompt from page-load code. Unknown sites and undeclared capabilities
// keep their normal first-use flow. This is only a UI rule, never authority.
export function reviewBlocks(frame, kind, origin) {
  if (frame?.id !== 'live-artifact-frame') return false;
  const review = document.getElementById('access-review');
  if (!review) return false;
  const rows = [...review.querySelectorAll('[data-kind]')];
  if (kind === 'site') {
    // A running frame keeps its old CSP even after approval. The refresh
    // notice covers that case. Only new sites go to the network prompt.
    return rows.some(({ dataset }) => dataset.kind === 'site' && dataset.origin === origin);
  }
  return review.open || rows.some(({ dataset }) => dataset.kind === kind && dataset.status !== 'approved');
}
