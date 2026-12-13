import { Controller } from '../stimulus/stimulus.js';

// Reveal the selected tile on initial layout, after opening the editor panel
// and on resize. Only move the strip, never the page around it.
export default class extends Controller {
  connect() {
    this.observer = new ResizeObserver(() => this.reveal());
    this.observer.observe(this.element);
  }

  disconnect() {
    this.observer.disconnect();
  }

  reveal() {
    const strip = this.element;
    const tile = strip.querySelector('input:checked')?.closest('label');
    if (!tile || !strip.clientWidth) return;
    const left = tile.offsetLeft - strip.scrollLeft;
    const right = left + tile.offsetWidth;
    // Leave space for the keyboard focus outline.
    if (left < 3) strip.scrollLeft += left - 3;
    else if (right > strip.clientWidth - 3) strip.scrollLeft += right - strip.clientWidth + 3;
  }
}
