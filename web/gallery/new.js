import { formatNumber, locale, msg, msgFragment } from './messages.js';
import { apiFetch } from './api-module.js';
import { storeBuildBrief } from './modify-build.js';

/* Add-artifact (ingest) page script. Served from the app origin at
 * /assets/gallery/new.js. The page's inline bootstrap <script> defines the
 * per-request global this file reads before it loads:
 *   TOKEN / READ_ONLY - this visitor's API credential, decided server-side
 *                       per request (av-5imk); spent via api.js's apiFetch
 *
 * This is the ingest half of what used to be the gallery index script
 * (av-qo0j); the library page kept search, tags and modals. Ingest behavior is
 * unchanged: persist first (network-inert), surface the scanned footprint for
 * explicit approval, then PATCH the approved allowlist.
 *
 * nw-d1dd added a third mode, agent, and made it the one the page opens on.
 * It shares the tile switch and nothing else: it creates a placeholder artifact
 * and hands a brief to that artifact's own page (Exh-xj41, build agent into
 * Modify), so it has its own panel, its own footer and its own submit.
 */

let currentMode = 'agent';
window.pendingIngestArtifactId = '';
let ingestPending = false;
let buildPending = false;
let buildAvailable = true;
let createdArtifactId = '';
let ingestComplete = false;
let buildComplete = false;

// The CodeMirror island mounts the first time Paste HTML is selected, not at
// load. The page no longer opens on paste, and an editor mounted inside a
// display:none wrapper measures itself as zero-height and stays that way until
// something forces a remeasure. The editor keeps textarea.value in sync, so
// ingest() below still reads the field — and if the bundle failed to load, the
// plain textarea still works.
let sourceEditor;
function mountEditor() {
  if (sourceEditor || !window.ArtifactEditor) return;
  sourceEditor = ArtifactEditor.mount(document.getElementById('body'));
}

// The route tiles are the page's mode switch: which panel is on screen and,
// for the two ingest modes, what that panel asks for.
function setMode(mode) {
  if (ingestPending || buildPending || createdArtifactId) return;
  clearFeedback();
  currentMode = mode;
  document.querySelectorAll('.route[data-mode]').forEach(function(tile) {
    const on = tile.dataset.mode === mode;
    tile.classList.toggle('is-selected', on);
    tile.setAttribute('aria-pressed', on ? 'true' : 'false');
    if (on) document.getElementById('route-description').textContent = tile.querySelector('.route-note').textContent;
  });
  const ingesting = mode !== 'agent';
  document.getElementById('agent-panel').hidden = ingesting;
  document.getElementById('ingest-panel').hidden = !ingesting;
  // Hide the field *wrappers*, not the controls: the mounted CodeMirror sets
  // .cm-editor{display:flex!important} on itself and would win against an
  // inline display:none of its own.
  document.getElementById('source-field').hidden = mode !== 'paste';
  document.getElementById('url-field').hidden = mode !== 'url';
  // Snapshot is URL-only and must stay that way: the API rejects `snapshot`
  // without a `url` (400 "snapshot requires a source url") because the
  // vendorer needs an absolute http(s) base to resolve references against.
  // Hiding the control here is the visible half of that rule; ingest() reads
  // the checkbox only on the url branch, so paste mode cannot send it at all.
  document.getElementById('snapshot-row').hidden = mode !== 'url';
  if (mode === 'paste') mountEditor();
}

// --- Build with agent ------------------------------------------------------
// Build with agent creates the artifact first, then hands its brief to that
// artifact's own page. Creating first is what gives a build a durable page: a
// visible v1, quota usage and the ordinary Edit/Delete recovery exist before
// the first turn, so a refusal, a question or a failure has somewhere to show
// up (Exh-xj41).
//
// The brief crosses in tab-local storage rather than in the HTML or the URL.
// These are the person's own words about what they are building, and a URL is
// copied into this server's request log, the operator's proxy access log and
// the browser's history — the same reasoning that keeps the SSE credential out
// of a URL (av-rgp1), applied to content instead of a secret. Same origin, same
// tab, and the artifact page removes the record before it submits, so a reload
// cannot send the same brief twice.
const BUILD_URL_FLAGS = '?modify=1&build=1';
const BUILD_STORAGE_PROBE_KEY = 'jigsmith:modify-build-probe';

