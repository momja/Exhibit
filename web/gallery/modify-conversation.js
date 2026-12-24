import { msg } from './messages.js';
import { apiFetch } from './api-module.js';
import { formatBytes, isImageAttachment, normalizeSummaries, normalizeSummary } from './modify-attachments.js';

/* The Modify conversation's transcript (Exh-64uv, package D).
 *
 * Renders the ordered exchange into #messages from the session's SSE events:
 * the person's own prompts as the server echoes them (never drawn
 * optimistically), the assistant's server-rendered Markdown, quiet one-line
 * rows for tool steps, and short system notices. The shells come from A's Go
 * templates (#modify-user-message, #agent-message-template,
 * #modify-tool-message), so this module fills markup the server owns instead
 * of building page structure in script. A page without a template — a partial
 * render, or the test harness — falls back to a bare div carrying the same
 * stable classes.
 *
 * Assistant text is only ever the authenticated server's `jigsmithMessageHTML`,
 * handed to htmx, so the server's renderer is the only one. Every
 * other string here — prompts, tool labels, notices — reaches the DOM through
 * textContent, so neither model output nor artifact data can become markup.
 *
 * Private conversation files (Exh-b81t) use the same markup and controls in
 * History and the live transcript: previews and downloads fetch the owner-only
 * route lazily, removal asks first and marks every occurrence unavailable, and
 * "Use again" is explicit selection that only the page's services may apply to
 * the same conversation.
 */

const SHELL_TEMPLATE_IDS = {
  user: 'modify-user-message',
  assistant: 'agent-message-template',
  tool: 'modify-tool-message'
};

// Tool status labels are deliberately flat: a quiet row says what the agent is
// doing, in the person's words for the artifact, and never quotes model prose
// or artifact text into the transcript.
const TOOL_LABELS = {
  codemode: msg('modify.conversation.computing'),
  list_connections: msg('modify.conversation.checkingConnections'),
  get_permissions: msg('modify.conversation.checkingPermissions'),
  request_permission: msg('modify.conversation.requestingPermission'),
  request_connection: msg('modify.conversation.suggestingConnection'),
  get_selection: msg('modify.conversation.readingSelection'),
  get_diagnostics: msg('modify.conversation.readingDiagnostics'),
  get_current_time: msg('modify.conversation.checkingTime'),
  get_artifact: msg('modify.conversation.readingArtifactSource'),
  write_artifact: msg('modify.conversation.writingArtifact'),
  edit_artifact: msg('modify.conversation.editingArtifact'),
  create_artifact: msg('modify.conversation.creatingArtifact'),
  get_widget: msg('modify.conversation.readingCardWidget'),
  set_widget: msg('modify.conversation.savingCardWidget'),
  get_home_widget: msg('modify.conversation.readingHomeWidget'),
  set_home_widget: msg('modify.conversation.savingHomeWidget'),
  edit_widget: msg('modify.conversation.editingCardWidget'),
  get_state: msg('modify.conversation.readingSavedData'),
  set_state: args => args.key ? msg('modify.conversation.savingKey', { key: args.key }) : msg('modify.conversation.savingData'),
  delete_state: args => args.key ? msg('modify.conversation.deletingKey', { key: args.key }) : msg('modify.conversation.erasingSavedData')
};

// Tools whose progress the transcript must not draw: ask_user and choose_theme
// open cards, which are their own surfaces.
const SILENT_TOOLS = new Set(['ask_user', 'choose_theme']);

export function toolStatusLabel(toolName, args = {}) {
  if (SILENT_TOOLS.has(toolName)) return null;
  const label = TOOL_LABELS[toolName];
  if (!label) return msg("modify.conversation.working");
  return typeof label === 'function' ? label(args) : label;
}

// The assistant's Markdown snapshot is rendered by the server; htmx swaps it in
// because a fragment of HTML is not text. A page without htmx (the transcript
// is then not interactive anyway) keeps the streamed plain text it already has.
function swapAssistantHTML(bubble, ev) {
  if (typeof ev.jigsmithMessageHTML === 'string' && typeof window.htmx?.swap === 'function') {
    window.htmx.swap({ sourceElement: bubble.node, target: bubble.content,
      text: ev.jigsmithMessageHTML, swap: 'innerHTML settle:0' });
    return;
  }
  if (typeof ev.jigsmithMessageText === 'string') bubble.content.textContent = ev.jigsmithMessageText;
}

// The plain text of one Pi message: `content` is a string, or parts of which
// only text parts are words (the saved transcript is read the same way).
//
// The session appends fixed notes to a prompt for the model — a selection notice,
// and a resume notice on a continued conversation — and this page appends one of
// its own when a marked request had to leave some context out. A tab that only
// has the server's echo, such as one watching a live run, shows the person's
// words without any of them. The server's transcripts and titles strip the same
// notes (internal/agent/prompt.go).
//
// The selection notice's second sentence about numbered marks is optional because
// a conversation kept before it existed still ends at "get_selection.". A note
// and a notice can sit on top of one another (the page's note precedes the
// server's), so they are stripped until nothing more comes off.
const HOST_NOTES = [
  /\n\n\(The user attached the linked service "[^\n]*" to this message\.\)\s*$/,
  /\n\n\(This conversation is being continued\.[^()]*\)\s*$/,
  /\n\n\(The user selected \d+ elements? in the artifact preview — read (?:it|them) with get_selection(?:\. The marks are numbered, so make small targeted edits)?\.\)\s*$/,
  /\n\n\(Some marked context was trimmed to fit this request\.\)\s*$/
];

