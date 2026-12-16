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
import english from './messages-en.json' with { type: 'json' };
import { formatList, msg } from './messages.js';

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
  assert.equal(msg('payload.imageSize', { size: 4 }), 'Each image is limited to 4 MB. Downscale it in a canvas before sending.');
});

test('an unknown key is shown, not blanked', () => {
  assert.equal(msg('nope.notAKey'), 'nope.notAKey');
});

test('a placeholder with no value stays visible', () => {
  assert.equal(msg('payload.imageSize', { bytes: 4 }), 'Each image is limited to {size} MB. Downscale it in a canvas before sending.');
  assert.equal(msg('payload.imageSize'), 'Each image is limited to {size} MB. Downscale it in a canvas before sending.');
});

test('values may be any type and are not re-scanned for placeholders', () => {
  assert.equal(msg('payload.imageSize', { size: 4.5 }), 'Each image is limited to 4.5 MB. Downscale it in a canvas before sending.');
  assert.equal(msg('payload.imageSize', { size: '{scope}' }), 'Each image is limited to {scope} MB. Downscale it in a canvas before sending.');
});

test('a plural message picks its form from count, in the page locale', () => {
  assert.equal(msg('state.summary', { count: 1 }), 'Saved data · 1 key');
  assert.equal(msg('state.summary', { count: 3 }), 'Saved data · 3 keys');
  assert.equal(msg('state.summary', { count: 0 }), 'Saved data · 0 keys');
  // count is formatted with the locale's grouping, not printed raw.
  assert.equal(withLanguage('en-US', () => msg('state.summary', { count: 1234 })), 'Saved data · 1,234 keys');
  // No count: the general form, with the placeholder left visible.
  assert.equal(msg('state.summary'), 'Saved data · {count} keys');
});

test('a list is joined the way the locale writes one', () => {
  assert.equal(withLanguage('en-US', () => formatList(['a', 'b', 'c'])), 'a, b, and c');
  assert.equal(withLanguage('en-US', () => formatList(['a', 'b'])), 'a and b');
  assert.equal(withLanguage('en-US', () => formatList(['a', 'b'], 'unit')), 'a, b');
});

test('a page language without a catalog falls back to English', () => {
  for (const lang of ['en', 'en-US', 'en-GB', 'fr', '']) {
    assert.equal(withLanguage(lang, () => msg('tags.added')), 'Tag added.', lang);
  }
});

// Every wording of an entry: its message, or each of its plural forms. The
// description is for the translator and never rendered.
function wordings(entry) {
  return entry.message !== undefined
    ? [entry.message]
    : Object.entries(entry).filter(([name]) => name !== 'description').map(([, text]) => text);
}

const isPlural = entry => entry.message === undefined;

// The values a message takes: every placeholder any form names, since a
// translation may need a value in one plural form that English uses in
// another, plus `count` for a plural entry, which chooses the form even where
// no form shows the number.
function placeholders(entry) {
  const texts = wordings(entry);
  const named = texts.flatMap(text => [...text.matchAll(/\{([A-Za-z0-9_]+)\}/g)].map(m => m[1]));
  return [...new Set(isPlural(entry) ? ['count', ...named] : named)];
}

test('plural entries are well formed and whole', () => {
  const problems = [];
  for (const [key, entry] of Object.entries(english)) {
    if (!isPlural(entry)) {
      if (Object.keys(entry).some(name => name !== 'message' && name !== 'description')) {
        problems.push(key + ': a message entry has no plural forms');
      }
      continue;
    }
    if (typeof entry.other !== 'string') problems.push(key + ': no "other" form');
    for (const form of Object.keys(entry).filter(name => name !== 'description')) {
      if (!['zero', 'one', 'two', 'few', 'many', 'other'].includes(form) && !/^=\d+$/.test(form)) {
        problems.push(key + ': unknown plural form ' + form);
      }
    }
  }
  assert.deepEqual(problems, []);
});

// A sentence assembled from pieces cannot be translated: word order, agreement
// and punctuation all differ between languages. So no entry is a fragment
// meant to be glued to another.
test('messages are whole sentences, not pieces', () => {
  const problems = [];
  for (const [key, entry] of Object.entries(english)) {
    if (/(?:[_.](?:prefix|suffix|before|after|lead|tail)|[a-z](?:Prefix|Suffix|Before|After|Lead|Tail))$/.test(key)) {
      problems.push(key + ': fragment key');
    }
    for (const text of wordings(entry)) {
      if (text !== text.trimStart() || text.replace(/\n$/, '') !== text.replace(/\n$/, '').trimEnd()) {
        problems.push(key + ': leading or trailing space');
      }
    }
  }
  assert.deepEqual(problems, []);
});

