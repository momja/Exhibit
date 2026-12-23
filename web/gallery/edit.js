/* Artifact edit page script. Served from the app origin at
 * /assets/gallery/edit.js. The page's inline bootstrap <script> defines the
 * per-request globals this file reads (and reassigns) before it loads:
 *   TOKEN / READ_ONLY - this visitor's API credential, decided server-side
 *                       per request (av-5imk); spent via api.js's apiFetch
 *   ID                - the artifact id
 *   INITIAL_SOURCE_FOOTPRINT - origins referenced by the saved artifact source
 *   allowlist         - approved network origins (mutable working copy)
 *   unapproved        - origins the current body references that carry no
 *                        decision at all (mutable working copy)
 *   blocked           - origins with an explicit block decision, i.e. a
 *                        "don't ask again" answer (mutable working copy).
 *                        They never reach the CSP; allowing one here moves it
 *                        into the allowlist and Save's PATCH upserts it as an
 *                        allow decision; forgetting one deletes the decision
 *                        outright (av-kmwj) so the runtime prompt may ask
 *                        again. Block decisions this page doesn't touch are
 *                        never cleared by Save (exhibit-x87).
 *   downloadsApproved  - persisted first-use download approval (mutable)
 *   clipboardApproved  - persisted first-use clipboard approval (mutable)
 *   linksApproved      - persisted first-use external-link approval (mutable)
 *   cameraApproved     - persisted first-use camera approval (mutable)
 *   microphoneApproved - persisted first-use microphone approval (mutable)
 *   geolocationApproved - persisted first-use location approval (mutable)
 *   inferenceApproved  - persisted first-use AI approval (mutable, Exh-zue3)
 *   networkUnrestricted - the "any site" switch: allowlist off (mutable, Exh-rxbp)
 *   agentStatePrivate  - saved data kept from agents by default (mutable, Exh-uf6a)
 */

import { applyPageTheme } from './page-theme.js';
import { formatList, msg } from './messages.js';
import { connectInferenceHost } from './inference-host.js';
import { apiFetch, apiEventSource, artifactJobURLs } from './api-module.js';
import { registerEditorSection, editorChanged, saveEditorChanges, clearSaveIssue, lockEditorSave } from './editor-session.js';
import { recoverFocus } from './focus-reveal.js';
import { differsFromAny, reconcileUnknown } from './unknown-outcome.js';
import { modalFor } from './modal.js';

// --- CodeMirror islands ----------------------------------------------------
// Both source fields get the same editor: the artifact's own body and its
// gallery widget are both single-file HTML documents, and there is no reason
// one of them should be a bare textarea. The editor keeps textarea.value in
// sync, so the save paths below are oblivious to it — and if the bundle failed
// to load, both plain textareas still work. Line wrapping stays off so
// long/deeply-nested lines scroll horizontally instead of reflowing.
//
// Mounting is deferred until a panel is actually open. CodeMirror measures the
// DOM when it is constructed, and a closed <details> is display:none, so
// mounting into one yields an editor with zero-width gutters and a misplaced
// cursor when it is later revealed. Waiting for the first open sidesteps the
// whole problem — and a panel the user never opens costs nothing.
const editors = {};

function mountEditorWhenOpen(panelID, textareaID) {
  const panel = document.getElementById(panelID);
  const textarea = document.getElementById(textareaID);
  if (!panel || !textarea || !window.ArtifactEditor) return;
  function mount() {
    if (editors[textareaID]) return;
    editors[textareaID] = ArtifactEditor.mount(textarea);
  }
  // The settings navigation shows one section at a time and announces it;
  // mount only while this section is the visible one, so CodeMirror always
  // measures a laid-out editor. The dataset check covers a section shown
  // before this script loaded (a deep link), in any load order.
  document.body.addEventListener('exhibit:section-shown', event => {
    // No rAF deferral: the navigation controller forces a layout read
    // before dispatching, so the editor measures true dimensions now —
    // and a backgrounded page that never paints must still mount.
    if (event.detail?.id === panelID) mount();
  });
  if (document.body.dataset.currentSettingsSection === panelID ||
      (!document.body.dataset.currentSettingsSection && location.hash === '#' + panelID)) mount();
}

// Replaces a field's contents from code. The textarea alone is not enough once
// an editor is mounted over it: the sync only runs editor -> textarea, so a
// bare textarea.value assignment would leave the visible document stale.
function setSource(textareaID, text) {
  const textarea = document.getElementById(textareaID);
  if (textarea) textarea.value = text;
  editors[textareaID]?.setValue(text);
}

mountEditorWhenOpen('source-panel', 'body');
mountEditorWhenOpen('widget-panel', 'widget-src');

// Deep links (#tags-panel, #security-panel, …) are the settings
// navigation controller's job: it reads the fragment at connect and shows
// the named section. There is nothing to do here beyond that.

// --- security panel: allowlist + capabilities (working copy, applied on Save) ---
// All edits here mutate the in-memory allowlist/unapproved/downloadsApproved/
// clipboardApproved copies and re-render; nothing hits the API until the one
// Save button fires the single PATCH below. This mirrors the panel's own
// posture summary, which is also derived from these working copies.

// Dirty flags for the grants the *host frame* can also change while this page
// is open (av-r0dk, av-mv3k, av-f446): their bootstrap value goes stale the
// moment the viewer approves in another tab, so an unconditional write on Save
// would revoke a newer grant nobody asked to revoke. Only a select the user
// actually touched ships.
let linksApprovedDirty = false;
let cameraApprovedDirty = false;
let microphoneApprovedDirty = false;
let geolocationApprovedDirty = false;
let inferenceApprovedDirty = false;
// The same holds for the Agents row (Exh-uf6a): another tab may change it, and
// a save whose answer was lost may have changed it already, so the baseline
// cannot say whether the row's value is on the server. A touched row ships
// until a save confirms it. Its edits are counted, so a save's answer knows
// whether the owner touched the row meanwhile, even back to where it was.
let agentStatePrivateDirty = false;
let agentStatePrivateEdits = 0;
// Empty follows the library. Theme changes share the editor's Save and
// Discard controls, including when the user edits again during a save.
let themeChoices = document.getElementById('artifact-themes');
let artifactLook = themeChoices?.dataset.look || '';
let libraryLook = themeChoices?.dataset.libraryLook || 'folio';

// The server names each theme on its radio, in the page's language. Reuse
// that name rather than building one from the ID.
function themeName(look) {
  return themeChoices?.querySelector(`input[value="${look}"]`)?.getAttribute('aria-label') || look;
}

// A running theme job outranks every other Appearance value — at
// start, on reconnect and on return — including "Not supported".
function themeJobRunning() {
  const controls = document.getElementById('theme-update-controls');
  const progress = controls?.querySelector('[data-theme-update-target="progress"]');
  if (progress && !progress.hidden) return true;
  return !!controls?.querySelector('[data-theme-update-target="action"]')?.dataset.sessionId;
}

function renderPresentationPanel() {
  const summary = document.getElementById('presentation-summary-text');
  const look = artifactLook || libraryLook;
  summary.textContent = themeJobRunning() ? msg('settingsNav.addingThemes')
    : !themeChoices ? msg('settingsNav.notSupported')
    : !artifactLook ? msg('settingsNav.libraryLook', { theme: themeName(libraryLook) })
    : themeName(look);
  const selected = themeChoices?.querySelector(`input[value="${artifactLook}"]`);
  if (selected) selected.checked = true;
}

function chooseTheme(event) {
  artifactLook = event.target.value;
  renderPresentationPanel();
  editorChanged();
}
themeChoices?.addEventListener('change', chooseTheme);
renderPresentationPanel();

