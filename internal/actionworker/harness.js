/*
 * The headless artifact environment (portable format §3.1).
 *
 * This file runs inside a bare QuickJS realm: no DOM, no storage, no network,
 * no timers, no modules and no I/O globals. `actionworker` evaluates it first,
 * then the artifact's own portable runtime and app scripts, then calls
 * `__exhibitAction` exactly once with a JSON request string.
 *
 * The artifact sees what the format promises: the same runtime entry points a
 * browser frame uses (`ExhibitPortable.definition()` and `validateInput()`),
 * and a handler call with state, validated arguments and an explicit context.
 * Everything else is absent on purpose — the realm is the boundary, not a
 * convention.
 *
 * A staged artifact may still touch a few browser globals while it registers
 * its handlers (the run tracker builds `Intl` formatters for its renderers at
 * load time). Those stand-ins are inert or throw: they exist so a handler can
 * be reached, never so a handler can use them. Handlers must be pure
 * (spec §3.1); a handler that formats text is a handler that belongs in a
 * renderer, and the runner refuses it loudly instead of disagreeing with the
 * browser.
 *
 * The request shape is actionworker.Request in Go. The response is one of:
 *
 *   { "ok": true, "state": {…}, "result": … }
 *   { "ok": false, "code": "…", "message": "…", "field": "…" }
 *
 * Nothing here writes to stdout or stderr: there is no path from artifact code
 * to a host byte stream.
 */