// The artifact a build starts from. It is deliberately fixed and
// self-contained: it carries no part of the brief, it says plainly what it is
// waiting for, and the host reports the progress, any setup step and any
// failure on the artifact's page around it. The first build replaces it.
const BUILD_PLACEHOLDER_BODY = [
  '<!DOCTYPE html>',
  '<html lang="' + esc(locale()) + '">',
  '<head>',
  '<meta charset="utf-8">',
  '<meta name="viewport" content="width=device-width,initial-scale=1">',
  '<title>' + esc(msg("new.placeholderTitle")) + '</title>',
  '<style>',
  'html{color-scheme:light dark}',
  'body{margin:0;min-height:100vh;display:grid;place-items:center;padding:24px;background:Canvas;color:CanvasText;font:16px/1.6 system-ui,sans-serif}',
  'main{max-width:34em}',
  'h1{margin:0 0 8px;font-size:1.25rem}',
  'p{margin:0;color:GrayText}',
  '</style>',
  '</head>',
  '<body>',
  '<main>',
  '<h1>' + esc(msg("new.placeholderHeading")) + '</h1>',
  '<p>' + esc(msg("new.placeholderDescription")) + '</p>',
  '</main>',
  '</body>',
  '</html>',
  ''
].join('\n');

// Build with agent is the form's submit handler, so the browser has already
// enforced `required` on the description by the time it runs; the check below
// is what a submit triggered any other way falls back on.
async function startBuild(event) {
  if (event) event.preventDefault();
  if (buildPending || !buildAvailable || createdArtifactId) return;
  clearFeedback();
  const titleField = document.getElementById('agent-title');
  const descriptionField = document.getElementById('agent-description');
  const title = titleField.value.trim();
  const description = descriptionField.value.trim();
  if (!description) { showFieldError(descriptionField, msg("new.describeWhatYouWantTheArtifact")); return; }

  // Asked before anything is created: a brief that cannot be stored would leave
  // an artifact nothing can build, so the check belongs before the POST rather
  // than after it.
  if (!buildStorageWorks()) {
    showBuildError(msg("new.thisBrowserIsBlockingTheStorage"));
    return;
  }

  setBuildStatus(msg("new.creatingYourArtifact"), false);
  lockBuild(true);
  try {
    let resp;
    try {
      resp = await apiFetch('/api/artifacts', {
        method: 'POST',
        body: JSON.stringify({ title: title || msg("new.untitledArtifact"), body: BUILD_PLACEHOLDER_BODY })
      });
    } catch (err) {
      // Offline, DNS, a dropped connection: the artifact may or may not exist.
      // Never create a second one on a guess.
      showBuildError(msg("new.couldnTReachTheServerSo"));
      return;
    }
    if (!resp.ok) {
      // A refusal is definite — nothing was created — so the brief stays where
      // it is and the form stays usable.
      showBuildError(msg("new.createFailed", { reason: await errorMessage(resp) }));
      return;
    }
    const id = await createdId(resp);
    if (!id) {
      showBuildError(msg("new.theArtifactWasCreatedButThe"));
      return;
    }
    // The artifact exists now: one id, one page, and no second create whatever
    // happens to the hand-off below.
    createdArtifactId = id;
    try {
      storeBuildBrief({ artifactId: id, title, description });
    } catch (err) {
      // The artifact is saved but the brief did not travel with it. Keep the
      // brief on screen and offer the artifact — never a second create.
      showBuildRecovery(id);
      return;
    }
    setBuildStatus(msg("new.openingYourArtifact"), false);
    buildComplete = true;
    location.href = '/artifacts/' + encodeURIComponent(id) + BUILD_URL_FLAGS;
  } finally {
    lockBuild(false);
  }
}

// The id of the artifact a create response names, or '' when the body does not
// carry one. The API answers {artifact: {id, …}}; anything else is unreadable,
// not a reason to try again.
async function createdId(resp) {
  try {
    const data = await resp.json();
    return data && data.artifact && data.artifact.id ? String(data.artifact.id) : '';
  } catch (err) {
    return '';
  }
}

