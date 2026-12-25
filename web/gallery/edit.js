/* Artifact edit page script. The inline bootstrap defines TOKEN/ID and
 * the mutable working copies (allowlist, unapproved, blocked, the grant
 * flags, networkUnrestricted, agentStatePrivate) this file edits in
 * memory; nothing hits the API until Save. INITIAL_SOURCE_FOOTPRINT is
 * the saved source's origin scan. */

import { applyPageTheme } from './page-theme.js';
import { formatList, msg } from './messages.js';
import { connectInferenceHost } from './inference-host.js';
import { apiFetch, apiEventSource, artifactJobURLs, readMutationResponse } from './api-module.js';
import { registerEditorSection, editorChanged, clearSaveIssue, editorSaveStatus, lockEditorSave } from './editor-session.js';
import { updateSettingsRow } from './settings-navigation-controller.js';
import { recoverFocus } from './focus-reveal.js';
import { createWriteRecovery } from './unknown-outcome.js';
import { modalFor } from './modal.js';

// CodeMirror islands over the body and widget textareas, mounted
// only once their section shows (CodeMirror measures on mount).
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
  document.body.addEventListener('jigsmith:section-shown', event => {
    if (event.detail?.id === panelID) mount();
  });
  if (document.body.dataset.currentSettingsSection === panelID) mount();
}

// Code must reach the mounted editor too, not just the textarea.
function setSource(textareaID, text) {
  const textarea = document.getElementById(textareaID);
  if (textarea) textarea.value = text;
  editors[textareaID]?.setValue(text);
}

mountEditorWhenOpen('source-panel', 'body');
mountEditorWhenOpen('widget-panel', 'widget-src');


// Security panel: edits mutate working copies only; Save PATCHes.

// Grants can change while this page is open (a preview, Modify or another
// tab), so only a control the owner touched ships. Each touch gets a new
// number: toggling back during a save is still a later decision.
const touchedFields = new Map();
let touches = 0;
function touch(key) { touchedFields.set(key, ++touches); }

let themeChoices = document.getElementById('artifact-themes');
let artifactLook = themeChoices?.dataset.look || '';
let libraryLook = themeChoices?.dataset.libraryLook || 'folio';

function themeName(look) {
  return themeChoices?.querySelector(`input[value="${look}"]`)?.getAttribute('aria-label') || look;
}

function themeJobRunning() {
  const controls = document.getElementById('theme-update-controls');
  const progress = controls?.querySelector('[data-theme-update-target="progress"]');
  if (progress && !progress.hidden) return true;
  return !!controls?.querySelector('[data-theme-update-target="action"]')?.dataset.sessionId;
}

function renderPresentationPanel() {
  const look = artifactLook || libraryLook;
  updateSettingsRow('presentation-panel', { value: themeJobRunning() ? msg('settingsNav.addingThemes')
    : !themeChoices ? msg('settingsNav.notSupported')
    : !artifactLook ? msg('settingsNav.libraryLook', { theme: themeName(libraryLook) })
    : themeName(look) });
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
    document.body.dispatchEvent(new CustomEvent('jigsmith:artifact-look-changed'));
  }
  editorChanged();
});

// The first-use permission switches. AI renders only where it is offered.
const features = [
  { key: 'downloadsApproved', id: 'dl-select', value: downloadsApproved },
  { key: 'clipboardApproved', id: 'clip-select', value: clipboardApproved },
  { key: 'linksApproved', id: 'link-select', value: linksApproved },
  { key: 'cameraApproved', id: 'cam-select', value: cameraApproved },
  { key: 'microphoneApproved', id: 'mic-select', value: microphoneApproved },
  { key: 'geolocationApproved', id: 'geo-select', value: geolocationApproved },
  { key: 'inferenceApproved', id: 'ai-select', value: inferenceApproved },
];
for (const feature of features) {
  const control = document.getElementById(feature.id);
  if (control) control.checked = feature.value;
  control?.addEventListener('change', event => {
    feature.value = event.target.checked;
    touch(feature.key);
    renderSecurityPanel();
  });
}