(function () {
  'use strict';

  var G = globalThis;

  /* ==========================================================================
   * The inert browser surface
   * ======================================================================== */

  function inertElement() {
    return {
      nodeType: 1,
      style: {},
      dataset: {},
      classList: { add: function () {}, remove: function () {}, toggle: function () {} },
      setAttribute: function () {},
      removeAttribute: function () {},
      getAttribute: function () { return null; },
      appendChild: function () {},
      removeChild: function () {},
      addEventListener: function () {},
      removeEventListener: function () {},
      querySelector: function () { return null; },
      querySelectorAll: function () { return []; }
    };
  }

  G.window = G;
  G.self = G;
  G.ExhibitPortableBootstrap = null;

  // readyState stays "loading" so the portable runtime's boot() only records
  // its listener and returns. The worker reads the manifest itself (Go parses
  // it before this realm exists) and never asks the runtime to paint.
  G.document = {
    readyState: 'loading',
    baseURI: 'https://portable.invalid/',
    addEventListener: function () {},
    removeEventListener: function () {},
    getElementById: function () { return null; },
    querySelector: function () { return null; },
    querySelectorAll: function () { return []; },
    createElement: function () { return inertElement(); },
    createTextNode: function () { return { nodeType: 3, textContent: '' }; }
  };

  // The browser has console; the worker keeps it as a no-op so a script that
  // logs while registering is not broken by its absence, and never reaches a
  // host stream.
  G.console = {
    log: function () {},
    info: function () {},
    warn: function () {},
    error: function () {},
    debug: function () {}
  };

  // QuickJS implements no Intl. Renderers own display formatting and are never
  // called headlessly, so a constructor that throws on use is the honest
  // surface: the tracker's load-time formatters are inert, and a handler that
  // tries to format fails instead of producing locale-different output.
  function unsupported(name) {
    return function () {
      throw new TypeError(
        'The headless action runner has no ' + name +
        '. Handlers return state and a structured result; formatting belongs to a renderer.'
      );
    };
  }

  function IntlDateTimeFormat() {
    this.format = unsupported('Intl.DateTimeFormat#format');
    this.formatToParts = unsupported('Intl.DateTimeFormat#formatToParts');
    this.resolvedOptions = function () { return { locale: 'en-US', timeZone: 'UTC' }; };
  }

  function IntlNumberFormat() {
    this.format = unsupported('Intl.NumberFormat#format');
    this.formatToParts = unsupported('Intl.NumberFormat#formatToParts');
    this.resolvedOptions = function () { return { locale: 'en-US' }; };
  }

  G.Intl = {
    DateTimeFormat: IntlDateTimeFormat,
    NumberFormat: IntlNumberFormat,
    Collator: function () { this.compare = unsupported('Intl.Collator#compare'); },
    getCanonicalLocales: function (locales) { return locales || []; }
  };

  /* ==========================================================================
   * The action entry point
   * ======================================================================== */

  function isPlainObject(value) {
    return !!value && typeof value === 'object' && !Array.isArray(value);
  }

  // The same deep copy the browser runtime makes before calling a handler, so
  // a handler that mutates its arguments by mistake cannot corrupt the request.
  function cloneJSON(value) {
    return value === undefined ? undefined : JSON.parse(JSON.stringify(value));
  }

  function failure(code, message, field) {
    return { ok: false, code: code, message: String(message || 'That did not work.'), field: field || '' };
  }

  // QuickJS reports its own resource limits as exceptions. They are the
  // handler's environment running out, not the handler deciding something:
  // classify them as the bound they are, never as a refusal the user could fix.
  function resourceLimitIn(e) {
    var message = '';
    try { message = String((e && e.message) || e); } catch (ignored) { message = ''; }
    if (/out of memory|stack overflow|interrupted/i.test(message)) {
      return failure('resource_limit', 'The action used more memory or stack than it is allowed to.');
    }
    return null;
  }

  function run(req) {
    var manifest;
    try {
      manifest = JSON.parse(req.manifest);
    } catch (e) {
      return failure('artifact_unusable', 'The artifact manifest is not valid JSON.');
    }

    var declared = (manifest && isPlainObject(manifest.actions)) ? manifest.actions[req.action] : null;
    if (!declared) {
      return failure('unknown_action', 'The artifact does not declare an action named "' + req.action + '".');
    }
    if (req.actionVersion && declared.version !== req.actionVersion) {
      return failure(
        'action_version_mismatch',
        'The artifact action has changed since it was approved; the pending change was not applied.'
      );
    }
    if (req.requireExposed && declared.exposed !== true) {
      return failure('not_exposed', 'That action is not available to agents.');
    }

    var portable = G.ExhibitPortable;
    if (!portable || typeof portable.definition !== 'function' || typeof portable.validateInput !== 'function') {
      return failure('artifact_unusable', 'The artifact did not load the portable runtime.');
    }

    var handlerName = declared.handler || req.action;
    var handler = portable.definition().actions[handlerName];
    if (typeof handler !== 'function') {
      return failure(
        'artifact_unusable',
        'The artifact declares "' + req.action + '" but its script does not define the handler "' + handlerName + '".'
      );
    }

    // One validator for both surfaces (spec §3.2): the runtime's own, so a
    // headless invocation and a form submit cannot disagree about an argument.
    var checked = portable.validateInput(declared.input, cloneJSON(req.args || {}));
    if (!checked.ok) {
      return failure('invalid_args', checked.message, checked.field);
    }

    // ctx mirrors the browser runtime's executeAction, including resolving the
    // effective date once, so a replay and a click produce identical state.
    var ctx = {
      operationId: req.operationId,
      today: req.today,
      date: (typeof checked.args.date === 'string' && checked.args.date) || req.date || req.today,
      actionVersion: declared.version
    };

    var outcome;
    try {
      outcome = handler(cloneJSON(req.state || {}), cloneJSON(checked.args), ctx);
    } catch (e) {
      if (e && e.name === 'PortableActionError') {
        return failure('invalid_args', e.message, e.field);
      }
      return resourceLimitIn(e) || failure('handler_threw', 'Something went wrong applying that change.');
    }

    if (!isPlainObject(outcome) || !isPlainObject(outcome.state) || outcome.result === undefined) {
      return failure('invalid_result', 'The action did not return an updated state and a result.');
    }
    return { ok: true, state: outcome.state, result: outcome.result };
  }

  G.__exhibitAction = function (rawRequest) {
    var response;
    var limit = 0;
    try {
      var req = JSON.parse(rawRequest);
      limit = req.maxResponseBytes || 0;
      response = run(req);
    } catch (e) {
      // Loading and cloning happen outside the handler's try: a limit hit
      // there is still a resource bound, not a runner bug.
      response = resourceLimitIn(e) || failure('internal', 'The action runner could not run this action.');
    }
    var encoded;
    try {
      encoded = JSON.stringify(response);
    } catch (e) {
      return JSON.stringify(failure('resource_limit', 'The action result is too large to return.'));
    }
    // Refuse an oversized result inside the realm, so the host never copies a
    // result it is going to throw away. (JavaScript lengths are UTF-16 code
    // units; the host re-checks the encoded byte length.)
    if (limit > 0 && encoded.length > limit) {
      return JSON.stringify(failure('resource_limit', 'The action result is too large to return.'));
    }
    return encoded;
  };
})();