export function withoutHostNotes(text) {
  let out = String(text || '');
  for (let pass = 0; pass <= HOST_NOTES.length; pass++) {
    const before = out;
    for (const note of HOST_NOTES) out = out.replace(note, '');
    if (out === before) break;
  }
  return out;
}

export function messageTextOf(message) {
  const content = message?.content;
  if (typeof content === 'string') return content;
  if (!Array.isArray(content)) return '';
  return content.filter(part => part?.type === 'text').map(part => part.text || '').join('\n');
}

// A persisted or live attachment failure carries one closed category. The
// category never contains provider text or attachment content.
export function attachmentFailureMessage(code) {
  switch (String(code || '')) {
    case 'image': return msg('modify.conversation.attachmentImageUnsupported');
    case 'context': return msg('modify.conversation.attachmentContextTooLarge');
    default: return msg('modify.conversation.attachmentProjectionFailed');
  }
}

// --- Private conversation attachments --------------------------------------

export function attachmentURL(artifactId, sessionId, attachmentId) {
  return '/api/artifacts/' + encodeURIComponent(String(artifactId || '')) +
    '/transcripts/' + encodeURIComponent(String(sessionId || '')) +
    '/attachments/' + encodeURIComponent(String(attachmentId || ''));
}

function docFor(root) {
  return root?.ownerDocument?.createElement ? root.ownerDocument
    : (typeof document !== 'undefined' ? document : null);
}

function createElement(doc, tag, className = '') {
  const node = doc.createElement(tag);
  if (className) {
    node.className = className;
    for (const name of className.split(/\s+/)) if (name) node.classList?.add?.(name);
  }
  return node;
}

function setData(node, name, value) {
  const text = value === undefined || value === null ? '' : String(value);
  if (node.dataset) node.dataset[name] = text;
  const attr = 'data-' + name.replace(/[A-Z]/g, letter => '-' + letter.toLowerCase());
  node.setAttribute?.(attr, text);
}

function setHidden(node, hidden) {
  if (!node) return;
  node.hidden = Boolean(hidden);
  if (hidden) node.setAttribute?.('hidden', '');
  else node.removeAttribute?.('hidden');
}

export function hasData(node, name) {
  if (!node || node.nodeType === 3) return false;
  if (node.dataset && Object.prototype.hasOwnProperty.call(node.dataset, name)) return true;
  const attr = 'data-' + name.replace(/[A-Z]/g, letter => '-' + letter.toLowerCase());
  const value = node.getAttribute?.(attr);
  return value !== null && value !== undefined;
}

function walk(root, visit) {
  if (!root) return;
  visit(root);
  for (const child of Array.from(root.children || [])) walk(child, visit);
}

export function elementsWithData(root, name) {
  const out = [];
  walk(root, node => { if (hasData(node, name)) out.push(node); });
  return out;
}

export function attachmentItems(root) {
  const out = [];
  walk(root, node => {
    if (hasData(node, 'attachmentItem') || node.classList?.contains?.('modify-attachment')) out.push(node);
  });
  return out;
}

export function attachmentGroups(root) {
  return elementsWithData(root, 'attachments');
}

function closestData(node, name) {
  for (let current = node; current; current = current.parentElement || current.parent) {
    if (hasData(current, name)) return current;
  }
  return null;
}

export function summaryFromElement(item) {
  const data = item?.dataset || {};
  const attr = name => item?.getAttribute?.(name) ?? undefined;
  return normalizeSummary({
    id: data.attachmentId || attr('data-attachment-id') || '',
    name: data.attachmentName || attr('data-attachment-name') || '',
    mime_type: data.attachmentMime || attr('data-attachment-mime') || '',
    size: data.attachmentSize ?? attr('data-attachment-size') ?? 0,
    unavailable: data.unavailable === 'true' || attr('data-unavailable') === 'true'
  });
}

export function attachmentsEnabledFor(root = null) {
  if (root && hasData(root, 'attachmentsEnabled') && root.dataset?.attachmentsEnabled === 'true') return true;
  for (let node = root; node; node = node.parentElement || node.parent) {
    if (hasData(node, 'attachmentsEnabled') && node.dataset?.attachmentsEnabled === 'true') return true;
  }
  const doc = typeof document !== 'undefined' ? document : null;
  const conversation = doc?.getElementById?.('modify-conversation');
  const mode = doc?.getElementById?.('modify-mode');
  return conversation?.dataset?.attachmentsEnabled === 'true'
    || mode?.dataset?.attachmentsEnabled === 'true';
}