// A write/remove pair, because that is the whole question: this browser either
// lets this tab keep a short record across a same-tab navigation or it does not.
function buildStorageWorks() {
  try {
    sessionStorage.setItem(BUILD_STORAGE_PROBE_KEY, '1');
    sessionStorage.removeItem(BUILD_STORAGE_PROBE_KEY);
    return true;
  } catch (err) {
    return false;
  }
}

// A brief that is on its way, or one that has nowhere to go, is locked — but not
// the same way. While the create is in flight the fields are disabled. Once the
// artifact exists and the hand-off did not land, the brief on screen is the thing
// to copy, and a disabled field cannot be selected or copied in some browsers: so
// the fields there are read-only instead (Exh-xj41).
function lockBuild(pending) {
  buildPending = pending;
  const panel = document.getElementById('agent-panel');
  panel.setAttribute('aria-busy', String(pending));
  const created = Boolean(createdArtifactId);
  for (const field of panel.querySelectorAll('.ingest-field input,.ingest-field textarea')) {
    field.disabled = pending;
    field.readOnly = created;
  }
  for (const button of panel.querySelectorAll('.ingest-foot button')) {
    button.disabled = pending || created || (button.type === 'submit' && !buildAvailable);
  }
}

function setBuildStatus(text, error) {
  const status = document.getElementById('agent-status');
  status.classList.toggle('is-error', Boolean(error));
  status.textContent = text;
}

function showBuildError(message) {
  setBuildStatus(message, true);
}

// Created, but the hand-off did not land: the brief is still in the form, so
// say so and open the new artifact for the person to paste it into.
function showBuildRecovery(id) {
  const status = document.getElementById('agent-status');
  status.classList.remove('is-error');
  const link = document.createElement('a');
  link.href = '/artifacts/' + encodeURIComponent(id) + '?modify=1';
  link.textContent = msg('new.openItInModify');
  status.replaceChildren(msgFragment('new.buildRecovery', { link }));
}

// A server with no agent can still take pasted HTML and page URLs, so only
// Build is turned off — with a reason on screen, because a disabled button that
// explains nothing reads as a broken page. The page's view says which server
// this is; anything but "false" is an agent-capable server.
function applyAgentAvailability() {
  const panel = document.getElementById('agent-panel');
  if (panel.dataset.agentAvailable !== 'false') return;
  buildAvailable = false;
  for (const field of panel.querySelectorAll('.ingest-field input,.ingest-field textarea,.ingest-foot button')) {
    if (field.type === 'submit') { field.disabled = true; field.setAttribute('aria-disabled', 'true'); }
  }
  showBuildError(msg("new.buildingWithTheAgentIsNot"));
}

document.getElementById('agent-panel').addEventListener('submit', startBuild);
applyAgentAvailability();

// errorMessage extracts something readable from a failed response, whatever
// shape it came in. JSON {error: …} is preferred; the API's http.Error path
// sends plain text; and a body that is empty or unreadable falls back to the
// status line, which at least names what happened.
async function errorMessage(resp) {
  let text = '';
  try {
    text = (await resp.text()).trim();
  } catch (err) {
    return resp.statusText || ('HTTP ' + resp.status);
  }
  if (text.startsWith('{')) {
    try {
      const parsed = JSON.parse(text);
      if (parsed.error) return parsed.error;
    } catch (err) { /* not JSON after all; fall through to the text */ }
  }
  return text || resp.statusText || ('HTTP ' + resp.status);
}

function showFieldError(field, message) {
  const error = document.getElementById(field.id + '-error');
  error.textContent = message;
  error.hidden = false;
  field.setAttribute('aria-invalid', 'true');
  if (field.id === 'body' && sourceEditor) {
    sourceEditor.setInvalid(true);
    sourceEditor.focus();
  } else field.focus();
}

