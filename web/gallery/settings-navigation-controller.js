import { Controller } from '../stimulus/stimulus.js';
import { dirtyEditorAreas } from './editor-session.js';
import { focusAndReveal, headerOffset } from './focus-reveal.js';
import { formatList, msg } from './messages.js';

// The settings shell: an index beside (wide) or above (narrow) the one
// showing section. This controller alone knows the breakpoint, history
// and navigation focus. Rows are real #fragment links; opening pushes an
// entry, Back/Forward re-show, unknown fragments fall back to the source
// section wide and the index narrow. Showing a section sets
// body.dataset.currentSettingsSection, then dispatches a bubbling
// exhibit:section-shown ({id, changed, fallback}); `changed` is whether
// the effective section differs from the last one shown, so consumers
// never track it themselves. Sections are hidden, never re-rendered:
// unsaved edits survive moving around.
// The one way sections update their index row: navigation owns how a
// value/attention pair is represented, the section owns what it is.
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
    document.body.addEventListener('exhibit:show-section', event => {
      const id = event.detail?.id;
      // A failed Title save belongs to the index itself: on a phone
      // the title field lives there, so show the index (the caller
      // then focuses the field). Wide, the index is already beside
      // the showing section and the title is reachable as it stands.
      if (id === null) {
        if (!this.wide.matches) this.showIndex();
        return;
      }
      if (this.available.has(id)) this.openSection(id, true);
    }, { signal });
    document.body.addEventListener('exhibit:editor-changed', () => this.markUnsaved(), { signal });
    // Typing in an editor (source, glance) or the title fires input long
    // before any control's editorChanged(): the index markers must follow
    // keystrokes, not wait for a change elsewhere.
    document.body.addEventListener('input', () => this.markUnsaved(), { signal });
    this.element.addEventListener('htmx:after:swap', event => this.syncRowValues(event), { signal });
    this.onBreakpoint = () => this.apply();
    this.wide.addEventListener?.('change', this.onBreakpoint);

    this.element.classList.add('settings-nav-on');
    this.current = this.sectionFromURL();
    // A theme update keeps running when settings is left and reopened by
    // its ordinary link (no fragment): show Appearance, where its status
    // lives, instead of the index or the wide default. A fragment naming
    // another section is the owner's explicit choice and stands.
    if (!this.current && !location.hash.slice(1) && this.available.has('presentation-panel') &&
        this.element.querySelector('[data-theme-update-target="action"]')?.dataset.sessionId) {
      this.current = 'presentation-panel';
    }
    // This entry starts here: nothing this session pushed sits behind it,
    // so its own state records that a section on it has no index behind.
    // htmx history is off on this page (the edit template's htmx-config),
    // so no foreign state is ours to preserve or to trip over.
    this.atIndexEntry = !this.current;
    // Record the server's validated return destination in the URL (the
    // body carries it) so reloads keep it; this entry's state is ours alone.
    const entryURL = new URL(location.href);
    if (document.body.dataset.editorReturnUrl) entryURL.searchParams.set('return_to', document.body.dataset.editorReturnUrl);
    history.replaceState({ exhibitSection: this.current, exhibitBehindIndex: false }, '', entryURL);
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

  // Actions joins the available sections only when its panel carries the
  // status carrier the server renders with real content. Returns whether
  // availability changed, so a showing section that vanished falls back.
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
    // Showing the section already showing must not push a duplicate entry:
    // a failed save that jumps to the source you are already reading would
    // otherwise leave a phantom entry for Back to land on. On a wide
    // screen the source is already showing implicitly (no fragment), so
    // asking for it is the same no-op, not a new entry.
    if (this.effective(this.current) === id && (this.current === id || !this.current)) {
      this.show(id, { focus });
      return;
    }
    const url = new URL(location.href);
    url.hash = id;
    // Our entries carry only our own state, and record whether the entry
    // behind this one is the index, so the phone Settings control can
    // tell a plain Back from a replace on any later resize.
    history.pushState({ exhibitSection: id, exhibitBehindIndex: this.atIndexEntry }, '', url);
    this.show(id, { focus });
  }

  // Show the index as the current entry (no new history): the phone
  // Settings control's replace, for a failure that belongs here.
  showIndex() {
    const url = new URL(location.href);
    url.hash = '';
    history.replaceState({ exhibitSection: null, exhibitBehindIndex: false }, '', url);
    this.show(null, {});
  }

  backClick(event) {
    if (this.wide.matches || !this.current || event.defaultPrevented ||
        event.button > 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    if (history.state?.exhibitBehindIndex) {
      // The index entry is right behind this section's; going back to it
      // keeps Forward able to reopen the section.
      history.back();
      return;
    }
    // No index behind this entry (a deep link, a resize to a phone, a
    // jump from a failed save): replace it with the index so Settings
    // always lands there and never leaves the page.
    const url = new URL(location.href);
    url.hash = '';
    history.replaceState({ exhibitSection: null, exhibitBehindIndex: false }, '', url);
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
    }
  }

  // Every section starts at the same offset below the pinned header,
  // however it was reached: a native fragment jump measures before the
  // controller has hidden the other sections, so align explicitly.
  alignSection() {
    const shown = this.effective(this.current);
    const section = this.sections.find(candidate => candidate.id === shown);
    if (!section) return;
    const top = section.getBoundingClientRect().top + window.scrollY;
    window.scrollTo(0, Math.max(0, top - headerOffset()));
  }

  apply() {
    const shown = this.effective(this.current);
    // A section that became unavailable (Actions lost its content) falls
    // back instead of stranding the current pointer on a hidden panel,
    // and the fragment follows: it names where the user actually is
    // now, not the section that vanished.
    if (this.current && !this.available.has(this.current)) {
      this.current = null;
      const effective = this.effective(null);
      if (location.hash && location.hash !== (effective ? '#' + effective : '')) {
        const url = new URL(location.href);
        url.hash = effective || '';
        history.replaceState({ exhibitSection: effective, exhibitBehindIndex: this.atIndexEntry }, '', url);
      }
    }
    for (const section of this.sections) section.hidden = section.id !== shown;
    const index = this.indexTarget;
    if (index) index.hidden = !this.wide.matches && !!shown;
    // The title field autosizes against scrollHeight, which is wrong
    // while the index is hidden: say when it becomes visible so it can
    // resize itself then, and on every later reveal.
    if (index && !index.hidden) index.dispatchEvent(new CustomEvent('exhibit:settings-index-shown', { bubbles: true }));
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
      section.dispatchEvent(new CustomEvent('exhibit:section-shown', { bubbles: true, detail: { id: shown, changed, fallback: this.effective(null) } }));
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
    // Areas are fragment ids ('security-panel'), the title's own marker
    // ('title'), or a registered section name for the two sections that
    // save entirely on their own ('state', 'home-screen').
    const dirty = new Set();
    for (const area of dirtyEditorAreas()) {
      dirty.add(area === 'state' ? 'state-panel' : area === 'home-screen' ? 'home-screen' : area);
    }
    for (const marker of this.element.querySelectorAll('[data-settings-unsaved]')) {
      const area = marker.dataset.settingsUnsaved;
      // Ticked-but-unapplied action choices are unsaved too; their own
      // controller records that on the row between our recomputes.
      const actionsPending = area === 'actions-panel' && this.row(area)?.dataset.pending === '1';
      marker.hidden = !dirty.has(area) && !actionsPending;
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
