// Move each bar one pixel per pixel scrolled. Discard excess travel at
// either limit so reversing direction moves it immediately. In the last
// bar-height of the list, bring the controls back at the same speed.
export function barOffset(offset, delta, height, edgeDistance) {
  return Math.max(0, Math.min(offset + delta, height, edgeDistance));
}

// Reduced motion keeps the two discrete states with no sliding.
// Pixels of travel against the current state before it flips.
export const SCROLL_CHROME_TOLERANCE = 12;

// state:  { hidden, anchor } from the previous call; anchor is the extreme
//         position reached since the last flip (lowest while shown, highest
//         while hidden). Start from initialScrollChrome(y).
// y:      the scroll position, already clamped to [0, maxY] so a rubber-band
//         overscroll is not read as travel in the other direction.
// maxY:   the furthest the page can scroll.
// topZone: positions this close to the top always show the bars, so the
//         header returns before the user reaches the content it sat above.
export function nextScrollChrome(state, y, maxY, topZone) {
  // At either end there is nothing further to reveal: the top is where the
  // header belongs, and the end of the list is where people switch spaces.
  if (y <= topZone || y >= maxY - 1) return { hidden: false, anchor: y };
  if (state.hidden) {
    if (y < state.anchor - SCROLL_CHROME_TOLERANCE) return { hidden: false, anchor: y };
    return { hidden: true, anchor: Math.max(state.anchor, y) };
  }
  if (y > state.anchor + SCROLL_CHROME_TOLERANCE) return { hidden: true, anchor: y };
  return { hidden: false, anchor: Math.min(state.anchor, y) };
}

export function initialScrollChrome(y) {
  return { hidden: false, anchor: y };
}