function clearFeedback() {
  for (const field of document.querySelectorAll('[aria-invalid]')) field.removeAttribute('aria-invalid');
  sourceEditor?.setInvalid(false);
  for (const error of document.querySelectorAll('.field-error')) error.hidden = true;
  for (const id of ['status', 'agent-status']) {
    const status = document.getElementById(id);
    status.textContent = '';
    status.classList.remove('is-error');
  }
}

function showIngestError(message) {
  const status = document.getElementById('status');
  status.textContent = message;
  status.classList.add('is-error');
}

function lockIngest(pending) {
  ingestPending = pending;
  const panel = document.getElementById('ingest-panel');
  panel.setAttribute('aria-busy', String(pending));
  for (const field of panel.querySelectorAll('.ingest-field input,.ingest-field textarea,#snapshot-toggle')) field.disabled = pending || !!createdArtifactId;
  sourceEditor?.setReadOnly(pending || !!createdArtifactId);
  for (const control of panel.querySelectorAll('#network-approval button,#network-approval input')) control.disabled = pending;
  for (const control of document.querySelectorAll('.route, #ingest-panel .ingest-foot button')) control.disabled = pending || !!createdArtifactId;
}

async function ingest() {
  if (ingestPending || createdArtifactId) return;
  clearFeedback();
  const title = document.getElementById('title').value.trim();
  const status = document.getElementById('status');
  const scanDiv = document.getElementById('scan-result');
  scanDiv.style.display = 'none';

  let payload;
  if (currentMode === 'url') {
    const url = document.getElementById('url-input').value.trim();
    if (!url) { showFieldError(document.getElementById('url-input'), msg("new.enterAUrlFirst")); return; }
    try {
      if (!['http:', 'https:'].includes(new URL(url).protocol)) throw new Error('protocol');
    } catch { showFieldError(document.getElementById('url-input'), msg("new.enterAFullHttpOrHttps")); return; }
    const snapshot = document.getElementById('snapshot-toggle').checked;
    payload = {title: title || '', url, snapshot, network_allowlist: []};
  } else {
    const body = document.getElementById('body').value.trim();
    if (!body) { showFieldError(document.getElementById('body'), msg("new.pasteHtmlFirst")); return; }
    payload = {title: title || msg("new.untitled"), body, network_allowlist: []};
  }

  status.textContent = currentMode === 'url' && payload.snapshot
    ? msg("new.fetchingThePageAndItsFiles") : msg("new.addingArtifact");
  lockIngest(true);
  try {
    let resp;
    try {
      resp = await apiFetch('/api/artifacts', {
        method: 'POST',
        body: JSON.stringify(payload)
      });
    } catch (err) {
      // The request never completed — offline, DNS, a dropped connection. Say so
      // rather than leaving the last progress message on screen, which reads as a
      // hang and is indistinguishable from a slow snapshot.
      showIngestError(msg("new.couldnTReachTheServerCheck"));
      return;
    }

    // The failure branch has to come before parsing, and parsing has to tolerate
    // a non-JSON body. The API's error path is http.Error, which writes plain
    // text: calling resp.json() first threw on every failed ingest, and with
    // nothing catching it the status stayed on 'Fetching page and snapshotting
    // assets…' forever. A dead URL looked identical to a slow one.
    if (!resp.ok) {
      showIngestError(msg("new.addFailed", { reason: await errorMessage(resp) }));
      return;
    }

    let data;
    try {
      data = await resp.json();
    } catch (err) {
      showIngestError(msg("new.couldnTReadTheServerS"));
      return;
    }

    const id = data.artifact.id;
    createdArtifactId = id;
    const footprint = data.network_footprint || [];
    snapshotReportHTML = renderSnapshotReport(data.snapshot);
    snapshotNeedsAttention = snapshotHasProblems(data.snapshot);
    if (footprint.length > 0 || (data.network_warnings || []).length > 0) {
      // The artifact is saved but network-blocked (CSP connect-src 'none').
      // Pause here for explicit approval — nothing is added to the allowlist,
      // and no origin gains network access, until the user decides.
      status.textContent = footprint.length > 0
        ? msg("new.savedReviewNetworkAccessBeforeContinuing")
        : msg("new.savedReviewWarnings");
      showApproval(id);
      return;
    }
    finishIngest(id);
  } finally {
    lockIngest(false);
  }
}