// A theme can be saved while a previous source save is refreshing the
// picker. An older response may already be buffered when hx-sync aborts it.
const themeControls = document.getElementById('theme-update-controls');
let pendingThemeRefresh;
themeControls.addEventListener('htmx:before:request', event => {
  pendingThemeRefresh = event.detail.ctx;
});
themeControls.addEventListener('htmx:before:swap', event => {
  if (event.detail.ctx !== pendingThemeRefresh) event.preventDefault();
});
themeControls.addEventListener('htmx:finally:request', event => {
  if (event.detail.ctx === pendingThemeRefresh) pendingThemeRefresh = null;
});

// Saving source can add or remove the opt-in. Keep a newer selection made
// during the request if the refreshed document still offers themes.
themeControls.addEventListener('htmx:after:swap', () => {
  themeChoices = document.getElementById('artifact-themes');
  themeChoices?.addEventListener('change', chooseTheme);
  libraryLook = themeChoices?.dataset.libraryLook || 'folio';
  if (!themeChoices || artifactLook === savedArtifact.artifactLook) {
    artifactLook = savedArtifact.artifactLook = themeChoices?.dataset.look || '';
  }
  renderPresentationPanel();
  const result = document.getElementById('artifact-theme-result').dataset;
  if (result.effectiveLook !== document.documentElement.dataset.galleryTheme) {
    applyPageTheme(result.effectiveLook, result);
    document.body.dispatchEvent(new CustomEvent('exhibit:artifact-look-changed'));
  }
  editorChanged();
});

// The AI row (Exh-zue3) renders only where the instance offers AI. The
// feature controls are switches: checked means always allow, off means the
// artifact asks first (the line above the list says so).
const aiSelect = document.getElementById('ai-select');
if (aiSelect) aiSelect.checked = inferenceApproved;
aiSelect?.addEventListener('change', function(e) {
  inferenceApproved = e.target.checked;
  inferenceApprovedDirty = true;
  renderSecurityPanel();
});

document.getElementById('dl-select').checked = downloadsApproved;
document.getElementById('clip-select').checked = clipboardApproved;
document.getElementById('link-select').checked = linksApproved;
document.getElementById('cam-select').checked = cameraApproved;
document.getElementById('mic-select').checked = microphoneApproved;
document.getElementById('geo-select').checked = geolocationApproved;

// The Agents row (Exh-uf6a) always renders: any instance can have connected agents.
const agentStateSelect = document.getElementById('agent-state-select');
if (agentStateSelect) agentStateSelect.value = String(agentStatePrivate);
agentStateSelect?.addEventListener('change', function(e) {
  agentStatePrivate = e.target.value === 'true';
  agentStatePrivateDirty = true;
  agentStatePrivateEdits++;
  renderSecurityPanel();
});
document.getElementById('dl-select').addEventListener('change', function(e) {
  downloadsApproved = e.target.checked;
  renderSecurityPanel();
});
document.getElementById('clip-select').addEventListener('change', function(e) {
  clipboardApproved = e.target.checked;
  renderSecurityPanel();
});
document.getElementById('link-select').addEventListener('change', function(e) {
  linksApproved = e.target.checked;
  linksApprovedDirty = true;
  renderSecurityPanel();
});
document.getElementById('cam-select').addEventListener('change', function(e) {
  cameraApproved = e.target.checked;
  cameraApprovedDirty = true;
  renderSecurityPanel();
});
document.getElementById('mic-select').addEventListener('change', function(e) {
  microphoneApproved = e.target.checked;
  microphoneApprovedDirty = true;
  renderSecurityPanel();
});
document.getElementById('geo-select').addEventListener('change', function(e) {
  geolocationApproved = e.target.checked;
  geolocationApprovedDirty = true;
  renderSecurityPanel();
});

// Network access (Exh-rxbp). "Any site" switches the allowlist off, so the
// select never widens on its own: choosing it opens the confirmation dialog
// and the select stays on "Only allowed sites" unless the owner confirms.
// Narrowing back needs no confirmation. Like every other control here, the
// answer is a working copy until Save, and ships only when it was touched.
let networkUnrestrictedDirty = false;
const netModeSelect = document.getElementById('net-mode-select');
const netModeHint = document.getElementById('net-mode-hint');
// The origin decisions, which "Any site" keeps but makes moot, so hides.
const originDecisions = document.getElementById('origin-decisions');
const netModeDialog = document.getElementById('network-unrestricted-modal');
const netModeModal = netModeDialog && modalFor(netModeDialog);

function setNetworkUnrestricted(value) {
  networkUnrestricted = value;
  networkUnrestrictedDirty = true;
  renderNetworkMode();
  renderSecurityPanel();
}

function renderNetworkMode() {
  netModeSelect.value = String(networkUnrestricted);
  netModeHint.hidden = !networkUnrestricted;
  originDecisions.hidden = networkUnrestricted;
  const awaiting = document.getElementById('origin-awaiting');
  if (awaiting) awaiting.hidden = networkUnrestricted;
}

renderNetworkMode();
netModeSelect.addEventListener('change', function(e) {
  if (e.target.value !== 'true') {
    setNetworkUnrestricted(false);
    return;
  }
  if (networkUnrestricted) return;
  // Hold the visible answer at the current value until the dialog says yes:
  // a dismissed dialog must leave nothing to undo.
  renderNetworkMode();
  netModeModal.show(netModeSelect);
});
document.getElementById('network-unrestricted-confirm').addEventListener('click', function() {
  netModeModal.close();
  setNetworkUnrestricted(true);
});

const originLists = document.getElementById('security-panel');
let sourceFootprint = [...INITIAL_SOURCE_FOOTPRINT];
originLists.addEventListener('htmx:config:request', function(e) {
  e.detail.ctx.request.body.set('draft', JSON.stringify({allowlist, blocked, unapproved}));
});

// "Forget" drops a block decision instead of overriding it: the origin returns
// to undecided, so the runtime network prompt (av-kmwj) may ask about it again.
// PATCH cannot express that — it replaces the allow set and deliberately leaves
// block rows alone — so Save deletes these through the per-origin route.
// Collected here and applied there, like every other edit on this page.
let forgotten = [];
let pendingOriginFocus = null;
originLists.addEventListener('click', function(e) {
  const btn = e.target.closest('button[data-action]');
  if (!btn) return;
  const origin = btn.closest('.allowlist-row').dataset.origin;
  // The lists re-render from the server draft after this click: remember
  // where focus belonged so the swap can put it on the next Allow (or the
  // heading) instead of dropping it on <body>.
  if (btn.dataset.action === 'allow' || btn.dataset.action === 'remove' || btn.dataset.action === 'forget') {
    const peers = [...document.querySelectorAll(`[data-action="${btn.dataset.action}"]`)];
    pendingOriginFocus = { origin, index: Math.max(0, peers.indexOf(btn)), kind: btn.dataset.action, starter: btn };
  }
  switch (btn.dataset.action) {
    case 'remove': allowlist = allowlist.filter(o => o !== origin); break;
    case 'allow': if (!allowlist.includes(origin)) allowlist.push(origin); break;
    case 'forget': if (!forgotten.includes(origin)) forgotten.push(origin); break;
    default: return;
  }
  renderSecurityPanel();
});
document.addEventListener('htmx:after:swap', function(e) {
  if (!pendingOriginFocus || !e.target.closest?.('#security-panel')) return;
  const peers = [...document.querySelectorAll(`[data-action="${pendingOriginFocus.kind}"]`)];
  // Two regions refresh in parallel (awaiting sites, then the lists): only
  // act once the clicked origin is actually gone from its peer list, or
  // the first swap would focus a stale button the second is replacing.
  if (peers.some(b => b.closest('.allowlist-row')?.dataset.origin === pendingOriginFocus.origin)) return;
  const next = peers[pendingOriginFocus.index] || peers[pendingOriginFocus.index - 1];
  const kind = pendingOriginFocus.kind;
  const origin = pendingOriginFocus.origin;
  const starter = pendingOriginFocus.starter;
  pendingOriginFocus = null;
  const heading = document.getElementById('security-panel-title');
  let target = heading;
  if (kind === 'forget') {
    // Ask again moves the site back to awaiting: focus the Allow
    // button now carrying this origin, or the section heading.
    const row = [...document.querySelectorAll('.allowlist-row')].find(candidate => candidate.dataset.origin === origin);
    target = row?.querySelector('[data-action="allow"]') || heading;
  }
  else if (next) target = next;
  else if (kind === 'remove') target = document.getElementById('al-add-input');
  // The swap landed after an await: focus returns only for the button
  // that started this, never from typing elsewhere meanwhile.
  recoverFocus(target, heading, starter);
});

