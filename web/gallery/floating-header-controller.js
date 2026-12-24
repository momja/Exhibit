import { Controller } from '../stimulus/stimulus.js';
import { connectFloatingHeader } from './pip.js';
import { modalFor } from './modal.js';
import { msg } from './messages.js';

export default class extends Controller {
  connect() {
    this.dispose = connectFloatingHeader(this.element);
    this.events = new AbortController();
    document.body.addEventListener('jigsmith:home-widget-saved', () => {
      const status = this.element.querySelector('[data-home-status]');
      if (!status) return;
      status.textContent = msg('header.homeAvailable');
      this.element.querySelector('[data-home-missing]').hidden = true;
      this.element.querySelector('[data-home-available]').hidden = false;
    }, { signal: this.events.signal });
  }

  home() {
    modalFor(this.element.querySelector('#home-install-dialog')).show(this.element.querySelector('#pip-more'));
  }

  disconnect() {
    this.events.abort();
    this.dispose?.();
  }
}
