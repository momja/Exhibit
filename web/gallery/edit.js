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
import { createWriteRecovery, isUnsettledStatus } from './unknown-outcome.js';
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

// Touched fields for the grants the *host frame* can also change while this
// page is open (av-r0dk, av-mv3k, av-f446): their bootstrap value goes stale
// the moment the viewer approves in another tab, so an unconditional write
// on Save would revoke a newer grant nobody asked to revoke. Only a select
// the user actually touched ships. One set, keyed by draft field name (see
// the field table at the recovery below).
const touchedFields = new Set();
// The same holds for the Agents row (Exh-uf6a, in touchedFields above):
// another tab may change it, and a save whose answer was lost may have
// changed it already, so the baseline cannot say whether the row's value
// is on the server. A touched row ships until a save confirms it. Its
// edits are counted, so a save's answer knows whether the owner touched
// the row meanwhile, even back to where it was.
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
  touchedFields.add('inferenceApproved');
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
  touchedFields.add('agentStatePrivate');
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
  touchedFields.add('linksApproved');
  renderSecurityPanel();
});
document.getElementById('cam-select').addEventListener('change', function(e) {
  cameraApproved = e.target.checked;
  touchedFields.add('cameraApproved');
  renderSecurityPanel();
});
document.getElementById('mic-select').addEventListener('change', function(e) {
  microphoneApproved = e.target.checked;
  touchedFields.add('microphoneApproved');
  renderSecurityPanel();
});
document.getElementById('geo-select').addEventListener('change', function(e) {
  geolocationApproved = e.target.checked;
  touchedFields.add('geolocationApproved');
  renderSecurityPanel();
});

// Network access (Exh-rxbp). "Any site" switches the allowlist off, so the
// select never widens on its own: choosing it opens the confirmation dialog
// and the select stays on "Only allowed sites" unless the owner confirms.
// Narrowing back needs no confirmation. Like every other control here, the
// answer is a working copy until Save, and ships only when it was touched.
const netModeSelect = document.getElementById('net-mode-select');
const netModeHint = document.getElementById('net-mode-hint');
// The origin decisions, which "Any site" keeps but makes moot, so hides.
const originDecisions = document.getElementById('origin-decisions');
const netModeDialog = document.getElementById('network-unrestricted-modal');
const netModeModal = netModeDialog && modalFor(netModeDialog);

function setNetworkUnrestricted(value) {
  networkUnrestricted = value;
  touchedFields.add('networkUnrestricted');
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
// A landed source whose site footprint a read could not return:
// the source is saved (installed below), but the review it may
// need is still outstanding until a later read checks it.
let pendingSiteCheck = false;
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
  // Sources can be many megabytes. Compare their strings directly rather
  // than serializing another copy on every input event. Until an unsettled
  // save is decided by a read, a field differing from EITHER base or
  // submitted is unsaved — reverting to the old text does not make it
  // saved while the server may hold the edit.
  return artifactChanges(draft, savedArtifact).length > 0 ||
    ARTIFACT_FIELDS.some(field => artifactWrites.isDirty(field.key, draft[field.key])) ||
    pendingSourceFootprint.length > 0 || pendingSourceWarnings.length > 0 || pendingSiteCheck ||
    forgotten.length > 0 || !!widgetPanel?.isDirty() || derivedListsDiffer(draft);
}

// The derived origin lists move only with the allowlist, a footprint
// install or a forget — all counted above — but compare them anyway so
// the index and the header can never disagree about a decision.
function derivedListsDiffer(draft) {
  return JSON.stringify(draft.unapproved) !== JSON.stringify(savedArtifact.unapproved) ||
    JSON.stringify(draft.blocked) !== JSON.stringify(savedArtifact.blocked);
}

