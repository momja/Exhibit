import { Controller } from '../stimulus/stimulus.js';
import { dirtyEditorAreas } from './editor-session.js';
import { focusAndReveal, headerOffset } from './focus-reveal.js';
import { formatList, msg } from './messages.js';

// The settings shell: this controller alone knows the breakpoint,
// history, URL fragment and navigation focus. Showing a section
// sets currentSettingsSection, then dispatches section-shown with
// {id, changed, fallback}; changed compares effective sections.
const ROW_VALUE_IDS = {
  'presentation-panel': 'presentation-summary-text',
  'security-panel': 'security-summary-text',
  'state-panel': 'state-summary-text',
};

export function updateSettingsRow(id, { value, attention } = {}) {
  const target = document.querySelector?.(`[data-settings-row="${id}"] .settings-nav-value`) ||
    (ROW_VALUE_IDS[id] ? document.getElementById(ROW_VALUE_IDS[id]) : null);
  if (value !== undefined && target) target.textContent = value;
  if (attention !== undefined) {
    const row = document.querySelector?.(`[data-settings-row="${id}"]`);
    row?.classList?.toggle('is-attention', attention);
    const icon = row?.querySelector?.('[data-settings-attention]');
    if (icon) icon.hidden = !attention;
  }
}

export default class SettingsNavigationController extends Controller {
  static targets = ['index'];

  connect() {
    this.sections = [...this.element.querySelectorAll('.settings-section')];
    this.sectionIDs = new Set(this.sections.map(section => section.id));
    this.available = new Set(this.sectionIDs);
    this.syncActionsVisibility();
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
    document.body.addEventListener('jigsmith:show-section', event => {
      const id = event.detail?.id;
      // A failed Title save belongs to the index narrow (the field
      // lives there); wide, the index already sits beside the section.
      if (id === null) {
        if (!this.wide.matches) this.showIndex();
        return;
      }
      if (this.available.has(id)) this.openSection(id, true);
    }, { signal });
    document.body.addEventListener('jigsmith:editor-changed', () => this.markUnsaved(), { signal });
    // Typing in an editor (source, glance) or the title fires input long
    // before any control's editorChanged(): the index markers must follow
    // keystrokes, not wait for a change elsewhere.
    document.body.addEventListener('input', () => this.markUnsaved(), { signal });
    this.element.addEventListener('htmx:after:swap', event => this.syncRowValues(event), { signal });
    this.onBreakpoint = () => this.apply();
    this.wide.addEventListener?.('change', this.onBreakpoint);

    this.element.classList.add('settings-nav-on');
    this.current = this.sectionFromURL();
    // A running theme update reopens on Appearance, not the default.
    if (!this.current && !location.hash.slice(1) && this.available.has('presentation-panel') &&
        this.element.querySelector('[data-theme-update-target="action"]')?.dataset.sessionId) {
      this.current = 'presentation-panel';
    }
    // This entry starts here: record that a section on it has no
    // index entry behind it (htmx history is off on this page).
    this.atIndexEntry = !this.current;
    // Record the validated return destination so reloads keep it.
    const entryURL = new URL(location.href);
    if (document.body.dataset.editorReturnUrl) entryURL.searchParams.set('return_to', document.body.dataset.editorReturnUrl);
    history.replaceState({ jigsmithSection: this.current, jigsmithBehindIndex: false }, '', entryURL);
    this.apply();
    if (this.current) this.alignSection();
    this.markUnsaved();
    this.syncRowValues();
  }

  disconnect() {
    this.abort?.abort();
    this.wide?.removeEventListener?.('change', this.onBreakpoint);
    document.body.dataset.currentSettingsSection = '';
    this.previousShown = null;
  }

  // Actions is available only with rendered content; returns
  // whether availability changed, so a vanished section falls back.
  syncActionsVisibility() {
    if (!this.sectionIDs.has('actions-panel')) return false;
    const hasContent = !!document.querySelector('#actions-panel-body [data-action-status]');
    const was = this.available.has('actions-panel');
    if (hasContent) this.available.add('actions-panel');
    else this.available.delete('actions-panel');
    const row = this.element?.querySelector('[data-settings-row="actions-panel"]');
    if (row) row.hidden = !hasContent;
    return hasContent !== was;
  }

