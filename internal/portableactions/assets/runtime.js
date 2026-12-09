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

  // Runtime state. `state` is the document the renderers draw, rebuilt from
  // `authoritative` — the last document the host gave us — and the pending
  // queue, so an operation is never applied twice or on top of its own earlier
  // effect. `pending` holds every operation the host has not acknowledged yet,
  // with the id, date, source and version it was created under (spec §5.3); it
  // is empty in local/standalone mode after a synchronous write.
  var manifest = null;
  var bootstrap = null;
  var state = {};
  var authoritative = {};
  var pending = [];
  var revision = null;
  var live = false;
  var started = false;
  // A hosted document holds its changes instead of writing them. Before the
  // host has answered, writing the legacy key would save the change somewhere
  // the shared board never reads — which is how an action entered before the
  // first snapshot used to disappear. Only a document whose host never speaks
  // falls back to local storage, and only after the hello budget (§5.4).
  var localFallback = false;
  // The artifact source this document's code was rendered from. Every commit
  // this document makes is pinned to it, so a source edit after the render
  // refuses the commit instead of applying a command under different rules.
  var sourceRevision = '';
  // The one operation posted to the host and awaiting an answer. Sending one at
  // a time keeps the queue in order and lets an acknowledgement rebase the next
  // operation before it goes out rather than after it has conflicted.
  var offered = null;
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

  // postHost is the one route for a commit, an acknowledgement or a report. It
  // answers whether the message went anywhere: a message for a port that is
  // already gone reaches nobody, and the operation it carried stays pending so
  // the next verified handshake can offer it again.
  function postHost(msg) {
    if (!hosted() || !hostPort || hostEpoch === null) return false;
    msg.__exhibitPortable = true;
    msg.artifactId = bootstrap.artifactId;
    msg.epoch = hostEpoch;
    try {
      hostPort.postMessage(msg);
      return true;
    } catch (e) {
      // A closed port is a host that went away; the queue outlives it.
      return false;
    }
  }

  function closeHostPort() {
    // Whatever was on the wire has no answer now: the operation it carried has
    // to be offered again on the next port rather than wait forever.
    offered = null;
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
      var offeredPort = event.ports[0];
      closeHostPort();
      hostPort = offeredPort;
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
        sourceRevision: sourceRevision,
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
    } else if (d.type === 'pending') {
      adoptPending(d);
    } else if (d.type === 'committed') {
      commitConfirmed(d);
    } else if (d.type === 'conflict') {
      commitConflicted(d);
    } else if (d.type === 'rejected') {
      commitRejected(d);
    } else if (d.type === 'recover') {
      recoverOperations(d.operationIds);
    } else if (d.type === 'discarded') {
      discardOperation(d.operationId);
    } else if (d.type === 'reconnect') {
      // The host re-established its subscription. Re-announce on the port we
      // already proved rather than handshaking again; the host answers with a
      // fresh snapshot.
      postHost({
        type: 'hello', format: FORMAT, stateKey: stateKey(), sourceRevision: sourceRevision,
        revision: revision, hasActions: Object.keys(manifest.actions || {}).length > 0
      });
    } else if (d.type === 'invoke') {
      runInvoked(d);
    }
  }

  /* ---- The pending queue -------------------------------------------------
   *
   * The frame owns execution and the host owns durability (spec §5.3). What
   * connects them is this list: every operation the person caused, in order,
   * with the operation id, date, source and action version it was created
   * under. It survives a port loss, a rehandshake and a source pin, because it
   * lives here in memory; the host's copy is what makes it survive a reload.
   *
   * At most one operation is on the wire. The next one is offered only after
   * the host answers the previous one, so an acknowledgement can rebase the
   * queue before it is sent rather than after it has already conflicted.
   */

  function pendingOperation(operationId) {
    for (var i = 0; i < pending.length; i++) {
      if (pending[i].operationId === operationId) return pending[i];
    }
    return null;
  }

  function removePending(operationId) {
    for (var i = 0; i < pending.length; i++) {
      if (pending[i].operationId !== operationId) continue;
      var op = pending[i];
      pending.splice(i, 1);
      return op;
    }
    return null;
  }

  // reconcilePending rebuilds the view from the last authoritative document and
  // the queue, in order. Every operation is applied once, on top of the host's
  // document rather than on top of its own previous effect, which is what keeps
  // a rebase from doubling a run.
  //
  // rebased names the operations that are also being committed again at the
  // current revision: their payload and base revision move with the recomputed
  // state. An operation that is merely being re-rendered keeps the payload it
  // will send, so an unsolicited snapshot cannot silently rebase work the
  // person has not seen a conflict for.
  function reconcilePending(rebased) {
    var applied = {};
    var working = clone(authoritative);
    for (var i = 0; i < pending.length; i++) {
      var op = pending[i];
      var action = (manifest.actions || {})[op.action];
      var handler = action ? actions[action.handler || op.action] : null;
      if (typeof handler !== 'function') {
        // The document cannot run this operation any more. Its effect cannot be
        // shown either, so the view stops here and the person is asked.
        break;
      }
      var next;
      try {
        next = handler(clone(working), clone(op.args), clone(op.ctx));
      } catch (e) {
        break;
      }
      if (!next || !isPlainObject(next.state)) break;
      working = next.state;
      applied[op.operationId] = true;
      if (rebased && rebased[op.operationId]) {
        op.document = next.state;
        if (typeof revision === 'string' && revision !== '') op.baseRevision = revision;
      }
    }
    state = working;
    return applied;
  }

  // offerPending puts the next operation on the wire. The head of the queue is
  // the only candidate: an operation behind a held one was computed on top of
  // it, so sending it first would apply work whose base is not there.
  function offerPending() {
    if (localFallback || !live || !hostPort || hostEpoch === null || offered) return;
    var op = pending.length ? pending[0] : null;
    if (!op || op.status === 'rejected') return;
    if (typeof op.baseRevision !== 'string' || op.baseRevision === '') {
      if (typeof revision !== 'string' || revision === '') return;
      op.baseRevision = revision;
    }
    offered = op.operationId;
    var posted = postHost({
      type: 'commit',
      operationId: op.operationId,
      action: op.action,
      actionVersion: op.actionVersion,
      args: op.args,
      date: op.date,
      today: op.today,
      baseRevision: op.baseRevision,
      sourceRevision: op.sourceRevision || '',
      stateKey: stateKey(),
      state: op.document,
      retry: op.retry,
      actionHash: op.actionHash
    });
    if (!posted) offered = null;
  }

  // applySnapshot installs the host's authoritative document. A snapshot is
  // the only thing that makes a document live: before it arrives, nothing is
  // sent, because there is no revision to commit against.
  function applySnapshot(d) {
    live = true;
    localFallback = false;
    if (typeof d.sourceRevision === 'string' && d.sourceRevision !== '') sourceRevision = d.sourceRevision;
    var same = false;
    // Revisions are opaque (a host may use strings, and this runtime must not
    // guess at their order). The one comparison that is always safe is
    // equality: the revision already applied is applied once.
    if (typeof d.revision === 'string' || typeof d.revision === 'number') {
      if (d.revision !== '' && revision !== null && d.revision === revision) same = true;
      revision = d.revision;
    }
    if (!same) {
      if (isPlainObject(d.state)) authoritative = d.state;
      // Work entered before this document had a revision was computed against
      // whatever the frame could see, not against the host's document. It must
      // move onto the snapshot, or its first commit would carry a document that
      // never included the host's changes. Work that already names a base keeps
      // it: an unsolicited snapshot is not a conflict, and silently rebasing it
      // would apply a command to a view the person never approved.
      var unbased = {};
      pending.forEach(function (op) {
        if (typeof op.baseRevision !== 'string' || op.baseRevision === '') unbased[op.operationId] = true;
      });
      reconcilePending(unbased);
      paint('snapshot');
    }
    offerPending();
  }

  // commitConfirmed answers an acknowledgement. The operation is gone from the
  // queue, and everything behind it is reconciled on top of what the host says
  // it produced — before painting, so the person does not see their later
  // changes vanish for a round trip.
  function commitConfirmed(d) {
    var done = removePending(d.operationId);
    offered = null;
    var named = typeof d.revision === 'string' || typeof d.revision === 'number';
    // The answer is current unless a snapshot moved the page past the base this
    // operation was committed against while it was on the wire.
    var base = done && done.baseRevision;
    var current = revision === null || revision === d.revision || (!!base && revision === base);
    if (named && d.revision !== '' && current) {
      // This commit is what the page is now at: the operations behind it were
      // computed on top of it, so they move with it rather than conflicting
      // against their own base.
      revision = d.revision;
      if (isPlainObject(d.state)) authoritative = d.state;
      reconcilePending(rebasedAll());
    } else {
      // A newer snapshot overtook this answer. It is still the acknowledgement
      // of this operation, but its document is historical: reconcile the rest
      // against what the page already has and let the server report a real
      // conflict if one is left.
      reconcilePending();
    }
    postHost({ type: 'ack', operationId: d.operationId, revision: revision });
    if (done) transient.error = null;
    paint('committed');
    offerPending();
  }

  function rebasedAll() {
    var ids = {};
    pending.forEach(function (op) { ids[op.operationId] = true; });
    return ids;
  }

  function oneOperation(operationId) {
    var ids = {};
    if (operationId) ids[operationId] = true;
    return ids;
  }

  // commitConflicted is the one case the host does not resolve: the operation
  // lost a race. It may be re-run without asking only when the action is the
  // one that produced it and the source has not moved since (spec §5.2). Either
  // way the record stays: it is the person's work, and a source change is their
  // decision to recover or discard, never the host's to drop.
  function commitConflicted(d) {
    var op = pendingOperation(d.operationId);
    offered = null;
    live = true;
    localFallback = false;
    // The snapshot's source first: whether this operation may be re-run depends
    // on it, so it has to be current before that question is asked.
    if (typeof d.sourceRevision === 'string' && d.sourceRevision !== '') sourceRevision = d.sourceRevision;
    if (typeof d.revision === 'string' || typeof d.revision === 'number') revision = d.revision;
    var replay = !!op && d.retryable === true && replayable(op);
    if (op && !replay) {
      op.status = 'rejected';
      op.reason = rejectionReason(op, d);
    }
    if (isPlainObject(d.state)) authoritative = d.state;
    // The rebase is computed before anything is offered, so the payload that
    // goes out names the snapshot's revision rather than the one it just lost.
    var applied = reconcilePending(replay ? oneOperation(op.operationId) : null);
    if (op && replay && !applied[op.operationId]) {
      // The handler cannot run against the newer document (its arguments no
      // longer fit, or it refuses that state). Re-running it would fail the
      // same way, so the person decides.
      op.status = 'rejected';
      op.reason = 'handler_error';
    }
    if (op && op.status === 'rejected') {
      transient.error = { message: rejectionMessage(op.reason), field: null };
      // The host holds the durable record, so it has to know the decision too:
      // otherwise its page cannot offer the person recover or discard.
      postHost({ type: 'held', operationId: op.operationId, code: op.reason });
    }
    paint('conflict');
    offerPending();
  }

  // commitRejected marks a record the host refused. The queue stops at it —
  // later operations were applied on top of this one and cannot be committed
  // without it — and the person is offered an explicit recover or discard.
  function commitRejected(d) {
    var op = pendingOperation(d.operationId);
    offered = null;
    if (!op) return;
    op.status = 'rejected';
    op.reason = d.code || 'refused';
    transient.error = { message: rejectionMessage(op.reason), field: null };
    paint('rejected');
  }

  // replayable is the format's opt-in: an idempotent action at the version that
  // produced the operation, pinned to the source it was created under. Anything
  // else is an explicit decision, because it would run old work under new rules.
  function replayable(op) {
    var action = (manifest.actions || {})[op.action];
    if (!action || action.version !== op.actionVersion) return false;
    if (op.sourceRevision && sourceRevision && op.sourceRevision !== sourceRevision) return false;
    return true;
  }

  function rejectionReason(op, d) {
    if (d && d.reason) return d.reason;
    var action = (manifest.actions || {})[op.action];
    if (!action) return 'unknown_action';
    if (action.version !== op.actionVersion) return 'action_version_changed';
    if (op.sourceRevision && sourceRevision && op.sourceRevision !== sourceRevision) return 'source_conflict';
    return 'state_conflict';
  }

  var REJECTION_MESSAGES = {
    source_conflict: 'The artifact was updated after this change was made, so it is held here. Retry to apply it to the current version, or discard it.',
    action_version_changed: 'This action changed after this change was made, so it is held here. Retry to apply it to the current version, or discard it.',
    state_conflict: 'Exhibit has newer saved data, so this change is held here. Retry to apply it on top of the latest data, or discard it.',
    unknown_action: 'This action no longer exists in the artifact, so the change is held here. Discard it to continue.',
    operation_reused: 'Exhibit already saved a different change under this operation, so this one is held here. Discard it to keep the saved version.',
    artifact_not_portable: 'This artifact no longer saves through actions, so this change cannot be applied. Discard it to continue.',
    invalid_commit: 'Exhibit could not accept this change. Retry to try again, or discard it.'
  };

  function rejectionMessage(reason) {
    return REJECTION_MESSAGES[reason] || 'This change could not be saved. Retry to try again, or discard it.';
  }

  // adoptPending takes the host's durable queue. A reloaded document has no
  // memory of work the person did before, so the host hands it back over the
  // verified port with the original id, date, source and action version — and
  // this document decides what may be re-offered.
  //
  // An operation whose base is still the snapshot's is committed again as it
  // was; a replayable one is rebased; anything else waits for the person.
  function adoptPending(d) {
    var records = d && d.operations;
    if (!Array.isArray(records)) return;
    var adopted = 0;
    var rebase = {};
    records.forEach(function (record) {
      if (!record || typeof record.operationId !== 'string' || record.operationId === '') return;
      if (pendingOperation(record.operationId)) return; // this document already knows it
      var actionVersion = Number(record.actionVersion) || 0;
      var op = {
        operationId: record.operationId,
        action: typeof record.action === 'string' ? record.action : '',
        actionVersion: actionVersion,
        args: record.args,
        date: record.date,
        today: record.today || record.date,
        ctx: {
          operationId: record.operationId,
          today: record.today || record.date,
          date: record.date,
          actionVersion: actionVersion
        },
        baseRevision: typeof record.baseRevision === 'string' ? record.baseRevision : '',
        sourceRevision: typeof record.sourceRevision === 'string' ? record.sourceRevision : '',
        document: isPlainObject(record.document) ? record.document : {},
        retry: record.retry === 'replay' ? 'replay' : 'none',
        actionHash: typeof record.actionHash === 'string' ? record.actionHash : '',
        status: record.status === 'rejected' ? 'rejected' : 'queued',
        reason: record.status === 'rejected' ? (record.reason || 'refused') : null
      };
      var action = (manifest.actions || {})[op.action];
      var handler = action ? actions[action.handler || op.action] : null;
      if (op.status === 'queued' && record.recovered === true && typeof handler === 'function') {
        // The person already said to apply this to the artifact as it is now.
        // That decision outlives the reload, so the record moves to the current
        // declaration and source instead of asking again.
        op.actionVersion = action.version;
        op.retry = action.retry === 'replay' ? 'replay' : 'none';
        op.actionHash = actionHash(action, handler);
        op.sourceRevision = sourceRevision;
        op.ctx.actionVersion = action.version;
      } else if (op.status === 'queued') {
        if (!action || typeof handler !== 'function') {
          op.status = 'rejected';
          op.reason = 'unknown_action';
        } else if (actionVersion !== action.version) {
          op.status = 'rejected';
          op.reason = 'action_version_changed';
        } else if (op.sourceRevision && sourceRevision && op.sourceRevision !== sourceRevision) {
          op.status = 'rejected';
          op.reason = 'source_conflict';
        } else if (op.baseRevision && typeof revision === 'string' && revision !== '' &&
                   op.baseRevision !== revision && op.retry !== 'replay') {
          // The base moved while this document was gone and the action has no
          // replay semantics, so re-running it would invent a command.
          op.status = 'rejected';
          op.reason = 'state_conflict';
        }
      }
      if (op.status === 'queued') rebase[op.operationId] = true;
      pending.push(op);
      adopted++;
      if (op.status === 'rejected') {
        // A record the host believed was still sendable is not: this document
        // cannot commit it, and the person has to decide.
        postHost({ type: 'held', operationId: op.operationId, code: op.reason });
      }
    });
    if (!adopted) return;
    reconcilePending(rebase);
    var head = pending.length ? pending[0] : null;
    if (head && head.status === 'rejected') {
      transient.error = { message: rejectionMessage(head.reason), field: null };
    }
    paint('pending');
    offerPending();
  }

  // recoverOperations is the person saying yes: apply this held work to the
  // artifact as it is now. It is the only path that may move an operation to a
  // newer declaration or source, because it is the only one they asked for.
  function recoverOperations(operationIds) {
    if (!Array.isArray(operationIds)) return;
    var rebase = {};
    operationIds.forEach(function (operationId) {
      var op = pendingOperation(operationId);
      if (!op) return;
      var action = (manifest.actions || {})[op.action];
      var handler = action ? actions[action.handler || op.action] : null;
      if (typeof handler !== 'function') {
        op.status = 'rejected';
        op.reason = 'unknown_action';
        postHost({ type: 'held', operationId: op.operationId, code: op.reason });
        return;
      }
      op.status = 'queued';
      op.reason = null;
      op.actionVersion = action.version;
      op.retry = action.retry === 'replay' ? 'replay' : 'none';
      op.actionHash = actionHash(action, handler);
      // Recovering is applying the work to the artifact as it is now; the old
      // pin is exactly what would refuse it, so it is replaced.
      op.sourceRevision = sourceRevision;
      op.ctx = clone(op.ctx) || {};
      op.ctx.actionVersion = action.version;
      rebase[op.operationId] = true;
    });
    offered = null;
    var applied = reconcilePending(rebase);
    operationIds.forEach(function (operationId) {
      var op = pendingOperation(operationId);
      if (!op || op.status !== 'queued' || applied[operationId]) return;
      op.status = 'rejected';
      op.reason = 'handler_error';
      postHost({ type: 'held', operationId: op.operationId, code: op.reason });
    });
    transient.error = null;
    paint('recover');
    offerPending();
  }

  // discardOperation drops held work the person chose to let go. The view falls
  // back to the authoritative document plus whatever is still pending.
  function discardOperation(operationId) {
    if (!removePending(operationId)) return;
    if (offered === operationId) offered = null;
    reconcilePending();
    transient.error = null;
    paint('discarded');
    offerPending();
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
    var msg = {
      type: 'hello', format: FORMAT, stateKey: stateKey(), sourceRevision: sourceRevision,
      revision: revision, hasActions: Object.keys(manifest.actions || {}).length > 0
    };
    if (typeof bootstrap.channel === 'string' && bootstrap.channel !== '') msg.channel = bootstrap.channel;
    return msg;
  }

  function hello() {
    if (typeof bootstrap.channel !== 'string' || bootstrap.channel === '') {
      settleLocalMode();
      return;
    }
    postWindow(helloMessage());
    if (hostPort) return;
    var attempt = 0;
    (function again() {
      if (hostPort || attempt >= HELLO_RETRY_MS.length || !hosted()) return;
      setTimeout(function () {
        if (hostPort || !hosted()) return;
        // A later hello carries the same key; only an edit that replaced the
        // document changes it, and the host takes the newest hello's key. A
        // port that was lost mid-session is re-earned the same way, so held
        // work is offered again instead of waiting for a reload.
        postWindow(helloMessage());
        attempt++;
        if (attempt >= HELLO_RETRY_MS.length) settleLocalMode();
        else again();
      }, HELLO_RETRY_MS[attempt]);
    })();
  }

  // settleLocalMode is §5.4: a host that never answers leaves this document to
  // read and write storage itself, exactly as the artifact did before the
  // format existed. Held operations are written in one go — each was already
  // applied to `state` — so an action entered while the host was deciding is
  // saved rather than lost.
  function settleLocalMode() {
    if (live || hostPort) return;
    localFallback = true;
    if (pending.length === 0) return;
    writeLocalState(state);
    pending = [];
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

    // A retry keeps the admission time it was created with: a queued operation
    // that crosses midnight is still the command the person submitted.
    var today = opts.today || todayISO();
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

  // persist writes the new state through whichever adapter owns it. A hosted
  // document records the command and offers it to the host; a document with no
  // host (standalone, local mode) writes the storage key directly, exactly as
  // the artifact did before the format.
  //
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
    if (!hosted() || localFallback) {
      // Local and standalone mode own their storage (§5.4, §5.5).
      writeLocalState(nextState);
      return;
    }
    // Everything the command is made of travels with it, so a reoffer after a
    // handshake, a rebase after a conflict and a reload that rebuilds the queue
    // all send the same command rather than a lookalike (spec §5.3).
    var op = {
      operationId: ctx.operationId,
      action: name,
      actionVersion: action.version,
      args: args,
      date: ctx.date,
      today: ctx.today,
      ctx: clone(ctx),
      baseRevision: typeof revision === 'string' ? revision : '',
      sourceRevision: frameSourceRevision(),
      document: nextState,
      retry: action.retry === 'replay' ? 'replay' : 'none',
      actionHash: actionHash(action, handler),
      status: 'queued',
      reason: null
    };
    pending.push(op);
    offerPending();
  }

  // frameSourceRevision is the source this document was rendered from: the pin
  // every commit carries, so a command built by old action code is refused by
  // a source that has moved on rather than run under the new rules.
  function frameSourceRevision() {
    return bootstrap && typeof bootstrap.sourceRevision === 'string' ? bootstrap.sourceRevision : '';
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
      // Before the first snapshot the legacy document is the base a held
      // operation is applied to; a host that answers replaces it.
      authoritative = state;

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