function createAttachmentItem(doc, summary, inherited, enabled) {
  const item = createElement(doc, 'li',
    'modify-attachment' + (inherited ? ' is-inherited' : '') + (summary.unavailable ? ' is-unavailable' : ''));
  setData(item, 'attachmentItem', '');
  setData(item, 'attachmentId', summary.id);
  setData(item, 'attachmentName', summary.name);
  setData(item, 'attachmentMime', summary.mime_type);
  setData(item, 'attachmentSize', summary.size);
  setData(item, 'unavailable', summary.unavailable ? 'true' : 'false');

  const body = createElement(doc, 'span', 'modify-attachment-body');
  if (inherited) {
    const name = createElement(doc, 'span', 'modify-attachment-name');
    name.textContent = summary.name;
    body.appendChild(name);
    const size = createElement(doc, 'span', 'modify-attachment-size');
    setData(size, 'attachmentSizeLabel', '');
    size.textContent = formatBytes(summary.size);
    body.appendChild(size);
    if (summary.unavailable) {
      const marker = createElement(doc, 'span', 'modify-attachment-unavailable');
      setData(marker, 'attachmentUnavailable', '');
      marker.textContent = msg('modify.attachments.unavailable');
      body.appendChild(marker);
    }
    item.appendChild(body);
    return item;
  }

  const preview = createElement(doc, 'span', 'modify-attachment-preview');
  setData(preview, 'attachmentPreview', '');
  preview.setAttribute?.('aria-hidden', 'true');
  const icon = createElement(doc, 'i', 'ph ' + (isImageAttachment(summary) ? 'ph-image' : 'ph-file-arrow-down'));
  icon.setAttribute?.('aria-hidden', 'true');
  preview.appendChild(icon);
  item.appendChild(preview);
  item.appendChild(body);

  const open = createElement(doc, 'button', 'modify-attachment-open');
  setData(open, 'attachmentOpen', '');
  open.setAttribute?.('type', 'button');
  open.setAttribute?.('aria-label', msg('modify.attachments.downloadAria', { name: summary.name }));
  setHidden(open, summary.unavailable);
  const name = createElement(doc, 'span', 'modify-attachment-name');
  name.textContent = summary.name;
  const size = createElement(doc, 'span', 'modify-attachment-size');
  setData(size, 'attachmentSizeLabel', '');
  size.textContent = formatBytes(summary.size);
  open.appendChild(name);
  open.appendChild(size);
  body.appendChild(open);

  const unavailable = createElement(doc, 'span', 'modify-attachment-unavailable');
  setData(unavailable, 'attachmentUnavailable', '');
  setHidden(unavailable, !summary.unavailable);
  const warning = createElement(doc, 'i', 'ph ph-warning-circle');
  warning.setAttribute?.('aria-hidden', 'true');
  unavailable.appendChild(warning);
  const unavailableName = createElement(doc, 'span', 'modify-attachment-name');
  unavailableName.textContent = summary.name;
  unavailable.appendChild(unavailableName);
  unavailable.appendChild(doc.createTextNode(' ' + msg('modify.attachments.unavailable')));
  body.appendChild(unavailable);

  const actions = createElement(doc, 'span', 'modify-attachment-actions');
  setData(actions, 'attachmentActions', '');
  setHidden(actions, summary.unavailable);
  if (enabled) {
    const use = createElement(doc, 'button', 'modify-attachment-use');
    setData(use, 'attachmentUse', '');
    use.setAttribute?.('type', 'button');
    use.setAttribute?.('aria-pressed', 'false');
    use.setAttribute?.('aria-label', msg('modify.attachments.useAgainAria', { name: summary.name }));
    use.textContent = msg('modify.attachments.useAgain');
    actions.appendChild(use);
  }
  const remove = createElement(doc, 'button', 'modify-attachment-remove');
  setData(remove, 'attachmentRemove', '');
  remove.setAttribute?.('type', 'button');
  remove.setAttribute?.('aria-label', msg('modify.attachments.removeAria', { name: summary.name }));
  remove.textContent = msg('modify.attachments.remove');
  actions.appendChild(remove);
  body.appendChild(actions);
  return item;
}

/** renderAttachmentGroup builds the ordered attachment list shared by live rows. */
export function renderAttachmentGroup(attachments, { inherited = false, submissionId = '', enabled = true } = {}) {
  const summaries = normalizeSummaries(attachments);
  if (!summaries.length) return null;
  const doc = typeof document !== 'undefined' ? document : null;
  if (!doc) return null;
  const group = createElement(doc, 'div', 'modify-attachments' + (inherited ? ' is-inherited' : ''));
  setData(group, 'attachments', '');
  setData(group, 'inherited', inherited ? 'true' : 'false');
  if (submissionId) setData(group, 'submissionId', submissionId);
  if (inherited) {
    const label = createElement(doc, 'span', 'modify-attachments-inherited');
    label.textContent = msg('modify.attachments.inheritedLabel');
    group.appendChild(label);
  }
  const list = createElement(doc, 'ul', inherited ? 'modify-attachment-chips' : 'modify-attachment-list');
  list.setAttribute?.('aria-label', msg('modify.attachments.listAria'));
  for (const summary of summaries) list.appendChild(createAttachmentItem(doc, summary, inherited, enabled));
  group.appendChild(list);
  return group;
}

const announcedAttachmentRemovals = new WeakMap();

