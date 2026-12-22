import { Controller } from '../stimulus/stimulus.js';
import { dirtyEditorSections } from './editor-session.js';
import { formatList, msg } from './messages.js';

// The settings shell: an index of section links beside (wide) or above
// (narrow) the one section that is showing. This controller is the only
// place that knows about the breakpoint, the URL fragment and focus:
//
//   - Rows are ordinary links to #<section-id>, so they work before this
//     script loads and in a new tab. A plain click is taken over to push a
//     history entry and show the section instead of jumping to it.
//   - Opening a section pushes its fragment; Back and Forward re-show it.
//     Unknown fragments show the index (or, wide, the source section).
//   - Wide, the default section is the source — what "Edit" has always
//     meant. Narrow, the default is the index.
//   - When a section becomes visible it dispatches one bubbling
//     exhibit:section-shown from the section element. That event replaces
//     every details-toggle dependency (editor mounting, the saved-data
//     load, the Home Screen refresh): consumers listen for it, and on
//     connect they also read document.body.dataset.currentSettingsSection, which
//     is set before the event fires, so load order cannot strand them.
//   - Unsaved edits survive moving around: sections are only hidden, never
//     re-rendered, so no editor loses its buffer.
//
// The phone header's back control is borrowed while a section is open: it
// reads "Settings" and returns to the index with a pushed entry (never a
// page leave, even on a direct deep link). Wide, it keeps its server label
// and leaves the page as it always did.
export default class SettingsNavigationController extends Controller {
  static targets = ['index'];

  // Registered editor sections and the settings rows they belong to. The
  // artifact registration covers the title, source, permissions, theme and
  // glance together, so its rows share its marker; state and Home Screen
  // save through their own registrations.
  static dirtyMarks = {
    'artifact': ['presentation-panel', 'security-panel', 'widget-panel', 'source-panel'],
    'state': ['state-panel'],
    'home-screen': ['home-screen'],
  };

  connect() {
    this.sections = [...this.element.querySelectorAll('.settings-section')];
    this.sectionIDs = new Set(this.sections.map(section => section.id));
    this.wide = window.matchMedia('(min-width: 860px)');
    this.backLink = document.querySelector('.app-header-back');
    this.backLabel = this.backLink?.querySelector('.app-header-back-label');
    this.homeBack = this.backLink ? { href: this.backLink.getAttribute('href'), label: this.backLabel?.textContent } : null;
    this.abort = new AbortController();
    const { signal } = this.abort;

    this.element.addEventListener('click', event => this.openFromClick(event), { signal });
    this.backLink?.addEventListener('click', event => this.backClick(event), { signal });
    window.addEventListener('popstate', () => this.syncFromURL(true), { signal });
    window.addEventListener('hashchange', () => this.syncFromURL(true), { signal });
    document.body.addEventListener('exhibit:show-section', event => {
      const id = event.detail?.id;
      if (this.sectionIDs.has(id)) this.openSection(id, true);
    }, { signal });
    document.body.addEventListener('exhibit:editor-changed', () => this.markUnsaved(), { signal });
    this.element.addEventListener('htmx:after:swap', event => this.syncRowValues(event), { signal });
    this.onBreakpoint = () => this.apply();
    this.wide.addEventListener?.('change', this.onBreakpoint);

    this.element.classList.add('settings-nav-on');
    this.current = this.sectionFromURL();
    this.apply();
    this.markUnsaved();
    this.syncRowValues();
  }

  disconnect() {
    this.abort?.abort();
    this.wide?.removeEventListener?.('change', this.onBreakpoint);
    document.body.dataset.currentSettingsSection = '';
  }

  sectionFromURL() {
    const id = location.hash.slice(1);
    return this.sectionIDs.has(id) ? id : null;
  }

  // The section to show for a state: the requested one, else the source on
  // wide screens, else the index (null).
  effective(id) {
    if (id) return id;
    return this.wide.matches ? (this.sectionIDs.has('source-panel') ? 'source-panel' : null) : null;
  }

