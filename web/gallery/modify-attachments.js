/* Shared helpers for Modify's private conversation files (Exh-b81t).
 *
 * This module stays small and display-only: supported types and limits,
 * summary normalization, browser-memory preview URLs, and file-size wording.
 * No bytes leave the browser here, and no upload starts before Send.
 */
import { msg, formatNumber } from './messages.js';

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

const previewURLs = new WeakMap();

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

/** normalizeSummary keeps only the fields wire summaries use, never bytes. */
export function normalizeSummary(raw) {
  if (!raw || typeof raw !== 'object') return null;
  const id = String(raw.id ?? raw.ID ?? raw.attachment_id ?? '').trim();
  if (!id) return null;
  const name = String(raw.name ?? raw.Name ?? id) || id;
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
  if (!file || typeof file !== 'object') return null;
  const rawName = String(file.name || '').trim();
  const mimeType = attachmentMimeType(rawName, file.type);
  const summary = { name: rawName, mime_type: mimeType };
  if (!isSupportedAttachment(summary)) return null;
  const size = Number(file.size);
  return {
    file,
    name: rawName || msg('modify.attachments.unnamedFile'),
    mime_type: mimeType,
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

/** formatBytes phrases a byte count for the page locale, such as "5 MiB". */
export function formatBytes(value) {
  const n = Number(value);
  if (!Number.isFinite(n)) return '';
  if (n < 1024) return formatNumber(Math.max(0, Math.round(n))) + ' B';
  const units = ['KiB', 'MiB', 'GiB', 'TiB', 'PiB', 'EiB'];
  let div = 1024;
  let exp = 0;
  for (let m = Math.floor(n / 1024); m >= 1024 && exp < units.length - 1; m = Math.floor(m / 1024)) {
    div *= 1024;
    exp++;
  }
  return formatNumber(n / div, { maximumFractionDigits: 1, minimumFractionDigits: 0 }) + ' ' + units[exp];
}

/** previewURLFor returns (or creates) the browser-only object URL for a File. */
export function previewURLFor(file, create = false) {
  if (!file || typeof file !== 'object') return '';
  let url = previewURLs.get(file) || '';
  if (!url && create) {
    try {
      if (typeof URL !== 'undefined' && typeof URL.createObjectURL === 'function') {
        url = URL.createObjectURL(file) || '';
        if (url) previewURLs.set(file, url);
      }
    } catch {
      // A browser without object URLs still sends the file, just without a thumb.
    }
  }
  return url;
}

/** releasePreview revokes one file's preview URL, once. */
export function releasePreview(file) {
  if (!file || typeof file !== 'object') return;
  const url = previewURLs.get(file);
  if (!url) return;
  previewURLs.delete(file);
  try {
    if (typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') URL.revokeObjectURL(url);
  } catch {
    // Revoking a URL that already went away is harmless.
  }
}

/** releaseAttachmentFiles releases preview URLs on draft attachments. */
export function releaseAttachmentFiles(attachments) {
  for (const item of Array.isArray(attachments) ? attachments : []) {
    if (item?.file) releasePreview(item.file);
  }
}