const agentStateSelect = document.getElementById('agent-state-select');
if (agentStateSelect) agentStateSelect.value = String(agentStatePrivate);
agentStateSelect?.addEventListener('change', function(e) {
  agentStatePrivate = e.target.value === 'true';
  touch('agentStatePrivate');
  renderSecurityPanel();
});
// Show the server's (or the saved) choice in a control nobody is editing.
function showTouchedField(key, value) {
  if (key === 'networkUnrestricted') {
    networkUnrestricted = value;
    renderNetworkMode();
  } else if (key === 'agentStatePrivate') {
    agentStatePrivate = value;
    if (agentStateSelect) agentStateSelect.value = String(value);
  } else {
    const feature = features.find(candidate => candidate.key === key);
    feature.value = value;
    const control = document.getElementById(feature.id);
    if (control) control.checked = value;
  }
}

// "Any site" opens a confirmation dialog first; the select stays
// put until the owner confirms. Narrowing needs none.
const netModeSelect = document.getElementById('net-mode-select');
const netModeHint = document.getElementById('net-mode-hint');
const originDecisions = document.getElementById('origin-decisions');
const netModeDialog = document.getElementById('network-unrestricted-modal');
const netModeModal = netModeDialog && modalFor(netModeDialog);

function setNetworkUnrestricted(value) {
  networkUnrestricted = value;
  touch('networkUnrestricted');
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
  // Hold the visible answer until the dialog says yes.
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

// Forget deletes the block decision (via its own route at Save),
// returning the origin to undecided.
let forgotten = [];
let pendingOriginFocus = null;
originLists.addEventListener('click', function(e) {
  const btn = e.target.closest('button[data-action]');
  if (!btn) return;
  const origin = btn.closest('.allowlist-row').dataset.origin;
  // Remember where focus belonged across the re-render swap.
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
  // Act only once the clicked origin is gone from its peer list.
  if (peers.some(b => b.closest('.allowlist-row')?.dataset.origin === pendingOriginFocus.origin)) return;
  const next = peers[pendingOriginFocus.index] || peers[pendingOriginFocus.index - 1];
  const kind = pendingOriginFocus.kind;
  const origin = pendingOriginFocus.origin;
  const starter = pendingOriginFocus.starter;
  pendingOriginFocus = null;
  const heading = document.getElementById('security-panel-title');
  let target = heading;
  if (kind === 'forget') {
    const row = [...document.querySelectorAll('.allowlist-row')].find(candidate => candidate.dataset.origin === origin);
    target = row?.querySelector('[data-action="allow"]') || heading;
  }
  else if (next) target = next;
  else if (kind === 'remove') target = document.getElementById('al-add-input');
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
  const removed = new Set(previous.filter(origin => !allowlist.includes(origin)));
  const added = allowlist.filter(origin => !previous.includes(origin));
  allowlist = [...new Set([...confirmed.filter(origin => !removed.has(origin)), ...added])];
}

let lastOriginDraft = null;

function renderSecurityPanel() {
  ({blocked, unapproved} = originGroups(allowlist, savedArtifact.blocked, forgotten));
  // The origin lists refresh only when the origin draft itself
  // changed: a capability toggle (camera, downloads, ...) recomputes
  // the summary above without touching either list.
  const originDraft = JSON.stringify({ allowlist, blocked, unapproved, forgotten });
  if (originDraft !== lastOriginDraft) {
    lastOriginDraft = originDraft;
    document.body.dispatchEvent(new CustomEvent('jigsmith:origin-draft-changed'));
  }

  let value;
  let attention = false;
  // Unrestricted beats awaiting sites; privacy leads the value.
  const privatePrefix = agentStatePrivate ? msg('settingsNav.agentDataPrivate') + ' · ' : '';
  if (networkUnrestricted) {
    value = privatePrefix + msg('settingsNav.anySite');
    attention = true;
  } else if (unapproved.length > 0) {
    value = privatePrefix + msg('settingsNav.sitesToReview', { count: unapproved.length });
    attention = true;
  } else {
    const parts = [];
    if (agentStatePrivate) parts.push(msg('settingsNav.agentDataPrivate'));
    if (allowlist.length > 0) parts.push(msg('settingsNav.site', { count: allowlist.length }));
    if (features.some(feature => feature.key === 'inferenceApproved' && feature.value)) parts.push(msg('settingsNav.aiToken'));
    const others = features.filter(feature => feature.key !== 'inferenceApproved' && feature.value).length;
    if (others > 0) parts.push(msg('settingsNav.featureCount', { count: others }));
    value = parts.length ? parts.join(' · ') : msg('settingsNav.asksFirst');
  }
  updateSettingsRow('security-panel', { value, attention });
  editorChanged();
}

let pendingSourceFootprint = [];
let pendingSourceWarnings = [];
// Source saved, site check outstanding: stays dirty until a
// later read returns the footprint.
let pendingSiteCheck = false;
let savedArtifact;

function artifactDraft() {
  return {
    title: document.getElementById('title').value,
    body: document.getElementById('body').value,
    allowlist: [...allowlist], unapproved: [...unapproved], blocked: [...blocked], forgotten: [...forgotten],
    ...Object.fromEntries(features.map(feature => [feature.key, feature.value])),
    networkUnrestricted, agentStatePrivate,
    artifactLook
  };
}

// Dirty is exactly "some area is dirty": the one area calculation
// (changes, unsettled writes, a pending review, staged forgets and
// the widget panel) is the definition, not a second copy of it.
function artifactDirty() {
  return artifactDirtyAreas().length > 0;
}

function derivedListsDiffer(draft) {
  return JSON.stringify(draft.unapproved) !== JSON.stringify(savedArtifact.unapproved) ||
    JSON.stringify(draft.blocked) !== JSON.stringify(savedArtifact.blocked);
}

function discardArtifact() {
  // Discard never writes and never reads (leave dialog only).
  artifactWrites.reset();
  touchedFields.clear();
  const draft = savedArtifact;
  document.getElementById('title').value = draft.title;
  setSource('body', draft.body);
  allowlist = [...draft.allowlist]; unapproved = [...draft.unapproved]; blocked = [...draft.blocked]; forgotten = [...draft.forgotten];
  for (const field of ARTIFACT_FIELDS) if (field.touched) showTouchedField(field.key, draft[field.key]);
  artifactLook = draft.artifactLook || '';
  renderPresentationPanel();
  pendingSourceFootprint = [];
  pendingSourceWarnings = [];
  pendingSiteCheck = false;
  document.getElementById('source-network-warnings').hidden = false;
  document.getElementById('scan-result').style.display = 'none';
  widgetPanel?.discard();
  renderSecurityPanel();
}

// A failure outcome: reason, index area, and where focus lands.
function failure(message, area, focus, standalone = false) {
  return { message, standalone, area, focus: focus || (() => document.getElementById(area + '-title') || document.getElementById('title')) };
}

let saveStarter = null;

// One field table: wire name, index area, touched-only and
// keep-base-when-absent exceptions. Changes, payload, dirty
// areas, recovery and adoption all derive from it.
const ARTIFACT_FIELDS = [
  { key: 'title', wire: 'title', area: 'title', equals: (a, b) => String(a ?? '').trim() === String(b ?? '').trim() },
  { key: 'body', wire: 'body', area: 'source-panel' },
  { key: 'allowlist', wire: 'network_allowlist', area: 'security-panel' },
  { key: 'downloadsApproved', wire: 'downloads_approved', area: 'security-panel', touched: true },
  { key: 'clipboardApproved', wire: 'clipboard_approved', area: 'security-panel', touched: true },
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

// The server normalises origins: compare allowlists as sets.
function normalizeOriginForCompare(s) {
  try {
    const u = new URL(String(s));
    return u.protocol.toLowerCase() + '//' + u.host.toLowerCase().replace(/\.$/, '');
  } catch { return String(s ?? '').trim().toLowerCase(); }
}
// Compare bodies with line endings normalised.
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
// Unsettled PATCHes: one bounded read decides each sent field
// and installs landed fields before the next write.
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
    // A landed touched grant is confirmed unless retouched meanwhile.
    if (field.touched && artifactDraft()[field.key] === submitted) touchedFields.delete(field.key);
    savedArtifact[field.key] = field.key === 'body' ? normalizeBody(serverValue)
      : Array.isArray(serverValue) ? [...serverValue] : serverValue;
    if (field.key === 'allowlist') {
      if (JSON.stringify(allowlist) === JSON.stringify(submitted)) allowlist = [...serverValue];
      confirmAllowlist(serverValue);
      renderSecurityPanel();
    }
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
        document.body.dispatchEvent(new CustomEvent('jigsmith:artifact-look-changed'));
        lookAppliedByRecovery = true;
      }
    }
  },
  equals: (key, a, b) => {
    const field = artifactFieldByKey[key];
    return field?.equals ? field.equals(a, b) : sameFieldValue(key, a, b);
  },
});


