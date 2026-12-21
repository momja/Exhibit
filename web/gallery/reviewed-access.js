function liveReview(frame) {
  return frame?.id === 'live-artifact-frame' ? document.getElementById('access-review') : null;
}

// A manual review has priority from the click through viewer verification
// and until the owner dismisses it.
export function reviewActive(dialog) {
  return Boolean(dialog?.open || dialog?.dataset?.opening);
}

// A running frame keeps its old CSP. Relay checks here only when the
// server asks for consent, even if the page still shows a prior approval.
// AI checks before making a call, so an approved request must pass through.
function coveredPrompts(review) {
  const keys = new Set();
  for (const { dataset: { kind, origin, status } } of review.querySelectorAll('[data-kind]')) {
    if (kind === 'site') keys.add(origin);
    else if (kind === 'relay' || (kind === 'ai' && status !== 'approved')) keys.add(kind);
  }
  return keys;
}

// Losing the viewer check removes all private content. Keep only the
// prompt keys for this frame so a retry can't ask again through another UI.
const retired = new WeakMap();

export function removeReview(frame, review) {
  if (!review) return;
  retired.set(frame, coveredPrompts(review));
  review.remove();
  review.replaceChildren();
}

// This suppresses duplicate prompts only. The server checks every request.
export function reviewCovers(frame, kind, origin) {
  const review = liveReview(frame);
  const keys = review ? coveredPrompts(review) : retired.get(frame);
  return keys?.has(kind === 'site' ? origin : kind) ?? false;
}

// AI and relay calls can retry. Site reports have their own queue so a
// one-time CSP violation survives dismissal.
export function reviewBlocks(frame, kind) {
  return reviewActive(liveReview(frame)) || reviewCovers(frame, kind);
}