document.getElementById('al-add-btn').addEventListener('click', function() {
  const inp = document.getElementById('al-add-input');
  const val = inp.value.trim();
  if (!val) return;
  if (!allowlist.includes(val)) allowlist.push(val);
  inp.value = '';
  renderSecurityPanel();
});
document.getElementById('al-add-input').addEventListener('keydown', function(e) {
  if (e.key === 'Enter') { e.preventDefault(); document.getElementById('al-add-btn').click(); }
});

function originGroups(allowed, denied, forgotten = []) {
  const approved = new Set(allowed);
  const forgottenSet = new Set(forgotten);
  const blocks = denied.filter(origin => !approved.has(origin) && !forgottenSet.has(origin));
  const decided = new Set([...allowed, ...blocks]);
  return {blocked: blocks, unapproved: sourceFootprint.filter(origin => !decided.has(origin))};
}

function applySavedAllowlist(previous, confirmed) {
  // Rebase the working copy onto the confirmed save without losing edits
  // made while the request was pending.
  const removed = new Set(previous.filter(origin => !allowlist.includes(origin)));
  const added = allowlist.filter(origin => !previous.includes(origin));
  allowlist = [...new Set([...confirmed.filter(origin => !removed.has(origin)), ...added])];
}

function renderSecurityPanel() {
  ({blocked, unapproved} = originGroups(allowlist, savedArtifact.blocked, forgotten));
  document.body.dispatchEvent(new CustomEvent('exhibit:origin-draft-changed'));

  const summaryEl = document.getElementById('security-summary-text');
  const navRow = document.querySelector('[data-settings-row="security-panel"]');
  // One rule, mirrored from permissionsValue in settingsnav.go: awaiting
  // sites, then open access (both attention), then whatever is allowed.
  let attention = false;
  // Unrestricted beats awaiting sites: with Any site on there is no review
  // left to do, so counting one would be a false value.
  // Privacy first, mirrored from permissionsValue in settingsnav.go,
  // so it survives the row's truncation at phone width.
  const privatePrefix = agentStatePrivate ? msg('settingsNav.agentDataPrivate') + ' · ' : '';
  if (networkUnrestricted) {
    summaryEl.textContent = privatePrefix + msg('settingsNav.anySite');
    attention = true;
  } else if (unapproved.length > 0) {
    summaryEl.textContent = privatePrefix + msg('settingsNav.sitesToReview', { count: unapproved.length });
    attention = true;
  } else {
    const parts = [];
    if (agentStatePrivate) parts.push(msg('settingsNav.agentDataPrivate'));
    if (allowlist.length > 0) parts.push(msg('settingsNav.site', { count: allowlist.length }));
    if (inferenceApproved) parts.push(msg('settingsNav.aiToken'));
    const others = [downloadsApproved, clipboardApproved, linksApproved, cameraApproved, microphoneApproved, geolocationApproved].filter(Boolean).length;
    if (others > 0) parts.push(msg('settingsNav.featureCount', { count: others }));
    summaryEl.textContent = parts.length ? parts.join(' · ') : msg('settingsNav.asksFirst');
  }
  navRow?.classList.toggle('is-attention', attention);
  const attentionIcon = navRow?.querySelector('[data-settings-attention]');
  if (attentionIcon) attentionIcon.hidden = !attention;
  editorChanged();
}

// Keep the approval gate across retries when a later widget save fails.
let pendingSourceFootprint = [];
let pendingSourceWarnings = [];
let savedArtifact;

function artifactDraft() {
  return {
    title: document.getElementById('title').value,
    body: document.getElementById('body').value,
    allowlist: [...allowlist], unapproved: [...unapproved], blocked: [...blocked], forgotten: [...forgotten],
    downloadsApproved, clipboardApproved, linksApproved, cameraApproved, microphoneApproved, geolocationApproved, inferenceApproved,
    networkUnrestricted, agentStatePrivate,
    artifactLook
  };
}

function artifactDirty() {
  const draft = artifactDraft();
  const {title, body, ...settings} = draft;
  const {title: savedTitle, body: savedBody, ...savedSettings} = savedArtifact;
  // Sources can be many megabytes. Compare their strings directly rather
  // than serializing another copy on every input event.
  // Until a lost save is decided by a read, a field differing from
  // EITHER base or submitted is unsaved — reverting to the old text
  // does not make it saved while the server may hold the edit.
  return networkUnrestrictedDirty || agentStatePrivateDirty || linksApprovedDirty || cameraApprovedDirty || microphoneApprovedDirty || geolocationApprovedDirty || inferenceApprovedDirty || pendingSourceFootprint.length > 0 || pendingSourceWarnings.length > 0 || forgotten.length > 0 || title !== savedTitle || body !== savedBody || JSON.stringify(settings) !== JSON.stringify(savedSettings) || !!widgetPanel?.isDirty() || unknownDirtyFields(draft).length > 0;
}

let discardingUnknownSave = false;
function discardArtifact() {
  // Discarding after a lost save must first learn what the server
  // holds: reverting to the pre-submit snapshot would claim the old
  // text is saved when the submitted edit may have landed. The read
  // settles the confirmed snapshot to the server's truth, then the
  // ordinary discard reverts to it. A failed read keeps the draft
  // and the unknown state rather than claiming a discard happened.
  if (unknownArtifactSave && !discardingUnknownSave) {
    discardingUnknownSave = true;
    reconcileUnknownSave({ forDiscard: true }).then(result => {
      discardingUnknownSave = false;
      if (!result || result.failed) return;
      discardArtifactNow();
    }).catch(() => { discardingUnknownSave = false; });
    return;
  }
  discardArtifactNow();
}

function discardArtifactNow() {
  const draft = savedArtifact;
  document.getElementById('title').value = draft.title;
  setSource('body', draft.body);
  allowlist = [...draft.allowlist]; unapproved = [...draft.unapproved]; blocked = [...draft.blocked]; forgotten = [...draft.forgotten];
  downloadsApproved = draft.downloadsApproved; clipboardApproved = draft.clipboardApproved;
  linksApproved = draft.linksApproved; cameraApproved = draft.cameraApproved;
  microphoneApproved = draft.microphoneApproved; geolocationApproved = draft.geolocationApproved;
  inferenceApproved = draft.inferenceApproved;
  networkUnrestricted = draft.networkUnrestricted;
  agentStatePrivate = draft.agentStatePrivate;
  if (agentStateSelect) agentStateSelect.value = String(agentStatePrivate);
  artifactLook = draft.artifactLook || '';
  renderNetworkMode();
  renderPresentationPanel();
  if (aiSelect) aiSelect.checked = inferenceApproved;
  for (const [id, value] of [['dl-select', downloadsApproved], ['clip-select', clipboardApproved], ['link-select', linksApproved], ['cam-select', cameraApproved], ['mic-select', microphoneApproved], ['geo-select', geolocationApproved]]) {
    document.getElementById(id).checked = value;
  }
  linksApprovedDirty = cameraApprovedDirty = microphoneApprovedDirty = geolocationApprovedDirty = inferenceApprovedDirty = networkUnrestrictedDirty = agentStatePrivateDirty = false;
  pendingSourceFootprint = [];
  pendingSourceWarnings = [];
  document.getElementById('source-network-warnings').hidden = false;
  document.getElementById('scan-result').style.display = 'none';
  widgetPanel?.discard();
  renderSecurityPanel();
}

