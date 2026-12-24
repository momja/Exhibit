/* The artifact bar (Exh-i8q4, docs/artifact-bar.md).
 *
 * The artifact fills the window and the page's controls are one bar pinned to
 * the bottom centre, like Safari's address bar on iOS. While the artifact is
 * scrolled down or used, the bar shrinks to a strip showing only the title;
 * scrolling back up, reaching either end, tapping it, focusing into it or (with
 * a mouse) pointing at it brings the full controls back.
 *
 * By default the frame ends above the bar (a reserved band, body.pip-inset)
 * and follows it as it changes size, so the bar never covers the artifact. An
 * artifact that opts in with <meta name="jigsmith-bar" content="overlay"> gets
 * the whole window instead, and is told the bar's height, which it reads as
 * var(--jigsmith-bar).
 *
 * Scrolling happens inside the sandboxed frame, which this page cannot see.
 * The render preamble's bar script posts {__avBar: 'scroll' | 'settle' | 'use' | 'mode'}.
 * Its identity is the frame's window, and the most a forged message can do is
 * resize this bar or the band: the artifact affecting its own presentation.
 */
import { popupPlacement } from './pip-placement.js';
import { moveMenuFocus } from './menu-focus.js';
import { barOffset } from './scroll-chrome.js';

// Where the shipped pill remembered its corner. Read by nothing now; removed
// once so stale placements do not linger in visitors' storage.
const LEGACY_PLACEMENT_KEY = 'exhibit.pipControls';
// Leaving a bar that hover expanded compacts it again after this long, which
// also forgives a slightly unsteady pointer (WCAG 1.4.13).
const HOVER_LEAVE_MS = 500;
// A click this soon after a press that expanded the compact strip is that
// press's own click, and is swallowed.
const PRESS_CLICK_MS = 800;
// The bar's transitions are 0.32s (components.css); the band follows a little
// longer so it lands on the final position.
const TRANSITION_FOLLOW_MS = 400;
// A window this short (400% zoom on a laptop, a phone in landscape) starts
// compact: the full band would take a third of it.
const SHORT_VIEWPORT_PX = 450;