// The current ingest's snapshot report, kept so it stays on screen through the
// approval step; snapshotNeedsAttention records whether it says anything the
// user must read before we navigate away from it (see finishIngest).
let snapshotReportHTML = '';
let snapshotNeedsAttention = false;

function esc(s) {
  return String(s).replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;').replace(/"/g,'&quot;');
}

function fmtBytes(n) {
  if (n < 1024) return msg("new.bytes", { value: formatNumber(n) });
  const oneDecimal = { minimumFractionDigits: 1, maximumFractionDigits: 1 };
  if (n < 1048576) return msg("new.kilobytes", { value: formatNumber(n / 1024, oneDecimal) });
  return msg("new.megabytes", { value: formatNumber(n / 1048576, oneDecimal) });
}

// A snapshot report is worth stopping for only when something did not vendor:
// the whole snapshot failed, or individual assets were left as live
// references. A clean report is a summary the detail page makes redundant.
function snapshotHasProblems(rep) {
  if (!rep) return false;
  return !rep.applied || (rep.failures || []).length > 0;
}

function snapshotFailureMessage(kind, ref) {
  switch (kind) {
    case 'bad-ref': return msgFragment('new.snapshot.badAddress', { ref });
    case 'blocked-address': return msgFragment('new.snapshot.blockedAddress', { ref });
    case 'too-large': return msgFragment('new.snapshot.tooLarge', { ref });
    case 'budget-exhausted': return msgFragment('new.snapshot.totalLimit', { ref });
    case 'http-status': return msgFragment('new.snapshot.httpStatus', { ref });
    case 'too-many-redirects': return msgFragment('new.snapshot.redirects', { ref });
    case 'network': return msgFragment('new.snapshot.network', { ref });
    default: return msgFragment('new.snapshotUnknown', { ref });
  }
}

function snapshotDetails(detail) {
  const details = document.createElement('details');
  const summary = document.createElement('summary');
  summary.textContent = msg('new.snapshot.details');
  details.append(summary, detail);
  return details;
}

function snapshotFailureHTML(failure) {
  const ref = document.createElement('code');
  ref.textContent = failure.ref;
  const item = document.createElement('li');
  item.append(snapshotFailureMessage(failure.kind, ref));
  if (failure.detail) item.append(snapshotDetails(failure.detail));
  return item.outerHTML;
}

// renderSnapshotReport turns the ingest response's snapshot report into HTML
// for the scan-result panel: vendored summary, per-asset failures, and whether
// the artifact came out fully self-contained. Returns '' when the ingest ran
// without a snapshot.
function renderSnapshotReport(rep) {
  if (!rep) return '';
  if (!rep.applied) {
    return '<div class="snapshot-report"><strong>' + esc(msg("new.snapshotFailedTitle")) + '</strong>' +
      '<div class="snapshot-line">' + esc(msg("new.snapshotFailed")) + '</div>' +
      (rep.error ? '<div class="snapshot-bad">' + esc(rep.error) + '</div>' : '') +
      '</div>';
  }
  // The fetcher records URLs before the server stores the batch. A failed
  // batch has no individual file reference or reliable saved count.
  const failures = rep.failures || [];
  const batch = failures.find(f => f.kind === 'asset_store');
  const files = failures.filter(f => f.kind !== 'asset_store');
  let html = '<div class="snapshot-report">';
  if (batch) {
    html += '<div class="snapshot-bad">' + esc(msg('new.snapshotStoreFailed')) + '</div>';
    if (batch.detail) html += snapshotDetails(batch.detail).outerHTML;
  } else {
    html += snapshotSavedFilesHTML(rep);
    if (files.length) {
      html += '<div class="snapshot-bad">' + esc(msg('new.snapshotAssetsFailed', { count: files.length })) + '</div>';
    }
  }
  if (files.length) {
    html += '<ul class="snapshot-list">' + files.map(snapshotFailureHTML).join('') + '</ul>';
  }
  if (!failures.length && (rep.residual_origins || []).length === 0) {
    html += '<div class="snapshot-good">' + esc(msg("new.snapshotComplete")) + '</div>';
  }
  return html + '</div>';
}