function discardArtifact() {
  // Discard never writes and never reads: reached only from the leave
  // dialog, which leaves straight after. Clearing the records just
  // stops the discarded draft counting as unsaved work.
  artifactWrites.reset();
  touchedFields.clear();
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
  pendingSourceFootprint = [];
  pendingSourceWarnings = [];
  pendingSiteCheck = false;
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

// One field table for the whole artifact draft: wire name, index area,
// and the exceptional behaviour (touched-only grants, a field whose
// answer may omit it). Changes, dirty areas, the payload, recovery
// records and adoption all derive from it, so the confirmed snapshot
// is the only base — no second overlay of submitted values. A touched
// field ships whenever its select was changed, even back to the
// confirmed value; others ship only when they differ from the snapshot.
const ARTIFACT_FIELDS = [
  { key: 'title', wire: 'title', area: 'title', equals: (a, b) => String(a ?? '').trim() === String(b ?? '').trim() },
  { key: 'body', wire: 'body', area: 'source-panel' },
  { key: 'allowlist', wire: 'network_allowlist', area: 'security-panel' },
  { key: 'downloadsApproved', wire: 'downloads_approved', area: 'security-panel' },
  { key: 'clipboardApproved', wire: 'clipboard_approved', area: 'security-panel' },
  { key: 'linksApproved', wire: 'links_approved', area: 'security-panel', touched: true },
  { key: 'cameraApproved', wire: 'camera_approved', area: 'security-panel', touched: true },
  { key: 'microphoneApproved', wire: 'microphone_approved', area: 'security-panel', touched: true },
  { key: 'geolocationApproved', wire: 'geolocation_approved', area: 'security-panel', touched: true },
  { key: 'inferenceApproved', wire: 'inference_approved', area: 'security-panel', touched: true },
  { key: 'networkUnrestricted', wire: 'network_unrestricted', area: 'security-panel', touched: true },
  { key: 'agentStatePrivate', wire: 'agent_state_private', area: 'security-panel', touched: true, keepBaseWhenAbsent: true },
  { key: 'artifactLook', wire: 'look', area: 'presentation-panel' },
];
const artifactFieldByKey = Object.fromEntries(ARTIFACT_FIELDS.map(f => [f.key, f]));

// What this save would send, field by field: { field, value } with the
// wire value (the title trimmed, with the untitled fallback).
function artifactChanges(draft, base) {
  const changes = [];
  for (const field of ARTIFACT_FIELDS) {
    const value = draft[field.key];
    let changed, wireValue = value;
    if (field.touched) changed = touchedFields.has(field.key);
    else if (field.key === 'title') {
      wireValue = value.trim() || msg('edit.untitled');
      changed = wireValue !== base.title;
    } else if (field.key === 'body') changed = normalizeBody(value) !== normalizeBody(base.body);
    else if (field.key === 'allowlist') changed = JSON.stringify(value) !== JSON.stringify(base.allowlist);
    else changed = value !== base[field.key];
    if (changed) changes.push({ field, value: wireValue });
  }
  return changes;
}

// The server normalises origins (scheme/host lowercased, default port
// and path dropped, trailing dot stripped): compare allowlists as
// the sets they describe, not by order or spelling.
function normalizeOriginForCompare(s) {
  try {
    const u = new URL(String(s));
    return u.protocol.toLowerCase() + '//' + u.host.toLowerCase().replace(/\.$/, '');
  } catch { return String(s ?? '').trim().toLowerCase(); }
}
// Textareas (and CodeMirror over them) normalise line endings, so a
// source the server holds with CRLF endings is the same source:
// compare bodies with endings normalised, or a save that never
// arrived reads as someone else's change.
function normalizeBody(text) {
  return String(text ?? '').replace(/\r\n?/g, '\n');
}
function sameFieldValue(draftKey, a, b) {
  if (draftKey === 'body') return normalizeBody(a) === normalizeBody(b);
  if (draftKey === 'allowlist') {
    const norm = v => [...new Set((v || []).map(normalizeOriginForCompare))].sort();
    return JSON.stringify(norm(a)) === JSON.stringify(norm(b));
  }
  return JSON.stringify(a) === JSON.stringify(b);
}
// Unsettled PATCHes are owned by the recovery module: it decides each
// sent field against one bounded read and installs landed fields into
// the confirmed snapshot (with source revision, footprint and theme)
// before the next write can fail. The read carries the body only when
// the source is to be decided (or a site check is outstanding).
let lookAppliedByRecovery = false;
const artifactWrites = createWriteRecovery({
  read: async (signal, keys) => {
    const path = '/api/artifacts/' + encodeURIComponent(ID) +
      (keys.includes('body') || pendingSiteCheck ? '/?body=true' : '');
    const resp = await apiFetch(path, { signal });
    if (resp.status === 401) { const e = new Error(msg('editorSession.signedOut')); e.status = 401; throw e; }
    if (!resp.ok) { const e = new Error('unreadable'); e.status = resp.status; throw e; }
    const data = await resp.json().catch(() => null);
    if (!data || typeof data !== 'object') throw new Error('unreadable');
    return data;
  },
  decode: (data, keys) => {
    const values = {};
    for (const key of keys) {
      const field = artifactFieldByKey[key];
      const value = data[field.wire];
      if (value !== undefined) values[key] = field.key === 'artifactLook' ? (value || '') : value;
    }
    return { values };
  },
  adopt: (key, serverValue, { outcome, submitted, raw }) => {
    if (outcome !== 'landed') return;
    const field = artifactFieldByKey[key];
    // A landed touched grant is confirmed: the next ordinary save must
    // not ship it again (and thereby restore a revocation made since
    // the deciding read), unless the owner touched it again meanwhile.
    if (field.touched && artifactDraft()[field.key] === submitted) touchedFields.delete(field.key);
    savedArtifact[field.key] = field.key === 'body' ? normalizeBody(serverValue)
      : Array.isArray(serverValue) ? [...serverValue] : serverValue;
    if (field.key === 'allowlist' && JSON.stringify(allowlist) === JSON.stringify(submitted))
      allowlist = [...serverValue];
    if (field.key === 'body') {
      if (typeof raw.source_revision === 'string')
        document.getElementById('body').dataset.revision = raw.source_revision;
      pendingSourceWarnings = raw.network_warnings || [];
      if (Array.isArray(raw.network_footprint)) installSourceFootprint(raw);
      else pendingSiteCheck = true;
    }
    if (field.key === 'artifactLook' && artifactLook === serverValue && themeChoices) {
      const savedOption = themeChoices.querySelector(`input[value="${serverValue || libraryLook}"]`);
      if (savedOption) {
        applyPageTheme(serverValue || libraryLook, savedOption.dataset);
        document.body.dispatchEvent(new CustomEvent('exhibit:artifact-look-changed'));
        lookAppliedByRecovery = true;
      }
    }
  },
  equals: (key, a, b) => {
    const field = artifactFieldByKey[key];
    return field?.equals ? field.equals(a, b) : sameFieldValue(key, a, b);
  },
});


// The transport-failure sentence names what this save actually
// carried: the title, the permissions, the source, or (several
// things at once, or just the appearance) the owner's changes.
function unreachableForFields(keys) {
  const fields = keys.map(k => artifactFieldByKey[k]).filter(Boolean);
  if (fields.length === 1 && fields[0].key === 'title') return msg('editorSession.unreachableTitle');
  if (fields.length > 0 && fields.every(f => f.area === 'security-panel')) return msg('editorSession.unreachablePermissions');
  if (fields.length === 1 && fields[0].key === 'body') return msg('editorSession.unreachableSource');
  return msg('editorSession.unreachableChanges');
}

function unknownConflictMessage(draftKey) {
  if (draftKey === 'title') return msg('edit.titleChangedElsewhere');
  if (draftKey === 'artifactLook') return msg('edit.lookChangedElsewhere');
  if (draftKey === 'body') return msg('edit.sourceChangedElsewhereYourEditsAre');
  return msg('edit.permissionsChangedElsewhere');
}

// Install the footprint a read returned as the current source
// footprint (the Permissions lists derive from it) and remember it
// for review when it changed: a landed source ends exactly like
// an ordinary source save, without probing rendered markup.
function installSourceFootprint(data) {
  const next = [...data.network_footprint];
  const norm = list => [...new Set(list.map(normalizeOriginForCompare))].sort();
  if (JSON.stringify(norm(sourceFootprint)) !== JSON.stringify(norm(next))) pendingSourceFootprint = [...next];
  sourceFootprint = next;
  renderSecurityPanel();
}

async function save(origin) {
  saveStarter = origin?.starter || null;
  // Areas are captured when this save is submitted, not when it fails:
  // typing elsewhere during the request must not rename the failure.
  const submittedAreas = artifactDirtyAreas();
  if (!document.getElementById('body').value.trim()) return failure(msg("edit.htmlSourceRequired"), 'source-panel');
  // An unsettled PATCH (lost answer, 5xx, 409, or an unreadable success
  // that needed a representation) is decided by one bounded read first;
  // clear answers fall through into the one ordinary save below, computed
  // from what is on screen now against the base that read establishes.
  let reconciled = null;
  if (artifactWrites.hasOutstanding() || pendingSiteCheck) {
    const hadRecords = artifactWrites.hasOutstanding();
    lookAppliedByRecovery = false;
    const result = await artifactWrites.read();
    if (result.reason === 'signed-out') {
      return failure(msg('editorSession.signedOut'), submittedAreas[0] || 'source-panel', undefined, true);
    }
    if (!result.ok && result.reason === 'conflict') {
      return failure(unknownConflictMessage(result.conflictKey), artifactFieldByKey[result.conflictKey].area, undefined, true);
    }
    if (!result.ok) {
      if (!hadRecords) return failure(msg('edit.siteCheckFailed'), 'source-panel', undefined, true);
      return failure(unreachableForFields(result.keys), submittedAreas[0] || 'source-panel', undefined, true);
    }
    reconciled = {
      data: result.raw,
      warnings: result.raw?.network_warnings || [],
      bodyLanded: result.outcomes.get('body') === 'landed',
      landedLook: result.outcomes.get('artifactLook') === 'landed' ? result.values.get('artifactLook') : undefined,
      lookApplied: lookAppliedByRecovery,
    };
    if (pendingSiteCheck && !reconciled.bodyLanded && Array.isArray(result.raw?.network_footprint)) {
      pendingSiteCheck = false;
      installSourceFootprint(result.raw);
      pendingSourceWarnings = result.raw.network_warnings || pendingSourceWarnings;
    }
  }
  const submitted = artifactDraft();
  const submittedPrivacyEdits = agentStatePrivateEdits;
  const base = savedArtifact;
  const changes = artifactChanges(submitted, base);
  const payload = {};
  for (const { field, value } of changes) payload[field.wire] = value;
  if (changes.some(c => c.field.key === 'body'))
    payload.expected_source_revision = document.getElementById('body').dataset.revision;
  // Remember every sent field, against the snapshot it was computed from.
  const recordUnsettled = () => {
    for (const { field, value } of changes) artifactWrites.record(field.key, base[field.key], value);
  };
  if (Object.keys(payload).length === 0) {
    // Nothing left to send (the unsettled save landed, or never did and
    // the draft matches the base, or only the glance/forgotten blocks
    // are outstanding): no empty PATCH — finish through the same
    // success path over what the server is confirmed to hold.
    const data = reconciled
      ? { artifact: reconciled.data, network_warnings: reconciled.warnings }
      : { artifact: { title: savedArtifact.title, network_allowlist: savedArtifact.allowlist, agent_state_private: savedArtifact.agentStatePrivate, source_revision: document.getElementById('body').dataset.revision } };
    return applySavedArtifact(data, payload, submitted, submittedPrivacyEdits, reconciled);
  }
  document.getElementById('scan-result').style.display = 'none';
  document.getElementById('source-network-warnings').hidden = false;
  let resp;
  try {
    resp = await apiFetch('/api/artifacts/' + ID, {
      method: 'PATCH',
      body: JSON.stringify(payload)
    });
  } catch {
    recordUnsettled();
    return failure(unreachableForFields(changes.map(c => c.field.key)), submittedAreas[0] || 'source-panel', undefined, true);
  }
  const parsed = await resp.json?.().catch(() => null);
  const data = parsed || {};
  if (!resp.ok) {
    if (resp.status === 401) {
      return failure(msg('editorSession.signedOut'), submittedAreas[0] || 'source-panel', undefined, true);
    }
    if (isUnsettledStatus(resp.status)) recordUnsettled();
    if (resp.status === 409) {
      // Not clearly refused either: the same unsettled record a lost
      // answer leaves, decided by the next read — so the conflict
      // stands through typing the old text back and through saving
      // another field.
      return failure(msg("edit.sourceChangedElsewhereYourEditsAre"), 'source-panel', undefined, true);
    }
    if (resp.status >= 500) {
      // A server failure may have committed: unsettled, decided by
      // the next read. The server's own error sentence is kept;
      // a bare status text ("Gateway Timeout" and kin) never shows.
      const bareStatus = typeof data.error === 'string' && /^(gateway timeout|service unavailable|bad gateway|internal server error)$/i.test(data.error.trim());
      const serverReason = typeof data.error === 'string' && data.error && data.error !== resp.statusText && !bareStatus ? data.error : null;
      if (serverReason) {
        const area = /origin|site|network|allowlist/.test(serverReason.toLowerCase()) ? 'security-panel' : (submittedAreas[0] || 'source-panel');
        return failure(serverReason, area);
      }
      const message = 'body' in payload ? msg('edit.sourceSaveFailed') : unreachableForFields(changes.map(c => c.field.key));
      return failure(message, submittedAreas[0] || 'source-panel', undefined, true);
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
  // A source save is only confirmed by an answer naming the new
  // revision: a successful status without that representation is
  // unsettled, decided by the next read — never adopted from the
  // submitted draft, which would clear the edit and skip the review.
  if ('body' in payload &&
      (!parsed?.artifact || typeof parsed.artifact !== 'object' || typeof parsed.artifact.source_revision !== 'string')) {
    recordUnsettled();
    return failure(unreachableForFields(changes.map(c => c.field.key)), submittedAreas[0] || 'source-panel', undefined, true);
  }
  return applySavedArtifact(data, payload, submitted, submittedPrivacyEdits, reconciled);
}

// The one success path for an artifact save: a PATCH answer and a
// reconciled lost-save read both land here, so footprint review,
// source-changed refreshes, the artifact-saved event (Home
// read-back), theme application and the document title happen
// identically whichever way the save was confirmed. `reconciled`
// carries what the read decided about the lost save, when there was
// one: a landed source counts as the source change this save makes.
async function applySavedArtifact(data, payload, submitted, submittedPrivacyEdits, reconciled = null) {
  // An answer that cannot be read names no revision; the last one known stays.
  const savedRevision = data.artifact?.source_revision;
  if ('body' in payload && typeof savedRevision === 'string') document.getElementById('body').dataset.revision = savedRevision;
  // The confirmed snapshot adopts the server's representation field by
  // field (the table's keepBaseWhenAbsent fields keep the old base
  // instead): an answer that does not name a field confirms nothing
  // about it, and no submitted overlay is laid over a reconciled read.
  const confirmed = { ...submitted };
  for (const field of ARTIFACT_FIELDS) {
    // The look stays the submitted snapshot: the theme refresh compares
    // it against the picked look to decide whether to adopt the
    // refreshed panel's look, and a landed look was already installed
    // by the recovery read that confirmed it.
    if (field.key === 'artifactLook') continue;
    const value = data.artifact?.[field.wire];
    if (value !== undefined) confirmed[field.key] = Array.isArray(value) ? [...value] : value;
    else if (field.keepBaseWhenAbsent) confirmed[field.key] = savedArtifact[field.key];
  }
  // PATCH overrides blocks only for submitted allow decisions. A queued Forget
  // remains an unsaved operation until its own DELETE succeeds below.
  const savedAllowlist = confirmed.allowlist;
  const savedBlocks = savedArtifact.blocked.filter(origin => !savedAllowlist.includes(origin));
  if (JSON.stringify(allowlist) === JSON.stringify(submitted.allowlist)) allowlist = [...savedAllowlist];
  if (Array.isArray(data.network_footprint) && ('body' in payload || data.footprint_changed)) {
    sourceFootprint = data.network_footprint;
    pendingSiteCheck = false;
  }
  const sourceChanged = !!reconciled?.bodyLanded || ('body' in payload && normalizeBody(submitted.body) !== normalizeBody(savedArtifact.body));
  // A PATCH without a body answers with no warnings and no
  // footprint (the server scans only a submitted source), so only
  // a save that concerned the source may replace the pending
  // warnings — a title-only save must not clear a site review
  // still waiting from an earlier source save.
  const sourceSave = 'body' in payload || !!reconciled?.bodyLanded;
  const savedTitle = confirmed.title;
  // The row shows what the server now holds, which another tab or a save
  // whose answer was lost may have changed, unless the owner touched the row
  // while this save was on its way. An answer that does not say confirms
  // nothing: a touched row stays to be saved.
  const heldPrivate = data.artifact?.agent_state_private;
  const privacyConfirmed = typeof heldPrivate === 'boolean';
  savedArtifact = { ...confirmed, forgotten: [], ...originGroups(savedAllowlist, savedBlocks) };
  if (privacyConfirmed && agentStatePrivateEdits === submittedPrivacyEdits) {
    agentStatePrivate = heldPrivate;
    touchedFields.delete('agentStatePrivate');
    if (agentStateSelect) agentStateSelect.value = String(heldPrivate);
  }
  if (document.getElementById('title').value === submitted.title) document.getElementById('title').value = savedTitle;
  if (typeof TITLE !== 'undefined') TITLE = savedTitle;
  document.title = msg("edit.title", { title: savedTitle });
  const now = artifactDraft();
  for (const field of ARTIFACT_FIELDS) {
    if (field.touched && field.key !== 'agentStatePrivate' && now[field.key] === submitted[field.key])
      touchedFields.delete(field.key);
  }
  if (themeChoices && data.library_look) {
    libraryLook = data.library_look;
    document.getElementById('library-theme-name').textContent = themeName(libraryLook);
  }
  renderPresentationPanel();
  if (themeChoices && ('look' in payload || (reconciled?.landedLook !== undefined && !reconciled?.lookApplied))) {
    const savedLook = ('look' in payload ? submitted.artifactLook : reconciled.landedLook) || libraryLook;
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
  if (sourceSave) pendingSourceWarnings = 'body' in payload ? (data.network_warnings || []) : (reconciled?.warnings || pendingSourceWarnings);
  document.body.dispatchEvent(new CustomEvent('exhibit:network-warnings-changed'));
  // Blocks the user chose to forget, applied after the PATCH so a failed save
  // leaves every decision exactly as it was. A forget that fails is reported
  // rather than swallowed: the row is already gone from the panel, so silence
  // would show an origin as undecided that the next render still suppresses.
  const forgottenFailure = submitted.forgotten.length === 0 ? null : await forgetBlockedOrigins(submitted);
  renderSecurityPanel();
  if (forgottenFailure) return failure(forgottenFailure, 'security-panel', undefined, true);
  if (widgetPanel?.isDirty()) {
    const widgetOutcome = await widgetPanel.save();
    if (widgetOutcome !== true) return { ...widgetOutcome, area: 'widget-panel' };
  }
  if ('agent_state_private' in payload && !privacyConfirmed) {
    // The PATCH saved, but its answer does not say whether the Agents
    // setting changed: the touched row stays dirty (above) and this is
    // the one report, in the session's standalone shape.
    return failure(msg("edit.agentPrivacyUnconfirmed"), 'security-panel', undefined, true);
  }
  if (pendingSiteCheck) {
    // The source saved and is installed, but its site permissions
    // could not be checked: say so instead of hiding the review,
    // and stay dirty until a later Save re-checks.
    return failure(msg('edit.siteCheckFailed'), 'source-panel', undefined, true);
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
  // Union the ticked sites with the allowlist the server holds right
  // now — read just before writing, never with this page's working
  // copy, which another tab may have revoked since. If the read fails
  // nothing is written.
  let current;
  try {
    const read = await apiFetch('/api/artifacts/' + encodeURIComponent(ID));
    const data = read.ok ? await read.json().catch(() => null) : null;
    if (!data || !Array.isArray(data.network_allowlist)) throw new Error('unreadable');
    current = data.network_allowlist;
  } catch {
    say(msg('edit.networkApprovalUnconfirmed'));
    return;
  }
  const merged = Array.from(new Set([...current, ...selected]));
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
  const answer = await r.json?.().catch(() => null);
  const confirmed = Array.isArray(answer?.artifact?.network_allowlist) ? answer.artifact.network_allowlist : merged;
  applySavedAllowlist(previousAllowlist, confirmed);
  savedArtifact.allowlist = [...confirmed];
  Object.assign(savedArtifact, originGroups(confirmed, savedArtifact.blocked));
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
  const removeBtn = document.getElementById('widget-remove');
  const generateBtn = document.getElementById('widget-generate');
  if (!src) return;
  let hasWidget = !!src.value.trim();
  let savedWidget = src.value;

  function refreshPreview() {
    document.body.dispatchEvent(new CustomEvent('exhibit:widget-saved'));
  }

  // Unsettled glance writes share the recovery module: a lost PUT or
  // removal is decided by one bounded GET (a missing widget's 404 is
  // a value, not a failure). Comparisons trim: the server holds the
  // trimmed document, the buffer is as typed.
  const widgetWrites = createWriteRecovery({
    read: async (signal) => {
      const resp = await apiFetch('/api/artifacts/' + encodeURIComponent(ID) + '/widget', { signal });
      if (resp.status === 401) { const e = new Error(msg('editorSession.signedOut')); e.status = 401; throw e; }
      const data = await resp.json().catch(() => null);
      if (resp.status === 404) return data && typeof data === 'object' ? data : { body: '', widget_revision: src.dataset.revision };
      if (!resp.ok) { const e = new Error('unreadable'); e.status = resp.status; throw e; }
      if (!data || typeof data !== 'object') throw new Error('unreadable');
      return data;
    },
    decode: (data) => typeof data?.widget_revision === 'string'
      ? { values: { widget: data.body || '' } } : null,
    adopt: (key, serverValue, { outcome, base, submitted, raw }) => {
      if (typeof raw.widget_revision === 'string') src.dataset.revision = raw.widget_revision;
      if (outcome !== 'landed') return;
      savedWidget = submitted;
      if (submitted === '' && src.value === base) setSource('widget-src', '');
      setHasWidget(!!serverValue.trim());
    },
    equals: (key, a, b) => String(a ?? '').trim() === String(b ?? '').trim(),
  });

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
    // The glance saves only through the shared header Save, so a
    // failure's plain reason returns to the session and the local
    // line stays empty — the header carries the one report.
    const refused = (message, standalone = false) => {
      status.textContent = '';
      return { message, standalone, focus: () => src };
    };
    // An unsettled earlier write is decided by one bounded read first;
    // a landed one simply confirms, with no second PUT.
    if (widgetWrites.hasOutstanding()) {
      const result = await widgetWrites.read();
      if (result.reason === 'signed-out') return refused(msg('editorSession.signedOut'), true);
      if (!result.ok && result.reason === 'conflict') return refused(msg("edit.widgetChangedElsewhereYourEditsAre"));
      if (!result.ok) return refused(msg('editorSession.unreachable'));
      if (src.value === savedWidget) {
        status.textContent = msg("edit.saved");
        setHasWidget(!!savedWidget.trim());
        refreshPreview();
        editorChanged();
        return true;
      }
    }
    const submitted = src.value;
    const body = submitted.trim();
    if (!body) {
      if (!hasWidget) { savedWidget = submitted; return true; }
      return refused(msg("edit.widgetHtmlCannotBeEmptyChoose"));
    }
    status.textContent = msg("edit.saving");
    const recordUnsettled = () => widgetWrites.record('widget', savedWidget, submitted);
    let r;
    try {
      r = await apiFetch('/api/artifacts/' + ID + '/widget', {
        method: 'PUT',
        body: JSON.stringify({body: body, expected_widget_revision: src.dataset.revision})
      });
    } catch {
      recordUnsettled();
      return refused(msg('editorSession.unreachable'));
    }
    const data = await r.json?.().catch(() => null);
    if (r.status === 401) return refused(msg('editorSession.signedOut'), true);
    if (isUnsettledStatus(r.status)) recordUnsettled();
    if (!r.ok) {
      if (r.status === 409) return refused(msg("edit.widgetChangedElsewhereYourEditsAre"));
      return refused(data?.error || msg("edit.saveFailed", { reason: r.statusText }));
    }
    // A success naming no revision confirms nothing: unsettled, to be
    // decided by the next read instead of adopting the submitted text.
    if (!data || typeof data.widget_revision !== 'string') {
      recordUnsettled();
      return refused(msg('editorSession.unreachable'));
    }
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
      widgetWrites.record('widget', savedWidget, '');
      status.textContent = msg('editorSession.unreachable');
      return;
    }
    if (!r.ok) {
      if (isUnsettledStatus(r.status)) widgetWrites.record('widget', savedWidget, '');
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
                widgetWrites.reset();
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
    isDirty: () => src.value !== savedWidget || widgetWrites.isDirty('widget', src.value),
    discard: () => { widgetWrites.reset(); setSource('widget-src', savedWidget); }
  };
})();

// Which settings rows hold the artifact registration's unsaved edits:
// exactly the areas the field table's changes (touched grants
// included), an unsettled write's dirty fields, a pending review or a
// staged forget name, so the index marks one row for one change (and
// the title field itself for a title change).
function artifactDirtyAreas() {
  const draft = artifactDraft();
  const areas = new Set(artifactChanges(draft, savedArtifact).map(c => c.field.area));
  for (const field of ARTIFACT_FIELDS) {
    if (artifactWrites.isDirty(field.key, draft[field.key])) areas.add(field.area);
  }
  if (pendingSourceFootprint.length > 0 || pendingSourceWarnings.length > 0 || pendingSiteCheck) areas.add('source-panel');
  if (draft.forgotten.length > 0 || derivedListsDiffer(draft)) areas.add('security-panel');
  if (widgetPanel?.isDirty()) areas.add('widget-panel');
  return ['title', 'source-panel', 'security-panel', 'presentation-panel', 'widget-panel'].filter(a => areas.has(a));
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
// Source edits report through the same path: undoing a refused
// edit back to the saved source makes the section clean again,
// which withdraws its failure — as a title edit does. (An
// unsettled record keeps the section dirty regardless.)
document.getElementById('body').addEventListener('input', () => { editorChanged(); });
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
