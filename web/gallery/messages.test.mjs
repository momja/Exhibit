/* The browser message catalog, held to the two promises the page scripts rely
 * on: a key that exists renders its English phrase with the caller's values in
 * it, and a key that does not exist is visible rather than silent.
 *
 * The last test is the one that protects a translation from a refactor: every
 * page script names its copy by key, so a key renamed in one place and not the
 * other, or a placeholder added to a phrase and not to its call, would ship as
 * "edit.saved" or "{title}" on a real page. It reads the source files, not the
 * built copies, because the invariant belongs to the source.
 */
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import english from './messages-en.js';
import { msg } from './messages.js';

const here = path.dirname(fileURLToPath(import.meta.url));
const scripts = [here, path.join(here, '..', 'editor')];

// Locale selection reads document.documentElement.lang, so a test stands in a
// document with just that much of it. messages.js consults it per call.
function withLanguage(lang, run) {
  const had = 'document' in globalThis;
  const previous = globalThis.document;
  globalThis.document = { documentElement: { lang } };
  try {
    return run();
  } finally {
    if (had) globalThis.document = previous;
    else delete globalThis.document;
  }
}

// The returned text of one call expression: everything between the parentheses
// that open at `start`, so a value containing a comma, a quote, or another call
// cannot be mistaken for the end of the argument list.
function callBody(source, start) {
  let depth = 0;
  let quote = null;
  for (let i = start; i < source.length; i++) {
    const character = source[i];
    if (quote) {
      if (character === '\\') { i++; continue; }
      if (character === quote) quote = null;
      continue;
    }
    if (character === '"' || character === "'" || character === '`') { quote = character; continue; }
    if ('([{'.includes(character)) { depth++; continue; }
    if (')]}'.includes(character)) {
      depth--;
      if (depth === 0) return source.slice(start + 1, i);
    }
  }
  return null;
}

// Names bound at the top level of an object literal, shorthand included, so a
// `{ title }` call is read the same as `{ title: title }`.
function boundNames(objectBody) {
  const names = [];
  let depth = 0;
  let quote = null;
  let part = '';
  const flush = () => {
    const name = part.split(':')[0].trim();
    if (name) names.push(name);
    part = '';
  };
  for (let i = 0; i < objectBody.length; i++) {
    const character = objectBody[i];
    if (quote) {
      part += character;
      if (character === '\\') { part += objectBody[++i] ?? ''; continue; }
      if (character === quote) quote = null;
      continue;
    }
    if (character === '"' || character === "'" || character === '`') { quote = character; part += character; continue; }
    if ('([{'.includes(character)) { depth++; part += character; continue; }
    if (')]}'.includes(character)) { depth--; part += character; continue; }
    if (character === ',' && depth === 0) { flush(); continue; }
    part += character;
  }
  flush();
  return names;
}

test('a message renders its English phrase with the caller\'s values', () => {
  assert.equal(msg('tags.added'), 'Tag added.');
  assert.equal(msg('state.summaryMany', { count: 3 }), 'Saved data · 3 keys');
});

test('an unknown key is shown, not blanked', () => {
  assert.equal(msg('nope.notAKey'), 'nope.notAKey');
});

test('a placeholder with no value stays visible', () => {
  assert.equal(msg('state.summaryMany', { keys: 3 }), 'Saved data · {count} keys');
  assert.equal(msg('state.summaryMany'), 'Saved data · {count} keys');
});

test('values may be any type and are not re-scanned for placeholders', () => {
  assert.equal(msg('state.summaryOne', { count: 1 }), 'Saved data · 1 key');
  assert.equal(msg('state.summaryOne', { count: '{scope}' }), 'Saved data · {scope} key');
});

test('a page language without a catalog falls back to English', () => {
  for (const lang of ['en', 'en-GB', 'fr', '']) {
    assert.equal(withLanguage(lang, () => msg('tags.added')), 'Tag added.', lang);
  }
});

test('every page-script key exists, with exactly the placeholders it passes', () => {
  const problems = [];
  for (const directory of scripts) {
    for (const file of readdirSync(directory)) {
      if (!file.endsWith('.js') || file === 'messages-en.js') continue;
      const source = readFileSync(path.join(directory, file), 'utf8');
      for (let at = source.indexOf('msg('); at >= 0; at = source.indexOf('msg(', at + 4)) {
        // A key chosen by a condition (`msg(one ? 'a' : 'b')`) still names a
        // literal per branch, so only a computed key is skipped.
        if (/\w/.test(source[at - 1] ?? '')) continue;
        const call = callBody(source, at + 3);
        if (call === null) continue;
        const literal = call.match(/^\s*['"]([^'"]+)['"]/);
        if (!literal) continue;
        const [, key] = literal;
        const template = english[key];
        if (template === undefined) {
          problems.push(path.join(directory, file) + ': missing key ' + key);
          continue;
        }
        const rest = call.slice(literal[0].length);
        const supplied = rest.match(/^\s*,\s*\{/)
          ? boundNames(callBody(rest, rest.indexOf('{')) ?? '')
          : [];
        const needed = [...new Set([...String(template).matchAll(/\{([A-Za-z0-9_]+)\}/g)].map(m => m[1]))];
        const missing = needed.filter(name => !supplied.includes(name));
        const extra = supplied.filter(name => !needed.includes(name));
        if (missing.length || extra.length) {
          problems.push(path.join(directory, file) + ': ' + key +
            ' needs {' + needed + '} but passes {' + supplied + '}');
        }
      }
    }
  }
  assert.deepEqual(problems, []);
});

// A duplicated key is silently overwritten by the second definition, which
// would leave one surface's copy rendering another's phrase.
test('the catalog defines each key once', () => {
  const source = readFileSync(path.join(here, 'messages-en.js'), 'utf8');
  const defined = [...source.matchAll(/^\s*['"]([A-Za-z0-9_.]+)['"]\s*:/gm)].map(m => m[1]);
  const duplicates = defined.filter((key, index) => defined.indexOf(key) !== index);
  assert.deepEqual(duplicates, []);
  assert.equal(defined.length, Object.keys(english).length);
});