function snapshotSavedFilesHTML(rep) {
  const urls = rep.vendored_urls || [];
  let html = '<strong>' + esc(msg("new.snapshotSavedFiles")) + '</strong>' +
    '<div class="snapshot-line">' + esc(msg('new.snapshotSaved', {
      count: urls.length, size: fmtBytes(rep.vendored_bytes || 0)
    })) + '</div>';
  if (urls.length > 0) {
    html += '<details class="snapshot-line"><summary>' + esc(msg("new.snapshotSavedAssets")) + '</summary>' +
      '<ul class="snapshot-list">' +
      urls.map(u => '<li><code>' + esc(u) + '</code></li>').join('') +
      '</ul></details>';
  }
  return html;
}

// showApproval presents the scanned origins for explicit approval. Origins are
// blocked until the user approves them; nothing is written to the allowlist here.
// The snapshot report, when one exists, is shown above the approval controls.
function showApproval(id) {
  const scanDiv = document.getElementById('scan-result');
  window.pendingIngestArtifactId = id;
  scanDiv.style.display = 'block';
  document.getElementById('snapshot-report').innerHTML = snapshotReportHTML;
  document.body.dispatchEvent(new CustomEvent('jigsmith:network-approval-changed'));
}

// approveOrigins writes the user-selected origins to the artifact's allowlist.
async function approveOrigins(id) {
  if (ingestPending) return;
  const selected = Array.from(document.querySelectorAll('.al-origin:checked')).map(c => c.value);
  const status = document.getElementById('status');
  status.classList.remove('is-error');
  status.textContent = msg("new.applying");
  lockIngest(true);
  try {
    const response = await apiFetch('/api/artifacts/' + id, {
      method: 'PATCH',
      body: JSON.stringify({network_allowlist: selected})
    });
    if (!response.ok) throw new Error(await errorMessage(response));
    finishIngest(id);
  } catch (error) {
    showIngestError(msg("new.sitesUpdateFailed", { reason: error.message }));
  } finally {
    lockIngest(false);
  }
}

// The page's job ends when the artifact exists, so it hands off to the
// artifact's own page rather than sitting on a form the user is done with.
// The one exception is a snapshot report with something to read: navigating
// away would throw away the only account of what didn't vendor, so that stays
// on screen behind an explicit link.
function finishIngest(id) {
  ingestComplete = true;
  const status = document.getElementById('status');
  const href = '/artifacts/' + id;
  if (snapshotNeedsAttention) {
    const link = document.createElement('a');
    link.href = href;
    link.textContent = msg("new.viewArtifact");
    status.replaceChildren(msgFragment('new.saved', { link }));
    const scanDiv = document.getElementById('scan-result');
    scanDiv.style.display = 'block';
    document.getElementById('snapshot-report').innerHTML = snapshotReportHTML;
    document.getElementById('network-approval').replaceChildren();
    return;
  }
  status.textContent = msg("new.savedOpeningArtifact");
  location.href = href;
}

// Back may restore this module and its completed-import lock from BFCache.
// A fresh page starts another capture; unfinished network approval stays intact.
// A brief that was already handed off comes back as a clean form rather than as
// a locked one whose artifact already exists.
window.addEventListener('pageshow', event => {
  if (event.persisted && (ingestComplete || buildComplete)) location.reload();
});

// Feature handlers stay local to this module. The network approval partial is
// also used by the classic editor and retains its explicit callback bridge.
window.approveOrigins = approveOrigins;
window.finishIngest = finishIngest;
for (const route of document.querySelectorAll('.route[data-mode]')) {
  route.addEventListener('click', () => setMode(route.dataset.mode));
}
document.getElementById('ingest-panel').addEventListener('submit', event => {
  event.preventDefault();
  ingest();
});
for (const field of document.querySelectorAll('#agent-description,#body,#url-input')) {
  field.addEventListener('input', () => { if (!ingestPending && !buildPending && !createdArtifactId) clearFeedback(); });
}