// A failure outcome for the shared session: the reason captured here,
// the index row it belongs to, and where focus should land once the
// session has opened that row. The session composes the one header
// report from these; nothing is mirrored into a footer line.
function failure(message, area, focus, standalone = false) {
  return { message, standalone, area, focus: focus || (() => document.getElementById(area + '-title') || document.getElementById('title')) };
}

// The press that started the current shared save: a network review that
// arrives by swap may only take focus back for it.
let saveStarter = null;

// A PATCH whose answer never arrived: what it carried, field by field,
// against the last confirmed snapshot. The next Save reads the
// artifact first and decides per field (unknown-outcome.js): landed
// fields become the confirmed snapshot, unlanded ones simply save
// again, and a field the server holds at a third value is a conflict
// named before anything else is written.
let unknownArtifactSave = null;
const unknownFieldFor = {
  title: ['title', 'title'], body: ['body', 'source-panel'],
  network_allowlist: ['allowlist', 'security-panel'], downloads_approved: ['downloadsApproved', 'security-panel'],
  clipboard_approved: ['clipboardApproved', 'security-panel'], links_approved: ['linksApproved', 'security-panel'],
  camera_approved: ['cameraApproved', 'security-panel'], microphone_approved: ['microphoneApproved', 'security-panel'],
  geolocation_approved: ['geolocationApproved', 'security-panel'], inference_approved: ['inferenceApproved', 'security-panel'],
  network_unrestricted: ['networkUnrestricted', 'security-panel'], agent_state_private: ['agentStatePrivate', 'security-panel'],
  look: ['artifactLook', 'presentation-panel'],
};
// The server normalises origins (scheme/host lowercased, default port
// and path dropped, trailing dot stripped): compare allowlists as
// the sets they describe, not by order or spelling.
function normalizeOriginForCompare(s) {
  try {
    const u = new URL(String(s));
    return u.protocol.toLowerCase() + '//' + u.host.toLowerCase().replace(/\.$/, '');
  } catch { return String(s ?? '').trim().toLowerCase(); }
}
function sameFieldValue(draftKey, a, b) {
  if (draftKey === 'allowlist') {
    const norm = v => [...new Set((v || []).map(normalizeOriginForCompare))].sort();
    return JSON.stringify(norm(a)) === JSON.stringify(norm(b));
  }
  return JSON.stringify(a) === JSON.stringify(b);
}
// Fields whose on-screen value differs from EITHER the confirmed base
// or the submitted (lost) value: unsaved work until a read decides.
function unknownDirtyFields(draft) {
  if (!unknownArtifactSave) return [];
  return unknownArtifactSave.fields.filter(f =>
    differsFromAny(draft[f.draftKey], [f.base, f.submitted], (a, b) => sameFieldValue(f.draftKey, a, b)));
}

function rememberUnknownSave(payload, confirmed, submittedDraft, submittedPrivacyEdits) {
  const fields = [];
  for (const key of Object.keys(payload)) {
    const spec = unknownFieldFor[key];
    if (!spec) continue;
    const [draftKey, area] = spec;
    fields.push({ draftKey, area, submitted: payload[key], base: confirmed[draftKey] });
  }
  unknownArtifactSave = { fields, payload: {...payload}, submittedDraft, submittedPrivacyEdits };
}

function unknownConflictMessage(draftKey) {
  if (draftKey === 'title') return msg('edit.titleChangedElsewhere');
  if (draftKey === 'artifactLook') return msg('edit.lookChangedElsewhere');
  if (draftKey === 'body') return msg("edit.sourceChangedElsewhereYourEditsAre");
  return msg('edit.permissionsChangedElsewhere');
}

// The origins the server's own review partial would offer for the
// saved source right now — the footprint a landed body save must
// surface into review (the GET carries warnings, not the footprint).
async function fetchPendingOrigins() {
  try {
    const resp = await apiFetch('/partials/network-approval?artifact=' + encodeURIComponent(ID) + '&mode=edit');
    if (!resp.ok) return [];
    const html = await resp.text();
    if (typeof DOMParser !== 'undefined') {
      const doc = new DOMParser().parseFromString(html, 'text/html');
      return [...doc.querySelectorAll('.al-origin')].map(i => i.value);
    }
    return [...html.matchAll(/class="al-origin"[^>]*value="([^"]+)"/g)].map(m => m[1]);
  } catch { return []; }
}

// Decide a lost PATCH against one read. Returns:
//   { failed: true }                     the read itself failed; the
//                                        unknown state is kept and the
//                                        caller must stop, not PATCH blind
//   { conflict, area, draftKey }         a changed field sits at a third
//                                        value on the server
//   { conflict: false, anyLanded, data, payload, submitted,
//     submittedPrivacyEdits, serverFields, footprintChanged,
//     footprint, warnings }              answered; the caller runs the
//                                        one success path over this
// Only fields the owner actually changed (base != submitted) can
// conflict: an untouched field someone else moved is adopted as the
// new base (`serverFields`), never a reason to refuse this save.
// With { forDiscard } the confirmed snapshot itself is settled to
// the server's truth (landed -> submitted, otherwise -> server), so
// a following discard reverts to what the server really holds.
async function reconcileUnknownSave({ forDiscard = false } = {}) {
  if (!unknownArtifactSave) return null;
  let data;
  try {
    const resp = await apiFetch('/api/artifacts/' + encodeURIComponent(ID) + '/?body=true');
    if (!resp.ok) return { failed: true };
    data = await resp.json().catch(() => null);
  } catch { return { failed: true }; }
  if (!data) return { failed: true };
  const unknown = unknownArtifactSave;
  unknownArtifactSave = null;
  const serverValue = {
    title: data.title, body: data.body, allowlist: data.network_allowlist,
    downloadsApproved: data.downloads_approved, clipboardApproved: data.clipboard_approved,
    linksApproved: data.links_approved, cameraApproved: data.camera_approved,
    microphoneApproved: data.microphone_approved, geolocationApproved: data.geolocation_approved,
    inferenceApproved: data.inference_approved, networkUnrestricted: data.network_unrestricted,
    agentStatePrivate: data.agent_state_private, artifactLook: data.look || '',
  };
  const serverFields = {};
  let conflict = null;
  let anyLanded = false;
  const adopt = (draftKey, value) => { savedArtifact[draftKey] = Array.isArray(value) ? [...value] : value; };
  for (const field of unknown.fields) {
    const server = serverValue[field.draftKey];
    if (server === undefined) continue;
    const eq = (a, b) => sameFieldValue(field.draftKey, a, b);
    const outcome = reconcileUnknown({ base: field.base, submitted: field.submitted, server }, eq);
    if (outcome === 'landed') {
      // An untouched field trivially "lands" (base == submitted ==
      // server): only a changed field landing counts as the lost
      // write having taken effect.
      if (!eq(field.base, field.submitted)) anyLanded = true;
      if (forDiscard) adopt(field.draftKey, field.submitted);
    } else if (outcome === 'conflict' && !eq(field.base, field.submitted)) {
      if (!conflict) conflict = { area: field.area, draftKey: field.draftKey };
      serverFields[field.draftKey] = server;
      if (forDiscard) adopt(field.draftKey, server);
    } else {
      // Not landed, or an untouched field the server moved: the
      // server's value is the base from here on.
      serverFields[field.draftKey] = server;
      if (forDiscard) adopt(field.draftKey, server);
    }
    if (field.draftKey === 'body' && !eq(server, field.base) && typeof data.source_revision === 'string') {
      document.getElementById('body').dataset.revision = data.source_revision;
    }
  }
  if (forDiscard) {
    if (linksApproved === savedArtifact.linksApproved) linksApprovedDirty = false;
    if (cameraApproved === savedArtifact.cameraApproved) cameraApprovedDirty = false;
    if (microphoneApproved === savedArtifact.microphoneApproved) microphoneApprovedDirty = false;
    if (geolocationApproved === savedArtifact.geolocationApproved) geolocationApprovedDirty = false;
    if (inferenceApproved === savedArtifact.inferenceApproved) inferenceApprovedDirty = false;
    if (networkUnrestricted === savedArtifact.networkUnrestricted) networkUnrestrictedDirty = false;
    if (agentStatePrivate === savedArtifact.agentStatePrivate) agentStatePrivateDirty = false;
    return { conflict: false };
  }
  if (conflict) return { conflict: true, area: conflict.area, draftKey: conflict.draftKey };
  let footprintChanged = false;
  let footprint = [];
  const bodyField = unknown.fields.find(f => f.draftKey === 'body');
  if (bodyField && serverValue.body !== undefined && !sameFieldValue('body', serverValue.body, bodyField.base)) {
    footprintChanged = true;
    footprint = await fetchPendingOrigins();
  }
  return {
    conflict: false, anyLanded, data, payload: unknown.payload,
    submitted: unknown.submittedDraft, submittedPrivacyEdits: unknown.submittedPrivacyEdits,
    serverFields, footprintChanged, footprint, warnings: data.network_warnings || [],
  };
}

