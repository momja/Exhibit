/*
 * Exhibit portable runtime (format v1).
 *
 * Spec: docs/designs/portable-format.md. This file is the browser half of the
 * format: it reads the artifact's manifest, owns the state document, runs the
 * artifact's own action handlers and region renderers, and swaps the regions
 * with htmx. It is loaded on the render origin for a hosted artifact and inlined
 * into a standalone export — the same bytes in both places, so there is no
 * "works in the preview" difference to debug.
 *
 * Three rules shape everything below:
 *
 *   1. No network. An action resolves in this document or not at all. Nothing
 *      here fetches a schema, a handler or a state.
 *   2. No ambient inputs. Time, ids and dates arrive through an explicit
 *      context, so a handler can be re-run (a conflict replay, a headless
 *      invocation) and produce the same state.
 *   3. The artifact owns its markup. This file never builds artifact HTML; the
 *      artifact's renderers do, and this file only moves their output into the
 *      declared targets through htmx.
 */
var ExhibitPortable = (function () {
  'use strict';

  // One runtime per document. A second copy of this script would boot a second
  // time: two state documents, two htmx extensions and two host listeners over
  // the same frame. The materialization paths strip their predecessor before
  // adding this one, so this only catches a document that reached them by
  // another route (an old export, a hand-edited file). The first copy wins, and
  // the assignment below hands the same object to the second script.
  if (window.ExhibitPortable && window.ExhibitPortable.__exhibitPortableRuntime === true) {
    return window.ExhibitPortable;
  }

  var MANIFEST_ID = 'exhibit-portable-manifest';
  var ACTION_PREFIX = '/portable/action/';
  var FORMAT = 1;

  // Registered by the artifact's own scripts, before or after this one loads.
  var actions = {};
  var regions = {};
  var booted = false;

  // Runtime state. `state` is the reconciled state document, `pending` is the
  // ordered queue of local operations the host has not acknowledged yet (empty
  // in local/standalone mode after a synchronous write).
  var manifest = null;
  var bootstrap = null;
  var state = {};
  var pending = [];
  var revision = null;
  var live = false;
  var started = false;
  var paintToken = 0;
  var paintChain = Promise.resolve();
  var transient = { lastAction: null, error: null };
  var focusField = null;

  /* ==========================================================================
   * Errors
   * ======================================================================== */

  // A user-facing action outcome: the message is shown as-is in the status
  // region and is never retried. Anything else a handler throws is a bug.
  function PortableError(message, opts) {
    this.name = 'PortableActionError';
    this.message = String(message || 'That did not work.');
    this.field = (opts && opts.field) || null;
  }
  PortableError.prototype = Object.create(Error.prototype);
  PortableError.prototype.constructor = PortableError;

  function error(message, opts) {
    return new PortableError(message, opts);
  }

  /* ==========================================================================
   * Small helpers shared with renderers
   * ======================================================================== */

  var ESCAPES = { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' };

  // Renderers build HTML strings, and user data is free text (a run note).
  // Every example in the format's docs goes through this.
  function escapeHTML(value) {
    if (value === null || value === undefined) return '';
    return String(value).replace(/[&<>"']/g, function (c) { return ESCAPES[c]; });
  }

  function pad2(n) { return String(n).padStart(2, '0'); }

  function todayISO() {
    var d = new Date();
    return d.getFullYear() + '-' + pad2(d.getMonth() + 1) + '-' + pad2(d.getDate());
  }

  // One decimal, the artifact's own convention for a distance headline.
  function km1(n) {
    return Number(n || 0).toLocaleString(undefined, { minimumFractionDigits: 1, maximumFractionDigits: 1 });
  }

  var helpers = { escape: escapeHTML, km: km1, today: todayISO };

  /* ==========================================================================
   * Schema validation (the subset in spec §3.2)
   * ======================================================================== */

  function isPlainObject(v) {
    return !!v && typeof v === 'object' && !Array.isArray(v);
  }

  function typeOf(v) {
    if (Array.isArray(v)) return 'array';
    if (v === null) return 'null';
    if (typeof v === 'number') return Number.isInteger(v) ? 'integer' : 'number';
    return typeof v;
  }

  function matchesType(v, want) {
    if (want === 'number') return typeof v === 'number' && isFinite(v);
    if (want === 'integer') return typeof v === 'number' && Number.isInteger(v);
    return typeOf(v) === want;
  }

  // coerce turns an htmx form value (always a string) into what the schema
  // declares. Only the three scalar shapes need it; anything else is passed
  // through so the validator can reject it.
  function coerce(value, schema) {
    if (typeof value !== 'string') return value;
    if (schema.type === 'number' || schema.type === 'integer') {
      if (value.trim() === '') return value;
      return Number(value);
    }
    if (schema.type === 'boolean') {
      if (value === 'true' || value === 'on' || value === '1') return true;
      if (value === 'false' || value === 'off' || value === '0' || value === '') return false;
    }
    return value;
  }

  // applyDefaults returns a copy of args with declared defaults filled in. What
  // it does NOT do is drop anything: an undeclared argument survives so the
  // validator can refuse it (additionalProperties is false by default, and a
  // silently ignored typo is worse than a rejection).
  function applyDefaults(args, schema) {
    var out = {};
    if (isPlainObject(args)) {
      Object.keys(args).forEach(function (name) { out[name] = args[name]; });
    }
    var props = (schema && schema.properties) || {};
    Object.keys(props).forEach(function (name) {
      var sub = props[name];
      if (Object.prototype.hasOwnProperty.call(out, name)) {
        if (sub.type === 'object' && isPlainObject(out[name])) out[name] = applyDefaults(out[name], sub);
      } else if (Object.prototype.hasOwnProperty.call(sub, 'default')) {
        out[name] = JSON.parse(JSON.stringify(sub.default));
      }
    });
    return out;
  }

  // validateArgs returns null when the value fits, or {message, field}.
  function validateArgs(value, schema, path) {
    path = path || '';
    var where = path || 'arguments';
    var t = schema.type || 'any';

    if (t !== 'any' && !matchesType(value, t)) {
      return { message: '“' + (path || 'value') + '” must be a ' + t + '.', field: path };
    }
    if (schema.enum && schema.enum.indexOf(value) === -1) {
      return { message: '“' + where + '” must be one of ' + schema.enum.join(', ') + '.', field: path };
    }
    if ((t === 'number' || t === 'integer') && typeof value === 'number') {
      if (typeof schema.minimum === 'number' && value < schema.minimum) {
        return { message: '“' + where + '” must be at least ' + schema.minimum + '.', field: path };
      }
      if (typeof schema.maximum === 'number' && value > schema.maximum) {
        return { message: '“' + where + '” must be at most ' + schema.maximum + '.', field: path };
      }
    }
    if (t === 'string') {
      if (typeof schema.minLength === 'number' && value.length < schema.minLength) {
        return { message: '“' + where + '” is too short.', field: path };
      }
      if (typeof schema.maxLength === 'number' && value.length > schema.maxLength) {
        return { message: '“' + where + '” is too long.', field: path };
      }
      if (schema.pattern && !(new RegExp(schema.pattern)).test(value)) {
        return { message: '“' + where + '” is not in the expected form.', field: path };
      }
    }
    if (t === 'array' && schema.items) {
      for (var i = 0; i < value.length; i++) {
        var itemError = validateArgs(value[i], schema.items, path ? path + '.' + i : String(i));
        if (itemError) return itemError;
      }
    }
    if (t === 'object') {
      var props = schema.properties || {};
      var required = schema.required || [];
      for (var r = 0; r < required.length; r++) {
        if (!Object.prototype.hasOwnProperty.call(value, required[r])) {
          return { message: '“' + required[r] + '” is required.', field: path ? path + '.' + required[r] : required[r] };
        }
      }
      var keys = Object.keys(value);
      for (var k = 0; k < keys.length; k++) {
        var name = keys[k];
        var sub = props[name];
        if (!sub) {
          if (schema.additionalProperties === true) continue;
          return { message: 'Unknown argument “' + name + '”.', field: path ? path + '.' + name : name };
        }
        var nested = validateArgs(value[name], sub, path ? path + '.' + name : name);
        if (nested) return nested;
      }
    }
    return null;
  }

  /* ==========================================================================
   * define(): the artifact's own handlers and renderers
   * ======================================================================== */

  function define(def) {
    if (!def || typeof def !== 'object') throw new TypeError('ExhibitPortable.define expects an object');
    Object.keys(def.actions || {}).forEach(function (name) {
      if (typeof def.actions[name] !== 'function') throw new TypeError('action “' + name + '” is not a function');
      if (actions[name]) throw new Error('action “' + name + '” is declared twice');
      actions[name] = def.actions[name];
    });
    Object.keys(def.regions || {}).forEach(function (name) {
      var region = def.regions[name];
      if (!region || typeof region.render !== 'function') throw new TypeError('region “' + name + '” has no render()');
      if (regions[name]) throw new Error('region “' + name + '” is declared twice');
      regions[name] = region;
    });
    if (started) {
      // A script that loads after the runtime (a module, or a lazily loaded
      // chunk) still gets a paint; define() after boot is legal.
      paint('define');
    }
  }

  /* ==========================================================================
   * Manifest
   * ======================================================================== */

  function readManifest() {
    if (bootstrap && bootstrap.manifest) return bootstrap.manifest;
    var el = document.getElementById(MANIFEST_ID);
    if (!el) return null;
    try {
      return JSON.parse(el.textContent || '{}');
    } catch (e) {
      throw new Error('the portable manifest is not valid JSON');
    }
  }

  // manifestError mirrors the checks internal/portableactions makes. The
  // render surface refuses to inject the runtime for an invalid manifest, so
  // this mostly guards a hand-edited file — and it is the standalone path,
  // where nothing else has looked at the document.
  function manifestError(m) {
    if (!isPlainObject(m)) return 'the portable manifest is missing';
    if (m.format !== FORMAT) return 'unsupported portable format version ' + JSON.stringify(m.format);
    if (!isPlainObject(m.state) || typeof m.state.key !== 'string' || !/^[A-Za-z0-9._:-]{1,120}$/.test(m.state.key)) {
      return 'the portable manifest has no valid state key';
    }
    var regs = m.regions || {};
    var targets = {};
    var ids = Object.keys(regs);
    for (var i = 0; i < ids.length; i++) {
      var selector = regs[ids[i]] && regs[ids[i]].target;
      if (typeof selector !== 'string' || selector.charAt(0) !== '#') return 'region “' + ids[i] + '” needs an id target';
      if (targets[selector]) return 'two regions target ' + selector;
      targets[selector] = true;
    }
    var acts = m.actions || {};
    var names = Object.keys(acts);
    for (var j = 0; j < names.length; j++) {
      var a = acts[names[j]];
      if (!a || a.exposed === undefined || !isPlainObject(a.input) || a.input.type !== 'object' || !a.result) {
        return 'action “' + names[j] + '” is incomplete';
      }
    }
    return null;
  }

  // validateInput is the one place an action's arguments are checked: defaults
  // filled, form strings coerced to their declared types, then the schema
  // enforced. It is on the public API because a headless worker must make
  // exactly this decision — two validators is two answers to "is this allowed".
  function validateInput(schema, rawArgs) {
    var args = applyDefaults(rawArgs, schema);
    Object.keys(schema.properties || {}).forEach(function (prop) {
      if (Object.prototype.hasOwnProperty.call(args, prop)) {
        args[prop] = coerce(args[prop], schema.properties[prop]);
      }
    });
    var invalid = validateArgs(args, schema);
    if (invalid) return { ok: false, message: invalid.message, field: invalid.field };
    return { ok: true, args: args };
  }

  /* ==========================================================================
   * State
   * ======================================================================== */

  function stateKey() { return manifest.state.key; }

  function clone(value) {
    return value === undefined ? undefined : JSON.parse(JSON.stringify(value));
  }

  // An artifact that has never been written starts from an empty object. What
  // that means is the renderers' business (the tracker reads `runs || []`), not
  // the runtime's.
  function emptyState() {
    return {};
  }

  function readLocalState() {
    try {
      var raw = window.localStorage.getItem(stateKey());
      if (!raw) return emptyState();
      var parsed = JSON.parse(raw);
      return isPlainObject(parsed) ? parsed : emptyState();
    } catch (e) {
      // Malformed or unreadable storage must never take the artifact down.
      return emptyState();
    }
  }

  function writeLocalState(next) {
    try {
      window.localStorage.setItem(stateKey(), JSON.stringify(next));
    } catch (e) {
      // A full or denied quota loses the write, not the page.
    }
  }

  /* ==========================================================================
   * Host bridge (spec §5)
   * ======================================================================== */

  function hosted() {
    return !!bootstrap && bootstrap.mode === 'hosted' && window.parent !== window;
  }

  // hostPort is the per-document channel established by the handshake in
  // listenToHost. It is the ONLY route for anything the host and frame exchange
  // after hello: the WindowProxy survives navigation, so a message addressed to
  // it can reach a document that is not this one. hostEpoch names the document
  // this port belongs to and is echoed on every message, so a late arrival from
  // a previous handshake can be recognised and dropped.
  var hostPort = null;
  var hostEpoch = null;

  function postWindow(msg) {
    if (!hosted()) return;
    msg.__exhibitPortable = true;
    msg.artifactId = bootstrap.artifactId;
    try {
      window.parent.postMessage(msg, bootstrap.apiOrigin);
    } catch (e) { /* a host that went away is not an artifact failure */ }
  }

  function postHost(msg) {
    if (!hosted()) return;
    if (!hostPort || hostEpoch === null) return;
    msg.__exhibitPortable = true;
    msg.artifactId = bootstrap.artifactId;
    msg.epoch = hostEpoch;
    try {
      hostPort.postMessage(msg);
    } catch (e) { /* a closed port is a host that went away */ }
  }

  function closeHostPort() {
    if (!hostPort) return;
    var closing = hostPort;
    hostPort = null;
    hostEpoch = null;
    try {
      closing.onmessage = null;
      closing.close();
    } catch (e) { /* already closed */ }
  }

  // listenToHost accepts the host's port offer and then speaks only over that
  // port. The offer itself is a window message because it is the only thing
  // that can cross the boundary before a channel exists, and it carries no
  // state. Answering `ready` with the channel from the bootstrap is this
  // document's proof of identity; the host compares it with the channel it
  // rendered and only then sends a snapshot.
  function listenToHost() {
    if (!hosted()) return;
    window.addEventListener('message', function (event) {
      if (event.origin !== bootstrap.apiOrigin || event.source !== window.parent) return;
      var d = event.data;
      if (!d || d.__exhibitPortable !== true || d.artifactId !== bootstrap.artifactId) return;
      if (d.type === 'reconnect') {
        // The host saw the frame load and retired its port. It cannot tell this
        // document's load from a navigation's, so it asks whoever is there to
        // announce itself again. A document that holds the channel does; any
        // other document has nothing to announce.
        hello();
        return;
      }
      if (d.type !== 'port' || !event.ports || event.ports.length !== 1) return;
      if (typeof bootstrap.channel !== 'string' || bootstrap.channel === '') return;
      if (typeof d.epoch !== 'number') return;
      var offered = event.ports[0];
      closeHostPort();
      hostPort = offered;
      hostEpoch = d.epoch;
      hostPort.onmessage = function (messageEvent) { onHostMessage(messageEvent, d.epoch); };
      if (typeof hostPort.start === 'function') hostPort.start();
      hostPort.postMessage({
        __exhibitPortable: true,
        artifactId: bootstrap.artifactId,
        type: 'ready',
        epoch: d.epoch,
        channel: bootstrap.channel,
        stateKey: stateKey(),
        format: FORMAT
      });
    });
  }

  function onHostMessage(event, at) {
    if (!hostPort || hostEpoch !== at) return;
    var d = event.data;
    if (!d || d.__exhibitPortable !== true || d.artifactId !== bootstrap.artifactId) return;
    if (d.epoch !== hostEpoch) return;
    if (d.type === 'snapshot') {
      applySnapshot(d);
    } else if (d.type === 'committed') {
      pending = pending.filter(function (op) { return op.operationId !== d.operationId; });
      if (d.state) { state = d.state; revision = d.revision; }
      postHost({ type: 'ack', operationId: d.operationId, revision: revision });
      paint('committed');
    } else if (d.type === 'conflict') {
      applySnapshot({ revision: d.revision, state: d.state });
      if (d.retryable === true) {
        // The action is idempotent under its operation id, so the frame — the
        // only party that can run the handler — re-runs it against the
        // authoritative snapshot and offers the host the rebased commit. The
        // pending record stays until `committed`, so nothing is dropped if
        // this second send also loses its race.
        replayConflicted(d);
      } else {
        transient.error = { message: 'This copy could not be synced. Your change is still here.', field: null };
      }
      paint('conflict');
    } else if (d.type === 'reconnect') {
      // The host re-established its subscription. Re-announce on the port we
      // already proved rather than handshaking again; the host answers with a
      // fresh snapshot.
      postHost({ type: 'hello', format: FORMAT, stateKey: stateKey(), revision: revision, hasActions: Object.keys(manifest.actions || {}).length > 0 });
    } else if (d.type === 'invoke') {
      runInvoked(d);
    }
  }

  // hello announces that this frame speaks the portable protocol (§5.1). It is
  // sent at boot and re-sent, with backoff, until the host offers a port.
  //
  // The host is an ordinary page module, and this frame can finish its parse
  // before that module's message listener exists (a cached frame document, a
  // slow connection to the page script). A single hello at boot would then be
  // dropped on the floor and the artifact would spend the rest of its life in
  // local mode, never receiving the snapshot that makes it collaborative. The
  // retry is bounded: a host that genuinely does not speak the protocol gets a
  // handful of quiet messages and then local mode, which is §5.4's answer.
  // Re-announcing is harmless: the host's snapshot is the same document, and
  // applying it twice is already a no-op (applySnapshot).
  //
  // A render with no channel has no host that could verify it (an anonymous or
  // public-share frame, a standalone file), so it says nothing and stays in
  // local mode.
  var HELLO_RETRY_MS = [300, 1000, 2500, 6000, 12000];

  function helloMessage() {
    var msg = { type: 'hello', format: FORMAT, stateKey: stateKey(), revision: revision, hasActions: Object.keys(manifest.actions || {}).length > 0 };
    if (typeof bootstrap.channel === 'string' && bootstrap.channel !== '') msg.channel = bootstrap.channel;
    return msg;
  }

  function hello() {
    if (typeof bootstrap.channel !== 'string' || bootstrap.channel === '') return;
    postWindow(helloMessage());
    if (live || hostPort) return;
    var attempt = 0;
    (function again() {
      if (live || hostPort || attempt >= HELLO_RETRY_MS.length || !hosted()) return;
      setTimeout(function () {
        if (live || hostPort || !hosted()) return;
        // A later hello carries the same key; only an edit that replaced the
        // document changes it, and the host takes the newest hello's key.
        postWindow(helloMessage());
        attempt++;
        again();
      }, HELLO_RETRY_MS[attempt]);
    })();
  }

  // replayConflicted re-executes one pending operation the host reported as
  // retryable. Spec §5.2 lets a `retry: replay` action be re-run on the newest
  // snapshot without asking; execution lives here, so the frame runs it and
  // offers the host the rebased commit. The operation keeps its id and date,
  // which is what makes the re-run a no-op for state that already contains it.
  function replayConflicted(d) {
    for (var i = 0; i < pending.length; i++) {
      var op = pending[i];
      if (op.operationId !== d.operationId) continue;
      var action = (manifest.actions || {})[op.action];
      if (!action) {
        pending.splice(i, 1);
        postHost({ type: 'error', operationId: op.operationId, code: 'unknown_action', message: 'Unknown action.' });
        return;
      }
      // Re-execute against the authoritative snapshot, not the reconciled view
      // applySnapshot just built: committing that view would also carry any
      // operations queued behind this one before their own turn.
      var reconciled = state;
      state = clone(isPlainObject(d.state) ? d.state : {});
      var outcome = execute(op.action, op.args, { operationId: op.operationId, date: op.date, persist: false });
      state = reconciled;
      if (!outcome.ok) {
        pending.splice(i, 1);
        transient.error = { message: outcome.message, field: outcome.field || null };
        postHost({ type: 'error', operationId: op.operationId, code: outcome.code, message: outcome.message });
        return;
      }
      op.baseRevision = d.revision;
      op.ctx = outcome.ctx;
      postHost({
        type: 'commit', operationId: op.operationId, action: op.action, actionVersion: action.version,
        args: op.args, date: op.date, baseRevision: d.revision, state: outcome.state,
        retry: action.retry, actionHash: actionHash(action, actions[action.handler || op.action])
      });
      return;
    }
  }

  function applySnapshot(d) {
    live = true;
    // Revisions are opaque (a host may use strings, and this runtime must not
    // guess at their order). The one comparison that is always safe is
    // equality: the revision already applied is applied once. Everything else —
    // ordering, coalescing, refetching after a gap — is the host's job, which
    // is the only party that can see the sequence.
    if (typeof d.revision === 'string' || typeof d.revision === 'number') {
      if (d.revision !== '' && revision !== null && d.revision === revision) return;
      revision = d.revision;
    }
    if (isPlainObject(d.state)) state = d.state;
    pending = pending.filter(function (op) { return !op.acknowledged; });
    reconcilePending();
    paint('snapshot');
  }

  // reconcilePending replays unacknowledged local operations on top of the
  // fresh snapshot, with their ORIGINAL operation id and date, so the view does
  // not flicker back to a state the viewer already moved past. A handler that
  // is idempotent under its operation id (a format requirement for `replay`)
  // makes this a no-op when the snapshot already contains the operation.
  function reconcilePending() {
    pending.forEach(function (op) {
      var action = (manifest.actions || {})[op.action];
      if (!action || typeof actions[action.handler || op.action] !== 'function') return;
      try {
        var outcome = actions[action.handler || op.action](clone(state), clone(op.args), op.ctx);
        if (outcome && isPlainObject(outcome.state)) state = outcome.state;
      } catch (e) { /* a pending operation that cannot replay leaves the snapshot as-is */ }
    });
  }

  function runInvoked(d) {
    var action = (manifest.actions || {})[d.action];
    if (!action) {
      postHost({ type: 'result', operationId: d.operationId, ok: false, error: { code: 'unknown_action', message: 'Unknown action.' } });
      return;
    }
    if (typeof d.actionVersion === 'number' && d.actionVersion !== action.version) {
      postHost({ type: 'result', operationId: d.operationId, ok: false, error: { code: 'action_version_mismatch', message: 'The artifact changed since this command was queued.' } });
      return;
    }
    var outcome = execute(d.action, d.args, {
      operationId: d.operationId,
      date: d.date,
      persist: false
    });
    if (!outcome.ok) {
      postHost({ type: 'result', operationId: d.operationId, ok: false, error: { code: outcome.code, message: outcome.message } });
      return;
    }
    postHost({ type: 'result', operationId: d.operationId, ok: true, state: outcome.state, result: outcome.result });
  }

  /* ==========================================================================
   * Actions
   * ======================================================================== */

  function execute(name, rawArgs, opts) {
    var action = (manifest.actions || {})[name];
    if (!action) {
      return { ok: false, code: 'unknown_action', message: 'This artifact has no action named “' + name + '”.' };
    }
    var handler = actions[action.handler || name];
    if (typeof handler !== 'function') {
      return { ok: false, code: 'no_handler', message: 'That action is not available in this copy.' };
    }

    var checked = validateInput(action.input, rawArgs);
    if (!checked.ok) return { ok: false, code: 'invalid_args', message: checked.message, field: checked.field };
    var args = checked.args;

    var today = todayISO();
    var ctx = {
      operationId: opts.operationId || 'op-' + Date.now().toString(36) + '-' + Math.random().toString(36).slice(2, 10),
      today: today,
      date: (typeof args.date === 'string' && args.date) || opts.date || today,
      actionVersion: action.version
    };

    var next;
    try {
      next = handler(clone(state), clone(args), ctx);
    } catch (e) {
      if (e && e.name === 'PortableActionError') {
        return { ok: false, code: 'invalid_args', message: e.message, field: e.field };
      }
      return { ok: false, code: 'handler_threw', message: 'Something went wrong applying that change.' };
    }
    if (!next || !isPlainObject(next.state)) {
      return { ok: false, code: 'handler_threw', message: 'That action did not return a state.' };
    }
    var resultInvalid = validateArgs(next.result === undefined ? {} : next.result, action.result);
    if (resultInvalid) {
      return { ok: false, code: 'bad_result', message: 'That action returned an unexpected result.' };
    }

    state = next.state;

    if (opts.persist !== false) {
      persist(action, name, args, ctx, next.state, handler);
    }
    return { ok: true, state: next.state, result: next.result, ctx: ctx };
  }

  // persist writes the new state through whichever adapter owns it. Hosted (and
  // live) goes to the host with a revision check; everything else writes the
  // storage key directly, exactly as the artifact did before the format.
  // actionHash is the identity a commit receipt binds to (spec §6.4): the
  // action's declaration plus its handler's source. A version bump covers a
  // deliberate change; the hash also covers an edit that forgot to bump one.
  function actionHash(action, handler) {
    var text = JSON.stringify(action) + '\n' + (typeof handler === 'function' ? handler.toString() : '');
    var hash = 5381;
    for (var i = 0; i < text.length; i++) hash = ((hash << 5) + hash + text.charCodeAt(i)) >>> 0;
    return hash.toString(16) + '-' + text.length.toString(16);
  }

  function persist(action, name, args, ctx, nextState, handler) {
    transient.error = null;
    transient.lastAction = { name: name, operationId: ctx.operationId, date: ctx.date };
    var op = {
      operationId: ctx.operationId,
      action: name,
      actionVersion: action.version,
      args: args,
      date: ctx.date,
      ctx: ctx,
      baseRevision: revision
    };
    if (live) {
      pending.push(op);
      postHost({
        type: 'commit', operationId: op.operationId, action: name, actionVersion: action.version,
        args: args, date: ctx.date, baseRevision: revision, state: nextState,
        // The host records these next to the operation: the retry policy lets
        // it say "this may be re-run" on a conflict, and the hash is what a
        // commit receipt is bound to.
        retry: action.retry,
        actionHash: actionHash(action, handler)
      });
      return;
    }
    writeLocalState(nextState);
  }

  /* ==========================================================================
   * Regions and painting
   * ======================================================================== */

  function view() {
    return {
      state: state,
      ui: { today: todayISO(), lastAction: transient.lastAction, error: transient.error },
      h: helpers,
      // A renderer whose enhancement needs a redraw (the tracker's chart on a
      // width change) asks for one here rather than knowing how paint works.
      repaint: function () { paint('renderer'); }
    };
  }

  function regionElement(id) {
    var spec = (manifest.regions || {})[id];
    if (!spec) return null;
    return document.querySelector(spec.target);
  }

  // regionView is the view a single region renders with: the shared snapshot
  // plus the target's measured width, so a renderer can draw to fit (the
  // tracker's chart) without touching the DOM itself. A headless render passes
  // the same number, which is what keeps the two in step.
  function regionView(id, v) {
    var el = regionElement(id);
    var width = el ? Math.max(0, Math.round(el.clientWidth || 0)) : 0;
    return {
      state: v.state,
      ui: { today: v.ui.today, lastAction: v.ui.lastAction, error: v.ui.error, regionWidth: width },
      h: v.h,
      repaint: v.repaint
    };
  }

  function renderRegion(id, v) {
    var renderer = regions[id];
    if (!renderer) return '';
    try {
      return String(renderer.render(regionView(id, v)) || '');
    } catch (e) {
      if (window.console && console.error) console.error('Exhibit portable: region ' + id + ' failed to render', e);
      return '';
    }
  }

  function statusRegionId() {
    if (typeof manifest.status === 'string') return manifest.status;
    var ids = Object.keys(manifest.regions || {});
    for (var i = 0; i < ids.length; i++) {
      if (manifest.regions[ids[i]].role === 'status') return ids[i];
    }
    return null;
  }

  // paint renders every declared region and swaps it in. One pass for load,
  // for a local action, for a host snapshot and for a conflict: there is no
  // second rendering path whose differences could go unnoticed.
  function paint(reason) {
    paintToken++;
    var token = paintToken;
    var v = view();
    paintChain = paintChain.then(function () {
      if (token !== paintToken) return null; // a newer paint superseded this one
      var ids = Object.keys(manifest.regions || {});
      return ids.reduce(function (chain, id) {
        return chain.then(function () { return swapRegion(id, renderRegion(id, v), v); });
      }, Promise.resolve());
    }).catch(function () { /* a swap failure leaves the previous markup */ });
    return paintChain;
  }

  function swapRegion(id, html, v) {
    var spec = manifest.regions[id];
    var el = regionElement(id);
    if (!el) return null;
    var swap = spec.swap === 'outerHTML' ? 'outerHTML' : 'innerHTML';
    if (window.htmx && typeof window.htmx.swap === 'function') {
      return window.htmx.swap({ text: html, target: el, swap: swap }).then(function () {
        mountRegion(id, v);
      }, function () {
        el.innerHTML = html;
        mountRegion(id, v);
      });
    }
    el.innerHTML = html;
    mountRegion(id, v);
    return null;
  }

  function mountRegion(id, v) {
    var renderer = regions[id];
    var el = regionElement(id);
    if (!renderer || typeof renderer.mount !== 'function' || !el) return;
    // A region element that was not swapped (a partial that changed nothing, or
    // an unchanged sibling) keeps its listeners; mounting twice would double
    // every one of them.
    var stamp = id + ':' + paintToken;
    if (el.__exhibitMounted === stamp) return;
    el.__exhibitMounted = stamp;
    try {
      renderer.mount(el, regionView(id, v));
    } catch (e) { /* an enhancement that fails must not take the region down */ }
  }

  function mountAll(v) {
    Object.keys(manifest.regions || {}).forEach(function (id) { mountRegion(id, v); });
  }

  /* ==========================================================================
   * htmx transport
   * ======================================================================== */

  function actionFromURL(url) {
    try {
      var resolved = new URL(String(url), document.baseURI);
      var path = resolved.pathname;
      if (path.indexOf(ACTION_PREFIX) !== 0) return null;
      var name = path.slice(ACTION_PREFIX.length);
      if (!name || name.indexOf('/') !== -1) return null;
      return decodeURIComponent(name);
    } catch (e) {
      return null;
    }
  }

  function argsFromBody(body) {
    var out = {};
    if (!body) return out;
    try {
      if (typeof FormData !== 'function' || !(body instanceof FormData)) {
        // htmx serializes an urlencoded POST body to URLSearchParams before
        // htmx:before:request, which is where this runs.
        body = new URLSearchParams(body);
      }
      new Map(body).forEach(function (value, key) { out[key] = value; });
    } catch (e) { /* an unreadable body becomes an argument error below */ }
    return out;
  }

  // announce tells the artifact's own script that one of its actions ran, so it
  // can do the things a handler may not (clear a form, move focus). A host
  // snapshot never announces: the viewer may be mid-sentence in that form and
  // an agent's action is not their submit.
  function announce(name, outcome) {
    try {
      document.dispatchEvent(new CustomEvent('exhibit:portable:applied', {
        detail: { action: name, result: outcome.result }
      }));
    } catch (e) { /* dispatch is a courtesy; nothing depends on it */ }
  }

  function htmlResponse(text, headers) {
    var h = { 'Content-Type': 'text/html; charset=utf-8' };
    Object.keys(headers || {}).forEach(function (k) { h[k] = headers[k]; });
    return new Response(text, { status: 200, headers: h });
  }

  // regionResponse builds what a server would have sent: the primary region's
  // markup, then one <hx-partial> per other region (htmx 4's replaceable
  // regions). Local and hosted action dispatch share it.
  function regionResponse(primarySelector) {
    var v = view();
    var ids = Object.keys(manifest.regions || {});
    var primaryId = null;
    if (primarySelector) {
      var el = typeof primarySelector === 'string' ? document.querySelector(primarySelector) : primarySelector;
      ids.forEach(function (id) {
        if (primaryId) return;
        if (regionElement(id) === el) primaryId = id;
      });
    }
    var body = primaryId ? renderRegion(primaryId, v) : '';
    ids.forEach(function (id) {
      if (id === primaryId) return;
      var spec = manifest.regions[id];
      body += '<hx-partial hx-target="' + escapeHTML(spec.target) + '" hx-swap="' +
        (spec.swap === 'outerHTML' ? 'outerHTML' : 'innerHTML') + '">' + renderRegion(id, v) + '</hx-partial>';
    });
    return body;
  }

  function statusResponse(outcome) {
    transient.error = { message: outcome.message, field: outcome.field || null };
    var id = statusRegionId();
    var body = id ? renderRegion(id, view()) : '<p>' + escapeHTML(outcome.message) + '</p>';
    var headers = {};
    if (id) {
      headers['HX-Retarget'] = manifest.regions[id].target;
      headers['HX-Reswap'] = manifest.regions[id].swap === 'outerHTML' ? 'outerHTML' : 'innerHTML';
    }
    return htmlResponse(body, headers);
  }

  function installHtmxTransport() {
    if (!window.htmx || typeof window.htmx.registerExtension !== 'function') return;
    window.htmx.registerExtension('portable', {
      htmx_before_request: function (elt, detail) {
        var ctx = detail && detail.ctx;
        if (!ctx || !ctx.request) return;
        var name = actionFromURL(ctx.request.action);
        if (!name) return; // not a portable action: a real request, untouched
        var args = argsFromBody(ctx.request.body);
        var outcome = execute(name, args, { persist: true });
        if (outcome.ok) {
          transient.error = null;
          announce(name, outcome);
          var target = ctx.target;
          var primarySelector = typeof target === 'string' ? target : target;
          var body = regionResponse(primarySelector);
          ctx.fetch = function () { return Promise.resolve(htmlResponse(body)); };
          return;
        }
        focusField = outcome.field ? document.getElementById(outcome.field) : null;
        var response = statusResponse(outcome);
        ctx.fetch = function () { return Promise.resolve(response); };
      },
      htmx_after_swap: function (elt) {
        mountAll(view());
        if (focusField && typeof focusField.focus === 'function') {
          var field = focusField;
          focusField = null;
          field.focus();
        }
      }
    });
  }

  /* ==========================================================================
   * Standalone: data import/export (spec §2.4)
   * ======================================================================== */

  function installStandaloneTools() {
    var spec = manifest.standalone;
    if (!spec || !spec.dataImport || !bootstrap.standalone) return;
    var importAction = spec.importAction || null;
    var bar = document.createElement('div');
    bar.id = 'exhibit-portable-local';
    bar.setAttribute('role', 'note');
    bar.innerHTML = '<span class="exhibit-portable-local__label">' + escapeHTML(spec.label || 'Saved on this device') + '</span>' +
      '<button type="button" data-exhibit-import>Import data…</button>' +
      '<button type="button" data-exhibit-export>Export data</button>' +
      '<input type="file" accept="application/json,.json" hidden>';
    document.body.appendChild(bar);

    var input = bar.querySelector('input');
    bar.querySelector('[data-exhibit-import]').addEventListener('click', function () { input.click(); });
    bar.querySelector('[data-exhibit-export]').addEventListener('click', exportData);
    input.addEventListener('change', function () {
      var file = input.files && input.files[0];
      if (!file) return;
      file.text().then(function (text) { importData(text, importAction); }).catch(function () {
        transient.error = { message: 'Could not read that file.', field: null };
        paint('import');
      });
      input.value = '';
    });
  }

  // importData accepts both shapes a reader can plausibly have: the artifact's
  // state document ({"runs":[…]}) and Exhibit's own state export, which is a
  // map of key → string (`{"exhibit.run-tracker.v1": "{…}"}`). Accepting the
  // second is what makes "export from Exhibit, import into the download"
  // work without hand-editing JSON.
  function importData(text, importAction) {
    var parsed;
    try {
      parsed = JSON.parse(text);
    } catch (e) {
      return failImport('That file is not valid JSON.');
    }
    var doc = parsed;
    if (isPlainObject(parsed) && Object.prototype.hasOwnProperty.call(parsed, stateKey())) {
      var inner = parsed[stateKey()];
      try {
        doc = typeof inner === 'string' ? JSON.parse(inner) : inner;
      } catch (e) {
        return failImport('That file does not contain saved data.');
      }
    }
    if (!isPlainObject(doc)) return failImport('That file does not contain saved data.');

    if (importAction && typeof actions[(manifest.actions[importAction] || {}).handler || importAction] === 'function') {
      var outcome = execute(importAction, { runs: doc.runs }, { persist: true });
      if (!outcome.ok) return failImport(outcome.message);
    } else {
      state = doc;
      writeLocalState(state);
    }
    transient.error = null;
    transient.lastAction = { name: importAction || 'import', operationId: 'import', date: todayISO() };
    paint('import');
  }

  function failImport(message) {
    transient.error = { message: message, field: null };
    paint('import');
  }

  // exportData writes Exhibit's own state-export shape: a map of key → JSON
  // string. Reimporting it into Exhibit is the same file it already accepts.
  function exportData() {
    var payload = {};
    payload[stateKey()] = JSON.stringify(state);
    var blob = new Blob([JSON.stringify(payload, null, 2) + '\n'], { type: 'application/json' });
    var url = URL.createObjectURL(blob);
    var a = document.createElement('a');
    a.href = url;
    a.download = (manifest.name || 'artifact') + '-localStorage.json';
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(function () { URL.revokeObjectURL(url); }, 0);
  }

  /* ==========================================================================
   * Boot
   * ======================================================================== */

  function fail(reason) {
    if (window.console && console.warn) console.warn('Exhibit portable: ' + reason);
    var id = manifest && statusRegionId();
    var el = id && regionElement(id);
    if (el) el.textContent = 'This artifact could not start: ' + reason;
  }

  // boot waits for the whole document. The manifest script usually sits at the
  // end of the body, after this runtime's own <script> in the head, and the
  // first paint needs every element the regions target — so reading either at
  // parse time would race the document it is describing.
  function boot() {
    bootstrap = window.ExhibitPortableBootstrap || null;
    var begin = function () {
      if (booted) return;
      try {
        manifest = readManifest();
      } catch (e) {
        fail(e.message);
        return;
      }
      if (!manifest) return; // a plain document: nothing portable to run
      var problem = manifestError(manifest);
      if (problem) { fail(problem); return; }

      state = readLocalState();
      if (bootstrap && isPlainObject(bootstrap.state)) state = bootstrap.state;

      booted = true;
      started = true;
      listenToHost();
      hello();
      installStandaloneTools();
      installHtmxTransport();
      paint('boot');
    };
    if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', begin);
    else begin();
  }

  // Handlers and renderers register by calling define() from the artifact's own
  // script. A classic script that runs before this one would have no global to
  // call, so the documented order is runtime first (the render surface and the
  // standalone export both emit it that way); define() after boot just paints.
  window.ExhibitPortable = {
    // The marker the guard above reads. It is on the public object because a
    // second copy of the script can only see what is on the global.
    __exhibitPortableRuntime: true,
    define: define,
    error: error,
    escape: escapeHTML,
    version: FORMAT,
    // Headless entry points (spec §3.1). A worker loads this file with a stub
    // document, lets the artifact's script call define(), then asks for the
    // definition and uses validateInput before invoking a handler itself. The
    // browser path uses the same two functions, so a worker and a frame cannot
    // disagree about what an argument means.
    definition: function () { return { actions: actions, regions: regions }; },
    validateInput: validateInput
  };

  boot();

  return window.ExhibitPortable;
})();