// The Stimulus controller connects this behavior to one server-rendered
// header and disposes listeners, observers and pending work on disconnect.
export function connectFloatingHeader(root) {
  const listeners = [];
  function listen(target, type, handler, options) {
    target.addEventListener(type, handler, options);
    listeners.push(() => target.removeEventListener(type, handler, options));
  }
  let frameID = 0;
  function nextFrame(callback) {
    frameID = requestAnimationFrame(() => { frameID = 0; callback(); });
  }
  const pill = root.querySelector('#pip');
  const popups = [
    { panel: root.querySelector('#pip-info'), trigger: root.querySelector('#pip-title'), align: 'pill', side: 'left' },
    { panel: root.querySelector('#pip-menu'), trigger: root.querySelector('#pip-more'), align: 'trigger', side: 'right' }
  ];
  try { localStorage.removeItem(LEGACY_PLACEMENT_KEY); } catch (e) { /* storage refused: nothing to clear */ }

  function artifactFrame() { return document.querySelector('.panels > iframe'); }
  function anyPopupOpen() { return popups.some(p => !p.panel.hidden); }
  const reducedMotion = window.matchMedia('(prefers-reduced-motion: reduce)');
  const phoneMotion = window.matchMedia('(max-width: 767px) and (prefers-reduced-motion: no-preference)');

  // ------------------------------------------------------------ band/overlay
  // The space the bar takes from the bottom of the window: from the bar's top
  // edge down, plus the same gap again above it. Measured rather than
  // computed, so larger text (a bigger rem) grows the band with the bar, and
  // it includes the safe-area inset the bar sits above.
  let overlay = false;
  let reserve = 0;
  function measureReserve() {
    const gap = parseFloat(getComputedStyle(pill).getPropertyValue('--pip-gap')) || 0;
    return Math.max(0, Math.round(innerHeight - pill.getBoundingClientRect().top + gap));
  }
  // The frame's height for this bar state. In band mode it is told 0, so an
  // artifact that opted in somewhere else still lays out correctly here. The
  // frame's origin is opaque, so '*'.
  function tellFrame(ask) {
    const frame = artifactFrame();
    if (!frame || !frame.contentWindow) return;
    // While Modify owns the bar it says how much of the set-back artifact its
    // taller bar covers (modifyCover); otherwise the band's own height.
    const covered = barLocked && modifyCover !== null ? modifyCover : reserve;
    const height = { __avBarHeight: overlay ? covered : 0, trackScroll: phoneMotion.matches };
    frame.contentWindow.postMessage(ask === true ? { ...height, ask: true } : height, '*');
  }

  // Whether Modify owns the bar (Exh-64uv). While it does, this controller
  // stops deciding anything about the band: the pill is a different control set
  // in the same place, and re-measuring would resize the artifact under the
  // person's hands mid-mark. It keeps listening to the frame and reconciles the
  // moment the mode ends.
  let barLocked = false;
  let modifyCover = null;
  listen(document, 'jigsmith:modify-bar-cover', function (e) {
    const height = e.detail?.height;
    modifyCover = Number.isFinite(height) ? height : null;
    tellFrame();
  });

  // ask: the frame answers with its mode (on connect, in case the frame
  // announced it before this listener existed).
  function applyBar(ask) {
    if (barLocked) {
      // Nothing about the band is re-decided, but every message is still
      // answered: a frame that reloaded while the bar was locked has never been
      // told a height, and its own bar needs one.
      tellFrame(ask);
      return;
    }
    document.body.classList.toggle('pip-inset', !overlay);
    // Under reduced motion the band stays at its full height while the bar
    // shrinks, so the artifact is never resized by a state change.
    const frozen = !overlay && compact && reducedMotion.matches && reserve > 0;
    if (!frozen) reserve = measureReserve();
    document.body.style.setProperty('--pip-reserve', reserve + 'px');
    tellFrame(ask);
  }
  // The bar's size changes with its state (animated, so on every frame of the
  // transition), with the text size, and when the posture mark gains a glyph.
  const observer = new ResizeObserver(() => applyBar());
  // The bar also moves while it changes state (its gap to the window
  // animates), which a ResizeObserver does not see, so a state change follows
  // the bar on every frame of its transition.
  let followFrame = 0;
  function followTransition() {
    window.cancelAnimationFrame?.(followFrame);
    const until = Date.now() + TRANSITION_FOLLOW_MS;
    const step = () => {
      applyBar();
      followFrame = Date.now() < until ? requestAnimationFrame(step) : 0;
    };
    followFrame = requestAnimationFrame(step);
  }
  observer.observe(pill);

  // ---------------------------------------------------------------- compact
  let compact = false;
  let hoverOpened = false;
  let leaveTimer = 0;
  let compactOnRelease = null;

  function stopTracking() {
    compactOnRelease = null;
    pill.classList.remove('pip-tracking');
    pill.style.removeProperty('--pip-progress');
  }

  function setCompact(next) {
    if (barLocked) return;
    if (next && (anyPopupOpen() || pill.contains(document.activeElement))) return;
    if (next === compact && compactOnRelease === null) return;
    if (compactOnRelease !== null) stopTracking();
    compact = next;
    pill.classList.toggle('pip-compact', compact);
    applyBar();
    followTransition();
  }
  function expand() { hoverOpened = false; clearTimeout(leaveTimer); setCompact(false); }

  // The gap is animated between 12px and 4px. Reading it lets a new
  // gesture take over a partially settled bar without jumping.
  function trackScroll({ delta, top, remaining }) {
    if (barLocked || anyPopupOpen() || pill.contains(document.activeElement)) return;
    if (![delta, top, remaining].every(Number.isFinite) || top < 0 || remaining < 0) return;
    const style = getComputedStyle(pill);
    const travel = parseFloat(style.getPropertyValue('--pip-travel'));
    const gap = parseFloat(style.getPropertyValue('--pip-gap'));
    if (!(travel > 0) || !Number.isFinite(gap)) return;
    const offset = travel * (12 - gap) / 8;
    // The frame grows by the distance the band shrinks. A fixed panel
    // may not grow with it, and a tap can compact the bar near the end.
    // Either way, reveal at most one pixel per pixel scrolled.
    const compactEnd = overlay ? remaining : remaining - (travel - offset);
    const end = Math.max(compactEnd, offset - Math.abs(delta));
    const next = barOffset(offset, delta, travel, end);
    if (next === offset && (next === 0 || next === travel)) return;

    window.cancelAnimationFrame?.(followFrame);
    hoverOpened = false;
    clearTimeout(leaveTimer);
    compact = next === travel;
    // A tap can compact the bar at the top. Use the distance from the
    // top only on release so reversing a short drag never jumps.
    compactOnRelease = Math.min(top, end) >= travel && next >= travel / 2;
    pill.classList.toggle('pip-compact', compact);
    pill.classList.add('pip-tracking');
    pill.style.setProperty('--pip-progress', String(next / travel));
    applyBar();
    if (compact || !next) stopTracking();
  }

  // A retiring frame can no longer send settle, even if its replacement
  // never loads. Leave a resting bar alone and release any partial drag.
  function cancelDrag() {
    if (compactOnRelease !== null) expand();
  }
  listen(document, 'jigsmith:preview-replacing', cancelDrag);
  listen(phoneMotion, 'change', () => {
    cancelDrag();
    applyBar();
  });

  // Modify's shell holds and releases the bar through this one event (design
  // §5, browser event contracts): nothing inside the artifact changes layout.
  listen(document, 'jigsmith:modify-bar-lock', function (e) {
    const locked = e.detail?.locked === true;
    if (locked === barLocked) return;
    if (locked) {
      // The pill replaces the bar's controls and needs the bar's full height, so
      // the bar comes back before the lock freezes it. setCompact defers to the
      // lock, which is why this runs first.
      closePopups();
      setCompact(false);
    }
    barLocked = locked;
    // On lock, the reservation the person was already using stays exactly as it
    // was measured; on release, the bar takes over again from where it is.
    if (!barLocked) {
      applyBar();
      followTransition();
    }
  });

  listen(window, 'message', function (e) {
    const frame = artifactFrame();
    if (!frame || e.source !== frame.contentWindow) return;
    const d = e.data;
    if (!d || typeof d.__avBar !== 'string') return;
    if (d.__avBar === 'mode') {
      cancelDrag();
      overlay = d.mode === 'overlay';
      applyBar();
    } else if (d.__avBar === 'settle') {
      if (compactOnRelease !== null) setCompact(compactOnRelease);
    } else if (d.__avBar === 'scroll' && phoneMotion.matches && 'delta' in d) {
      trackScroll(d);
    } else if (d.__avBar === 'use' || (d.__avBar === 'scroll' && d.dir === 'down')) {
      // A press inside the frame has already taken focus there; the popup it
      // dismisses (window blur) must not hold the bar open.
      if (d.__avBar === 'use' && document.activeElement === frame) closePopups();
      hoverOpened = false;
      setCompact(true);
    } else if (d.__avBar === 'scroll' && (d.dir === 'up' || d.dir === 'top' || d.dir === 'end')) {
      setCompact(false);
    }
  });

  // A pointer press on the compact strip expands it and does nothing else:
  // the title under the finger should not also open the info card. The bar
  // expands on the press itself (a tap does not always end in a click), and
  // only a click that press started, moments later, is swallowed. A click with
  // no press behind it (a screen reader's or voice control's activation)
  // expands the bar and also activates the control, so nobody activates twice
  // without being told why.
  let compactPressAt = -Infinity;
  listen(pill, 'pointerdown', function (e) {
    hoverOpened = false;
    clearTimeout(leaveTimer);
    if (!compact && compactOnRelease === null) return;
    // A touch can synthesize a mouse press on the title exposed underneath
    // the finger. Focusing that button would pin the bar open on scroll.
    e.preventDefault();
    compactPressAt = Date.now();
    setCompact(false);
  }, true);
  listen(pill, 'click', function (e) {
    const fromCompactPress = Date.now() - compactPressAt < PRESS_CLICK_MS;
    compactPressAt = -Infinity;
    if (fromCompactPress) { e.preventDefault(); e.stopPropagation(); return; }
    if (compact || compactOnRelease !== null) expand();
  }, true);
  // Compacted controls stay in the tab order; focusing one brings them back.
  listen(pill, 'focusin', expand);

  // With a mouse, pointing at the strip brings the controls back, and leaving
  // again tucks them away if hovering was all that opened them.
  listen(pill, 'pointerenter', function (e) {
    if (e.pointerType !== 'mouse') return;
    clearTimeout(leaveTimer);
    if (compact) { setCompact(false); hoverOpened = true; }
  });
  listen(pill, 'pointerleave', function (e) {
    if (e.pointerType !== 'mouse' || !hoverOpened) return;
    leaveTimer = setTimeout(function () { hoverOpened = false; setCompact(true); }, HOVER_LEAVE_MS);
  });

  // ---------------------------------------------------------------- popups
  // The info card (from the title) and the ⋮ menu. One open at a time, both
  // opening upward from the bar.
  function viewport() { return { width: innerWidth, height: innerHeight }; }
  function inset() {
    return parseFloat(getComputedStyle(pill).getPropertyValue('--pip-gap')) || 12;
  }
  function openPopup(popup) {
    closePopups();
    expand();
    const panel = popup.panel;
    panel.hidden = false;
    popup.trigger.setAttribute('aria-expanded', 'true');
    const pillRect = pill.getBoundingClientRect();
    const place = popupPlacement({
      side: popup.side,
      pill: pillRect,
      anchor: popup.align === 'pill' ? pillRect : popup.trigger.getBoundingClientRect(),
      align: popup.align,
      panelWidth: panel.offsetWidth,
      viewport: viewport(),
      inset: inset()
    });
    if (place.width !== null) panel.style.width = place.width + 'px';
    panel.style.maxHeight = place.maxHeight + 'px';
    for (const side of ['top', 'bottom', 'left', 'right']) {
      panel.style[side] = place[side] === '' ? '' : place[side] + 'px';
    }
    panel.style.setProperty('--pip-popup-origin', place.origin);
    (panel.querySelector('a[href],button') && popup.align === 'trigger'
      ? panel.querySelector('a[href],button') : panel).focus({ preventScroll: true });
  }

  function closePopups() {
    for (const popup of popups) {
      if (popup.panel.hidden) continue;
      popup.panel.hidden = true;
      popup.trigger.setAttribute('aria-expanded', 'false');
    }
  }

  function openPopupTrigger() {
    const open = popups.find(function (p) { return !p.panel.hidden; });
    return open ? open.trigger : null;
  }

  for (const popup of popups) {
    listen(popup.trigger, 'click', function () {
      if (popup.panel.hidden) openPopup(popup); else closePopups();
    });
    // A menu item that acts on this page closes the menu; one that navigates
    // leaves the page anyway.
    listen(popup.panel, 'click', function (e) {
      if (e.target.closest('a[href],button')) closePopups();
    });
  }
  listen(document, 'focusin', function (e) {
    const open = popups.find(p => !p.panel.hidden);
    if (open && !open.panel.contains(e.target) && !open.trigger.contains(e.target)) closePopups();
  });
  listen(window, 'pointerdown', function (e) {
    const inside = popups.some(function (p) {
      return p.panel.contains(e.target) || p.trigger.contains(e.target);
    });
    if (!inside) closePopups();
  }, true);
  // Events inside the sandboxed frame do not reach this window. Wait until the
  // focus transfer finishes so activeElement identifies the frame, and dismiss
  // the popup without moving focus away from the artifact.
  listen(window, 'blur', function () {
    nextFrame(function () {
      if (document.activeElement === artifactFrame()) closePopups();
    });
  });
  listen(window, 'keydown', function (e) {
    const trigger = openPopupTrigger();
    if (e.key === 'Escape' && trigger) { closePopups(); trigger.focus(); return; }
    const menu = popups.find(p => p.align === 'trigger');
    if (e.target !== menu.trigger && (menu.panel.hidden || !menu.panel.contains(e.target))) return;
    const items = [...menu.panel.querySelectorAll('a[href],button')].filter(item => !item.disabled && !item.hidden);
    if (e.target === menu.trigger && ['ArrowDown', 'ArrowUp'].includes(e.key)) {
      e.preventDefault();
      openPopup(menu);
      (e.key === 'ArrowUp' ? items.at(-1) : items[0])?.focus();
    } else if (!menu.panel.hidden && menu.panel.contains(e.target)) {
      if (e.key === 'Tab') { closePopups(); trigger?.focus(); }
      else moveMenuFocus(e, items);
    }
  });
  listen(window, 'resize', function () {
    closePopups();
    applyBar();
  });

  applyBar(true);
  if (innerHeight < SHORT_VIEWPORT_PX) setCompact(true);

  return () => {
    for (const remove of listeners) remove();
    if (frameID) window.cancelAnimationFrame?.(frameID);
    if (followFrame) window.cancelAnimationFrame?.(followFrame);
    clearTimeout(leaveTimer);
    observer.disconnect();
    closePopups();
    if (compactOnRelease !== null) stopTracking();
    pill.classList.remove('pip-compact');
    document.body.classList.remove('pip-inset');
    document.body.style.removeProperty('--pip-reserve');
  };
}