async function save(origin) {
  saveStarter = origin?.starter || null;
  const submitted = artifactDraft();
  const submittedPrivacyEdits = agentStatePrivateEdits;
  const title = document.getElementById('title').value.trim();
  const body  = document.getElementById('body').value;
  // Areas are captured when this save is submitted, not when it fails:
  // typing elsewhere during the request must not rename the failure.
  const submittedAreas = artifactDirtyAreas();
  if (!body.trim()) return failure(msg("edit.htmlSourceRequired"), 'source-panel');
  // A lost answer from the last PATCH is decided by a read first:
  // landed fields are confirmed through the same success path a
  // PATCH answer takes, a real conflict stops here naming its field,
  // a failed read stops with the unknown state kept, and only a
  // read that answers "nothing landed" falls through to resend.
  if (unknownArtifactSave) {
    const reconciled = await reconcileUnknownSave();
    if (reconciled?.failed) {
      return failure(msg('editorSession.unreachableSource'), submittedAreas[0] || 'source-panel', undefined, true);
    }
    if (reconciled?.conflict) return failure(unknownConflictMessage(reconciled.draftKey), reconciled.area);
    if (reconciled?.anyLanded) {
      const data = {
        artifact: reconciled.data,
        footprint_changed: reconciled.footprintChanged,
        network_footprint: reconciled.footprint,
        network_warnings: reconciled.warnings,
      };
      return applySavedArtifact(data, reconciled.payload, reconciled.submitted, reconciled.submittedPrivacyEdits, reconciled.serverFields);
    }
  }
  document.getElementById('scan-result').style.display = 'none';
  document.getElementById('source-network-warnings').hidden = false;
  const payload = {
    title: title || msg("edit.untitled"),
    body,
    expected_source_revision: document.getElementById('body').dataset.revision,
    network_allowlist: allowlist,
    downloads_approved: downloadsApproved,
    clipboard_approved: clipboardApproved
  };
  // These four ship only when their select was actually changed (see the
  // dirty flags above): the bootstrap value is stale if the host granted the
  // capability in another tab, and an unconditional write would revoke that
  // newer grant on an unrelated save.
  if (linksApprovedDirty) payload.links_approved = linksApproved;
  if (cameraApprovedDirty) payload.camera_approved = cameraApproved;
  if (microphoneApprovedDirty) payload.microphone_approved = microphoneApproved;
  if (geolocationApprovedDirty) payload.geolocation_approved = geolocationApproved;
  if (inferenceApprovedDirty) payload.inference_approved = inferenceApproved;
  if (networkUnrestrictedDirty) payload.network_unrestricted = networkUnrestricted;
  if (agentStatePrivateDirty) payload.agent_state_private = agentStatePrivate;
  if (submitted.artifactLook !== savedArtifact.artifactLook) {
    payload.look = submitted.artifactLook;
    if (submitted.title === savedArtifact.title) delete payload.title;
    if (JSON.stringify(submitted.allowlist) === JSON.stringify(savedArtifact.allowlist)) delete payload.network_allowlist;
    if (submitted.downloadsApproved === savedArtifact.downloadsApproved) delete payload.downloads_approved;
    if (submitted.clipboardApproved === savedArtifact.clipboardApproved) delete payload.clipboard_approved;
    // Textareas normalize line endings. A presentation change must leave
    // the stored source and the revision that backs this editor untouched.
    if (body === savedArtifact.body) {
      delete payload.body;
      delete payload.expected_source_revision;
    }
  }
  let resp;
  try {
    resp = await apiFetch('/api/artifacts/' + ID, {
      method: 'PATCH',
      body: JSON.stringify(payload)
    });
  } catch {
    rememberUnknownSave(payload, savedArtifact, submitted, submittedPrivacyEdits);
    return failure(msg('editorSession.unreachableSource'), submittedAreas[0] || 'source-panel', undefined, true);
  }
  const data = (await resp.json?.().catch(() => ({}))) || {};
  if (!resp.ok) {
    if (resp.status === 401) {
      return failure(msg('editorSession.signedOut'), submittedAreas[0] || 'source-panel', undefined, true);
    }
    if (resp.status === 409) {
      return failure(msg("edit.sourceChangedElsewhereYourEditsAre"), 'source-panel');
    }
    const reason = data.error || resp.statusText;
    // An origin refusal concerns Permissions; anything else is reported
    // against the first area outstanding when this save was submitted,
    // which is where the header message sends the person.
    const area = /origin|site|network|allowlist/.test(String(reason).toLowerCase()) ? 'security-panel' : (submittedAreas[0] || 'source-panel');
    // The session wraps this in "Couldn't save <section>:", so the
    // reason itself stays unwrapped.
    return failure(reason, area);
  }
  return applySavedArtifact(data, payload, submitted, submittedPrivacyEdits);
}

