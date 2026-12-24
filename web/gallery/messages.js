// Browser message lookup for first-party gallery and editor copy.
//
// English strings live in messages-en.json, each entry a message (or its
// plural forms) and a description for the translator. Page scripts ask for a
// flat, semantic key and pass any dynamic values separately, by name, so a
// translator can reorder them; a sentence is never assembled from pieces.
// Modules import `msg` from here; the helper also publishes it on the global
// object for classic scripts (api.js), which call it only from event handlers
// and so always run after this deferred module has evaluated.
//
// The locale is the page's <html lang>, which the server sets (en-US today).
// It picks the catalog and the plural and number rules. A message whose
// wording depends on a number carries CLDR plural forms instead of a message,
// { one: '…', other: '…' }, chosen from params.count; an exact value such as
// '=0' takes precedence, as in ICU MessageFormat.
import english from './messages-en.json' with { type: 'json' };

const catalogs = { 'en-US': english, en: english };
const fallback = 'en-US';

/** The page's locale, as the server rendered it into <html lang>. */
export function locale() {
  if (typeof document === 'undefined') return fallback;
  const lang = document.documentElement?.lang || '';
  return lang || fallback;
}

function catalog(lang) {
  if (catalogs[lang]) return catalogs[lang];
  const base = lang.split('-')[0].toLowerCase();
  return catalogs[base] || catalogs[fallback];
}

function intlLocale(lang) {
  try { return Intl.getCanonicalLocales(lang)[0] || fallback; } catch { return fallback; }
}

/**
 * formatNumber formats a quantity with the page locale's digit grouping.
 * options are Intl.NumberFormat options, such as a fixed number of decimals
 * or style 'percent'.
 */
export function formatNumber(value, options) {
  return new Intl.NumberFormat(intlLocale(locale()), options).format(value);
}

/** formatDateTime writes a date and time as the page locale does. */
export function formatDateTime(date) {
  return date.toLocaleString(intlLocale(locale()));
}

/** formatBytes phrases a byte count for someone reading the page, such as
 * "5.4 MiB" or "123 B", using the locale's decimal separator. */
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

function template(key, params) {
  const lang = locale();
  const entry = catalog(lang)[key];
  if (entry === undefined) return undefined;
  if (entry.message !== undefined) return entry.message;
  const count = Number(params?.count);
  if (!Number.isFinite(count)) return entry.other;
  if (entry['=' + count] !== undefined) return entry['=' + count];
  const form = new Intl.PluralRules(intlLocale(lang)).select(count);
  return entry[form] ?? entry.other;
}

function display(name, value) {
  return name === 'count' && typeof value === 'number' ? formatNumber(value) : String(value);
}

// parts splits a message into literal text and the values it names, leaving a
// placeholder with no value visible, as text.
function parts(text, params) {
  const out = [];
  let last = 0;
  for (const match of text.matchAll(/\{([A-Za-z0-9_]+)\}/g)) {
    const [whole, name] = match;
    if (!params || !Object.prototype.hasOwnProperty.call(params, name)) continue;
    out.push(text.slice(last, match.index), { name, value: params[name] });
    last = match.index + whole.length;
  }
  out.push(text.slice(last));
  return out;
}

/**
 * formatList joins values as the page locale writes a list ("a, b, and c" in
 * English), so a message takes the whole list as one value. type 'unit' drops
 * the conjunction ("a, b, c"), for a list of separate items rather than a
 * phrase.
 */
export function formatList(values, type = 'conjunction') {
  return new Intl.ListFormat(intlLocale(locale()), { type }).format(values.map(String));
}

/**
 * msg returns one message as plain text. Values in {braces} are replaced from
 * params; an unknown key is returned as-is so a missing entry is visible in
 * the page instead of blanking the text around it.
 */
export function msg(key, params) {
  const text = template(key, params);
  if (text === undefined) return key;
  return parts(text, params).map(part => typeof part === 'string' ? part : display(part.name, part.value)).join('');
}

/**
 * msgFragment returns one message as a DocumentFragment, for a sentence that
 * puts markup around one of its values. A Node value is inserted as it is;
 * every other value and all of the message's text become text nodes, so
 * nothing in the copy or the values is parsed as markup.
 */
export function msgFragment(key, params) {
  const text = template(key, params) ?? key;
  const fragment = document.createDocumentFragment();
  for (const part of parts(text, params)) {
    if (typeof part === 'string') {
      if (part) fragment.append(document.createTextNode(part));
    } else if (part.value && typeof part.value === 'object' && 'nodeType' in part.value) {
      fragment.append(part.value);
    } else {
      fragment.append(document.createTextNode(display(part.name, part.value)));
    }
  }
  return fragment;
}

globalThis.msg = msg;
