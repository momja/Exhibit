/* Private conversation attachments (Exh-b81t): shared summary handling,
 * owner previews/downloads and confirmed removal, plus the DOM for the
 * attachments a message carries.
 *
 * Only opaque attachment IDs and display metadata travel here. Every byte a
 * person reads back is fetched from the owner-scoped attachment route, never
 * placed in a History URL or a shared artifact, and every name reaches the DOM
 * through textContent and attributes — never markup.
 */
import { msg, formatBytes } from './messages.js';
import { apiFetch } from './api-module.js';

export const MAX_ATTACHMENT_FILES = 8;
export const MAX_IMAGE_BYTES = 5 * 1024 * 1024;
export const MAX_IMAGE_TOTAL_BYTES = 16 * 1024 * 1024;
export const MAX_TEXT_BYTES = 64 * 1024;

const IMAGE_TYPES = new Set(['image/png', 'image/jpeg', 'image/webp']);
const TEXT_TYPES = new Set(['text/plain', 'text/markdown', 'text/csv', 'application/json']);
const EXTENSION_TYPES = {
  png: 'image/png', jpg: 'image/jpeg', jpeg: 'image/jpeg', webp: 'image/webp',
  txt: 'text/plain', md: 'text/markdown', markdown: 'text/markdown', csv: 'text/csv', json: 'application/json'
};

/** attachmentURL builds the owner-scoped route for one file in one conversation. */
export function attachmentURL(artifactId, sessionId, attachmentId) {
  return '/api/artifacts/' + encodeURIComponent(String(artifactId || '')) +
    '/transcripts/' + encodeURIComponent(String(sessionId || '')) +
    '/attachments/' + encodeURIComponent(String(attachmentId || ''));
}

/** attachmentMimeType resolves the type a summary or picker can rely on. */
export function attachmentMimeType(name, declared) {
  const raw = String(declared || '').split(';')[0].trim().toLowerCase();
  if (raw === 'image/jpg') return 'image/jpeg';
  if (IMAGE_TYPES.has(raw) || TEXT_TYPES.has(raw)) return raw;
  const ext = String(name || '').toLowerCase().split('.').pop();
  return EXTENSION_TYPES[ext] || raw;
}

export function isImageAttachment(summary) {
  const mime = attachmentMimeType(summary?.name, summary?.mime_type ?? summary?.mimeType);
  return IMAGE_TYPES.has(mime);
}

export function isTextAttachment(summary) {
  const mime = attachmentMimeType(summary?.name, summary?.mime_type ?? summary?.mimeType);
  return TEXT_TYPES.has(mime);
}

export function isSupportedAttachment(summary) {
  return isImageAttachment(summary) || isTextAttachment(summary);
}

/** normalizeSummary keeps only the wire summary fields, never bytes or paths. */
export function normalizeSummary(raw) {
  if (!raw || typeof raw !== 'object') return null;
  const id = String(raw.id ?? raw.ID ?? raw.attachment_id ?? '').trim();
  if (!id) return null;
  const name = String(raw.name ?? raw.Name ?? id);
  const mime = String(raw.mime_type ?? raw.mimeType ?? raw.MimeType ?? '');
  const size = Number(raw.size ?? raw.Size);
  const unavailable = raw.unavailable ?? raw.Unavailable;
  return {
    id,
    name,
    mime_type: attachmentMimeType(name, mime),
    size: Number.isFinite(size) && size >= 0 ? size : 0,
    ...(unavailable === true || unavailable === 'true' ? { unavailable: true } : {})
  };
}

export function normalizeSummaries(list) {
  if (!Array.isArray(list)) return [];
  const out = [];
  for (const raw of list) {
    const summary = normalizeSummary(raw);
    if (summary) out.push(summary);
  }
  return out;
}

/** attachmentFileDescriptor turns a picked File into a draft item, or null. */
export function attachmentFileDescriptor(file) {
  if (!file) return null;
  const name = String(file.name || '').trim();
  const mimeType = attachmentMimeType(name, file.type);
  const summary = { name, mime_type: mimeType };
  if (!isSupportedAttachment(summary)) return null;
  const size = Number(file.size);
  return {
    file,
    name: name || msg('modify.attachments.unnamedFile'),
    mimeType,
    size: Number.isFinite(size) && size >= 0 ? size : 0,
    kind: isImageAttachment(summary) ? 'image' : 'text'
  };
}