  openFromClick(event) {
    if (event.defaultPrevented || event.button > 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    const link = event.target.closest('[data-settings-section]');
    if (!link) return;
    event.preventDefault();
    this.openSection(link.dataset.settingsSection, true);
  }

  openSection(id, focus) {
    const url = new URL(location.href);
    url.hash = id;
    history.pushState(history.state, '', url);
    this.show(id, { focus });
  }

  backClick(event) {
    if (this.wide.matches || !this.current || event.defaultPrevented ||
        event.button > 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    const url = new URL(location.href);
    url.hash = '';
    history.pushState(history.state, '', url);
    this.show(null, { focusRow: this.current });
  }

  syncFromURL(refocus) {
    const next = this.sectionFromURL();
    const previous = this.current;
    // A hashchange our own pushState caused never arrives; one from Back,
    // Forward or a pasted fragment lands here. Returning to the index
    // puts focus back on the row that was open, mirroring the Settings
    // back control; arriving at a section focuses its heading.
    this.show(next, refocus ? (next ? { focus: true } : { focusRow: previous }) : {});
  }

  show(id, { focus = false, focusRow = null } = {}) {
    this.current = id;
    this.apply();
    if (focusRow && this.wide.matches === false) {
      this.row(focusRow)?.focus({ preventScroll: true });
    } else if (focus) {
      this.heading(this.effective(id))?.focus({ preventScroll: true });
      window.scrollTo(0, 0);
    }
  }

  apply() {
    const shown = this.effective(this.current);
    for (const section of this.sections) section.hidden = section.id !== shown;
    const index = this.indexTarget;
    if (index) index.hidden = !this.wide.matches && !!shown;
    for (const link of this.element.querySelectorAll('[data-settings-section]')) {
      if (link.dataset.settingsSection === shown) link.setAttribute('aria-current', 'true');
      else link.removeAttribute('aria-current');
    }
    document.body.dataset.currentSettingsSection = shown || '';
    this.applyHeader(shown);
    if (shown) {
      const section = this.sections.find(candidate => candidate.id === shown);
      // CodeMirror measures on mount; force the layout the new visibility
      // implies before listeners mount into the revealed section.
      void section.offsetHeight;
      section.dispatchEvent(new CustomEvent('exhibit:section-shown', { bubbles: true, detail: { id: shown } }));
    }
  }

  applyHeader(shown) {
    if (!this.backLink || !this.homeBack) return;
    if (!this.wide.matches && shown) {
      this.backLink.setAttribute('href', '#settings-index');
      if (this.backLabel) this.backLabel.textContent = msg('settingsNav.backToSettings');
      this.backLink.title = msg('settingsNav.backToSettings');
    } else {
      this.backLink.setAttribute('href', this.homeBack.href);
      if (this.backLabel) this.backLabel.textContent = this.homeBack.label;
      this.backLink.title = this.homeBack.label;
    }
  }

  heading(id) {
    return this.sections.find(section => section.id === id)?.querySelector('h2');
  }

  row(id) {
    return this.element.querySelector(`[data-settings-row="${id}"]`);
  }

  value(id) {
    return this.row(id)?.querySelector('.settings-nav-value');
  }

  markUnsaved() {
    const dirty = new Set();
    for (const name of dirtyEditorSections()) {
      for (const id of SettingsNavigationController.dirtyMarks[name] || []) dirty.add(id);
    }
    for (const marker of this.element.querySelectorAll('[data-settings-unsaved]')) {
      marker.hidden = !dirty.has(marker.dataset.settingsUnsaved);
    }
  }

  setAttention(id, attention) {
    const link = this.row(id);
    if (!link) return;
    link.classList.toggle('is-attention', attention);
    const icon = link.querySelector('[data-settings-attention]');
    if (icon) icon.hidden = !attention;
  }

  // Row values the server could not know at render time, or that change
  // when a region refreshes: tags and stored files after their htmx swaps,
  // hosted-action status after its policy refresh. Anything else is kept
  // current where the value itself changes (theme, permissions, saved
  // data, glance, Home Screen each write their own row).
  syncRowValues(event) {
    if (!event || event.target.id === 'tags-body') {
      const names = [...document.querySelectorAll('#tag-edit-list .tag-pill-label')].map(el => el.textContent.trim()).filter(Boolean);
      const value = this.value('tags-panel');
      if (value && (names.length || document.querySelector('#tag-panel, #tags-panel'))) {
        value.textContent = !names.length ? msg('settingsNav.none')
          : names.length <= 2 ? formatList(names)
          : msg('settingsNav.tagMore', { first: names[0], count: names.length - 1 });
      }
    }
    if (!event || event.target.id === 'assets-rows') {
      const rows = document.querySelectorAll('#assets-rows .asset-row').length;
      const count = document.querySelector('#assets-rows .form-help')?.textContent.trim();
      const value = this.value('assets-panel');
      if (value && count) value.textContent = rows ? count : msg('settingsNav.none');
    }
    if (!event || event.target.closest?.('#actions-panel-body')) {
      const carrier = document.querySelector('#actions-panel-body [data-action-status]');
      const value = this.value('actions-panel');
      if (carrier && value) {
        const status = carrier.dataset.actionStatus;
        value.textContent = status === 'approved' ? msg('settingsNav.approved')
          : status === 'paused' ? msg('settingsNav.paused')
          : status === 'disabled' ? msg('settingsNav.disabled') : msg('settingsNav.reviewRequired');
        this.setAttention('actions-panel', status === 'review');
      }
    }
    if (event) this.markUnsaved();
  }
}

