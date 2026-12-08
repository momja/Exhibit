// Browser message lookup for first-party gallery and editor copy.
//
// English strings live in messages-en.js. Page scripts ask for a flat,
// semantic key and pass any dynamic values separately, so a translator can
// reorder them. Modules import `msg` from here; the helper also publishes it
// on the global object for classic scripts (api.js), which call it only from
// event handlers and so always run after this deferred module has evaluated.
import english from './messages-en.js';

const catalogs = { en: english };
const fallback = 'en';

function locale() {
  if (typeof document === 'undefined') return fallback;
  const lang = (document.documentElement?.lang || '').toLowerCase();
  if (catalogs[lang]) return lang;
  const base = lang.split('-')[0];
  return catalogs[base] ? base : fallback;
}

// msg returns one English message. Values in {braces} are replaced from
// params; an unknown key is returned as-is so a missing entry is visible in
// the page instead of blanking the text around it.
export function msg(key, params) {
  const template = catalogs[locale()][key];
  if (template === undefined) return key;
  if (params === undefined) return template;
  return template.replace(/\{([A-Za-z0-9_]+)\}/g, (match, name) =>
    Object.prototype.hasOwnProperty.call(params, name) ? String(params[name]) : match);
}

globalThis.msg = msg;