// The problems with each msg and msgFragment call in one script's source.
// A key chosen by a condition (`msg(one ? 'a' : 'b')`) still names a literal
// per branch. Any other key must be one whole literal: a computed key, even a
// literal with something added to it, can't be checked, so it is a problem.
function scriptKeyProblems(file, source) {
  const problems = [];
  for (const found of source.matchAll(/(?<![\w.])(msg|msgFragment)\s*\(/g)) {
    const call = callBody(source, found.index + found[0].length - 1);
    if (call === null) continue;
    const choice = call.match(/^\s*(?:[^'"?,]|'[^']*'|"[^"]*")+\?\s*['"]([^'"]+)['"]\s*:\s*['"]([^'"]+)['"]\s*(?=,|$)/);
    const literal = choice || call.match(/^\s*['"]([^'"]+)['"]\s*(?=,|$)/);
    if (!literal) {
      problems.push(file + ': computed key in ' + found[1] + '(' + call.slice(0, 40));
      continue;
    }
    const keys = literal.slice(1).filter(Boolean);
    const rest = call.slice(literal[0].length);
    const supplied = rest.match(/^\s*,\s*\{/)
      ? boundNames(callBody(rest, rest.indexOf('{')) ?? '')
      : [];
    for (const key of keys) {
      const template = english[key];
      if (template === undefined) {
        problems.push(file + ': missing key ' + key);
        continue;
      }
      const needed = placeholders(template);
      const missing = needed.filter(name => !supplied.includes(name));
      const extra = supplied.filter(name => !needed.includes(name));
      if (missing.length || extra.length) {
        problems.push(file + ': ' + key + ' needs {' + needed + '} but passes {' + supplied + '}');
      }
    }
  }
  return problems;
}

test('every page-script key exists, with exactly the placeholders it passes', () => {
  const problems = [];
  for (const directory of scripts) {
    for (const file of readdirSync(directory)) {
      // messages.js defines msg and msgFragment; every other call is checked.
      if (!file.endsWith('.js') || file === 'messages.js') continue;
      const source = readFileSync(path.join(directory, file), 'utf8');
      problems.push(...scriptKeyProblems(path.join(directory, file), source));
    }
  }
  assert.deepEqual(problems, []);
});

test('a key built from pieces is reported, not read as its first literal', () => {
  const computed = [
    "msg('tags.removed' + '.bad')",
    "msg('tags.removed' + suffix, { name })",
    "msg(done ? 'tags.added' : 'tags.removed' + '.bad')",
    'msg(key)',
    'msg(`tags.${kind}`)',
    "msg ('tags.removed' + suffix)",
    'msgFragment\n(key)',
  ];
  for (const call of computed) {
    assert.match(scriptKeyProblems('sample.js', call).join('\n'), /computed key/, call);
  }
  const literal = scriptKeyProblems('sample.js', "msg( 'tags.refreshed' ) + msg(a ? 'tags.refreshed' : 'tags.refreshed')");
  assert.deepEqual(literal.filter(problem => /computed/.test(problem)), []);
});

// Keys are dotted lowerCamel segments, the same convention as the server's
// catalogs: the area, then what the message is.
test('catalog keys are dotted lowerCamel', () => {
  const bad = Object.keys(english).filter(key => !key.split('.').every(part => /^[a-z][A-Za-z0-9]*$/.test(part)));
  assert.deepEqual(bad, []);
});

// A translator sees a key and an English sentence, and neither says who reads
// it, where, or what a value will be. Every entry carries a description that
// names each of its placeholders.
test('every entry describes itself for its translator', () => {
  const undescribed = Object.keys(english).filter(key => !String(english[key].description ?? '').trim());
  assert.deepEqual(undescribed, []);
  const padded = Object.keys(english).filter(key => english[key].description !== english[key].description.trim());
  assert.deepEqual(padded, []);
  const unexplained = Object.entries(english).flatMap(([key, entry]) =>
    placeholders(entry).filter(name => !entry.description?.includes('{' + name + '}')).map(name => key + ' {' + name + '}'));
  assert.deepEqual(unexplained, []);
});

// A duplicated key is silently overwritten by the second definition, which
// would leave one surface's copy rendering another's phrase. JSON.parse keeps
// the last silently, so the keys are counted in the file's text.
test('the catalog defines each key once', () => {
  const source = readFileSync(path.join(here, 'messages-en.json'), 'utf8');
  const defined = [...source.matchAll(/^ {2}"([A-Za-z0-9_.]+)":/gm)].map(m => m[1]);
  const duplicates = defined.filter((key, index) => defined.indexOf(key) !== index);
  assert.deepEqual(duplicates, []);
  assert.equal(defined.length, Object.keys(english).length);
});

// A key nothing asks for is dead copy a translator would still be paid to
// translate. Keys are named in page scripts as quoted literals.
test('every catalog key is used by a page script', () => {
  let sources = '';
  for (const directory of scripts) {
    for (const file of readdirSync(directory)) {
      if (!file.endsWith('.js') || file.includes('.test.')) continue;
      sources += readFileSync(path.join(directory, file), 'utf8');
    }
  }
  const unused = Object.keys(english).filter(key => !sources.includes("'" + key + "'") && !sources.includes('"' + key + '"'));
  assert.deepEqual(unused, []);
});
