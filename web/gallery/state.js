/* Artifact state inspector — the edit page's typed view of the state an
 * artifact wrote through localStorage (av-hg5f). Served from the app origin at
 * /assets/gallery/state.js, after edit.js, and reads the per-request globals
 * the page's inline bootstrap defines: TOKEN/READ_ONLY (this visitor's API
 * credential, spent through api.js's apiFetch — av-5imk), ID, TITLE.
 *
 * Two rules shape everything below.
 *
 * 1. No raw-text editing, ever. State is a flat key/value map of strings, but
 *    artifacts almost always store JSON, so each value is parsed and rendered
 *    through the control its shape implies — a list as a list, a number as a
 *    number. A hand-typed JSON blob is precisely the corruption this panel
 *    exists to undo, so a value the form model can't represent renders
 *    read-only (and stays deletable) rather than falling back to a textarea.
 *
 * 2. Keys and values are artifact-controlled text rendered on the *app*
 *    origin. Every one of them reaches the DOM through createElement +
 *    textContent; nothing here interpolates them into markup. Same reasoning
 *    as edit.js's buildOriginRow (av-tux9).
 *
 * Nothing is written until Save: edits mutate an in-memory working copy, and
 * Cancel rebuilds that copy from the last server-confirmed serialization —
 * which is exactly what a page reload would show.
 */

import { apiFetch } from './api-module.js';
import { waitForStateOperation, withStateOperation } from './state-operations.js';
import { announceEditorNotice, clearEditorNotice, clearSaveIssue, registerEditorSection, editorChanged, waitForPolicyRefresh } from './editor-session.js';
import { focusAndReveal, recoverFocus } from './focus-reveal.js';
import { msg } from './messages.js';
import { reconcileUnknown } from './unknown-outcome.js';

