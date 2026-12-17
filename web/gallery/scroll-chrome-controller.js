import { Controller } from '../stimulus/stimulus.js';
import { eventScope } from './event-scope.js';
import { initialScrollChrome, nextScrollChrome, barOffset } from './scroll-chrome.js';

const BARS = '[data-app-header], .gallery-rail';

export default class extends Controller {
  connect() {
    this.phone = matchMedia('(max-width: 767px)');
    this.reduced = matchMedia('(prefers-reduced-motion: reduce)');
    this.touching = false;
    this.events = eventScope();
    this.reset();
    this.events.on(this.phone, 'change', () => this.reset());
    this.events.on(this.reduced, 'change', () => this.reset());
    this.events.on(window, 'scroll', () => this.update(), { passive: true });
    this.events.on(this.element, 'focusin', event => {
      if (event.target.closest(BARS)) this.reveal();
    });

    this.hasScrollEnd = 'onscrollend' in document;
    if (this.hasScrollEnd) {
      // WebKit can deliver scrollend in the same frame as the scroll.
      // Allow that position to paint and consecutive steps to arrive.
      this.events.on(document, 'scrollend', () => this.scheduleSettle(60));
    } else {
      // Older Safari has no scrollend. A stationary finger is still a drag.
      this.events.on(document, 'touchstart', () => {
        this.touching = true;
        clearTimeout(this.timer);
      }, { passive: true });
      const release = event => {
        this.touching = event.touches.length > 0;
        this.scheduleSettle();
      };
      this.events.on(document, 'touchend', release);
      this.events.on(document, 'touchcancel', release);
    }
  }

  disconnect() {
    this.events.disconnect();
    this.reset();
  }

  reset() {
    clearTimeout(this.timer);
    this.lastScrollY = window.scrollY;
    this.y = this.position().y;
    this.reducedState = initialScrollChrome(this.y);
    this.finish(false);
  }

  update() {
    if (!this.phone.matches) return;
    this.lastScrollY = window.scrollY;
    const { y, maxY } = this.position();
    const delta = y - this.y;
    this.y = y;
    if (!delta) return;
    clearTimeout(this.timer);
    const active = document.activeElement;
    if (active?.matches(':focus-visible') && active.closest(BARS)) {
      this.reset();
      return;
    }
    const header = this.element.querySelector('[data-app-header]');
    if (this.reduced.matches) {
      this.reducedState = nextScrollChrome(this.reducedState, y, maxY, header.offsetHeight);
      this.finish(this.reducedState.hidden);
      return;
    }
    this.track(header, delta, maxY);
  }

  track(header, delta, maxY) {
    // Read both positions before writing. A new gesture can interrupt
    // a settle, so start at the painted offsets, not the destination.
    const rail = this.element.querySelector('.gallery-rail');
    const headerRect = header.getBoundingClientRect();
    const railRect = rail?.getBoundingClientRect();
    // Leave the header background behind the status bar. The tabs travel
    // their full height, including wrapped labels and the home indicator.
    const headerTravel = headerRect.height - parseFloat(getComputedStyle(header).paddingTop);
    const railTravel = railRect?.height ?? 0;
    const travel = Math.max(headerTravel, railTravel);
    if (maxY <= travel) return this.finish(false);

    const edgeDistance = Math.min(this.y, maxY - this.y);
    const railOffset = railTravel ? railRect.bottom - innerHeight : 0;
    const up = barOffset(-headerRect.top, delta, headerTravel, edgeDistance);
    const down = barOffset(railOffset, delta, railTravel, edgeDistance);
    if (!up && !down) return this.finish(false);
    if (up === headerTravel && down === railTravel) return this.finish(true);

    this.element.removeAttribute('data-chrome-settling');
    this.element.removeAttribute('data-chrome-hidden');
    header.style.setProperty('--bar-shift', `translateY(${-up}px)`);
    rail?.style.setProperty('--bar-shift', `translateY(${down}px)`);
    // Settling must not put a bar further away than the scroll left
    // to bring it back at either edge.
    this.hideOnRelease = edgeDistance >= travel && up + down >= (headerTravel + railTravel) / 2;
    if (!this.hasScrollEnd) this.scheduleSettle();
  }

  scheduleSettle(delay = 120) {
    if (this.touching || this.hideOnRelease == null) return;
    clearTimeout(this.timer);
    this.timer = setTimeout(() => this.finish(this.hideOnRelease, true), delay);
  }

  // Only the endpoints need to survive replacement of the space tabs.
  // A shown bar must have no transform so fixed popups use the viewport.
  finish(hidden, animate = false) {
    this.element.toggleAttribute('data-chrome-settling', animate);
    this.element.toggleAttribute('data-chrome-hidden', hidden);
    if (this.hideOnRelease != null) {
      for (const bar of this.element.querySelectorAll(BARS)) bar.style.removeProperty('--bar-shift');
      this.hideOnRelease = null;
    }
  }

  reveal() {
    if (this.hideOnRelease == null && !this.element.hasAttribute('data-chrome-hidden') &&
        !this.element.hasAttribute('data-chrome-settling')) return;
    // Focus can scroll the page before focusin. Restore the last reported
    // scroll position in the same task, before that jump can paint.
    if (window.scrollY !== this.lastScrollY) window.scrollTo(window.scrollX, this.lastScrollY);
    this.reset();
  }

  position() {
    // Ignore rubber-band travel beyond either end on iOS.
    const page = document.scrollingElement || document.documentElement;
    const maxY = Math.max(0, page.scrollHeight - window.innerHeight);
    return { y: Math.min(Math.max(window.scrollY, 0), maxY), maxY };
  }
}