// The one success path for an artifact save: a PATCH answer and a
// reconciled lost-save read both land here, so footprint review,
// source-changed refreshes, the artifact-saved event (Home
// read-back), theme application and the document title happen
// identically whichever way the save was confirmed.
async function applySavedArtifact(data, payload, submitted, submittedPrivacyEdits, serverFields = {}) {
// An answer that cannot be read names no revision; the last one known stays.
const savedRevision = data.artifact?.source_revision;
if ('body' in payload && typeof savedRevision === 'string') document.getElementById('body').dataset.revision = savedRevision;
// PATCH overrides blocks only for submitted allow decisions. A queued Forget
// remains an unsaved operation until its own DELETE succeeds below.
const savedAllowlist = data.artifact?.network_allowlist ?? submitted.allowlist;
const savedBlocks = savedArtifact.blocked.filter(origin => !savedAllowlist.includes(origin));
if (JSON.stringify(allowlist) === JSON.stringify(submitted.allowlist)) allowlist = [...savedAllowlist];
if (data.footprint_changed) sourceFootprint = data.network_footprint || [];
const sourceChanged = 'body' in payload && submitted.body !== savedArtifact.body;
const savedTitle = data.artifact?.title ?? payload.title ?? submitted.title;
// The row shows what the server now holds, which another tab or a save
// whose answer was lost may have changed, unless the owner touched the row
// while this save was on its way. An answer that does not say confirms
// nothing: a touched row stays to be saved.
const heldPrivate = data.artifact?.agent_state_private;
const privacyConfirmed = typeof heldPrivate === 'boolean';
savedArtifact = {...submitted, title: savedTitle,
  agentStatePrivate: privacyConfirmed ? heldPrivate : savedArtifact.agentStatePrivate,
  allowlist: [...savedAllowlist], forgotten: [], ...originGroups(savedAllowlist, savedBlocks)};
// A reconciled read may have found fields the server holds at values
// this save did not land (untouched fields someone else moved, or a
// changed field that never landed): those server values are the base.
for (const [key, value] of Object.entries(serverFields)) {
  savedArtifact[key] = Array.isArray(value) ? [...value] : value;
}
if (privacyConfirmed && agentStatePrivateEdits === submittedPrivacyEdits) {
  agentStatePrivate = heldPrivate;
  agentStatePrivateDirty = false;
  if (agentStateSelect) agentStateSelect.value = String(heldPrivate);
}
if (document.getElementById('title').value === submitted.title) document.getElementById('title').value = savedTitle;
if (typeof TITLE !== 'undefined') TITLE = savedTitle;
document.title = msg("edit.title", { title: savedTitle });
if (linksApproved === submitted.linksApproved) linksApprovedDirty = false;
if (cameraApproved === submitted.cameraApproved) cameraApprovedDirty = false;
if (microphoneApproved === submitted.microphoneApproved) microphoneApprovedDirty = false;
if (geolocationApproved === submitted.geolocationApproved) geolocationApprovedDirty = false;
if (inferenceApproved === submitted.inferenceApproved) inferenceApprovedDirty = false;
if (networkUnrestricted === submitted.networkUnrestricted) networkUnrestrictedDirty = false;
if (themeChoices && data.library_look) {
  libraryLook = data.library_look;
  document.getElementById('library-theme-name').textContent = themeName(libraryLook);
}
renderPresentationPanel();
if (themeChoices && 'look' in payload) {
  const savedLook = submitted.artifactLook || libraryLook;
  const savedOption = themeChoices.querySelector(`input[value="${savedLook}"]`);
  if (savedOption) applyPageTheme(savedLook, savedOption.dataset);
  document.body.dispatchEvent(new CustomEvent('exhibit:artifact-look-changed'));
}
if (sourceChanged || ('look' in payload && pendingThemeRefresh)) {
  // Replace the in-flight panel so a change in source compatibility is
  // still reflected, using the newly saved theme.
  pendingThemeRefresh = null;
  document.body.dispatchEvent(new CustomEvent('exhibit:source-changed'));
}
document.body.dispatchEvent(new CustomEvent('exhibit:artifact-saved'));
if (data.footprint_changed) pendingSourceFootprint = data.network_footprint || [];
pendingSourceWarnings = data.network_warnings || [];
document.body.dispatchEvent(new CustomEvent('exhibit:network-warnings-changed'));
// Blocks the user chose to forget, applied after the PATCH so a failed save
// leaves every decision exactly as it was. A forget that fails is reported
// rather than swallowed: the row is already gone from the panel, so silence
// would show an origin as undecided that the next render still suppresses.
const forgottenFailure = submitted.forgotten.length === 0 ? null : await forgetBlockedOrigins(submitted);
renderSecurityPanel();
if (forgottenFailure) return failure(forgottenFailure, 'security-panel', undefined, true);
if (widgetPanel && (!('look' in payload) || widgetPanel.isDirty())) {
  const widgetOutcome = await widgetPanel.save();
  if (widgetOutcome !== true) return { ...widgetOutcome, area: 'widget-panel' };
}
if ('agent_state_private' in payload && !privacyConfirmed) {
  // The PATCH saved, but its answer does not say whether the Agents
  // setting changed: the touched row stays dirty (above) and this is
  // the one report, in the session's standalone shape.
  return failure(msg("edit.agentPrivacyUnconfirmed"), 'security-panel', undefined, true);
}
// If the edited body changed the network footprint, the server re-ran the
// scan and returned it. Re-run the explicit-approval flow so the user can
// review/enable new origins — the same gate ingest uses. The allowlist is
// never seeded from the scan; only the origins the user selects are written.
if (pendingSourceFootprint.length > 0 || pendingSourceWarnings.length > 0) {
  showApproval();
  editorChanged();
  // Saved as far as it can go: a pending review, reported by the
  // session ahead of pending access choices. Focus lands via the
  // review heading's own swap listener when the review arrives.
  return { pending: true, kind: 'review', message: msg('editorSession.reviewNetwork'), area: 'source-panel', focus: () => document.querySelector('[data-network-review-heading]') };
}
finishEdit();
return true;

}

// Deletes each forgotten block decision through the per-origin route. Returns
// the failure sentence (naming the origin) on the first failure, leaving the
// rest in `forgotten` so a retried Save picks up where this one stopped.
async function forgetBlockedOrigins(submitted) {
  // An origin the user forgot and then re-added to the allowlist is not
  // forgotten — the PATCH just wrote it as an allow decision, and deleting it
  // here would silently undo the newer of the two answers.
  for (const origin of submitted.forgotten) {
    if (savedArtifact.allowlist.includes(origin)) {
      forgotten = forgotten.filter(o => o !== origin);
      continue;
    }
    const r = await apiFetch('/api/artifacts/' + encodeURIComponent(ID) +
      '/origins?origin=' + encodeURIComponent(origin), {
      method: 'DELETE'
    }).catch(() => null);
    if (!r || !r.ok) return msg("edit.resetBlockFailed", { origin });
    forgotten = forgotten.filter(o => o !== origin);
    Object.assign(savedArtifact, originGroups(savedArtifact.allowlist, savedArtifact.blocked.filter(o => o !== origin)));
  }
  return null;
}

function showApproval() {
  const scanDiv = document.getElementById('scan-result');
  document.getElementById('source-network-warnings').hidden = true;
  scanDiv.style.display = 'block';
  document.body.dispatchEvent(new CustomEvent('exhibit:network-approval-changed'));
  // The shared session opens this section and focuses the review; this
  // path is also reached from a plain Save, whose outcome carries both.
}

// The review arrives by htmx swap ahead of the code editor: reveal its
// heading and put focus there, so the decision is the first thing seen —
// but only out of the save that started it. A person who has moved to
// another control meanwhile keeps it (and their section): the pending
// report's Show button in the header is their route to the review.
document.getElementById('scan-result')?.addEventListener('htmx:after:swap', function() {
  if (document.querySelector?.('dialog[open]')) return;
  recoverFocus(this.querySelector('[data-network-review-heading]'), null, saveStarter);
});

