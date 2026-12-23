// Runs before the artifact's own scripts. Keep a small local window of
// failures, never the exception, its message, a stack, a URL or a DOM node.
(() => {
  if (window.parent === window) return;
  const config = __EXHIBIT_DIAGNOSTICS__;
  if (!config.channel) return;
  const events = [];
  let droppedAt = 0;
  const origin = performance.timeOrigin;
  const now = performance.now.bind(performance);
  const errors = new Map([Error, TypeError, SyntaxError, ReferenceError, RangeError,
    URIError, EvalError, AggregateError, DOMException].map(type => [type.prototype, type.name]));
  function errorName(value) {
    // A rejection need not be an Error. Never stringify it or call a getter.
    try { return errors.get(Object.getPrototypeOf(value)) || 'unknown'; }
    catch { return 'unknown'; }
  }
  function record(kind, detail, file, line, column) {
    const entry = { kind, detail, at: Math.floor(origin + now()) };
    if (file === document.URL && line > config.offset) {
      entry.line = line - config.offset;
      entry.column = column;
    }
    if (events.length === 20) droppedAt = events.shift().at;
    events.push(entry);
  }
  window.addEventListener('error', event => {
    if (!event.isTrusted) return;
    if (event instanceof ErrorEvent) {
      record('error', errorName(event.error), event.filename, event.lineno, event.colno);
    } else if (event.target instanceof Element) {
      const tag = event.target.localName;
      record('resource', ['script', 'link', 'img', 'audio', 'video', 'source', 'track', 'iframe'].includes(tag) ? tag : 'other');
    }
  }, true);
  window.addEventListener('unhandledrejection', event => {
    if (event.isTrusted) record('unhandledrejection', errorName(event.reason));
  });
  document.addEventListener('securitypolicyviolation', event => {
    if (event.isTrusted) record('policy', event.effectiveDirective, event.sourceFile, event.lineNumber, event.columnNumber);
  });
  window.addEventListener('message', event => {
    if (event.source !== window.parent || event.origin !== config.origin ||
        event.data?.__avDiagnostics !== true || event.data.artifactId !== config.id || event.ports.length !== 1) return;
    const [port] = event.ports;
    port.postMessage({ channel: config.channel, version: config.version, events, droppedAt });
    port.close();
  });
})();