  sectionFromURL() {
    const id = location.hash.slice(1);
    return this.available.has(id) ? id : null;
  }

  // The section to show for a state: the requested one, else the source on
  // wide screens, else the index (null).
  effective(id) {
    if (id && this.available.has(id)) return id;
    return this.wide.matches ? (this.available.has('source-panel') ? 'source-panel' : null) : null;
  }

  openFromClick(event) {
    if (event.defaultPrevented || event.button > 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    const link = event.target.closest('[data-settings-section]');
    if (!link) return;
    event.preventDefault();
    this.openSection(link.dataset.settingsSection, true);
  }

  openSection(id, focus) {
    // Showing the effective section already showing pushes no entry:
    // a failed save jumping here would leave a phantom for Back.
    if (this.effective(this.current) === id && (this.current === id || !this.current)) {
      this.show(id, { focus });
      return;
    }
    const url = new URL(location.href);
    url.hash = id;
    history.pushState({ jigsmithSection: id, jigsmithBehindIndex: this.atIndexEntry }, '', url);
    this.show(id, { focus });
  }

  showIndex() {
    const url = new URL(location.href);
    url.hash = '';
    history.replaceState({ jigsmithSection: null, jigsmithBehindIndex: false }, '', url);
    this.show(null, {});
  }

  backClick(event) {
    if (this.wide.matches || !this.current || event.defaultPrevented ||
        event.button > 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    if (history.state?.jigsmithBehindIndex) {
      // The index entry is right behind this section's; going back to it
      // keeps Forward able to reopen the section.
      history.back();
      return;
    }
    // No index behind this entry: replace it with the index, so
    // Settings never leaves the page.
    const url = new URL(location.href);
    url.hash = '';
    history.replaceState({ jigsmithSection: null, jigsmithBehindIndex: false }, '', url);
    this.show(null, { focusRow: this.current });
  }

  syncFromURL(refocus) {
    const next = this.sectionFromURL();
    const previous = this.current;
    // Back/Forward/pasted fragments land here; our pushState does not.
    this.show(next, refocus ? (next ? { focus: true } : { focusRow: previous }) : {});
    if (next) this.alignSection();
  }

  show(id, { focus = false, focusRow = null } = {}) {
    this.current = id;
    this.atIndexEntry = !id;
    this.apply();
    if (focusRow && this.wide.matches === false) {
      const row = this.row(focusRow);
      row?.focus({ preventScroll: true });
      row?.scrollIntoView({ block: 'nearest' });
    } else if (focus) {
      focusAndReveal(this.heading(this.effective(id)));
    } else if (focusRow) {
      // Wide Back to the default section: focus held by the section
      // just hidden is stranded (no rects, or <body>); rescue it to
      // the default heading. A control that stays visible — someone
      // typing in the title, say — keeps its focus.
      const active = document.activeElement;
      const stranded = !active || active === document.body ||
        (typeof active.getClientRects === 'function' && active.getClientRects().length === 0);
      if (stranded) focusAndReveal(this.heading(this.effective(id)));
    }
  }

  // Align explicitly: a native fragment jump measures before the
  // other sections hide.
  alignSection() {
    const shown = this.effective(this.current);
    const section = this.sections.find(candidate => candidate.id === shown);
    if (!section) return;
    const top = section.getBoundingClientRect().top + window.scrollY;
    window.scrollTo(0, Math.max(0, top - headerOffset()));
  }

  apply() {
    const shown = this.effective(this.current);
    // A section that became unavailable falls back, fragment included.
    if (this.current && !this.available.has(this.current)) {
      this.current = null;
      const effective = this.effective(null);
      if (location.hash && location.hash !== (effective ? '#' + effective : '')) {
        const url = new URL(location.href);
        url.hash = effective || '';
        history.replaceState({ jigsmithSection: effective, jigsmithBehindIndex: this.atIndexEntry }, '', url);
      }
    }
    for (const section of this.sections) section.hidden = section.id !== shown;
    const index = this.indexTarget;
    if (index) index.hidden = !this.wide.matches && !!shown;
    // scrollHeight lies while the index hides: announce each reveal.
    if (index && !index.hidden) index.dispatchEvent(new CustomEvent('jigsmith:settings-index-shown', { bubbles: true }));
    for (const link of this.element.querySelectorAll('[data-settings-section]')) {
      if (link.dataset.settingsSection === shown) link.setAttribute('aria-current', 'true');
      else link.removeAttribute('aria-current');
    }
    document.body.dataset.currentSettingsSection = shown || '';
    const changed = shown !== this.previousShown;
    this.previousShown = shown;
    this.applyHeader(shown);
    if (shown) {
      const section = this.sections.find(candidate => candidate.id === shown);
      // CodeMirror measures on mount; force the layout the new visibility
      // implies before listeners mount into the revealed section.
      void section.offsetHeight;
      section.dispatchEvent(new CustomEvent('jigsmith:section-shown', { bubbles: true, detail: { id: shown, changed, fallback: this.effective(null) } }));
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

  markUnsaved() {
    const dirty = new Set();
    for (const area of dirtyEditorAreas()) dirty.add(area);
    for (const marker of this.element.querySelectorAll('[data-settings-unsaved]')) {
      const area = marker.dataset.settingsUnsaved;
      // Ticked-but-unapplied action choices are unsaved too; their own
      // controller records that on the row between our recomputes.
      const actionsPending = area === 'actions-panel' && this.row(area)?.dataset.pending === '1';
      marker.hidden = !dirty.has(area) && !actionsPending;
    }
  }

  // Row values recomputed only from successful swaps (below).
  syncRowValues(event) {
    // A failed swap (an error fragment swapped in place, or nothing
    // swapped) is not evidence the collection is empty: keep the
    // row's previous value. Only a successful swap may recompute it.
    const failed = !!event && (event.detail?.ctx?.response?.status ?? 0) >= 400;
    if (!failed && (!event || event.target.id === 'tags-body')) {
      const names = [...document.querySelectorAll('#tag-edit-list .tag-pill-label')].map(el => el.textContent.trim()).filter(Boolean);
      if (this.row('tags-panel') && (names.length || document.querySelector('#tag-panel, #tags-panel'))) {
        updateSettingsRow('tags-panel', { value: !names.length ? msg('settingsNav.none')
          : names.length <= 2 ? formatList(names)
          : msg('settingsNav.tagMore', { first: names[0], count: names.length - 1 }) });
      }
    }
    if (!failed && (!event || event.target.id === 'assets-rows')) {
      const rows = document.querySelectorAll('#assets-rows .asset-row').length;
      const count = document.querySelector('#assets-rows .assets-count')?.textContent.trim();
      const settled = document.querySelector('#assets-rows .assets-empty, #assets-rows .asset-row');
      if (this.row('assets-panel') && settled) updateSettingsRow('assets-panel', { value: rows ? count : msg('settingsNav.none') });
    }
    if (!failed && (event?.target?.id === 'versions-rows' || (!event && document.querySelector('#versions-rows .version-row')))) {
      const count = document.querySelectorAll('#versions-rows .version-row').length;
      if (this.row('versions-panel')) updateSettingsRow('versions-panel', { value: msg('settingsNav.versions', { count }) });
    }
    if (!event || event.target.closest?.('#actions-panel-body')) {
      const carrier = document.querySelector('#actions-panel-body [data-action-status]');
      if (carrier && this.row('actions-panel')) {
        const status = carrier.dataset.actionStatus;
        updateSettingsRow('actions-panel', {
          value: status === 'approved' ? msg('settingsNav.approved')
            : status === 'paused' ? msg('settingsNav.paused')
            : status === 'disabled' ? msg('settingsNav.disabled') : msg('settingsNav.reviewRequired'),
          attention: status === 'review',
        });
      }
      if (this.syncActionsVisibility() && event) this.apply();
    }
    if (event) this.markUnsaved();
  }
}