async function approveOrigins(event) {
  const starter = event?.currentTarget ?? document.activeElement;
  const selected = Array.from(document.querySelectorAll('.al-origin:checked')).map(c => c.value);
  // The one live result for this operation sits beside its buttons.
  // A lost connection must say the outcome is unconfirmed here — the
  // old code never caught the rejection and sat on "Applying…".
  const status = document.getElementById('network-approval-status');
  const say = text => { if (status) status.textContent = text; };
  say(msg("edit.applying"));
  // Union with the allowlist already written by save() above — a bare
  // overwrite would drop origins the security panel approved that the new
  // body's footprint doesn't happen to reference.
  const merged = Array.from(new Set([...allowlist, ...selected]));
  const previousAllowlist = [...allowlist];
  let r;
  try {
    r = await apiFetch('/api/artifacts/' + ID, {
      method: 'PATCH',
      body: JSON.stringify({network_allowlist: merged})
    });
  } catch {
    say(msg('edit.networkApprovalUnconfirmed'));
    return;
  }
  if (!r.ok) {
    const data = (await r.json?.().catch(() => ({}))) || {};
    say(data.error || msg("edit.couldnTUpdateAllowedSites"));
    return;
  }
  applySavedAllowlist(previousAllowlist, merged);
  savedArtifact.allowlist = [...merged];
  Object.assign(savedArtifact, originGroups(merged, savedArtifact.blocked));
  renderSecurityPanel();
  finishEdit(true, starter);
}

function finishEdit(returnFocus = false, starter) {
  const start = starter ?? document.activeElement;
  pendingSourceFootprint = [];
  pendingSourceWarnings = [];
  document.getElementById('source-network-warnings').hidden = false;
  document.getElementById('scan-result').style.display = 'none';
  // The network decision is made: the header's pending review report
  // clears even if other sections are still dirty.
  clearSaveIssue();
  editorChanged();
  if (returnFocus) recoverFocus(document.getElementById('source-panel-title'), null, start);
}

function esc(s) {
  return String(s).replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;').replace(/"/g,'&quot;');
}

async function deleteArtifact() {
  if (!confirm(msg("edit.deleteConfirm", { title: TITLE }))) return;
  // Beside the button only: the API's own error wording if it sent one,
  // never raw JSON and never the browser's "Failed to fetch".
  const local = document.getElementById('delete-status');
  const say = text => { if (local) local.textContent = text; };
  say(msg("edit.deleting"));
  let resp;
  try {
    resp = await apiFetch('/api/artifacts/' + ID, { method: 'DELETE' });
  } catch {
    say(msg('editorSession.unreachable'));
    return;
  }
  if (!resp.ok) {
    const data = (await resp.json?.().catch(() => ({}))) || {};
    say(data.error || msg("edit.deleteResponseFailed", { reason: resp.statusText }));
    return;
  }
  document.body.dispatchEvent(new CustomEvent('exhibit:editor-exit'));
  window.location.href = '/';
}

// --- gallery widget panel (av-fafu) ----------------------------------------
// The widget is a separate document with its own endpoint. The page's Save
// waits for this panel's save before reporting success. On success the panel
// fires exhibit:widget-saved and htmx re-fetches the cardWidget fragment into
// the preview slot — no page reload (which would drop the editor buffer) and
// no markup rebuilt here that the template already owns.
const widgetPanel = (function() {
  const src = document.getElementById('widget-src');
  const status = document.getElementById('widget-status');
  const saveBtn = document.getElementById('save-button');
  const removeBtn = document.getElementById('widget-remove');
  const generateBtn = document.getElementById('widget-generate');
  if (!src) return;
  let hasWidget = !!src.value.trim();
  let savedWidget = src.value;

  function refreshPreview() {
    document.body.dispatchEvent(new CustomEvent('exhibit:widget-saved'));
  }

  // The summary line is the only thing outside this panel that reports whether
  // the artifact has a widget, so keep it honest as the panel changes it.
  function setHasWidget(has) {
    hasWidget = has;
    const glanceValue = document.querySelector('[data-settings-row="widget-panel"] .settings-nav-value');
    if (glanceValue) glanceValue.textContent = has ? msg('settingsNav.custom') : msg('settingsNav.defaultGlance');
    const label = document.getElementById('widget-generate-label');
    if (label) label.textContent = has ? msg("edit.regenerate") : msg("edit.generateWidget");
  }

  async function saveWidget() {
    const submitted = src.value;
    const body = submitted.trim();
    // The glance saves only through the shared header Save, so a
    // failure's plain reason returns to the session and the local
    // line stays empty — the header carries the one report.
    const refused = (message, standalone = false) => {
      status.textContent = '';
      return { message, standalone, focus: () => src };
    };
    if (!body) {
      if (!hasWidget) { savedWidget = submitted; return true; }
      return refused(msg("edit.widgetHtmlCannotBeEmptyChoose"));
    }
    status.textContent = msg("edit.saving");
    let r;
    try {
      r = await apiFetch('/api/artifacts/' + ID + '/widget', {
        method: 'PUT',
        body: JSON.stringify({body: body, expected_widget_revision: src.dataset.revision})
      });
    } catch {
      return refused(msg('editorSession.unreachable'));
    }
    if (!r.ok) {
      if (r.status === 401) return refused(msg('editorSession.signedOut'), true);
      if (r.status === 409) return refused(msg("edit.widgetChangedElsewhereYourEditsAre"));
      const data = (await r.json?.().catch(() => ({}))) || {};
      return refused(data.error || msg("edit.saveFailed", { reason: r.statusText }));
    }
    const data = (await r.json?.().catch(() => ({}))) || {};
    src.dataset.revision = data.widget_revision;
    savedWidget = submitted;
    // A widget shares the artifact's allowlist, so an origin missing from it
    // is already blocked at render — a fact to report, not a pending
    // approval. The allowlist panel above is where it would be granted.
    status.textContent = src.value !== submitted ? msg("edit.savedWithEdits")
      : (data.unapproved_origins || []).length
        ? msg("edit.widgetSavedBlocked", { origins: formatList(data.unapproved_origins) })
        : msg("edit.saved");
    setHasWidget(true);
    refreshPreview();
    editorChanged();
    return true;
  }

  removeBtn.addEventListener('click', async function() {
    if (!confirm(msg("edit.removeThisArtifactSCustomWidget"))) return;
    // Only replace what was sent: HTML typed while the DELETE is in
    // flight is newer than the submitted buffer and stays here, dirty
    // against the now-default saved glance instead of being wiped.
    const submitted = src.value;
    status.textContent = msg("edit.removing");
    let r;
    try {
      r = await apiFetch('/api/artifacts/' + ID + '/widget', {
        method: 'DELETE',
        headers: { 'If-Match': src.dataset.revision }
      });
    } catch {
      status.textContent = msg('editorSession.unreachable');
      return;
    }
    if (!r.ok) {
      if (r.status === 409) {
        status.textContent = msg("edit.widgetChangedElsewhereYourEditsAre");
      } else {
        const data = (await r.json?.().catch(() => ({}))) || {};
        status.textContent = data.error || msg("edit.saveFailed", { reason: r.statusText });
      }
      return;
    }
    src.dataset.revision = r.headers.get('X-Widget-Revision');
    if (src.value === submitted) setSource('widget-src', '');
    savedWidget = '';
    status.textContent = msg("edit.removed");
    setHasWidget(false);
    refreshPreview();
    editorChanged();
  });

  // --- Generate with the agent ---------------------------------------------
  // The button carries no prompt: POST returns a session id, and the whole
  // instruction lives server-side. Progress comes from the session's ordinary
  // SSE stream — the same route and the same exhibit_widget_saved event the
  // chat surface uses — so this adds no streaming machinery of its own and the
  // request never hangs waiting on a model.
  if (generateBtn && !generateBtn.disabled) {
    // An agent turn is slow but not unbounded; give up rather than spin forever.
    const GENERATE_TIMEOUT_MS = 180000;

    generateBtn.addEventListener('click', async function() {
      // Generation replaces the whole document: unsaved HTML needs a word first.
      if (src.value !== savedWidget && !confirm(msg("edit.widgetReplaceConfirm"))) return;
      const generationBuffer = src.value;
      const unlockSave = lockEditorSave();
      generateBtn.disabled = true;
      status.textContent = msg("edit.generatingWidget");

      let events = null, timer = null;
      function finish(message) {
        if (timer) clearTimeout(timer);
        if (events) events.close();
        generateBtn.disabled = false;
        unlockSave();
        status.textContent = message;
        editorChanged();
        // The button was disabled for the whole run, which dropped
        // focus to <body> when it was disabled; recover it here, in
        // the one place every terminal path passes through — subject
        // to the shared rule: a person typing elsewhere through the
        // end of the generation keeps their focus (and their Space
        // does not restart a paid generation).
        recoverFocus(generateBtn, null, generateBtn);
      }

      try {
        const r = await apiFetch('/api/artifacts/' + ID + '/widget/generate', {
          method: 'POST'
        });
        if (!r.ok) {
          const data = (await r.json?.().catch(() => ({}))) || {};
          finish(data.error || msg("edit.saveFailed", { reason: r.statusText }));
          return;
        }
        const started = await r.json();
        const job = artifactJobURLs(started);

        // EventSource cannot set headers, so the credential (when this page was
        // given one) travels in the query string: the single-use, session-bound
        // ticket this response carried, never the service token (av-rgp1).
        // api.js owns that, and omits it entirely when the session cookie is
        // what authenticates.
        events = apiEventSource(job.events, started.sse_ticket);
        timer = setTimeout(function() {
          finish(msg("edit.timedOutWaitingForTheAgent"));
        }, GENERATE_TIMEOUT_MS);

        events.onmessage = async function(e) {
          let ev;
          try { ev = JSON.parse(e.data); } catch (err) { return; }

          if (ev.type === 'exhibit_widget_saved') {
            // Pull the saved source back into the editor so the user can see
            // and edit what the agent wrote, not just its rendered tile.
            try {
              const got = await apiFetch('/api/artifacts/' + ID + '/widget');
              if (got.ok) {
                const snapshot = await got.json();
                // The server's revision and saved baseline always move
                // to what the agent wrote; the visible buffer is only
                // replaced when nothing newer was typed over it, so
                // in-flight typing survives as a dirty draft.
                src.dataset.revision = snapshot.widget_revision;
                savedWidget = snapshot.body || '';
                if (src.value === generationBuffer) setSource('widget-src', snapshot.body || '');
                editorChanged();
              }
            } catch (err) { /* the tile still rendered; the source can be re-read */ }
            setHasWidget(true);
            refreshPreview();
            finish((ev.unapproved || []).length
              ? msg("edit.widgetGeneratedBlocked", { origins: formatList(ev.unapproved) })
              : msg("edit.widgetGenerated"));
            // One-shot session: the work is done, so don't leave a subprocess
            // alive until the idle reaper gets to it.
            apiFetch(job.close, { method: 'DELETE' }).catch(function(){});
            return;
          }
          // The usage-policy guardrail (av-gust) refused the request.
          if (ev.type === 'exhibit_guard_blocked') {
            finish(ev.message || msg("edit.theAgentFinishedWithoutSavingA"));
            return;
          }
          // The turn ended without a widget: the model declined, errored, or
          // ran out of room. Say so rather than leaving the button spinning.
          if (ev.type === 'exhibit_session_closed') {
            finish(msg("edit.theAgentFinishedWithoutSavingA"));
          }
        };
        events.onerror = function() {
          finish(msg("edit.lostTheConnectionToTheAgent"));
        };
      } catch {
        finish(msg('editorSession.unreachable'));
      }
    });
  }
  return {
    save: saveWidget,
    isDirty: () => src.value !== savedWidget,
    discard: () => setSource('widget-src', savedWidget)
  };
})();