(function () {
  const panel = document.getElementById('state-panel');
  if (!panel) return;

  const rowsEl = document.getElementById('state-rows');
  const statusEl = document.getElementById('state-status');
  const summaryEl = document.getElementById('state-summary-text');

  // Objects nest, but not without end: past this many levels the labelled-field
  // model stops being readable, and the value falls back to the read-only view.
  const MAX_OBJECT_DEPTH = 3;

  const TYPE_LABELS = {
    string: msg('state.type.text'),
    number: msg('state.type.number'),
    boolean: msg('state.type.trueFalse'),
    list: msg('state.type.list'),
    records: msg('state.type.records'),
    object: msg('state.type.object'),
  };

  let entries = [];   // working copy; see parseEntry
  let loaded = false; // state is fetched on first open, not with the page
  let loadSequence = 0; // only the latest read may replace the working copy

  // --- type inference ---------------------------------------------------
  // describe() maps a parsed value onto the form model, or returns null for
  // "no control can represent this" — the read-only case (AC 3).

  function isPrimitive(v) {
    const t = typeof v;
    return t === 'string' || t === 'number' || t === 'boolean';
  }

  function isPlainObject(v) {
    return v !== null && typeof v === 'object' && !Array.isArray(v);
  }

  function describe(value, depth) {
    if (isPrimitive(value)) return { kind: typeof value };
    if (Array.isArray(value)) return describeArray(value, depth);
    if (isPlainObject(value)) return describeObject(value, depth);
    // null (and nothing else reaches here from JSON.parse): absence has no
    // control that could edit it into something.
    return null;
  }

  function describeArray(items, depth) {
    if (items.every(isPrimitive)) {
      // An empty list has no item to infer from; text is the type a user can
      // always retype into something else.
      return { kind: 'list', item: items.length ? typeof items[0] : 'string' };
    }
    const columns = uniformColumns(items);
    if (columns) return { kind: 'records', columns };
    return null;
  }

  // An array of objects renders as a repeater only when the objects agree on
  // their fields and every field is a primitive — a ragged array has no
  // columns to label, so it is read-only instead.
  function uniformColumns(items) {
    if (!items.length) return null;
    let columns = null;
    for (const item of items) {
      if (!isPlainObject(item)) return null;
      const keys = Object.keys(item);
      if (!keys.every(k => isPrimitive(item[k]))) return null;
      if (columns === null) {
        columns = keys.map(k => ({ key: k, type: typeof item[k] }));
      } else if (columns.length !== keys.length ||
                 !columns.every(c => Object.prototype.hasOwnProperty.call(item, c.key))) {
        return null;
      }
    }
    return columns;
  }

  function describeObject(obj, depth) {
    if (depth >= MAX_OBJECT_DEPTH) return null;
    const fields = [];
    for (const key of Object.keys(obj)) {
      const node = describe(obj[key], depth + 1);
      if (!node) return null; // one unrepresentable branch makes the whole value read-only
      fields.push({ key, node });
    }
    return { kind: 'object', fields };
  }

  // --- entries ----------------------------------------------------------

  // An entry is one (key, value) row's working state.
  //   value  — the parsed JSON value, or the raw string when it wasn't JSON
  //   json   — how to serialize it back: JSON.stringify vs verbatim
  //   saved  — the serialization the server holds, or null for a key added
  //            here; Save writes only where the current serialization differs,
  //            so an untouched value is a true no-op even if the stored text
  //            was formatted differently.
  //   deleted — pending row removal, applied by Save, forgotten by Cancel
  function parseEntry(key, raw) {
    let value, json = true;
    try {
      value = JSON.parse(raw);
    } catch (e) {
      // Not JSON — a plain string, which includes any legacy empty-string
      // tombstones left by the early removeItem that wrote "" instead of
      // deleting (av-ms3r, since fixed). They are indistinguishable from an
      // intentional "" and are shown as what they are: an empty text value
      // the user can delete.
      value = raw;
      json = false;
    }
    const entry = { key, value, json, raw, saved: null, deleted: false };
    entry.saved = serialize(entry);
    return entry;
  }

  function serialize(entry) {
    return entry.json ? JSON.stringify(entry.value) : String(entry.value);
  }

  // The name of one edit, kept across resends of that same edit and
  // renewed only when the submitted value changes — the identity the
  // server honours for a retried write (Exh-3qkq, as in detail.js), so
  // a resend after a lost answer is not taken for a conflict.
  let writeSequence = 0;
  function newWriteName() {
    if (globalThis.crypto?.getRandomValues) {
      return Array.from(crypto.getRandomValues(new Uint8Array(16)), b => b.toString(16).padStart(2, '0')).join('');
    }
    return 'w' + Date.now().toString(36) + (++writeSequence).toString(36);
  }

  function writeNameFor(entry, submitted) {
    if (entry.writeFor !== submitted) {
      entry.writeFor = submitted;
      entry.writeId = newWriteName();
    }
    return entry.writeId;
  }

  function signedOutError() {
    const error = new Error(msg('editorSession.signedOut'));
    error.standalone = true;
    return error;
  }

  // The key-named 5xx failure: flagged where it is created, never
  // recognised later by reading the (translated) message text.
  function saveKeyError(key) {
    const error = new Error(msg('state.saveKeyFailed', { key: key }));
    error.keyNamed = true;
    return error;
  }

  // A write whose answer never arrived, remembered on its entry:
  // {kind, value, expectedRaw, writeId} — value is what the lost PUT
  // carried, expectedRaw the confirmed base it was sent against.
  // Until one read decides it, the entry is unsaved work whenever
  // the screen differs from EITHER: putting the old text back (or
  // undoing a lost delete) is not Saved while the server may hold it.
  function unknownUnsaved(entry) {
    if (!entry.unknownWrite) return false;
    if (entry.unknownWrite.kind === 'delete') return !entry.deleted;
    return serialize(entry) !== entry.unknownWrite.value;
  }

  function conflictError() {
    const error = new Error(msg('state.conflictSave'));
    error.standalone = true;
    error.conflict = true;
    return error;
  }

  function unreachableData() {
    const error = new Error(msg('editorSession.unreachableData'));
    error.standalone = true;
    return error;
  }

  // Decide each unanswered write against ONE read (rules 2+3):
  // server == submitted landed (it becomes the base), == base never
  // arrived (base stands), else conflict — the record stays so every
  // later Save refuses again, and nothing is written. No lost write
  // is ever resent: its receipt cannot say what the server holds now.
  // One read of the whole state map; failure is the unreachable
  // report (a transport TypeError propagates and maps the same way).
  async function readState(timeoutMs = 0) {
    let timer = null;
    let signal;
    if (timeoutMs && typeof AbortController !== 'undefined') {
      const controller = new AbortController();
      signal = controller.signal;
      timer = setTimeout(() => controller.abort(), timeoutMs);
    }
    try {
      const resp = await api('GET', stateURL(), undefined, signal);
      if (resp.status === 401) throw signedOutError();
      if (!resp.ok) throw unreachableData();
      const data = await resp.json().catch(() => null);
      if (!data || typeof data !== 'object') throw unreachableData();
      return data;
    } finally {
      if (timer) clearTimeout(timer);
    }
  }

  async function reconcileUnknownWrites() {
    const uncertain = entries.filter(entry => entry.unknownWrite);
    if (!uncertain.length) return 0;
    const data = await readState();
    let settled = 0;
    for (const entry of uncertain) {
      const unknown = entry.unknownWrite;
      const submitted = unknown.kind === 'delete' ? null : unknown.value;
      const server = Object.prototype.hasOwnProperty.call(data, entry.key) ? data[entry.key] : null;
      const outcome = reconcileUnknown({ base: unknown.expectedRaw, submitted, server });
      if (outcome === 'conflict') throw conflictError();
      entry.unknownWrite = null;
      // The next write is a new write, never a resend of this one:
      // its old write id would be honoured as a receipt for a value
      // the server no longer holds (A->B lost, B->A elsewhere).
      delete entry.writeFor;
      delete entry.writeId;
      settled++;
      if (outcome === 'landed') entry.raw = entry.saved = unknown.kind === 'delete' ? null : unknown.value;
      // Not landed: the confirmed base stands and the ordinary save
      // loop below sends what is on screen now against it.
    }
    return settled;
  }

  function isChanged(entry) {
    return entry.saved === null || serialize(entry) !== entry.saved;
  }

  function zeroFor(kind) {
    switch (kind) {
      case 'number': return 0;
      case 'boolean': return false;
      case 'list': return [];
      case 'object': return {};
      default: return '';
    }
  }

  // --- small DOM helpers ------------------------------------------------

  function el(tag, className) {
    const n = document.createElement(tag);
    if (className) n.className = className;
    return n;
  }

  function icon(name) {
    const i = el('i', 'ph ' + name);
    i.setAttribute('aria-hidden', 'true');
    return i;
  }

  // The shared disclosure caret (panelCaret): right while collapsed, down
  // while open, swapped by the toggle's aria-expanded in edit.css.
  function caret() {
    const span = el('span', 'state-caret');
    span.append(icon('ph-caret-right details-caret-closed'), icon('ph-caret-down details-caret-open'));
    return span;
  }

  function iconButton(glyph, label, className, onClick) {
    const b = el('button', className);
    b.type = 'button';
    b.title = label;
    b.setAttribute('aria-label', label);
    b.appendChild(icon(glyph));
    b.addEventListener('click', onClick);
    return b;
  }

  function moveButton(glyph, label, enabled, onClick) {
    const b = iconButton(glyph, label, 'btn btn-sm btn-sec state-move', onClick);
    b.disabled = !enabled;
    return b;
  }

  function addButton(label, onClick) {
    const b = el('button', 'btn btn-sm btn-sec state-inline-add');
    b.type = 'button';
    b.appendChild(icon('ph-plus'));
    b.appendChild(document.createTextNode(' ' + label));
    b.addEventListener('click', onClick);
    return b;
  }

  function hint(text) {
    const s = el('div', 'text-sm faint');
    s.textContent = text;
    return s;
  }

  // Whether a status is the routine dirty notice is stated by its
  // setter, never guessed back from its wording: phone CSS keeps the
  // routine notice live-only so the dirty bar stays one row, while real
  // messages (errors, results) stay visible on a row of their own.
  function setStatus(text, routine = false) {
    statusEl.textContent = text;
    statusEl.dataset.routine = routine ? 'true' : 'false';
    syncSaveBar();
    editorChanged();
  }

  function stateDirty() {
    // A staged deletion is dirty while it names a confirmed value —
    // or carries an unanswered write a later Save must still check.
    return entries.some(entry => entry.deleted ? (entry.saved !== null || !!entry.unknownWrite) : (isChanged(entry) || unknownUnsaved(entry)));
  }

  // The local Save/Discard pair exists only while the working copy differs
  // from the last confirmed one — secondary to the header Save, but always
  // reachable when there is something to decide.
  // In-flight reads and writes also show the bar: their status (Loading…,
  // Erasing…) lives there, and hiding it mid-operation would swallow the
  // announcement a screen reader — and a sighted owner — is waiting on.
  let operationsInFlight = 0;
  // Adding a key before the first read succeeds would let a local value
  // silently replace the server's on retry, so the add controls stay
  // disabled until then and the failure offers an explicit Retry.
  function syncAddKeyControls() {
    const disabled = !loaded || protectedData();
    const details = document.getElementById('state-add-details');
    // Add key is not offered at all until the first read lands: a key
    // added blind could silently replace the server's value on retry.
    if (details) { details.inert = disabled; details.hidden = disabled; }
    for (const id of ['state-add-key', 'state-add-type', 'state-add-btn']) {
      const control = document.getElementById(id);
      if (control) control.disabled = disabled;
    }
    const retry = document.getElementById('state-retry');
    if (retry) retry.hidden = loaded || operationsInFlight > 0;
  }

  // Protection arrived (from elsewhere) while a draft exists: the
  // draft stays in the working copy until Discard, but it can no
  // longer be saved, and the rows show the confirmed server values.
  let strandedDraft = false;

  function syncSaveBar() {
    syncAddKeyControls();
    // The bar is visible whenever there is a status worth reading or an
    // edit worth deciding on; its buttons appear only for unsaved edits.
    // Visibility never depends on what the status text happens to say.
    // Under protection Save hides (it could only be refused) while
    // Discard stays for a stranded draft.
    const bar = document.getElementById('state-savebar');
    const dirty = stateDirty();
    if (bar) bar.hidden = operationsInFlight === 0 && !dirty && !statusEl.textContent;
    const saveBtn = document.getElementById('state-save');
    if (saveBtn) saveBtn.hidden = !dirty || protectedData();
    const cancelBtn = document.getElementById('state-cancel');
    if (cancelBtn) cancelBtn.hidden = !(dirty || strandedDraft);
  }

  // Dirtiness is computed from the working copy, never assumed: undoing
  // a staged deletion (or retyping the saved value) returns to clean,
  // and the routine notice and bar go away with it.
  function markDirty() {
    if (stateDirty()) setStatus(msg('state.unsaved'), true);
    // Back to clean (an undo, a retyped value): whatever result was
    // showing — a failed delete's error included — no longer belongs
    // to this draft, so it clears with the dirtiness.
    else setStatus('');
  }

  // --- controls ---------------------------------------------------------
  // assign(v) hands a new primitive value to whatever holds this position;
  // restructure() re-renders the row after a change to the *shape* of a value
  // (an item added, a property removed), which is also what keeps the inferred
  // form model in step with the value it describes.

  function buildControl(value, node, depth, assign, restructure, label) {
    switch (node.kind) {
      case 'number': return numberInput(value, assign, label);
      case 'boolean': return checkbox(value, assign, label);
      case 'list': return buildList(value, node, depth, restructure);
      case 'records': return buildRecords(value, node, depth, restructure);
      case 'object': return buildObject(value, node, depth, restructure);
      default: return textInput(value, assign, label);
    }
  }

  function textInput(value, assign, label) {
    const inp = el('input', 'field state-input');
    inp.type = 'text';
    if (label) inp.setAttribute('aria-label', label);
    inp.value = value;
    inp.addEventListener('input', () => { assign(inp.value); markDirty(); });
    return inp;
  }

  function numberInput(value, assign, label) {
    const inp = el('input', 'field state-input');
    inp.type = 'number';
    if (label) inp.setAttribute('aria-label', label);
    inp.step = 'any';
    inp.value = String(value);
    // A cleared or half-typed field ("-", "1e") is not a number yet, so the
    // model keeps its last valid value rather than taking NaN — which
    // JSON.stringify would silently store as null. Blur restores the display.
    inp.addEventListener('input', () => {
      const n = Number(inp.value);
      if (inp.value === '' || Number.isNaN(n)) return;
      assign(n);
      markDirty();
    });
    inp.addEventListener('blur', () => {
      const n = Number(inp.value);
      if (inp.value === '' || Number.isNaN(n)) inp.value = String(value);
    });
    return inp;
  }

  function checkbox(value, assign, name) {
    const label = el('label', 'state-toggle');
    const box = document.createElement('input');
    box.type = 'checkbox';
    box.checked = !!value;
    // Named by the property it holds, never by its own true/false text.
    if (name) box.setAttribute('aria-label', name);
    const text = el('span', 'text-sm muted');
    text.textContent = box.checked ? 'true' : 'false';
    box.addEventListener('change', () => {
      assign(box.checked);
      text.textContent = box.checked ? 'true' : 'false';
      markDirty();
    });
    label.append(box, text);
    return label;
  }

  function buildList(items, node, depth, restructure) {
    const box = el('div', 'state-list');
    items.forEach((item, i) => {
      const row = el('div', 'state-list-row');
      row.appendChild(buildControl(item, { kind: typeof item }, depth + 1,
        v => { items[i] = v; }, restructure, msg('state.itemName', { index: i + 1 })));
      row.appendChild(moveButton('ph-arrow-up', msg('state.moveUpItem', { position: i + 1 }), i > 0,
        () => { swap(items, i, i - 1); markDirty(); restructure(); }));
      row.appendChild(moveButton('ph-arrow-down', msg('state.moveDownItem', { position: i + 1 }), i < items.length - 1,
        () => { swap(items, i, i + 1); markDirty(); restructure(); }));
      row.appendChild(iconButton('ph-x', msg('state.removeItemTitle', { position: i + 1 }), 'btn btn-sm btn-sec',
        () => {
          items.splice(i, 1); markDirty();
          restructure(newRow => {
            const rows = newRow.querySelectorAll('.state-list-row');
            (rows[Math.min(i, rows.length - 1)]?.querySelector('input,select') ||
             [...newRow.querySelectorAll('.state-inline-add')].pop())?.focus();
          });
        }));
      box.appendChild(row);
    });
    if (!items.length) box.appendChild(hint(msg('state.emptyList')));
    box.appendChild(addButton(msg('state.addItem'), () => {
      items.push(zeroFor(node.item));
      markDirty();
      restructure();
    }));
    return box;
  }

  // A record's stable identity is the record object itself, never its
  // caption: two records can share a title, and two sibling collections
  // can hold records with the same title. The caption is only the
  // accessible name, disambiguated by position when it collides.
  const recordIds = new WeakMap();
  let recordSequence = 0;
  function recordId(record) {
    if (!recordIds.has(record)) recordIds.set(record, ++recordSequence);
    return recordIds.get(record);
  }
  const collectionIds = new WeakMap();
  let collectionSequence = 0;
  function collectionId(items) {
    if (!collectionIds.has(items)) collectionIds.set(items, ++collectionSequence);
    return collectionIds.get(items);
  }

  function buildRecords(items, node, depth, restructure) {
    const box = el('div', 'state-records');
    box.dataset.collectionId = collectionId(items);
    const cardEls = [];
    // A title edit can create or resolve a caption collision, which
    // renames siblings too: refresh every record's labels in this
    // collection, not just the edited one's.
    const refreshLabels = () => {
      cardEls.forEach(({ record: sibling, index, card, toggle, titleEl, upBtn, downBtn, removeBtn }) => {
        const title = recordTitle(sibling, index);
        const label = labelFor(sibling, index);
        titleEl.textContent = title;
        card.dataset.recordTitle = title;
        if (label !== title) toggle.setAttribute('aria-label', label);
        else toggle.removeAttribute('aria-label');
        upBtn.setAttribute('aria-label', msg('state.moveUpRecord', { title: label }));
        downBtn.setAttribute('aria-label', msg('state.moveDownRecord', { title: label }));
        removeBtn.setAttribute('aria-label', msg('state.removeRecordTitle', { title: label }));
      });
    };
    const titles = items.map((record, i) => recordTitle(record, i));
    const labelFor = (record, i) => {
      const title = recordTitle(record, i);
      const collisions = items.filter((other, j) => recordTitle(other, j) === title).length;
      return collisions > 1 ? msg('state.recordPositioned', { title, position: i + 1 }) : title;
    };
    items.forEach((record, i) => {
      const title = titles[i];
      const label = labelFor(record, i);
      const card = el('div', 'state-record');
      card.dataset.recordId = recordId(record);
      card.dataset.recordTitle = title;
      const head = el('div', 'state-record-head');
      const toggle = el('button', 'state-record-toggle');
      toggle.type = 'button';
      toggle.setAttribute('aria-expanded', 'false');
      const titleEl = el('span', 'state-record-name');
      titleEl.textContent = title;
      if (label !== title) toggle.setAttribute('aria-label', label);
      toggle.append(caret(), titleEl);
      const body = el('div', 'state-record-body');
      body.hidden = true;
      toggle.addEventListener('click', () => {
        body.hidden = !body.hidden;
        toggle.setAttribute('aria-expanded', String(!body.hidden));
      });
      head.appendChild(toggle);
      card.appendChild(head);
      const actions = el('div', 'state-record-actions');
      const upBtn = moveButton('ph-arrow-up', msg('state.moveUpRecord', { title: label }), i > 0,
        () => { swap(items, i, i - 1); markDirty(); restructure(); });
      const downBtn = moveButton('ph-arrow-down', msg('state.moveDownRecord', { title: label }), i < items.length - 1,
        () => { swap(items, i, i + 1); markDirty(); restructure(); });
      const removeBtn = iconButton('ph-x', msg('state.removeRecordTitle', { title: label }), 'btn btn-sm btn-sec',
        () => {
          const successor = items[i + 1] || items[i - 1];
          items.splice(i, 1); markDirty();
          restructure(newRow => {
            // The successor is found by its own id inside this
            // collection, never by position across the whole row: a
            // sibling collection's records come later in the row.
            const collection = [...newRow.querySelectorAll('.state-records')]
              .find(candidate => String(candidate.dataset.collectionId) === String(collectionId(items)));
            const next = successor && collection && [...collection.querySelectorAll('.state-record')]
              .find(card => String(card.dataset.recordId) === String(recordId(successor)))
              ?.querySelector('.state-record-toggle');
            (next || collection?.querySelector('.state-inline-add'))?.focus();
          });
        });
      actions.append(el('span', 'spacer'), upBtn, downBtn, removeBtn);
      cardEls.push({ record, index: i, card, toggle, titleEl, upBtn, downBtn, removeBtn });
      body.appendChild(actions);
      node.columns.forEach(col => {
        const control = buildControl(record[col.key], { kind: typeof record[col.key] },
          depth + 1, v => {
            record[col.key] = v;
            // The caption is this record's identity: keep it, every
            // sibling's collision label, and the buttons naming them
            // current as its title field is edited.
            refreshLabels();
          }, restructure, col.key);
        body.appendChild(labelledField(col.key, control));
      });
      card.appendChild(body);
      box.appendChild(card);
    });
    box.appendChild(addButton(msg('state.addRecord'), () => {
      const blank = {};
      node.columns.forEach(col => { blank[col.key] = zeroFor(col.type); });
      items.push(blank);
      markDirty();
      restructure(newRow => {
        // Open the new record — found by its id in this collection, so
        // a sibling collection later in the row cannot steal the focus
        // — and put focus in its first field.
        const collection = [...newRow.querySelectorAll('.state-records')]
          .find(candidate => String(candidate.dataset.collectionId) === String(collectionId(items)));
        const created = collection && [...collection.querySelectorAll('.state-record')]
          .find(card => String(card.dataset.recordId) === String(recordId(blank)));
        created?.querySelector('.state-record-toggle')?.click();
        created?.querySelector('.state-record-body input, .state-record-body select, .state-record-body textarea')?.focus();
      });
    }));
    return box;
  }

  function buildObject(obj, node, depth, restructure) {
    const box = el('div', 'state-object');
    node.fields.forEach(field => {
      const control = buildControl(obj[field.key], field.node, depth + 1,
        v => { obj[field.key] = v; }, restructure, field.key);
      const wrap = labelledField(field.key, control);
      wrap.appendChild(iconButton('ph-x', msg('state.removePropertyTitle', { name: field.key }), 'btn btn-sm btn-sec',
        () => {
          delete obj[field.key]; markDirty();
          restructure(newRow => newRow.querySelector('.state-adder input')?.focus());
        }));
      box.appendChild(wrap);
    });
    if (!node.fields.length) box.appendChild(hint(msg('state.noProperties')));
    box.appendChild(propertyAdder(obj, depth, restructure));
    return box;
  }

  let fieldSequence = 0;
  function labelledField(name, control) {
    const wrap = el('div', 'state-field');
    // A bare input or select gets an explicit label association; wrappers
    // (a checkbox's own label, a container's nested fields) already carry
    // their labelling, so theirs stays a plain caption.
    if (control.tagName === 'INPUT' || control.tagName === 'SELECT' || control.tagName === 'TEXTAREA') {
      control.id = 'state-field-' + (++fieldSequence);
      const label = el('label', 'state-field-label');
      label.htmlFor = control.id;
      label.textContent = name;
      label.title = name;
      wrap.append(label, control);
    } else {
      const label = el('span', 'state-field-label');
      label.textContent = name;
      label.title = name;
      wrap.append(label, control);
    }
    return wrap;
  }

  // A record's identity at a glance: its first useful text value (the
  // author, the title), never an interior id the person did not choose.
  function recordTitle(record, index) {
    // The first text field that says what the record is — an id field names
    // it only when nothing more useful exists.
    const usable = Object.entries(record).filter(([, value]) => typeof value === 'string' && value.trim());
    const named = usable.find(([key]) => !/^(id|_id|key)$/i.test(key)) || usable[0];
    return named ? named[1] : msg('state.record', { index: index + 1 });
  }

  // The same key+type question the top-level add-key row asks, scoped to one
  // object — without it a freshly added object would be a dead end, since the
  // form model has no other way to give it a property.
  function propertyAdder(obj, depth, restructure) {
    const box = el('div', 'state-adder');
    const name = el('input', 'field state-input');
    name.type = 'text';
    name.placeholder = msg('state.newProperty');
    name.setAttribute('aria-label', msg('state.newProperty'));
    const type = typeSelect(depth + 1);
    const add = () => {
      const key = name.value.trim();
      if (!key) { setStatus(msg('state.propertyNameRequired')); return; }
      if (Object.prototype.hasOwnProperty.call(obj, key)) {
        setStatus(msg('state.propertyExists', { key }));
        return;
      }
      obj[key] = zeroFor(type.value);
      markDirty();
      restructure();
    };
    name.addEventListener('keydown', e => {
      if (e.key === 'Enter') { e.preventDefault(); add(); }
    });
    box.append(name, type, addButton(msg('state.addProperty'), add));
    return box;
  }

  function typeSelect(depth) {
    const sel = el('select', 'select state-type-select');
    sel.setAttribute('aria-label', msg('state.propertyType'));
    const kinds = [['string', msg('state.select.text')], ['number', msg('state.select.number')], ['boolean', msg('state.select.trueFalse')], ['list', msg('state.select.list')]];
    // Only offer a nested object while one would still render as fields.
    if (depth < MAX_OBJECT_DEPTH) kinds.push(['object', msg('state.select.object')]);
    kinds.forEach(([value, label]) => {
      const opt = document.createElement('option');
      opt.value = value;
      opt.textContent = label;
      sel.appendChild(opt);
    });
    return sel;
  }

  function swap(items, a, b) {
    const t = items[a];
    items[a] = items[b];
    items[b] = t;
  }

  // Protection is monotonic for a page's life (a restore reloads):
  // the server-rendered note usually carries it, and a successful
  // approval PUT sets it at once via the event, before its refresh.
  let protectedNow = false;
  function protectedData() {
    return protectedNow || !!document.querySelector('#action-protected');
  }

  // The serialization the server confirmed for an entry: what a
  // protected row shows, never the working copy's unsaved value.
  function savedValue(entry) {
    if (entry.saved === null) return entry.value;
    try { return JSON.parse(entry.saved); } catch { return entry.saved; }
  }

  document.body.addEventListener('exhibit:protected-data', event => {
    if (event.detail?.protected) protectedNow = true;
    if (!loaded) return;
    const became = stateDirty() && !strandedDraft;
    if (stateDirty()) strandedDraft = true;
    render();
    if (strandedDraft) {
      // The protection message appears once: beside the rows while
      // this section shows, in the header while it is hidden.
      // Protection supersedes any failed or pending saved-data write's
      // report, so that issue is withdrawn rather than left to resurface
      // when this notice goes.
      clearSaveIssue('state');
      setStatus(msg('state.protectedDraft'));
      const sectionVisible = typeof panel.getClientRects !== 'function' || panel.getClientRects().length > 0;
      if (became && !sectionVisible) announceEditorNotice(msg('state.protectedDraft'));
    }
  });

  function readOnlyView(value) {
    const box = el('div', 'state-readonly');
    const note = el('div', 'text-sm muted');
    note.textContent = protectedData() ? msg('state.protectedNote') : msg('state.readOnlyNote');
    const pre = document.createElement('pre');
    pre.textContent = JSON.stringify(value, null, 2);
    box.append(note, pre);
    return box;
  }

  // --- rows -------------------------------------------------------------

  function countPhrase(node, value) {
    if (!node) return '';
    if (node.kind === 'records') return msg('state.recordCount', { count: value.length });
    if (node.kind === 'list') return msg('state.itemCount', { count: value.length });
    if (node.kind === 'object') return msg('state.propertyCount', { count: node.fields.length });
    return '';
  }

  function buildRow(entry) {
    const shownValue = protectedData() && entry.saved !== null ? savedValue(entry) : entry.value;
    const node = entry.json ? describe(shownValue, 0) : { kind: 'string' };
    const row = el('div', 'state-row' + (entry.deleted ? ' is-deleted' : ''));
    row.dataset.key = entry.key;

    const head = el('div', 'state-row-head');
    const key = el('code', 'state-key');
    key.textContent = entry.key;
    key.title = entry.key;
    const badge = el('span', 'badge state-type');
    const count = countPhrase(node, shownValue);
    badge.textContent = (node ? TYPE_LABELS[node.kind] : msg('state.readOnlyBadge')) + (count ? ' · ' + count : '');

    if (protectedData()) {
      // The confirmed server value is the row. A draft protection
      // stranded is still shown — as read-only text labelled not
      // saved, so the owner can copy what they typed before
      // discarding it — never dressed as the saved value.
      const draftStranded = strandedDraft && !entry.deleted &&
        (entry.saved === null || serialize(entry) !== entry.saved);
      if (entry.saved !== null || draftStranded) head.append(key, badge);
      if (entry.saved !== null) row.append(head, readOnlyView(shownValue));
      if (draftStranded) {
        const draft = el('div', 'state-draft-not-saved');
        const label = el('div', 'text-sm muted');
        label.textContent = msg('state.draftNotSaved');
        const pre = document.createElement('pre');
        pre.textContent = entry.json ? JSON.stringify(entry.value, null, 2) : String(entry.value);
        draft.append(label, pre);
        row.append(draft);
      }
      return row;
    }
    if (entry.deleted) {
      const note = el('span', 'text-sm muted');
      note.textContent = msg('state.deletedOnSave');
      const undo = el('button', 'btn btn-sm btn-sec state-undo');
      undo.type = 'button';
      undo.append(icon('ph-arrow-counter-clockwise'), document.createTextNode(' ' + msg('state.undoDelete')));
      undo.addEventListener('click', () => {
        entry.deleted = false;
        render();
        markDirty();
        // The Undo button itself is replaced by the restored row:
        // land on that row's toggle instead of <body>.
        const rebuilt = [...rowsEl.querySelectorAll('.state-row')].find(candidate => candidate.dataset.key === entry.key);
        focusAndReveal(rebuilt?.querySelector('.state-key-toggle'));
      });
      head.append(key, badge, el('span', 'spacer'), note, undo);
      row.appendChild(head);
      return row;
    }

    const body = el('div', 'state-key-body');
    const toggle = el('button', 'state-key-toggle');
    toggle.type = 'button';
    toggle.setAttribute('aria-expanded', 'true');
    toggle.append(key, badge);
    toggle.addEventListener('click', () => {
      body.hidden = !body.hidden;
      toggle.setAttribute('aria-expanded', String(!body.hidden));
    });
    toggle.prepend(caret());
    head.append(toggle, el('span', 'spacer'), iconButton('ph-trash', msg('state.deleteKeyTitle', { key: entry.key }), 'btn btn-sm btn-sec', () => {
      // A key added in this session was never written, so dropping it needs
      // no server round-trip and leaves nothing to undo on Save. One whose
      // save answer was lost may well be on the server, though: removing its
      // row stages a deletion instead, and the next Save checks and deletes
      // the key if it landed.
      if (entry.saved === null && !entry.unknownWrite) entries = entries.filter(e => e !== entry);
      else entry.deleted = true;
      render();
      markDirty();
      // The button just used is gone (or the row dropped): land on Undo
      // for a staged deletion, else the next row's delete control.
      const rebuilt = [...rowsEl.querySelectorAll('.state-row')].find(candidate => candidate.dataset.key === entry.key);
      focusAndReveal(rebuilt?.querySelector('.state-undo'));
      if (!rebuilt) focusAndReveal(document.getElementById('state-add-key'));
      else if (!rebuilt.querySelector('.state-undo')) focusAndReveal(rebuilt.querySelector('.state-key-toggle'));
    }));
    row.appendChild(head);

    // Rebuilding this row must not strand focus or collapse the record
    // being worked in: capture what was open and focused, rebuild, then
    // restore both (the element they belonged to is gone either way).
    const restructure = restoreFocus => {
      const active = document.activeElement;
      const container = active && row.contains(active) ? active : null;
      const recordCard = container?.closest('.state-record');
      const focusInfo = container ? {
        label: container.getAttribute?.('aria-label'),
        glyph: (container.querySelector?.('i')?.className || '').split(/\s+/).find(c => c.startsWith('ph' + '-arrow') || c === 'ph' + '-x' || c === 'ph' + '-plus'),
        recordId: recordCard?.dataset.recordId,
        fieldLabel: container.closest('.state-field')?.querySelector(':scope > label')?.textContent,
        tag: container.tagName,
      } : null;
      const openRecords = new Set([...row.querySelectorAll('.state-record-toggle')]
        .filter(t => t.getAttribute('aria-expanded') === 'true' ||
          !t.closest('.state-record')?.querySelector(':scope > .state-record-body')?.hidden)
        .map(t => t.closest('.state-record')?.dataset.recordId));
      const keyOpen = toggle.getAttribute('aria-expanded') === 'true' || !body.hidden;
      const newRow = buildRow(entry);
      row.replaceWith(newRow);
      if (!keyOpen) newRow.querySelector('.state-key-toggle')?.click();
      for (const t of newRow.querySelectorAll('.state-record-toggle')) {
        if (openRecords.has(t.closest('.state-record')?.dataset.recordId)) t.click();
      }
      if (restoreFocus) restoreFocus(newRow);
      else if (focusInfo) {
        const scope = (focusInfo.recordId && [...newRow.querySelectorAll('.state-record')].find(card => card.dataset.recordId === focusInfo.recordId)) || newRow;
        let target = null;
        if (focusInfo.label) {
          target = [...scope.querySelectorAll('button')].find(b =>
            b.getAttribute('aria-label') === focusInfo.label &&
            (!focusInfo.glyph || b.querySelector(`.${focusInfo.glyph}`)));
        }
        if (!target && focusInfo.fieldLabel) {
          target = [...scope.querySelectorAll('input,select,textarea')].find(input =>
            input.id && scope.querySelector(`label[for="${(window.CSS?.escape || (v => v))(input.id)}"]`)?.textContent === focusInfo.fieldLabel);
        }
        // The same arrow may now be disabled (a record moved to the end):
        // focus its opposite arrow in the same record instead of dropping
        // focus to the page.
        if (target?.disabled) {
          const other = [...scope.querySelectorAll('button')].find(b => !b.disabled &&
            [...b.querySelectorAll('i')].some(i => (i.className || '').includes('arrow-up') || (i.className || '').includes('arrow-down')));
          if (other) target = other;
        }
        (target || scope.querySelector('button,input,select,textarea'))?.focus();
      }
    };
    const control = node ? buildControl(entry.value, node, 0, v => { entry.value = v; }, restructure, entry.key) : null;
    body.appendChild(node
      ? (control.tagName === 'INPUT' || control.tagName === 'SELECT' ? labelledField(entry.key, control) : control)
      : readOnlyView(entry.value));
    row.appendChild(body);
    return row;
  }

  // A save re-renders every row from the working copy; that must not
  // collapse the record being worked in or jump the scroll position
  // the person saved from. Capture both, restore both (the same
  // open-state bookkeeping an in-row rebuild already does).
  function captureOpenView() {
    const open = new Map();
    for (const row of rowsEl.querySelectorAll('.state-row')) {
      const records = new Set([...row.querySelectorAll('.state-record')]
        .filter(card => card.querySelector('.state-record-toggle')?.getAttribute('aria-expanded') === 'true')
        .map(card => card.dataset.recordId));
      open.set(row.dataset.key, {
        keyClosed: row.querySelector('.state-key-toggle')?.getAttribute('aria-expanded') === 'false', records,
      });
    }
    return { scrollY: typeof window !== 'undefined' ? window.scrollY : 0, open };
  }

  function restoreOpenView(view) {
    for (const row of rowsEl.querySelectorAll('.state-row')) {
      const saved = view.open.get(row.dataset.key);
      if (!saved) continue;
      // Set the open state directly, not by clicking the toggles: a
      // save runs with the controls fieldset disabled, and a
      // programmatic click on a disabled button does nothing.
      if (saved.keyClosed) {
        const toggle = row.querySelector('.state-key-toggle');
        toggle?.setAttribute('aria-expanded', 'false');
        const body = row.querySelector('.state-key-body');
        if (body) body.hidden = true;
      }
      for (const card of row.querySelectorAll('.state-record')) {
        if (!saved.records.has(card.dataset.recordId)) continue;
        card.querySelector('.state-record-toggle')?.setAttribute('aria-expanded', 'true');
        const body = card.querySelector('.state-record-body');
        if (body) body.hidden = false;
      }
    }
    if (typeof window !== 'undefined' && typeof window.scrollTo === 'function') window.scrollTo(0, view.scrollY);
  }

  function renderPreservingView() {
    const view = captureOpenView();
    render();
    restoreOpenView(view);
  }

  function render() {
    rowsEl.replaceChildren();
    if (!entries.length) rowsEl.appendChild(emptyNotice());
    else entries.forEach(entry => rowsEl.appendChild(buildRow(entry)));
    updateSummary();
    syncSaveBar();
    // Export stays offered even when empty (the old page offered it):
    // an empty JSON file is a usable backup start. Erase needs data.
    const eraseBtn = document.getElementById('state-erase');
    if (eraseBtn) eraseBtn.hidden = !entries.some(e => e.saved !== null);
  }

  function emptyNotice() {
    const box = el('div', 'state-empty');
    box.appendChild(icon('ph-database'));
    const text = document.createElement('span');
    text.textContent = protectedData() ? msg('state.protectedEmpty') : msg('state.empty');
    box.appendChild(text);
    return box;
  }

  function updateSummary() {
    // The element is the settings index row's value now: a count a person
    // can read without opening the section. Blank until the first load
    // says what is actually there.
    if (!loaded) { summaryEl.textContent = ''; return; }
    if (protectedData()) { summaryEl.textContent = msg('settingsNav.protected'); return; }
    const live = entries.filter(e => !e.deleted).length;
    summaryEl.textContent = live
      ? msg('state.summary', { count: live })
      : msg('state.summaryEmpty');
  }

  // --- API --------------------------------------------------------------

  function api(method, path, body, signal) {
    return apiFetch(path, {
      method,
      headers: body?.expected ? { 'X-Exhibit-State-Match': '1' } : {},
      body: body === undefined ? undefined : JSON.stringify(body),
      ...(signal ? { signal } : {}),
    });
  }

  // Both delegate to state-api.js, the one definition of these URLs shared
  // with the storage-bridge listener in detail.js. State keys
  // are arbitrary artifact-chosen text, so the key travels as a query value
  // rather than a path segment — see that file for why a key of ".." made
  // this URL delete the artifact (av-hh1o).
  function stateURL() {
    return window.ExhibitState.url(ID);
  }

  function stateDeleteURL(key) {
    return window.ExhibitState.deleteURL(ID, key);
  }

  async function loadState() {
    const sequence = ++loadSequence;
    operationsInFlight++;
    setStatus(msg('state.loading'));
    try {
      let data;
      try {
        data = await readState();
      } catch (err) {
        if (sequence !== loadSequence) return;
        setStatus(msg('state.loadFailed'));
        return;
      }
      if (sequence !== loadSequence) return;
      // A key added while this cold load was in flight is not the server's
      // to overwrite: keep unsaved local additions the response lacks.
      const pendingAdds = entries.filter(entry => entry.saved === null && !Object.prototype.hasOwnProperty.call(data, entry.key));
      entries = [...Object.keys(data).sort().map(key => parseEntry(key, data[key])), ...pendingAdds];
      loaded = true;
      render();
      setStatus('');
    } finally {
      operationsInFlight--;
      syncSaveBar();
    }
  }

  async function saveState(origin) {
    const shared = !!origin?.shared;
    // Protection arrived over a draft: saving could only be refused.
    // Say so plainly (the header under a shared Save, the local line
    // under Save data) and leave Discard as the way out.
    if (strandedDraft) {
      const message = msg('state.protectedDraft');
      if (!shared) setStatus(message);
      return { message, standalone: true, focus: () => document.getElementById('state-panel-title') };
    }
    setStatus(msg('state.saving'));
    try {
      // Decide unanswered writes from earlier attempts against one
      // read first (see reconcileUnknownWrites), then judge what is
      // still to send against the bases that read establishes. A
      // third value throws the conflict before anything is written.
      const settled = await reconcileUnknownWrites();
      const doomed = entries.filter(e => e.deleted && e.saved !== null);
      const changed = entries.filter(e => !e.deleted && isChanged(e));
      if (!doomed.length && !changed.length) {
        // Settled deletions drop their rows here too, not only after
        // the write loop: the row is gone from the server either way.
        entries = entries.filter(e => !e.deleted);
        renderPreservingView();
        setStatus(settled ? msg('state.saved') : msg('state.nothingToSave'));
        return true;
      }
      // Deletes first: a key removed and re-added in one session must end up
      // written, not deleted. Each write is its own request — a handful of
      // keys per artifact makes batching cost more clarity than it saves.
      for (const entry of doomed) {
        let resp;
        try {
          resp = await api('DELETE', stateDeleteURL(entry.key), { expected: { value: entry.raw }, write: writeNameFor(entry, '\u0000delete') });
        } catch (e) {
          entry.unknownWrite = { kind: 'delete', value: '', expectedRaw: entry.raw, writeId: entry.writeId };
          throw e;
        }
        if (resp.status === 409) {
          entry.unknownWrite = { kind: 'delete', value: '', expectedRaw: entry.raw, writeId: entry.writeId };
          throw conflictError();
        }
        if (resp.status === 401) throw signedOutError();
        if (!resp.ok) {
          if (resp.status >= 500) entry.unknownWrite = { kind: 'delete', value: '', expectedRaw: entry.raw, writeId: entry.writeId };
          throw new Error(msg('state.deleteError', { key: entry.key }));
        }
        entry.unknownWrite = null;
        entry.saved = null; // A later conflict must not repeat this deletion.
      }
      for (const entry of changed) {
        const value = serialize(entry);
        let resp;
        try {
          resp = await api('PUT', stateURL(), { key: entry.key, value, expected: { value: entry.raw ?? null }, write: writeNameFor(entry, value) });
        } catch (e) {
          entry.unknownWrite = { kind: 'put', value, expectedRaw: entry.raw ?? null, writeId: entry.writeId };
          throw e;
        }
        if (resp.status === 409) {
          entry.unknownWrite = { kind: 'put', value, expectedRaw: entry.raw ?? null, writeId: entry.writeId };
          throw conflictError();
        }
        if (resp.status === 401) throw signedOutError();
        if (!resp.ok) {
          // A server failure names no refusal: retrying is the remedy.
          // A real refusal keeps the server's own reason. A 5xx may
          // have committed, so it leaves the same unsettled record
          // a lost answer does.
          if (resp.status >= 500) {
            entry.unknownWrite = { kind: 'put', value, expectedRaw: entry.raw ?? null, writeId: entry.writeId };
            throw saveKeyError(entry.key);
          }
          const refused = await resp.json().catch(() => ({}));
          throw new Error(refused.error || msg('state.saveError', { key: entry.key }));
        }
        entry.unknownWrite = null;
        entry.raw = value;
        entry.saved = value; // a retry after a later failure re-sends only the rest
      }
    } catch (err) {
      // A policy refresh still in flight may be about to say this data
      // is protected: wait for it (bounded) before reporting a bare
      // conflict the protection message would then contradict.
      await waitForPolicyRefresh();
      renderPreservingView();
      if (strandedDraft || protectedData()) {
        strandedDraft = stateDirty() || strandedDraft;
        // Protection arrived over this write: never the conflict it
        // displaced, and shown once — in the header under a shared
        // Save (the outcome below), beside the rows under this
        // section's own button.
        const message = msg('state.protectedDraft');
        if (!shared) setStatus(message);
        else setStatus('');
        return { message, standalone: true, focus: () => document.getElementById('state-panel-title') };
      }
      const unreachable = err instanceof TypeError;
      const message = unreachable ? msg('editorSession.unreachableData') : err.message;
      if (!shared) setStatus('✗ ' + message);
      else setStatus('');
      // A reason that already names the thing (the key-named failure,
      // the signed-out sentence) is the whole report, not a clause.
      // The key-named failure also opts into naming what saved first.
      const keyNamed = !!err.keyNamed;
      const standalone = unreachable || !!err.standalone || keyNamed;
      return standalone ? { message, standalone: true, savedPrefix: keyNamed } : { message };
    }
    entries = entries.filter(e => !e.deleted);
    renderPreservingView();
    setStatus(msg('state.saved'));
    return true;
  }

  // Cancel rebuilds the working copy from what the server last confirmed,
  // landing where a page reload would. Discard never writes (rule 1):
  // no unanswered write outstanding, that rebuild is purely local, as
  // always. With one (or after its conflict) the rows are rebuilt from
  // one fresh read instead — held inert while it runs so nothing typed
  // is lost; a failed read keeps the draft and says so. The leave
  // dialog's Discard takes the local path: leaving needs no read.
  async function cancelEdits() {
    if (!entries.some(e => e.unknownWrite)) { cancelEditsNow(); return; }
    const starter = document.getElementById('state-cancel');
    // Hold the section (other sections stay usable) and keep the
    // draft in place — and counted dirty — until the read ends:
    // nothing typed meanwhile can be replaced by it. The read has
    // the same 10 second bound as Home's and Actions'.
    panel.inert = true;
    setStatus(msg('state.checkingSaved'));
    let data;
    try {
      data = await readState(10000);
    } catch {
      panel.inert = false;
      setStatus(msg('state.discardCheckFailed'));
      if (starter) recoverFocus(starter, starter, starter);
      return;
    }
    panel.inert = false;
    entries = Object.keys(data).sort().map(key => parseEntry(key, data[key]));
    loaded = true;
    cancelEditsNow();
  }

  function cancelEditsNow() {
    strandedDraft = false;
    // Discarding the protected draft withdraws the protection notice
    // everywhere, header included.
    clearEditorNotice(msg('state.protectedDraft'));
    entries = entries.filter(e => e.saved !== null).map(e => parseEntry(e.key, e.raw));
    render();
    setStatus(msg('state.editsDiscarded'));
    // Discard hides its own button, which would drop focus to <body>.
    focusAndReveal(document.getElementById('state-panel-title'));
  }

  async function eraseAll() {
    const ok = window.confirm(msg('state.eraseConfirm', { title: TITLE }));
    if (!ok) return;
    operationsInFlight++;
    setStatus(msg('state.erasing'));
    // Erase is guarded by what this page last confirmed, exactly as
    // a save is: first decide any unanswered write by one read
    // (which only reads, and only when something is uncertain),
    // then check the erase against the confirmed entries. A value
    // another writer added or changed since then meets a 409
    // below — never a silent erase of work this page never saw.
    // A conflict from either step erases nothing.
    try { await reconcileUnknownWrites(); } catch (err) {
      setStatus(err?.conflict ? msg('state.conflictErase') : msg('state.eraseFailed'));
      operationsInFlight--; syncSaveBar();
      return;
    }
    const all = Object.fromEntries(entries.filter(e => e.saved !== null).map(e => [e.key, e.raw]));
    let resp;
    try {
      resp = await api('DELETE', stateDeleteURL(), { expected: { all } });
      if (resp.status === 409) {
        setStatus(msg('state.conflictErase'));
        operationsInFlight--; syncSaveBar();
        return;
      }
    } catch (err) {
      setStatus(msg('state.eraseFailed'));
      operationsInFlight--; syncSaveBar();
      return;
    }
    if (!resp.ok) { setStatus(msg('state.eraseFailed')); operationsInFlight--; syncSaveBar(); return; }
    entries = [];
    render();
    setStatus(msg('state.erased'));
    operationsInFlight--; syncSaveBar();
  }

  // --- wiring -----------------------------------------------------------

  const addKeyInput = document.getElementById('state-add-key');
  const addTypeSelect = document.getElementById('state-add-type');

  function addKey() {
    if (!loaded) return;
    const key = addKeyInput.value.trim();
    if (!key) { setStatus(msg('state.keyNameRequired')); return; }
    if (entries.some(e => e.key === key)) { setStatus(msg('state.keyExists', { key })); return; }
    const kind = addTypeSelect.value;
    entries.push({
      key,
      value: zeroFor(kind),
      // A hand-seeded text key is stored verbatim, so the artifact reads back
      // what was typed rather than a quoted JSON string.
      json: kind !== 'string',
      saved: null,
      deleted: false,
    });
    addKeyInput.value = '';
    render();
    markDirty();
  }

  document.getElementById('state-add-btn').addEventListener('click', addKey);
  document.getElementById('state-retry')?.addEventListener('click', async () => {
    const retryButton = document.getElementById('state-retry');
    await loadState();
    // The Retry button hid itself when the read landed (or stays for
    // the next try): recover focus onto what replaced it.
    if (loaded) {
      recoverFocus(document.getElementById('state-add-details')?.querySelector('summary'), document.getElementById('state-panel-title'), retryButton);
    } else {
      recoverFocus(document.getElementById('state-retry'), document.getElementById('state-panel-title'), retryButton);
    }
  });
  syncAddKeyControls();
  addKeyInput.addEventListener('keydown', e => {
    if (e.key === 'Enter') { e.preventDefault(); addKey(); }
  });
  document.getElementById('state-save').addEventListener('click', () => withStateOperation(() => saveState()));
  document.getElementById('state-cancel').addEventListener('click', cancelEdits);
  document.getElementById('state-erase').addEventListener('click', () => withStateOperation(eraseAll));

  // An import replaces the inspector's client-side working copy, preserving
  // the source and widget editor buffers elsewhere on this page.
  document.body.addEventListener('exhibit:state-imported', event => {
    // Replacement has committed. Discard the old draft even if the refresh
    // fails, so a later Save cannot restore keys from before the import.
    entries = [];
    loaded = false;
    rowsEl.replaceChildren();
    updateSummary();
    const refresh = loadState();
    event.detail?.waitUntil(refresh);
    return refresh;
  });

  // State is cold data no other part of the edit page needs, so it is fetched
  // the first time this section shows rather than inlined with the page.
  // The settings navigation announces each showing; the dataset check
  // covers arriving on a #state-panel deep link before this script ran.
  document.body.addEventListener('exhibit:section-shown', event => {
    if (event.detail?.id === 'state-panel' && !loaded) loadState();
  });
  if (document.body.dataset.currentSettingsSection === 'state-panel' ||
      (!document.body.dataset.currentSettingsSection && location.hash === '#state-panel')) loadState();
  registerEditorSection('state', {
    isDirty: stateDirty,
    save: origin => withStateOperation(() => saveState(origin), null, !!origin?.shared),
    idle: () => waitForStateOperation(),
    // The session's Discard is the leave dialog's, which leaves straight
    // after: the local rebuild, no read (round 9, rule 1). The section's
    // own Discard button is cancelEdits above.
    discard: cancelEditsNow
  });
})();
