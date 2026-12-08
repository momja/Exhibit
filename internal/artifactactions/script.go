// Package artifactactions lets an artifact name the changes its data accepts
// (Exh-vgx4), so that a person using the tool and an agent asked to change it
// both run the same code.
//
// The problem it solves is that an artifact's saved state is the tool's private
// format. "Log a 20 minute run" means whatever the tool's own code makes of it:
// an id, a date, a validated duration, perhaps a running total kept beside the
// list. An agent writing localStorage keys by hand has to reverse-engineer that
// from the source and gets it subtly wrong, so instead the artifact declares
//
//	exhibit.actions.define('add_run', {
//	  description: 'Log a run. Only its duration is tracked.',
//	  params: { type: 'object', properties: { minutes: { type: 'number', minimum: 1 } },
//	            required: ['minutes'], additionalProperties: false },
//	}, function (args) { ...the same code the Add button runs... });
//
// and its own UI calls exhibit.actions.call('add_run', {minutes}). An agent
// invokes the very same handler through the API, which loads the artifact in
// the operator's headless browser (Runner) and keeps only the state changes
// the handler made. There is one implementation of each change, and it lives
// in the artifact, where the rest of the tool's logic is.
//
// Script is installed in every render and every export, so an artifact that
// defines actions works wherever it is opened. It makes no network request and
// posts no message; in a framed render the writes a handler makes travel the
// ordinary storage shim, exactly as a button's would.
package artifactactions