// The transport sentence names what this save carried.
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

// A landed source ends like an ordinary one: footprint installed,
// review remembered when it changed.
function installSourceFootprint(data) {
  const next = [...data.network_footprint];
  const norm = list => [...new Set(list.map(normalizeOriginForCompare))].sort();
  if (JSON.stringify(norm(sourceFootprint)) !== JSON.stringify(norm(next))) pendingSourceFootprint = [...next];
  sourceFootprint = next;
  renderSecurityPanel();
}

async function save(origin) {
  saveStarter = origin?.starter || null;
  const submittedAreas = artifactDirtyAreas();
  if (!document.getElementById('body').value.trim()) return failure(msg("edit.htmlSourceRequired"), 'source-panel');
  // An unsettled PATCH is decided by one bounded read first, then
  // carried on as one ordinary save of what is on screen now.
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
  if (!submitted.body.trim()) return failure(msg("edit.htmlSourceRequired"), 'source-panel');
  const submittedTouches = new Map(touchedFields);
  const base = savedArtifact;
  const changes = artifactChanges(submitted, base);
  const payload = {};
  for (const { field, value } of changes) payload[field.wire] = value;
  if (changes.some(c => c.field.key === 'body' || c.field.area === 'security-panel'))
    payload.expected_source_revision = document.getElementById('body').dataset.revision;
  const recordUnsettled = () => {
    for (const { field, value } of changes) artifactWrites.record(field.key, base[field.key], value);
  };
  if (Object.keys(payload).length === 0) {
    // Nothing left to send: finish through the same success path.
    const data = reconciled
      ? { artifact: reconciled.data, network_warnings: reconciled.warnings }
      : { artifact: { title: savedArtifact.title, network_allowlist: savedArtifact.allowlist, agent_state_private: savedArtifact.agentStatePrivate, source_revision: document.getElementById('body').dataset.revision } };
    return applySavedArtifact(data, payload, submitted, submittedTouches, reconciled);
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
  // An ok status naming no artifact (or, for a source save, no
  // source revision) is unreadable: unsettled, decided by the next read.
  // A permission PATCH is confirmed only when the answer carries every
  // submitted permission field with the right type: a missing field
  // would otherwise read as the submitted value, which nobody confirmed.
  const permissionFields = ARTIFACT_FIELDS.filter(field => field.area === 'security-panel' && field.wire in payload);
  const confirmedPermissions = artifact => permissionFields.every(field =>
    field.key === 'allowlist' ? Array.isArray(artifact[field.wire]) : typeof artifact[field.wire] === 'boolean');
  const classified = await readMutationResponse(resp, data =>
    data && typeof data === 'object' && data.artifact && typeof data.artifact === 'object' &&
    confirmedPermissions(data.artifact) &&
    (!('body' in payload) || typeof data.artifact.source_revision === 'string'));
  const area = 'network_allowlist' in payload ? 'security-panel' : (submittedAreas[0] || 'source-panel');
  if (classified.kind === 'unreadable') {
    recordUnsettled();
    return failure(unreachableForFields(changes.map(c => c.field.key)), submittedAreas[0] || 'source-panel', undefined, true);
  }
  if (classified.kind === 'signed-out') {
    return failure(msg('editorSession.signedOut'), submittedAreas[0] || 'source-panel', undefined, true);
  }
  if (classified.kind === 'unsettled') {
    recordUnsettled();
    if (resp.status === 409) {
      // A permissions-only save (no source edit on screen) stays in
      // Permissions with its own reload instruction; a save carrying
      // the owner's source edits keeps the copy-your-edits message.
      if (!('body' in payload) && permissionFields.length > 0)
        return failure(msg('edit.permissionsSourceChanged'), 'security-panel', undefined, true);
      return failure(msg("edit.sourceChangedElsewhereYourEditsAre"), 'source-panel', undefined, true);
    }
    if (classified.reason) return failure(classified.reason, area);
    const message = 'body' in payload ? msg('edit.sourceSaveFailed') : unreachableForFields(changes.map(c => c.field.key));
    return failure(message, submittedAreas[0] || 'source-panel', undefined, true);
  }
  if (classified.kind === 'refused') {
    // The session wraps the reason; the area follows the payload.
    return failure(classified.reason || resp.statusText, area);
  }
  return applySavedArtifact(classified.data, payload, submitted, submittedTouches, reconciled);
}

// The one success path: PATCH answers and reconciled reads
// land here identically (review, theme, title, events).
async function applySavedArtifact(data, payload, submitted, submittedTouches, reconciled = null) {
  const savedRevision = data.artifact?.source_revision;
  if ('body' in payload && typeof savedRevision === 'string') document.getElementById('body').dataset.revision = savedRevision;
  // The confirmed snapshot adopts field by field; a field the
  // answer omits confirms nothing (keepBaseWhenAbsent excepted).
  const confirmed = { ...submitted };
  for (const field of ARTIFACT_FIELDS) {
    // The look stays the submitted snapshot (see theme refresh).
    if (field.key === 'artifactLook') continue;
    const value = data.artifact?.[field.wire];
    if (value !== undefined) confirmed[field.key] = Array.isArray(value) ? [...value] : value;
    else if (field.keepBaseWhenAbsent) confirmed[field.key] = savedArtifact[field.key];
  }
  const savedAllowlist = confirmed.allowlist;
  const savedBlocks = savedArtifact.blocked.filter(origin => !savedAllowlist.includes(origin));
  if (JSON.stringify(allowlist) === JSON.stringify(submitted.allowlist)) allowlist = [...savedAllowlist];
  else if (!('network_allowlist' in payload)) applySavedAllowlist(submitted.allowlist, savedAllowlist);
  if (Array.isArray(data.network_footprint) && ('body' in payload || data.footprint_changed)) {
    sourceFootprint = data.network_footprint;
    pendingSiteCheck = false;
  }
  const sourceChanged = !!reconciled?.bodyLanded || ('body' in payload && normalizeBody(submitted.body) !== normalizeBody(savedArtifact.body));
  // Only a source save may replace the pending warnings.
  const sourceSave = 'body' in payload || !!reconciled?.bodyLanded;
  const savedTitle = confirmed.title;
  savedArtifact = { ...confirmed, forgotten: [], ...originGroups(savedAllowlist, savedBlocks) };
  // Every permission not edited since this save began shows what the
  // server holds; submitted ones were confirmed by the answer itself.
  for (const { key, touched } of ARTIFACT_FIELDS) {
    if (!touched || touchedFields.get(key) !== submittedTouches.get(key)) continue;
    touchedFields.delete(key);
    showTouchedField(key, confirmed[key]);
  }
  if (document.getElementById('title').value === submitted.title) document.getElementById('title').value = savedTitle;
  if (typeof TITLE !== 'undefined') TITLE = savedTitle;
  document.title = msg("edit.title", { title: savedTitle });
  if (themeChoices && data.library_look) {
    libraryLook = data.library_look;
    document.getElementById('library-theme-name').textContent = themeName(libraryLook);
  }
  renderPresentationPanel();
  if (themeChoices && ('look' in payload || (reconciled?.landedLook !== undefined && !reconciled?.lookApplied))) {
    const savedLook = ('look' in payload ? submitted.artifactLook : reconciled.landedLook) || libraryLook;
    const savedOption = themeChoices.querySelector(`input[value="${savedLook}"]`);
    if (savedOption) applyPageTheme(savedLook, savedOption.dataset);
    document.body.dispatchEvent(new CustomEvent('jigsmith:artifact-look-changed'));
  }
  if (sourceChanged || ('look' in payload && pendingThemeRefresh)) {
    // Replace the in-flight panel so a change in source compatibility is
    // still reflected, using the newly saved theme.
    pendingThemeRefresh = null;
    document.body.dispatchEvent(new CustomEvent('jigsmith:source-changed'));
  }
  document.body.dispatchEvent(new CustomEvent('jigsmith:artifact-saved'));
  if (data.footprint_changed) pendingSourceFootprint = data.network_footprint || [];
  if (sourceSave) pendingSourceWarnings = 'body' in payload ? (data.network_warnings || []) : (reconciled?.warnings || pendingSourceWarnings);
  document.body.dispatchEvent(new CustomEvent('jigsmith:network-warnings-changed'));
  // Forgotten blocks are deleted after the PATCH; a failure is
  // reported, never swallowed.
  const forgottenFailure = submitted.forgotten.length === 0 ? null : await forgetBlockedOrigins(submitted);
  renderSecurityPanel();
  if (forgottenFailure) return failure(forgottenFailure, 'security-panel', undefined, true);
  if (widgetPanel?.isDirty()) {
    const widgetOutcome = await widgetPanel.save();
    if (widgetOutcome !== true) return { ...widgetOutcome, area: 'widget-panel' };
  }
  if (pendingSiteCheck) {
    // Source installed, site check outstanding: say so, stay dirty.
    return failure(msg('edit.siteCheckFailed'), 'source-panel', undefined, true);
  }
  // A changed footprint re-runs the explicit-approval review.
  if (pendingSourceFootprint.length > 0 || pendingSourceWarnings.length > 0) {
    showApproval();
    editorChanged();
    return { pending: true, kind: 'review', message: msg('editorSession.reviewNetwork'), area: 'source-panel', focus: () => document.querySelector('[data-network-review-heading]') };
  }
  finishEdit();
  return true;
}

// Delete forgotten blocks; stop at the first failure.
async function forgetBlockedOrigins(submitted) {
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
  // The previous review was of older source: gone before this one arrives.
  scanDiv.replaceChildren();
  scanDiv.style.display = 'block';
  document.body.dispatchEvent(new CustomEvent('jigsmith:network-approval-changed'));
  // The shared session opens this section and focuses the review; this
  // path is also reached from a plain Save, whose outcome carries both.
}

// Reveal the review heading only for the save that started it.
document.getElementById('scan-result')?.addEventListener('htmx:after:swap', function() {
  if (document.querySelector?.('dialog[open]')) return;
  recoverFocus(this.querySelector('[data-network-review-heading]'), null, saveStarter);
});

// Approves the ticked sites for the source revision on screen at the press.
// The page is frozen until the answer, so no newer source, review or
// Permissions edit can appear under the decision being sent.
async function approveOrigins(event) {
  if (editorSaveStatus().saving) return;
  const starter = event?.currentTarget ?? document.activeElement;
  const selected = Array.from(document.querySelectorAll('.al-origin:checked')).map(c => c.value);
  const status = document.getElementById('network-approval-status');
  if (status) status.textContent = '';
  const unfreeze = lockEditorSave({ freeze: msg('edit.applying') });
  let problem;
  try {
    problem = await sendApproval(selected, document.getElementById('body').dataset.revision);
  } finally {
    unfreeze();
  }
  if (!problem) {
    finishEdit(true, starter);
    return;
  }
  if (status) status.textContent = problem;
  recoverFocus(starter, null, starter, status);
}

// Returns what went wrong, or null once the server confirmed the sites.
async function sendApproval(selected, reviewedRevision) {
  const current = await readAllowlist();
  if (!current) return msg('edit.networkApprovalUnconfirmed');
  rebaseOnServerAllowlist(current);
  const merged = [...new Set([...current.filter(origin => !withdrawnOrigins.has(origin)), ...selected])];
  const result = await patchAllowlist(merged, reviewedRevision);
  if (result.kind === 'unconfirmed') {
    // An unanswered approval is an unsettled allowlist write like any
    // other: the next Save reads first, then sends the draft —
    // removing a landed site again, granting nothing if it never came.
    artifactWrites.record('allowlist', current, merged);
  }
  if (result.kind !== 'ok') return result.message;
  withdrawnOrigins.clear();
  allowlist = [...new Set([...allowlist, ...selected])];
  adoptServerAllowlist(result.allowlist);
  return null;
}

// The server's allowlist now, or null when it cannot be read.
async function readAllowlist() {
  try {
    const response = await apiFetch('/api/artifacts/' + encodeURIComponent(ID));
    const data = response.ok ? await response.json() : null;
    return Array.isArray(data?.network_allowlist) ? data.network_allowlist : null;
  } catch {
    return null;
  }
}

async function patchAllowlist(origins, sourceRevision) {
  const unconfirmed = { kind: 'unconfirmed', message: msg('edit.networkApprovalUnconfirmed') };
  let response;
  try {
    response = await apiFetch('/api/artifacts/' + ID, {
      method: 'PATCH',
      body: JSON.stringify({ network_allowlist: origins, expected_source_revision: sourceRevision })
    });
  } catch {
    return unconfirmed;
  }
  const { kind, data, reason } = await readMutationResponse(response, data => Array.isArray(data?.artifact?.network_allowlist));
  if (kind === 'ok') return { kind, allowlist: data.artifact.network_allowlist };
  if (kind === 'signed-out') return { kind, message: msg('editorSession.signedOut') };
  if (kind === 'refused') return { kind, message: reason || msg("edit.couldnTUpdateAllowedSites") };
  if (response.status === 409) return { kind: 'conflict', message: msg('edit.sourceChangedElsewhereYourEditsAre') };
  return unconfirmed;
}

// Installs a list the server just confirmed; unsaved additions and
// removals on screen stay unsaved edits against it.
function adoptServerAllowlist(confirmed) {
  applySavedAllowlist(savedArtifact.allowlist, confirmed);
  confirmAllowlist(confirmed);
  renderSecurityPanel();
}

// Allowing a site replaces its block, so the groups follow the list.
function confirmAllowlist(confirmed) {
  savedArtifact.allowlist = [...confirmed];
  Object.assign(savedArtifact, originGroups(confirmed, savedArtifact.blocked));
}

// Sites an unconfirmed write may have allowed that the draft does not
// hold: nobody has decided to keep them, however many attempts it takes.
let withdrawnOrigins = new Set();

function rebaseOnServerAllowlist(current) {
  const earlier = artifactWrites.take('allowlist');
  const submitted = (earlier?.submitted ?? []).filter(origin => !earlier.base.includes(origin));
  const stillAllowed = [...withdrawnOrigins].filter(origin => savedArtifact.allowlist.includes(origin));
  withdrawnOrigins = new Set([...submitted, ...stillAllowed].filter(origin => !allowlist.includes(origin)));
  adoptServerAllowlist(current);
  allowlist = allowlist.filter(origin => !withdrawnOrigins.has(origin));
  renderSecurityPanel();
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
  // Beside the button only: the server's error wording, never raw JSON.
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
  document.body.dispatchEvent(new CustomEvent('jigsmith:editor-exit'));
  window.location.href = '/';
}

// Gallery widget panel: shared Save waits for its save.
const widgetPanel = (function() {
  const src = document.getElementById('widget-src');
  const status = document.getElementById('widget-status');
  const removeBtn = document.getElementById('widget-remove');
  const generateBtn = document.getElementById('widget-generate');
  if (!src) return;
  let hasWidget = !!src.value.trim();
  let savedWidget = src.value;
  let discardedDraft = null; // buffer an unanswered Restore default gave up

  function refreshPreview() {
    document.body.dispatchEvent(new CustomEvent('jigsmith:widget-saved'));
  }

  // Unsettled glance writes share the recovery module; a missing
  // widget's 404 is a value, not a failure. Comparisons trim.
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
    adopt: (key, serverValue, { outcome, submitted, raw }) => {
      if (typeof raw.widget_revision === 'string') src.dataset.revision = raw.widget_revision;
      if (outcome !== 'landed') return;
      savedWidget = submitted;
      // A landed removal clears only the buffer it confirmed discarding;
      // text typed after that confirmation stays as a draft.
      if (submitted === '' && src.value === discardedDraft) setSource('widget-src', '');
      setHasWidget(!!serverValue.trim());
    },
    equals: (key, a, b) => String(a ?? '').trim() === String(b ?? '').trim(),
  });

  function setHasWidget(has) {
    hasWidget = has;
    updateSettingsRow('widget-panel', { value: has ? msg('settingsNav.custom') : msg('settingsNav.defaultGlance') });
    const label = document.getElementById('widget-generate-label');
    if (label) label.textContent = has ? msg("edit.regenerate") : msg("edit.generateWidget");
  }

  async function saveWidget() {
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
    const classified = await readMutationResponse(r, data => typeof data?.widget_revision === 'string');
    if (classified.kind === 'signed-out') return refused(msg('editorSession.signedOut'), true);
    if (classified.kind === 'unreadable') {
      recordUnsettled();
      return refused(msg('editorSession.unreachable'));
    }
    if (classified.kind === 'unsettled') {
      recordUnsettled();
      if (r.status === 409) return refused(msg("edit.widgetChangedElsewhereYourEditsAre"));
      return refused(classified.reason || msg('editorSession.unreachable'));
    }
    if (classified.kind === 'refused') return refused(classified.reason || msg('editorSession.unreachable'));
    const data = classified.data;
    src.dataset.revision = data.widget_revision;
    savedWidget = submitted;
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
    const submitted = src.value;
    const recordUnsettled = () => {
      discardedDraft = submitted;
      widgetWrites.record('widget', savedWidget, '');
      editorChanged();
    };
    status.textContent = msg("edit.removing");
    let r;
    try {
      r = await apiFetch('/api/artifacts/' + ID + '/widget', {
        method: 'DELETE',
        headers: { 'If-Match': src.dataset.revision }
      });
    } catch {
      recordUnsettled();
      status.textContent = msg('editorSession.unreachable');
      return;
    }
    const classified = await readMutationResponse(r);
    if (classified.kind === 'signed-out') {
      status.textContent = msg('editorSession.signedOut');
      return;
    }
    if (classified.kind === 'unsettled') {
      recordUnsettled();
      status.textContent = r.status === 409
        ? msg("edit.widgetChangedElsewhereYourEditsAre")
        : classified.reason || msg('editorSession.unreachable');
      return;
    }
    if (classified.kind === 'refused') {
      status.textContent = classified.reason || msg('editorSession.unreachable');
      return;
    }
    widgetWrites.reset();
    src.dataset.revision = r.headers.get('X-Widget-Revision');
    if (src.value === submitted) setSource('widget-src', '');
    savedWidget = '';
    status.textContent = msg("edit.removed");
    setHasWidget(false);
    refreshPreview();
    editorChanged();
  });

  // Generate with the agent: progress over the session SSE stream.
  if (generateBtn && !generateBtn.disabled) {
    const GENERATE_TIMEOUT_MS = 180000;

    generateBtn.addEventListener('click', async function() {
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

          if (ev.type === 'jigsmith_widget_saved') {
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
          if (ev.type === 'jigsmith_guard_blocked') {
            finish(ev.message || msg("edit.theAgentFinishedWithoutSavingA"));
            return;
          }
          // The turn ended without a widget: the model declined, errored, or
          // ran out of room. Say so rather than leaving the button spinning.
          if (ev.type === 'jigsmith_session_closed') {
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

// Dirty areas derive from the field table, unsettled writes,
// a pending review, staged forgets and the widget panel.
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
document.querySelector('[data-delete-artifact]')?.addEventListener('click', deleteArtifact);
const titleField = document.getElementById('title');
function autosizeTitle() {
  // A long title stays readable: the field grows with its lines instead
  // of scrolling a single line sideways.
  titleField.style.height = 'auto';
  // scrollHeight stops at the padding; the height includes the border too.
  titleField.style.height = titleField.scrollHeight + titleField.offsetHeight - titleField.clientHeight + 'px';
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
document.body.addEventListener('jigsmith:settings-index-shown', autosizeTitle);
if (typeof globalThis.requestAnimationFrame === 'function') globalThis.requestAnimationFrame(autosizeTitle);
autosizeTitle();
// There is no footer status line any more: the header carries the one
// Save report, and each section keeps its own line beside its controls.
// Existing approval controls are rendered by the legacy footprint panel.
Object.assign(window, {approveOrigins, finishEdit});

connectInferenceHost({ artifactId: () => ID, title: () => null });