export function fileArray(list) {
  if (!list) return [];
  if (Array.isArray(list)) return list.filter(Boolean);
  if (typeof list.length === 'number') return Array.from(list).filter(Boolean);
  return [];
}

export function createPreviewURL(file) {
  try {
    if (typeof URL !== 'undefined' && typeof URL.createObjectURL === 'function') return URL.createObjectURL(file);
  } catch {
    // A browser without object URLs still sends the file; it just has no thumbnail.
  }
  return '';
}

function revokeURL(url) {
  try {
    if (url && typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') URL.revokeObjectURL(url);
  } catch {
    // Revoking a URL that already went away is harmless.
  }
}

/** releaseAttachmentFiles gives back the object URLs of draft files. Idempotent. */
export function releaseAttachmentFiles(files) {
  for (const item of Array.isArray(files) ? files : []) {
    if (!item || item.released) continue;
    item.released = true;
    revokeURL(item.previewUrl);
    item.previewUrl = '';
  }
}

// --- DOM helpers -----------------------------------------------------------

function documentOf(root) {
  if (root?.ownerDocument?.createElement) return root.ownerDocument;
  return typeof document !== 'undefined' ? document : null;
}

function createElement(doc, tag, className) {
  const node = doc.createElement(tag);
  if (className) {
    node.className = className;
    // A light-DOM stand-in does not reflect className into classList; keep
    // both in step so selection works wherever DOM shims are minimal.
    for (const name of className.split(/\s+/)) if (name) node.classList?.add?.(name);
  }
  return node;
}

function setData(element, name, value) {
  const text = value === undefined || value === null ? '' : String(value);
  if (element.dataset) element.dataset[name] = text;
  const attr = 'data-' + name.replace(/[A-Z]/g, letter => '-' + letter.toLowerCase());
  element.setAttribute?.(attr, text);
}

function setBooleanData(element, name, on) {
  if (on) setData(element, name, 'true');
  else setData(element, name, 'false');
}

function queryAll(element, selector) {
  const found = element?.querySelectorAll?.(selector);
  if (!found) return [];
  return typeof found[Symbol.iterator] === 'function' ? Array.from(found) : [];
}

function classes(element, ...names) {
  if (element?.classList?.add) for (const name of names) element.classList.add(name);
  else if (element) element.className = [element.className, ...names].filter(Boolean).join(' ');
}

function hidden(element, on) {
  if (!element) return;
  element.hidden = Boolean(on);
  if (on) element.setAttribute?.('hidden', '');
  else element.removeAttribute?.('hidden');
}

export function summaryFromElement(item) {
  const data = item?.dataset || {};
  const attr = name => item?.getAttribute?.(name) ?? undefined;
  return normalizeSummary({
    id: data.attachmentId || attr('data-attachment-id') || '',
    name: data.attachmentName || attr('data-attachment-name') || '',
    mime_type: data.attachmentMime || attr('data-attachment-mime') || '',
    size: data.attachmentSize || attr('data-attachment-size') || 0,
    unavailable: data.unavailable === 'true' || attr('data-unavailable') === 'true'
  });
}

function createAttachmentItem(doc, summary, inherited) {
  const item = createElement(doc, 'li', 'modify-attachment');
  if (inherited) classes(item, 'is-inherited');
  setData(item, 'attachmentItem', '');
  setData(item, 'attachmentId', summary.id);
  setData(item, 'attachmentName', summary.name);
  setData(item, 'attachmentMime', summary.mime_type);
  setData(item, 'attachmentSize', summary.size);
  setBooleanData(item, 'unavailable', Boolean(summary.unavailable));

  const preview = createElement(doc, 'span', 'modify-attachment-preview');
  setData(preview, 'attachmentPreview', '');
  preview.setAttribute?.('aria-hidden', 'true');
  if (!inherited) {
    const icon = createElement(doc, 'i', 'ph ' + (isImageAttachment(summary) ? 'ph-image' : 'ph-file-arrow-down'));
    icon.setAttribute?.('aria-hidden', 'true');
    preview.appendChild(icon);
  }
  item.appendChild(preview);

  const body = createElement(doc, 'span', 'modify-attachment-body');
  item.appendChild(body);

  if (inherited) {
    const name = createElement(doc, 'span', 'modify-attachment-name');
    name.textContent = summary.name;
    body.appendChild(name);
    const size = createElement(doc, 'span', 'modify-attachment-size');
    size.textContent = formatBytes(summary.size);
    body.appendChild(size);
    if (summary.unavailable) {
      const marker = createElement(doc, 'span', 'modify-attachment-unavailable');
      setData(marker, 'attachmentUnavailable', '');
      marker.textContent = msg('modify.attachments.unavailable');
      body.appendChild(marker);
    }
    return item;
  }

  const open = createElement(doc, 'button', 'modify-attachment-open');
  open.setAttribute?.('type', 'button');
  setData(open, 'attachmentOpen', '');
  open.setAttribute?.('aria-label', msg('modify.attachments.downloadAria', { name: summary.name }));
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
  hidden(unavailable, true);
  const unavailableIcon = createElement(doc, 'i', 'ph ph-warning-circle');
  unavailableIcon.setAttribute?.('aria-hidden', 'true');
  unavailable.appendChild(unavailableIcon);
  const unavailableName = createElement(doc, 'span', 'modify-attachment-name');
  unavailableName.textContent = summary.name;
  unavailable.appendChild(unavailableName);
  unavailable.appendChild(doc.createTextNode(' ' + msg('modify.attachments.unavailable')));
  body.appendChild(unavailable);

  const actions = createElement(doc, 'span', 'modify-attachment-actions');
  setData(actions, 'attachmentActions', '');
  const use = createElement(doc, 'button', 'modify-attachment-use');
  use.setAttribute?.('type', 'button');
  setData(use, 'attachmentUse', '');
  use.setAttribute?.('aria-pressed', 'false');
  use.setAttribute?.('aria-label', msg('modify.attachments.useAgainAria', { name: summary.name }));
  use.textContent = msg('modify.attachments.useAgain');
  const remove = createElement(doc, 'button', 'modify-attachment-remove');
  remove.setAttribute?.('type', 'button');
  setData(remove, 'attachmentRemove', '');
  remove.setAttribute?.('aria-label', msg('modify.attachments.removeAria', { name: summary.name }));
  remove.textContent = msg('modify.attachments.remove');
  actions.appendChild(use);
  actions.appendChild(remove);
  body.appendChild(actions);

  if (summary.unavailable) markUnavailableItem(item);
  return item;
}

/** renderAttachmentGroup builds the message attachment list for live rows. */
export function renderAttachmentGroup(attachments, { inherited = false, turnId = '' } = {}) {
  const summaries = normalizeSummaries(attachments);
  if (!summaries.length) return null;
  const doc = typeof document !== 'undefined' ? document : null;
  if (!doc) return null;
  const group = createElement(doc, 'div', 'modify-attachments' + (inherited ? ' is-inherited' : ''));
  setData(group, 'attachments', '');
  setBooleanData(group, 'inherited', inherited);
  if (turnId) setData(group, 'turnId', turnId);
  if (inherited) {
    const note = createElement(doc, 'span', 'modify-attachments-inherited');
    note.textContent = msg('modify.attachments.inheritedLabel');
    group.appendChild(note);
  }
  const list = createElement(doc, inherited ? 'span' : 'ul', inherited ? 'modify-attachment-chips' : 'modify-attachment-list');
  if (!inherited) list.setAttribute?.('aria-label', msg('modify.attachments.listAria'));
  for (const summary of summaries) list.appendChild(createAttachmentItem(doc, summary, inherited));
  group.appendChild(list);
  return group;
}

function markUnavailableItem(item) {
  classes(item, 'is-unavailable');
  setBooleanData(item, 'unavailable', true);
  for (const selector of ['[data-attachment-open]', '[data-attachment-use]', '[data-attachment-remove]', '[data-attachment-actions]']) {
    for (const control of queryAll(item, selector)) {
      hidden(control, true);
      control.disabled = true;
    }
  }
  const unavailable = item.querySelector?.('[data-attachment-unavailable]');
  if (unavailable) hidden(unavailable, false);
  const preview = item.querySelector?.('[data-attachment-preview]');
  if (preview) {
    for (const image of queryAll(preview, 'img')) image.removeAttribute?.('src');
    preview.replaceChildren?.();
    if (preview.classList) preview.classList.remove('is-loaded');
  }
}

/** createAttachmentViews owns lazy previews, downloads and confirmed removal. */
export function createAttachmentViews({
  artifactId,
  fetch = (path, options) => apiFetch(path, options),
  confirm: ask = message => (typeof window !== 'undefined' && typeof window.confirm === 'function' ? window.confirm(message) : false),
  confirmMessage = summary => msg('modify.attachments.removeConfirm', { name: summary.name })
} = {}) {
  const urls = new Map();
  const pending = new Map();
  const epochs = new Map();
  // Removal tombstones outlive the DOM node: a retained replay or lazy
  // hydration must not resurrect a file whose bytes are gone.
  const tombstones = new Set();
  // Preview elements wait in this map until they approach the viewport. The
  // browser's lazy image loading only defers decoding, not these authenticated
  // fetches, so an observer owns the fetch instead.
  const previewWatchers = new Map();
  let previewObserver = null;
  let disposed = false;

  const cacheKey = (sessionId, attachmentId) => String(sessionId || '') + '\u0000' + String(attachmentId || '');

  function epochFor(key) {
    let token = epochs.get(key);
    if (!token) {
      token = {};
      epochs.set(key, token);
    }
    return token;
  }

  function revokeKey(key) {
    const url = urls.get(key);
    if (url) revokeURL(url);
    urls.delete(key);
    pending.delete(key);
    epochs.set(key, {});
  }

  function cancelPreviewWaits(attachmentId = null) {
    const suffix = attachmentId === null ? null : String(attachmentId);
    for (const [item, waiting] of previewWatchers) {
      if (suffix !== null && waiting.attachmentId !== suffix) continue;
      previewWatchers.delete(item);
      previewObserver?.unobserve?.(item);
    }
  }

  function tombstone(attachmentId) {
    const id = String(attachmentId || '');
    if (id) tombstones.add(id);
    return id;
  }

  function isTombstoned(attachmentId) {
    return tombstones.has(String(attachmentId || ''));
  }

  function forgetAttachment(attachmentId) {
    const id = tombstone(attachmentId);
    if (!id) return;
    const suffix = '\u0000' + id;
    const keys = new Set([...urls.keys(), ...pending.keys()]);
    for (const key of keys) if (key.endsWith(suffix)) revokeKey(key);
    cancelPreviewWaits(id);
  }

  function clear() {
    const keys = new Set([...urls.keys(), ...pending.keys()]);
    for (const key of keys) revokeKey(key);
    cancelPreviewWaits();
  }

  function observerConstructor() {
    if (typeof IntersectionObserver === 'function') return IntersectionObserver;
    if (typeof window !== 'undefined' && typeof window.IntersectionObserver === 'function') {
      return window.IntersectionObserver;
    }
    return null;
  }

  function ensurePreviewObserver() {
    if (previewObserver) return previewObserver;
    const Observer = observerConstructor();
    if (!Observer) return null;
    previewObserver = new Observer(entries => {
      for (const entry of entries || []) {
        const item = entry.target;
        if (!entry?.isIntersecting) {
          if (item?.isConnected === false) {
            previewWatchers.delete(item);
            previewObserver?.unobserve?.(item);
          }
          continue;
        }
        const waiting = previewWatchers.get(item);
        if (!waiting) continue;
        previewWatchers.delete(item);
        previewObserver?.unobserve?.(item);
        waiting.start();
      }
    }, { rootMargin: '240px 0px' });
    return previewObserver;
  }

  function missingSummary(item) {
    const summary = summaryFromElement(item);
    if (summary && isTombstoned(summary.id)) summary.unavailable = true;
    return summary;
  }

  async function blobURL(sessionId, summary) {
    if (disposed) throw new Error(msg('modify.attachments.unavailable'));
    if (summary.unavailable || isTombstoned(summary.id)) throw new Error(msg('modify.attachments.unavailable'));
    const key = cacheKey(sessionId, summary.id);
    if (urls.has(key)) return urls.get(key);
    if (pending.has(key)) return pending.get(key);
    const token = epochFor(key);
    const loading = (async () => {
      const response = await fetch(attachmentURL(artifactId, sessionId, summary.id), { headers: { Accept: '*/*' } });
      if (!response?.ok) {
        let detail = '';
        try {
          const body = await response.json?.();
          detail = body?.error || body?.message || '';
        } catch {
          // A non-JSON refusal falls back to the catalogued message.
        }
        const failure = new Error(detail || msg('modify.attachments.downloadFailed', { name: summary.name }));
        failure.status = response?.status;
        throw failure;
      }
      const blob = await response.blob();
      if (disposed || epochs.get(key) !== token) throw new Error(msg('modify.attachments.unavailable'));
      const url = createPreviewURL(blob);
      if (url && epochs.get(key) === token && !disposed) urls.set(key, url);
      return url;
    })();
    pending.set(key, loading);
    try {
      return await loading;
    } finally {
      if (pending.get(key) === loading) pending.delete(key);
    }
  }

  function hydrateItem(item, sessionId) {
    const summary = missingSummary(item);
    if (!summary) return;
    const sizeLabel = item.querySelector?.('[data-attachment-size-label]');
    if (sizeLabel) sizeLabel.textContent = formatBytes(summary.size);
    if (summary.unavailable) markUnavailableItem(item);
    const image = isImageAttachment(summary);
    classes(item, image ? 'is-image' : 'is-document');
    const preview = item.querySelector?.('[data-attachment-preview]');
    if (preview && !(preview.children?.length > 0) && !item.classList?.contains('is-inherited')) {
      const doc = documentOf(item) || documentOf(preview);
      if (doc && preview.replaceChildren) {
        const icon = createElement(doc, 'i', 'ph ' + (image ? 'ph-image' : 'ph-file-arrow-down'));
        icon.setAttribute?.('aria-hidden', 'true');
        preview.replaceChildren(icon);
      }
    }
    if (summary.unavailable) return;
    if (item.classList?.contains('is-inherited')) return;
    if (!image) return;
    if (!preview || preview.dataset?.loaded === 'true' || preview.dataset?.loading === 'true') return;
    if (previewWatchers.has(item)) return;
    const start = () => {
      if (disposed || item?.isConnected === false) return;
      const current = summaryFromElement(item);
      if (!current || current.id !== summary.id || current.unavailable) {
        if (current?.unavailable) forgetAttachment(summary.id);
        return;
      }
      if (preview.dataset?.loaded === 'true' || preview.dataset?.loading === 'true') return;
      if (preview.dataset) preview.dataset.loading = 'true';
      blobURL(sessionId, summary).then(url => {
        if (disposed || !url) return;
        const latest = summaryFromElement(item);
        if (!latest || latest.id !== summary.id || latest.unavailable) {
          if (latest?.unavailable) forgetAttachment(summary.id);
          return;
        }
        if (preview.dataset) preview.dataset.loading = 'false';
        if (preview.dataset) preview.dataset.loaded = 'true';
        const doc = documentOf(item) || documentOf(preview);
        if (!doc) return;
        const image = doc.createElement('img');
        image.className = 'modify-attachment-thumb';
        image.alt = '';
        image.setAttribute?.('loading', 'lazy');
        image.setAttribute?.('draggable', 'false');
        image.src = url;
        if (preview.replaceChildren) preview.replaceChildren(image);
        else {
          preview.textContent = '';
          preview.appendChild?.(image);
        }
        classes(preview, 'is-loaded');
      }).catch(() => {
        if (preview.dataset) preview.dataset.loading = 'false';
        if (summaryFromElement(item)?.unavailable) return;
        classes(preview, 'is-failed');
      });
    };
    const observer = ensurePreviewObserver();
    if (!observer) {
      start();
      return;
    }
    previewWatchers.set(item, { attachmentId: summary.id, start });
    observer.observe?.(item);
  }

  function hydrate(root, sessionId) {
    if (!root || !sessionId) return;
    const items = queryAll(root, '[data-attachment-item]');
    if (root.matches?.('[data-attachment-item]') && !items.includes(root)) items.push(root);
    for (const item of items) hydrateItem(item, sessionId);
  }

  function markUnavailable(root, attachmentId) {
    forgetAttachment(attachmentId);
    if (!root) return;
    const items = queryAll(root, '[data-attachment-item]');
    if (root.matches?.('[data-attachment-item]') && !items.includes(root)) items.push(root);
    for (const item of items) {
      const summary = missingSummary(item);
      if (summary?.id === attachmentId) markUnavailableItem(item);
    }
  }

  async function download(sessionId, summary) {
    const url = await blobURL(sessionId, summary);
    if (!url) throw new Error(msg('modify.attachments.downloadFailed', { name: summary.name }));
    const doc = typeof document !== 'undefined' ? document : null;
    if (!doc) return;
    const link = doc.createElement('a');
    link.href = url;
    link.download = summary.name;
    link.rel = 'noopener';
    if (doc.body?.appendChild) doc.body.appendChild(link);
    link.click?.();
    link.remove?.();
  }

  async function removeAttachment(root, sessionId, summary) {
    let allowed = false;
    try { allowed = await ask(confirmMessage(summary)); } catch { allowed = false; }
    if (!allowed) return { removed: false, cancelled: true };
    let response;
    try {
      response = await fetch(attachmentURL(artifactId, sessionId, summary.id), { method: 'DELETE' });
    } catch {
      return { removed: false, message: msg('modify.attachments.removeFailed', { name: summary.name }) };
    }
    if (!response?.ok) {
      let detail = '';
      try {
        const body = await response.json?.();
        detail = body?.error || body?.message || '';
      } catch {
        // An empty or non-JSON refusal falls back to the catalogued message.
      }
      return { removed: false, message: detail || msg('modify.attachments.removeFailed', { name: summary.name }) };
    }
    let state = {};
    if (response.status !== 204) {
      try { state = (await response.json?.()) || {}; } catch { state = {}; }
    }
    markUnavailable(root, summary.id);
    if (typeof document !== 'undefined' && typeof CustomEvent === 'function') {
      document.dispatchEvent(new CustomEvent('exhibit:attachment-removed', {
        detail: { artifactId, sessionId, attachmentId: summary.id, state }
      }));
    }
    return { removed: true, state };
  }

  async function handleClick(event, { sessionId, root = null, onUse, onRemoved, onError } = {}) {
    const target = event?.target;
    if (!target?.closest) return false;
    const item = target.closest('[data-attachment-item]');
    if (!item) return false;
    const summary = missingSummary(item);
    if (!summary) return false;
    if (target.closest('[data-attachment-use]')) {
      event.preventDefault?.();
      if (!summary.unavailable) onUse?.(summary, item);
      return true;
    }
    if (target.closest('[data-attachment-remove]')) {
      event.preventDefault?.();
      if (summary.unavailable) return true;
      const result = await removeAttachment(root, sessionId, summary);
      if (result.removed) onRemoved?.(summary, result, item);
      else if (!result.cancelled && result.message) onError?.(result.message, result, summary);
      return true;
    }
    if (target.closest('[data-attachment-open]')) {
      event.preventDefault?.();
      try {
        await download(sessionId, summary);
      } catch (error) {
        onError?.(error?.message || msg('modify.attachments.downloadFailed', { name: summary.name }), error, summary);
      }
      return true;
    }
    return false;
  }

  function dispose() {
    disposed = true;
    clear();
    previewObserver?.disconnect?.();
    previewObserver = null;
  }

  return { hydrate, markUnavailable, handleClick, blobURL, download, removeAttachment, forgetAttachment, clear, dispose };
}