// Script is the window.exhibit.actions runtime as plain JavaScript, for
// splicing into an existing preamble <script>. It must run after the storage
// shim (it reads localStorage to report a run's changes) and before any
// artifact script.
//
// The runner's hook, window.__exhibitActions, is defined non-configurable and
// non-writable so the page cannot swap it after the fact. That is tidiness,
// not a boundary: the artifact's own code is what an action runs, and it could
// write any of its own state when opened anyway. What a run may reach is set
// by the browser context the Runner opens, not by anything in this file.
const Script = `
  (function() {
    var exhibit = window.exhibit = window.exhibit || {};
    if (exhibit.actions && window.__exhibitActions) return;
    var registry = Object.create(null);
    var order = [];
    var NAME = /^[a-z][a-z0-9_]{0,63}$/;
    var MAX_DEPTH = 32;

    function ActionError(code, message) {
      var e = new Error(message);
      e.name = 'ExhibitActionError';
      e.code = code;
      return e;
    }

    function kindOf(v) {
      if (v === null) return 'null';
      if (Array.isArray(v)) return 'array';
      if (typeof v === 'number') return Number.isInteger(v) ? 'integer' : 'number';
      return typeof v;
    }
    function isKind(v, type) {
      var k = kindOf(v);
      if (type === 'number') return k === 'number' || k === 'integer';
      return k === type;
    }
    function equal(a, b) { return JSON.stringify(a) === JSON.stringify(b); }

    // validate checks value against a JSON Schema subset and returns the first
    // problem as a sentence naming where it is, or '' when the value fits. The
    // same function checks a button's call and an agent's, which is the point:
    // a person and an agent are held to one rule. Keywords: type (string or
    // list), properties, required, additionalProperties (boolean), items,
    // enum, const, minimum, maximum, exclusiveMinimum, exclusiveMaximum,
    // minLength, maxLength, pattern, minItems, maxItems. Anything else (title,
    // description, default, format, examples) documents the value and is not
    // checked.
    function validate(schema, value, path, depth) {
      if (!schema || typeof schema !== 'object') return '';
      if (depth > MAX_DEPTH) return path + ' is nested too deeply';
      if (schema.type !== undefined) {
        var types = Array.isArray(schema.type) ? schema.type : [schema.type];
        if (!types.some(function(t) { return isKind(value, t); })) {
          return path + ' must be ' + types.join(' or ') + ', not ' + kindOf(value);
        }
      }
      if (schema.enum !== undefined && !schema.enum.some(function(e) { return equal(e, value); })) {
        return path + ' must be one of ' + JSON.stringify(schema.enum);
      }
      if (schema.const !== undefined && !equal(schema.const, value)) {
        return path + ' must be ' + JSON.stringify(schema.const);
      }
      if (typeof value === 'number') {
        if (!isFinite(value)) return path + ' must be a finite number';
        if (schema.minimum !== undefined && value < schema.minimum) return path + ' must be at least ' + schema.minimum;
        if (schema.maximum !== undefined && value > schema.maximum) return path + ' must be at most ' + schema.maximum;
        if (schema.exclusiveMinimum !== undefined && value <= schema.exclusiveMinimum) return path + ' must be greater than ' + schema.exclusiveMinimum;
        if (schema.exclusiveMaximum !== undefined && value >= schema.exclusiveMaximum) return path + ' must be less than ' + schema.exclusiveMaximum;
      }
      if (typeof value === 'string') {
        if (schema.minLength !== undefined && value.length < schema.minLength) return path + ' must be at least ' + schema.minLength + ' characters';
        if (schema.maxLength !== undefined && value.length > schema.maxLength) return path + ' must be at most ' + schema.maxLength + ' characters';
        if (schema.pattern !== undefined && !(new RegExp(schema.pattern)).test(value)) return path + ' must match ' + schema.pattern;
      }
      if (Array.isArray(value)) {
        if (schema.minItems !== undefined && value.length < schema.minItems) return path + ' must have at least ' + schema.minItems + ' items';
        if (schema.maxItems !== undefined && value.length > schema.maxItems) return path + ' must have at most ' + schema.maxItems + ' items';
        if (schema.items) {
          for (var i = 0; i < value.length; i++) {
            var itemProblem = validate(schema.items, value[i], path + '[' + i + ']', depth + 1);
            if (itemProblem) return itemProblem;
          }
        }
      }
      if (kindOf(value) === 'object') {
        var props = schema.properties || {};
        var required = schema.required || [];
        for (var r = 0; r < required.length; r++) {
          if (!Object.prototype.hasOwnProperty.call(value, required[r])) return path + '.' + required[r] + ' is required';
        }
        var keys = Object.keys(value);
        for (var k = 0; k < keys.length; k++) {
          var key = keys[k];
          if (Object.prototype.hasOwnProperty.call(props, key)) {
            var problem = validate(props[key], value[key], path + '.' + key, depth + 1);
            if (problem) return problem;
          } else if (schema.additionalProperties === false) {
            return path + '.' + key + ' is not a parameter of this action';
          }
        }
      }
      return '';
    }

    // plain copies a value through JSON, so a handler receives the same plain
    // data whether a button or an agent called it, and a definition cannot be
    // changed after the fact through an object the page kept.
    function plain(value, what) {
      var text;
      try { text = JSON.stringify(value); } catch (e) { throw ActionError('invalid_args', what + ' must be JSON data'); }
      if (text === undefined) throw ActionError('invalid_args', what + ' must be JSON data');
      return JSON.parse(text);
    }

    function define(name, spec, handler) {
      if (typeof name !== 'string' || !NAME.test(name)) {
        throw ActionError('invalid_definition', 'Action names are lower_snake_case, starting with a letter, at most 64 characters: ' + String(name));
      }
      if (typeof spec === 'function' && handler === undefined) { handler = spec; spec = {}; }
      spec = spec || {};
      if (typeof handler !== 'function') throw ActionError('invalid_definition', 'Action ' + name + ' needs a handler function');
      if (typeof spec.description !== 'string' || !spec.description.trim()) {
        throw ActionError('invalid_definition', 'Action ' + name + ' needs a description: it is how an agent learns what the action does');
      }
      var params = spec.params === undefined ? { type: 'object', properties: {}, additionalProperties: false } : plain(spec.params, 'params');
      if (kindOf(params) !== 'object' || (params.type !== undefined && params.type !== 'object')) {
        throw ActionError('invalid_definition', 'Action ' + name + ' params must be an object schema');
      }
      if (!registry[name]) order.push(name);
      registry[name] = { name: name, description: spec.description.trim(), params: params, handler: handler };
    }

    function call(name, args) {
      return new Promise(function(resolve, reject) {
        var action = registry[name];
        if (!action) throw ActionError('unknown_action', 'This tool has no action named ' + String(name));
        var input = plain(args === undefined ? {} : args, 'Arguments');
        if (kindOf(input) !== 'object') throw ActionError('invalid_args', 'Arguments must be an object');
        var problem = validate(action.params, input, 'args', 0);
        if (problem) throw ActionError('invalid_args', problem);
        resolve(action.handler(input));
      }).then(nullForUndefined);
    }
    function nullForUndefined(result) { return result === undefined ? null : result; }

    function list() {
      return order.map(function(n) {
        var a = registry[n];
        return { name: a.name, description: a.description, params: plain(a.params, 'params') };
      });
    }

    function snapshot() {
      var out = {};
      var ls = window.localStorage;
      for (var i = 0; i < ls.length; i++) {
        var key = ls.key(i);
        out[key] = ls.getItem(key);
      }
      return out;
    }

    exhibit.actions = Object.freeze({ define: define, call: call, list: list });

    // The runner's way in. run() reports the handler's result and the state
    // it changed, as one JSON string: a key mapped to its new value, or to
    // null when the handler removed it. Only the difference made during the
    // call is reported, so what the page wrote while starting up stays in the
    // throwaway browser that loaded it.
    try {
      Object.defineProperty(window, '__exhibitActions', {
        configurable: false, writable: false, enumerable: false,
        value: Object.freeze({
          list: function() { return JSON.stringify(list()); },
          has: function(name) { return Object.prototype.hasOwnProperty.call(registry, name); },
          run: function(name, argsJSON) {
            var before = snapshot();
            function reportRun(result) {
              var after = snapshot();
              var changes = {};
              Object.keys(after).forEach(function(k) { if (before[k] !== after[k]) changes[k] = after[k]; });
              Object.keys(before).forEach(function(k) {
                if (!Object.prototype.hasOwnProperty.call(after, k)) changes[k] = null;
              });
              try {
                return JSON.stringify({ ok: true, result: result, changes: changes });
              } catch (e) {
                return JSON.stringify({ ok: false, code: 'invalid_result', message: 'The action returned something that is not JSON data' });
              }
            }
            function reportFailure(err) {
              return JSON.stringify({
                ok: false,
                code: (err && err.name === 'ExhibitActionError' && err.code) || 'action_failed',
                message: String((err && err.message) || err)
              });
            }
            return call(name, JSON.parse(argsJSON)).then(reportRun, reportFailure);
          }
        })
      });
    } catch (e) {}
  })();
`

// Tag is Script as a standalone <script> element, for documents with no
// preamble of their own (exports).
const Tag = "<script>" + Script + "</script>"