function announceAttachmentRemoval(artifactId, sessionId, attachmentId, state) {
  if (typeof document === 'undefined' || typeof CustomEvent !== 'function') return;
  const id = String(attachmentId || '');
  if (!id) return;
  let announced = announcedAttachmentRemovals.get(document);
  if (!announced) {
    announced = new Set();
    announcedAttachmentRemovals.set(document, announced);
  }
  const key = String(artifactId || '') + '\u0000' + String(sessionId || '') + '\u0000' + id;
  if (announced.has(key)) return;
  announced.add(key);
  document.dispatchEvent(new CustomEvent('jigsmith:attachment-removed', {
    detail: { artifactId, sessionId, attachmentId: id, state }
  }));
}

/** createAttachmentViews owns lazy previews, downloads and confirmed removal. */
export function createAttachmentViews({
  artifactId,
  fetch: request = (path, options) => apiFetch(path, options),
  confirm: ask = message => (typeof window !== 'undefined' && typeof window.confirm === 'function' ? window.confirm(message) : false)
} = {}) {
  const urls = new Map();
  const pending = new Map();
  const epochs = new Map();
  const tombstones = new Set();
  const watchers = new Map();
  let observer = null;
  let disposed = false;
  const resolveArtifact = () => typeof artifactId === 'function' ? artifactId() : artifactId;
  const keyOf = (sessionId, attachmentId) => String(sessionId || '') + '\u0000' + String(attachmentId || '');
  const epochOf = key => {
    let token = epochs.get(key);
    if (!token) { token = {}; epochs.set(key, token); }
    return token;
  };
  const revoke = url => {
    try { if (url && typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') URL.revokeObjectURL(url); } catch { /* already gone */ }
  };
  const createURL = blob => {
    try { return typeof URL !== 'undefined' && typeof URL.createObjectURL === 'function' ? URL.createObjectURL(blob) : ''; } catch { return ''; }
  };
  function forget(attachmentId) {
    const id = String(attachmentId || '');
    if (!id) return;
    tombstones.add(id);
    const suffix = '\u0000' + id;
    for (const key of [...urls.keys()]) {
      if (key.endsWith(suffix)) { revoke(urls.get(key)); urls.delete(key); }
    }
    for (const key of [...pending.keys()]) if (key.endsWith(suffix)) { epochs.set(key, {}); pending.delete(key); }
    for (const [item, waiting] of watchers) {
      if (waiting.id !== id) continue;
      watchers.delete(item);
      observer?.unobserve?.(item);
    }
  }
  function clear() {
    for (const [key, url] of urls) { revoke(url); epochs.set(key, {}); }
    urls.clear();
    for (const key of pending.keys()) epochs.set(key, {});
    pending.clear();
    for (const item of watchers.keys()) observer?.unobserve?.(item);
    watchers.clear();
  }
  function previewOf(item) {
    return elementsWithData(item, 'attachmentPreview')[0] || null;
  }
  function markUnavailableItem(item) {
    item.classList?.add?.('is-unavailable');
    setData(item, 'unavailable', 'true');
    for (const control of elementsWithData(item, 'attachmentOpen')) { setHidden(control, true); control.disabled = true; }
    for (const control of elementsWithData(item, 'attachmentActions')) { setHidden(control, true); control.disabled = true; }
    for (const control of [...elementsWithData(item, 'attachmentUse'), ...elementsWithData(item, 'attachmentRemove')]) {
      setHidden(control, true); control.disabled = true;
    }
    for (const marker of elementsWithData(item, 'attachmentUnavailable')) setHidden(marker, false);
    const preview = previewOf(item);
    if (preview) {
      for (const image of elementsWithData(preview, 'attachmentThumb')) image.removeAttribute?.('src');
      for (const child of [...(preview.children || [])]) child.remove?.();
      preview.replaceChildren?.();
      preview.classList?.remove?.('is-loaded');
      preview.classList?.remove?.('is-failed');
    }
  }
  function markUnavailable(root, attachmentId) {
    const id = String(attachmentId || '');
    if (!id) return;
    forget(id);
    if (!root) return;
    for (const item of attachmentItems(root)) {
      const summary = summaryFromElement(item);
      if (summary?.id === id) markUnavailableItem(item);
    }
  }
  function ensureIcon(item, summary) {
    const preview = previewOf(item);
    if (!preview || (preview.children?.length || 0) > 0) return;
    const doc = docFor(item);
    if (!doc) return;
    const icon = createElement(doc, 'i', 'ph ' + (isImageAttachment(summary) ? 'ph-image' : 'ph-file-arrow-down'));
    icon.setAttribute?.('aria-hidden', 'true');
    preview.appendChild(icon);
  }
  async function blobURL(sessionId, summary) {
    if (disposed) throw new Error(msg('modify.attachments.unavailable'));
    if (summary.unavailable || tombstones.has(summary.id)) throw new Error(msg('modify.attachments.unavailable'));
    const key = keyOf(sessionId, summary.id);
    if (urls.has(key)) return urls.get(key);
    if (pending.has(key)) return pending.get(key);
    const token = epochOf(key);
    const loading = (async () => {
      const response = await request(attachmentURL(resolveArtifact(), sessionId, summary.id), { headers: { Accept: '*/*' } });
      if (!response?.ok) {
        let detail = '';
        try { const body = await response.json?.(); detail = body?.error || body?.message || ''; } catch { /* closed wording */ }
        const error = new Error(detail || msg('modify.attachments.downloadFailed', { name: summary.name }));
        error.status = response?.status;
        throw error;
      }
      const blob = await response.blob();
      if (disposed || epochs.get(key) !== token || tombstones.has(summary.id)) throw new Error(msg('modify.attachments.unavailable'));
      const url = createURL(blob);
      if (url && !disposed && epochs.get(key) === token) urls.set(key, url);
      return url;
    })();
    pending.set(key, loading);
    try { return await loading; }
    finally { if (pending.get(key) === loading) pending.delete(key); }
  }
  function hydrateItem(item, sessionId) {
    const summary = summaryFromElement(item);
    if (!summary) return;
    if (tombstones.has(summary.id)) summary.unavailable = true;
    const label = elementsWithData(item, 'attachmentSizeLabel')[0];
    if (label) label.textContent = formatBytes(summary.size);
    if (summary.unavailable) { markUnavailableItem(item); return; }
    if (item.classList?.contains?.('is-inherited')) return;
    item.classList?.add?.(isImageAttachment(summary) ? 'is-image' : 'is-document');
    ensureIcon(item, summary);
    if (!isImageAttachment(summary)) return;
    const preview = previewOf(item);
    if (!preview || preview.dataset?.loaded === 'true' || preview.dataset?.loading === 'true') return;
    if (watchers.has(item)) return;
    const start = () => {
      if (disposed || item?.isConnected === false) return;
      const current = summaryFromElement(item);
      if (!current || current.unavailable) { if (current?.unavailable) forget(current.id); return; }
      if (preview.dataset?.loaded === 'true' || preview.dataset?.loading === 'true') return;
      if (preview.dataset) preview.dataset.loading = 'true';
      blobURL(sessionId, summary).then(url => {
        if (disposed || !url) return;
        const latest = summaryFromElement(item);
        if (!latest || latest.unavailable) { if (latest?.unavailable) forget(latest.id); return; }
        if (preview.dataset) { preview.dataset.loading = 'false'; preview.dataset.loaded = 'true'; }
        const doc = docFor(item);
        if (!doc) return;
        const image = createElement(doc, 'img', 'modify-attachment-thumb');
        image.alt = '';
        image.setAttribute?.('loading', 'lazy');
        image.setAttribute?.('draggable', 'false');
        image.src = url;
        setData(image, 'attachmentThumb', '');
        if (preview.replaceChildren) preview.replaceChildren(image);
        else { preview.textContent = ''; preview.appendChild?.(image); }
        preview.classList?.add?.('is-loaded');
      }).catch(() => {
        if (preview.dataset) preview.dataset.loading = 'false';
        if (!summaryFromElement(item)?.unavailable) preview.classList?.add?.('is-failed');
      });
    };
    const Observer = typeof IntersectionObserver === 'function' ? IntersectionObserver
      : (typeof window !== 'undefined' && typeof window.IntersectionObserver === 'function' ? window.IntersectionObserver : null);
    if (!Observer) { start(); return; }
    if (!observer) {
      observer = new Observer(entries => {
        for (const entry of entries || []) {
          const item = entry.target;
          const waiting = watchers.get(item);
          if (!entry?.isIntersecting) continue;
          watchers.delete(item);
          observer?.unobserve?.(item);
          waiting?.start?.();
        }
      }, { rootMargin: '240px 0px' });
    }
    watchers.set(item, { id: summary.id, start });
    observer.observe?.(item);
  }
  function hydrate(root, sessionId) {
    if (!root || !sessionId) return;
    for (const item of attachmentItems(root)) hydrateItem(item, sessionId);
  }
  async function download(sessionId, summary) {
    const url = await blobURL(sessionId, summary);
    if (!url) throw new Error(msg('modify.attachments.downloadFailed', { name: summary.name }));
    const doc = typeof document !== 'undefined' ? document : null;
    const link = doc?.createElement?.('a');
    if (!link) return;
    link.href = url;
    link.download = summary.name;
    link.rel = 'noopener';
    doc.body?.appendChild?.(link);
    link.click?.();
    link.remove?.();
  }
  async function remove(sessionId, summary) {
    let allowed = false;
    try { allowed = await ask(msg('modify.attachments.removeConfirm', { name: summary.name })); } catch { allowed = false; }
    if (!allowed) return { removed: false, cancelled: true };
    let response;
    try {
      response = await request(attachmentURL(resolveArtifact(), sessionId, summary.id), { method: 'DELETE' });
    } catch {
      return { removed: false, message: msg('modify.attachments.removeFailed', { name: summary.name }) };
    }
    if (!response?.ok) {
      let detail = '';
      try { const body = await response.json?.(); detail = body?.error || body?.message || ''; } catch { /* closed wording */ }
      return { removed: false, message: detail || msg('modify.attachments.removeFailed', { name: summary.name }) };
    }
    let state = {};
    if (response.status !== 204) {
      try { state = (await response.json?.()) || {}; } catch { state = {}; }
    }
    return { removed: true, state };
  }
  async function handleClick(event, { root = null, sessionId = '', onUse, onRemoved, onError } = {}) {
    const target = event?.target;
    const item = closestData(target, 'attachmentItem');
    if (!item) return false;
    const summary = summaryFromElement(item);
    if (!summary) return false;
    if (closestData(target, 'attachmentUse')) {
      event.preventDefault?.();
      if (!summary.unavailable) onUse?.(summary, item);
      return true;
    }
    if (closestData(target, 'attachmentRemove')) {
      event.preventDefault?.();
      if (summary.unavailable) return true;
      const result = await remove(sessionId, summary);
      if (result.removed) {
        markUnavailable(root, summary.id);
        announceAttachmentRemoval(resolveArtifact(), sessionId, summary.id, result.state);
        onRemoved?.(summary, result, item);
      } else if (!result.cancelled && result.message) {
        onError?.(result.message, result, summary);
      }
      return true;
    }
    if (closestData(target, 'attachmentOpen')) {
      event.preventDefault?.();
      if (summary.unavailable) return true;
      try { await download(sessionId, summary); }
      catch (error) { onError?.(error?.message || msg('modify.attachments.downloadFailed', { name: summary.name }), error, summary); }
      return true;
    }
    return false;
  }
  function dispose() {
    disposed = true;
    clear();
    observer?.disconnect?.();
    observer = null;
  }
  return { hydrate, handleClick, markUnavailable, forget, clear, download, remove, dispose };
}

const NO_TRANSCRIPT = {
  renderEvent() {}, addNotice() {}, addError() {}, clear() {}, seed() {},
  installRows: () => [], replaceRows: () => [], dropOpenAssistant() {}, assistantOpen: () => false,
  anchor: () => null, dispose() {}
};

function currentArtifactId() {
  if (typeof document === 'undefined') return '';
  return document.getElementById?.('modify-mode')?.dataset?.artifactId
    || document.getElementById?.('modify-conversation')?.dataset?.artifactId || '';
}

function attachmentPayload(ev, message) {
  const attachments = Array.isArray(ev?.attachments) ? ev.attachments
    : (Array.isArray(message?.attachments) ? message.attachments : null);
  const inherited = Boolean(ev?.attachments_inherited ?? message?.attachments_inherited ?? message?.inherited);
  const submissionId = String(ev?.submission_id ?? message?.submission_id ?? '');
  if (attachments === null && !inherited && !submissionId) return null;
  return { attachments: attachments || [], inherited, submissionId };
}

export function createTranscript({ messages, attachmentViews = null, sessionId = null }) {
  if (!messages) return NO_TRANSCRIPT;
  const ownViews = !attachmentViews;
  const views = attachmentViews || createAttachmentViews({
    artifactId: currentArtifactId,
    confirm: message => (typeof window !== 'undefined' && typeof window.confirm === 'function' ? window.confirm(message) : false)
  });
  const shells = new Set();          // every node this module appended
  const toolRows = new Map();        // toolCallId -> { node, content, label, done }
  const echoedPrompts = new Set();   // stable keys of prompts already shown
  const userBubbles = new Map();     // submission id or timestamp+text -> one bubble
  let assistant = null;              // the bubble streamed text is going into
  let serial = 0;
  let anchor = null;                 // the last node this render touched
  let liveSessionId = null;
  const session = typeof sessionId === 'function' ? sessionId : () => liveSessionId;
  const cleanups = [];

  function listen(target, type, handler) {
    if (!target?.addEventListener) return;
    target.addEventListener(type, handler);
    cleanups.push(() => target.removeEventListener(type, handler));
  }

  function contentOf(node) {
    return node.querySelector?.('[data-message-content]') || node;
  }

  function append(kind, text) {
    const template = SHELL_TEMPLATE_IDS[kind] && document.getElementById(SHELL_TEMPLATE_IDS[kind]);
    const node = template?.content?.firstElementChild?.cloneNode(true) || document.createElement('div');
    node.classList.add('modify-message', 'modify-message-' + kind);
    node.id = 'modify-message-' + (++serial);
    const content = contentOf(node);
    if (text !== undefined) content.textContent = text;
    shells.add(node);
    anchor = node.id;
    messages.appendChild(node);
    return { node, content, id: node.id };
  }

  function sealAssistant() { assistant = null; }

  function assistantBubble() {
    if (!assistant) assistant = append('assistant', '');
    return assistant;
  }

  // A replayed backlog repeats the same echoed prompt. The echo's own timestamp
  // is the one stable identity Pi gives a message, so it is the replay key.
  function echoKey(message, text) {
    const stamp = typeof message?.timestamp === 'number' ? message.timestamp : 'none';
    return stamp + '\u0000' + text;
  }

  function attachmentInto(entry, payload) {
    if (!payload) return;
    for (const old of Array.from(entry.content?.children || [])
      .filter(child => child.classList?.contains?.('modify-attachments'))) old.remove?.();
    if (!payload.attachments.length) return;
    const group = renderAttachmentGroup(payload.attachments, {
      inherited: payload.inherited,
      submissionId: payload.submissionId,
      enabled: attachmentsEnabledFor(messages)
    });
    if (!group) return;
    entry.content?.appendChild?.(group);
    views.hydrate(group, session());
  }

  function echoUser(ev, message, displayText) {
    const text = withoutHostNotes(messageTextOf(message));
    if (!text) return;
    const payload = attachmentPayload(ev, message);
    const key = payload?.submissionId ? 'sub:' + payload.submissionId : echoKey(message, text);
    const legacyKey = echoKey(message, text);
    const existing = userBubbles.get(key);
    if (existing) {
      attachmentInto(existing, payload);
      anchor = existing.id || anchor;
      return;
    }
    if (echoedPrompts.has(legacyKey)) {
      const match = [...userBubbles.values()].find(entry => entry.legacyKey === legacyKey);
      if (match) attachmentInto(match, payload);
      return;
    }
    echoedPrompts.add(legacyKey);
    sealAssistant();
    const entry = append('user', displayText || text);
    entry.legacyKey = legacyKey;
    userBubbles.set(key, entry);
    attachmentInto(entry, payload);
  }

  function renderAssistantUpdate(ev) {
    const update = ev.assistantMessageEvent;
    if (!update || ev.jigsmithMessagePending) return;
    // A decorated event already carries the whole rendered message, so the
    // delta has been applied above; appending it twice would double the text.
    const decorated = typeof ev.jigsmithMessageHTML === 'string' || typeof ev.jigsmithMessageText === 'string';
    if (update.type === 'text_delta') {
      if (decorated) return;
      const bubble = assistantBubble();
      bubble.content.textContent += update.delta || '';
      return;
    }
    if (update.type === 'text_end') {
      if (!decorated && typeof update.content === 'string') assistantBubble().content.textContent = update.content;
      sealAssistant();
    }
  }

  function startTool(ev) {
    const label = toolStatusLabel(ev.toolName, ev.args);
    if (!label || !ev.toolCallId || toolRows.has(ev.toolCallId)) return;
    sealAssistant();
    const row = append('tool', label + '…');
    row.node.dataset.toolCallId = ev.toolCallId;
    if (ev.toolName === 'get_permissions') row.node.dataset.permissionCheck = '';
    toolRows.set(ev.toolCallId, { ...row, label, done: false });
  }

  function endTool(ev) {
    const row = toolRows.get(ev.toolCallId);
    if (!row || row.done) return;
    row.done = true;
    if (ev.result?.details?.jigsmith === 'diagnostics_unavailable') {
      row.content.textContent = msg('modify.conversation.diagnosticsUnavailable');
      anchor = row.id;
      return;
    }
    row.node.classList.add(ev.isError ? 'is-failed' : 'is-done');
    row.content.textContent = row.label;
    anchor = row.id;
    if (!ev.isError) return;
    // Private saved data (Exh-uf6a) is the person's own choice, said in their
    // words rather than as the model-facing refusal.
    if (ev.result?.details?.jigsmith === 'state_private') {
      append('notice', ev.toolName === 'get_diagnostics'
        ? msg('modify.conversation.diagnosticsPrivate') : msg('modify.conversation.savedDataPrivate'));
      return;
    }
    const detail = ev.result?.content?.[0]?.text;
    if (detail) append('error', String(detail).slice(0, 400));
  }

  function agentEndNotice(ev) {
    if (ev.willRetry) return;
    const message = ev.messages?.findLast?.(item => item.role === 'assistant');
    if (message?.stopReason !== 'error') return;
    const detail = message.errorMessage ? String(message.errorMessage).slice(0, 300) : '';
    append('error', detail ? msg("modify.conversation.couldNotFinishDetail", { detail }) : msg("modify.conversation.couldNotFinishRetry"));
  }

  function renderEvent(ev, options = {}) {
    if (typeof ev.jigsmithMessageHTML === 'string' || typeof ev.jigsmithMessageText === 'string') {
      const bubble = assistantBubble();
      swapAssistantHTML(bubble, ev);
      anchor = bubble.id;
    }
    switch (ev.type) {
      case 'message_end':
        if (ev.message?.role === 'user') echoUser(ev, ev.message, options.userText);
        else if (ev.message?.role === 'assistant') sealAssistant();
        break;
      case 'agent_start':
      case 'agent_settled':
        // Providers can reuse a call ID on the next turn. Keep the
        // completed rows on screen, but only match replays within a turn.
        toolRows.clear();
        sealAssistant();
        break;
      case 'message_update':
        renderAssistantUpdate(ev);
        break;
      case 'tool_execution_start':
        startTool(ev);
        break;
      case 'tool_execution_end':
        endTool(ev);
        break;
      case 'agent_end':
        agentEndNotice(ev);
        break;
      case 'jigsmith_artifact_saved':
        append('notice', ev.action === 'created' ? msg("modify.conversation.createdTheArtifact") : msg("modify.conversation.savedAChangeToTheArtifact"));
        break;
      case 'jigsmith_widget_saved':
        append('notice', msg("modify.conversation.savedTheCardWidget"));
        break;
      case 'jigsmith_home_widget_saved':
        append('notice', msg('modify.conversation.savedHomeWidget'));
        break;
      case 'jigsmith_state_changed':
        append('notice', msg("modify.conversation.changedTheArtifactSSavedData"));
        break;
      case 'jigsmith_guard_blocked':
        if (ev.message) append('notice', String(ev.message));
        break;
      case 'jigsmith_spend_cap':
        append('error', ev.message || msg("modify.conversation.agentSpendLimitReached"));
        break;
      case 'jigsmith_attachments':
        if (Array.isArray(ev.attachments)) {
          for (const summary of ev.attachments) {
            if (summary?.unavailable && summary.id) views.markUnavailable(messages, summary.id);
          }
        }
        break;
      case 'extension_error':
        if (ev.attachment_failure) append('error', attachmentFailureMessage(ev.attachment_failure));
        else if (ev.error === 'attachment projection failed' || ev.error === 'attachment processing failed') {
          append('error', attachmentFailureMessage('projection'));
        } else append('error', msg("modify.conversation.theAgentEncounteredAnErrorTry"));
        break;
      case 'jigsmith_attachment_removed': {
        const attachmentId = String(ev.attachment_id || '');
        if (!attachmentId) break;
        const currentSession = session();
        if (currentSession) announceAttachmentRemoval(currentArtifactId(), currentSession, attachmentId);
        else views.markUnavailable(messages, attachmentId);
        break;
      }
      case 'jigsmith_transcript_unsaved':
        append('error', msg("modify.conversation.transcriptUnsaved"));
        break;
      case 'auto_retry_start':
        append('notice', msg("modify.conversation.providerRetry", { attempt: ev.attempt, maxAttempts: ev.maxAttempts }));
        break;
    }
  }

  function clear() {
    for (const node of shells) node.remove();
    shells.clear();
    toolRows.clear();
    echoedPrompts.clear();
    userBubbles.clear();
    assistant = null;
    anchor = null;
  }

  // Continuing a kept conversation starts from the messages the server already
  // rendered for History. They are the authenticated render of what was
  // persisted — escaped and sanitised there — so the transcript clones them
  // rather than rebuilding bubbles from strings this module was handed.
  function seed(container) {
    const nodes = container?.children ? [...container.children] : [];
    sealAssistant();
    for (const node of nodes) {
      const clone = node.cloneNode?.(true);
      if (!clone) continue;
      shells.add(clone);
      anchor = clone.id || anchor;
      messages.appendChild(clone);
      views.hydrate(clone, session());
    }
  }

  // A live conversation's settled rows, as the server rendered them for an
  // attachment (Exh-j8wc): the prefix a ticket carried, or the authoritative
  // replacement the stream sends when retention passed that prefix's cursor.
  // They go above everything this page drew itself, and the nodes are returned
  // so a replacement can take out exactly these and keep the rest.
  function insertRows(html) {
    const before = new Set(messages.children || []);
    if (html && typeof window.htmx?.swap === 'function') {
      window.htmx.swap({ sourceElement: messages, target: messages, text: html, swap: 'afterbegin settle:0' });
    }
    const rows = [...(messages.children || [])].filter(node => !before.has(node));
    for (const row of rows) {
      shells.add(row);
      views.hydrate(row, session());
    }
    return rows;
  }

  function replaceRows(rows, html) {
    for (const row of rows || []) { row.remove?.(); shells.delete(row); }
    sealAssistant();
    return insertRows(html);
  }

  // Events lost to retention may have finished the block being streamed; the
  // suffix can deliver it again whole, so the partial bubble goes.
  function dropOpenAssistant() {
    if (!assistant) return;
    assistant.node.remove?.();
    shells.delete(assistant.node);
    assistant = null;
  }

  listen(messages, 'click', event => {
    const currentSession = session();
    if (!currentSession) return;
    void views.handleClick(event, {
      root: messages,
      sessionId: currentSession,
      onUse: (summary, item) => {
        const artifact = currentArtifactId();
        if (typeof document === 'undefined' || typeof CustomEvent !== 'function') return;
        document.dispatchEvent(new CustomEvent('jigsmith:attachment-reuse', {
          detail: { artifactId: artifact, sessionId: currentSession, summary }
        }));
      },
      onError: message => append('error', message)
    });
  });
  listen(document, 'jigsmith:agent-session-changed', event => {
    const next = event?.detail?.sessionId || null;
    const previous = liveSessionId;
    liveSessionId = next;
    if (next && next !== previous) {
      views.clear();
      views.hydrate(messages, next);
    }
  });
  listen(document, 'jigsmith:attachment-removed', event => {
    const detail = event?.detail || {};
    const artifact = currentArtifactId();
    if (detail.artifactId && artifact && detail.artifactId !== artifact) return;
    const current = session();
    if (detail.sessionId && current && detail.sessionId !== current) return;
    if (detail.attachmentId) views.markUnavailable(messages, detail.attachmentId);
  });

  return {
    renderEvent,
    installRows: html => { sealAssistant(); return insertRows(html); },
    replaceRows,
    dropOpenAssistant,
    assistantOpen: () => assistant !== null,
    addNotice: text => append('notice', text),
    addError: text => append('error', text),
    clear,
    seed,
    anchor: () => anchor,
    dispose() {
      for (const off of cleanups) off();
      cleanups.length = 0;
      if (ownViews) views.dispose();
      shells.clear();
      toolRows.clear();
      echoedPrompts.clear();
      userBubbles.clear();
    }
  };
}