// Which settings rows hold the artifact registration's unsaved edits:
// exactly the areas whose working copy differs from the confirmed
// snapshot, so the index marks one row for one change (and the title
// field itself for a title change).
function artifactDirtyAreas() {
  const areas = [];
  const draft = artifactDraft();
  if (draft.title !== savedArtifact.title) areas.push('title');
  if (draft.body !== savedArtifact.body || pendingSourceFootprint.length > 0 || pendingSourceWarnings.length > 0) areas.push('source-panel');
  const permissionKeys = ['allowlist', 'unapproved', 'blocked', 'forgotten', 'downloadsApproved', 'clipboardApproved', 'linksApproved', 'cameraApproved', 'microphoneApproved', 'geolocationApproved', 'inferenceApproved', 'networkUnrestricted', 'agentStatePrivate'];
  if (permissionKeys.some(key => JSON.stringify(draft[key]) !== JSON.stringify(savedArtifact[key])) ||
      networkUnrestrictedDirty || linksApprovedDirty || cameraApprovedDirty || microphoneApprovedDirty ||
      geolocationApprovedDirty || inferenceApprovedDirty || draft.forgotten.length > 0) areas.push('security-panel');
  if (draft.artifactLook !== savedArtifact.artifactLook) areas.push('presentation-panel');
  if (widgetPanel?.isDirty()) areas.push('widget-panel');
  for (const field of unknownDirtyFields(draft)) {
    if (!areas.includes(field.area)) areas.push(field.area);
  }
  return ['title', 'source-panel', 'security-panel', 'presentation-panel', 'widget-panel'].filter(a => areas.includes(a));
}

savedArtifact = artifactDraft();
registerEditorSection('artifact', {isDirty: artifactDirty, dirtyAreas: artifactDirtyAreas, save, discard: discardArtifact});
renderSecurityPanel();
// Legacy entry links can use the same-origin referrer on their first request.
// Record the server's validated answer in the URL before a reload or bookmark.
if (document.body.dataset.editorReturnUrl && window.history?.replaceState) {
  const address = new URL(location.href);
  address.searchParams.set('return_to', document.body.dataset.editorReturnUrl);
  // Keep only the settings navigation's own state: copying history.state
  // wholesale would carry a foreign owner's marker into our entries.
  const { htmx, ...ownState } = window.history.state || {};
  window.history.replaceState(ownState, '', address);
}
document.querySelector('[data-delete-artifact]')?.addEventListener('click', deleteArtifact);
const titleField = document.getElementById('title');
function autosizeTitle() {
  // A long title stays readable: the field grows with its lines instead
  // of scrolling a single line sideways.
  titleField.style.height = 'auto';
  titleField.style.height = titleField.scrollHeight + 'px';
}
titleField.addEventListener('input', () => {
  document.getElementById('edit-title').textContent = titleField.value || msg("edit.untitled");
  autosizeTitle();
  editorChanged();
});
// scrollHeight lies while the index is hidden (a deep link) and after a
// resize or a font swap changes wrapping: resize on all three.
window.addEventListener('resize', autosizeTitle);
document.fonts?.ready.then(autosizeTitle);
document.body.addEventListener('exhibit:settings-index-shown', autosizeTitle);
if (typeof globalThis.requestAnimationFrame === 'function') globalThis.requestAnimationFrame(autosizeTitle);
autosizeTitle();
// There is no footer status line any more: the header carries the one
// Save report, and each section keeps its own line beside its controls.
// Existing approval controls are rendered by the legacy footprint panel.
Object.assign(window, {approveOrigins, finishEdit});

// A version preview's window.exhibit.ai calls (Exh-zue3): owner-only, metered.
connectInferenceHost({ artifactId: () => ID, title: () => null });
