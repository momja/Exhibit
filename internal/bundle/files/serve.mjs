#!/usr/bin/env node
// Browser-only Jigsmith bundle runner. Artifact code stays in an opaque frame.
// This file has no dependencies and works with Node 18+, Bun and Deno's Node
// compatibility mode (with --allow-net --allow-read --allow-write --allow-env).
import http from "node:http";
import https from "node:https";
import dns from "node:dns/promises";
import net from "node:net";
import fs from "node:fs";
import path from "node:path";
import crypto from "node:crypto";
import zlib from "node:zlib";
import {fileURLToPath} from "node:url";

const directory = path.dirname(fileURLToPath(import.meta.url));
// As in the Go runner: a variable from before the rename to Jigsmith is read
// when the new one is unset or empty (Exh-i55c).
const setting = name => process.env[`JIGSMITH_${name}`] || process.env[`EXHIBIT_${name}`];
const manifest = JSON.parse(fs.readFileSync(path.join(directory, "jigsmith.json"), "utf8"));
if (manifest.format !== "jigsmith-relay" || manifest.format_version !== 1 || manifest.files?.page !== "index.html" || manifest.files?.state !== "state.json") throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.unsupportedJigsmithRelayBundle"));
function normalizeOrigin(value) {
  if (typeof value !== "string" || value.trim() !== value || /\s/.test(value)) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.invalidAllowlistOrigin"));
  const url = new URL(value);
  if (url.username || url.password || !["https:", "http:"].includes(url.protocol) || !["", "/"].includes(url.pathname) || url.search || url.hash) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.allowlistEntriesMustBeOrigins"));
  url.hostname = url.hostname.toLowerCase().replace(/\.$/, "");
  if (url.protocol === "http:" && !(url.hostname === "localhost" || url.hostname.endsWith(".localhost") || url.hostname === "[::1]" || /^127\./.test(url.hostname))) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.plaintextAllowlistOriginIsNotLoopback"));
  return url.origin;
}
const allowed = new Set((manifest.network_allowlist || []).map(normalizeOrigin));
const requirements = [...(manifest.connections || [])];
for (const requirement of requirements) {
  requirement.origin = normalizeOrigin(requirement.origin);
  if (!allowed.has(requirement.origin) || !["bearer", "basic", "api-key"].includes(requirement.kind)) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.unsupportedLocalConnectionRequirementExportAgain"));
  validateLimits(requirement);
}
for (const origin of allowed) if (origin.startsWith("https:") && !requirements.some(requirement => requirement.origin === origin)) requirements.push({name:origin, origin, kind:"bearer", header:"X-API-Key"});
const page = fs.readFileSync(path.join(directory, "index.html"), "utf8");
const shim = fs.readFileSync(path.join(directory, "shim.js"), "utf8");
const hostScript = fs.readFileSync(path.join(directory, "host.js"), "utf8");
const connectScript = fs.readFileSync(path.join(directory, "connect.js"), "utf8");
const statePath = path.join(directory, "state.json");
let state = Object.assign(Object.create(null), JSON.parse(fs.readFileSync(statePath, "utf8")));
const csrf = crypto.randomBytes(32).toString("base64url");
let framePolicy = crypto.randomBytes(32).toString("base64url");
const connections = new Map();
const cache = new Map();
const connectionLocks = new Map();
const allowedHosts = new Set();
const requestHeaders = new Set(["accept", "accept-language", "content-type", "if-match", "if-none-match", "if-modified-since", "if-unmodified-since", "range", "if-range", "cache-control"]);
const responseHeaders = new Set(["content-type", "content-language", "cache-control", "etag", "last-modified", "expires", "date", "retry-after", "accept-ranges", "content-range", "vary"]);
let active = 0;
// Own agent with an explicit empty proxy environment. Node versions that
// support environment proxies must not inherit the runner's ambient proxy.
const outboundAgent = new https.Agent({keepAlive:true, maxSockets:8, maxFreeSockets:2, timeout:15000, proxyEnv:{}});

function ipv6Number(value) {
  let text = value.toLowerCase().replace(/^\[|\]$/g, "");
  if (text.includes(".")) text = text.replace(/([\d.]+)$/, tail => { const octets = tail.split(".").map(Number); return ((octets[0] << 8) | octets[1]).toString(16) + ":" + ((octets[2] << 8) | octets[3]).toString(16); });
  const halves = text.split("::");
  const left = halves[0] ? halves[0].split(":") : [];
  const right = halves[1] ? halves[1].split(":") : [];
  const groups = halves.length === 2 ? [...left, ...Array(8 - left.length - right.length).fill("0"), ...right] : left;
  if (groups.length !== 8) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.invalidIpv6Address"));
  return groups.reduce((value, group) => (value << 16n) | BigInt(parseInt(group, 16)), 0n);
}
function publicIPv4(value) {
  const octets = typeof value === "number" ? [value >>> 24, (value >>> 16) & 255, (value >>> 8) & 255, value & 255] : value.split(".").map(Number);
  const [a, b, c] = octets;
  return !(a === 0 || a === 10 || a === 127 || a >= 224 || a === 169 && b === 254 || a === 172 && b >= 16 && b <= 31 || a === 192 && b === 168 || a === 100 && b >= 64 && b <= 127 || a === 192 && b === 0 && [0, 2].includes(c) || a === 192 && b === 88 && c === 99 || a === 198 && [18, 19].includes(b) || a === 198 && b === 51 && c === 100 || a === 203 && b === 0 && c === 113);
}
function publicAddress(address) {
  const family = net.isIP(address);
  if (family === 4) return publicIPv4(address);
  if (family !== 6 || address.includes("%")) return false;
  const value = ipv6Number(address);
  if (value >> 32n === 0xffffn) return publicIPv4(Number(value & 0xffffffffn));
  if (value >> 125n !== 1n) return false; // assigned 2000::/3 global unicast
  for (const [prefix, length] of [["2001::", 23], ["2001:db8::", 32], ["2002::", 16], ["3fff::", 20]]) if (value >> BigInt(128 - length) === ipv6Number(prefix) >> BigInt(128 - length)) return false;
  return true;
}
function numericHost(host) { return host.split(".").every(label => /^\d+$/.test(label) || /^0x[0-9a-f]+$/i.test(label)); }
function checkURL(input, origins) {
  if (typeof input !== "string" || input.trim() !== input || /[\r\n\t]/.test(input)) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.invalidRelayUrl"));
  // Check the authority before WHATWG URL canonicalizes legacy numeric IPv4.
  const rawAuthority = /^https:\/\/([^/?#]+)/i.exec(input)?.[1];
  if (!rawAuthority || rawAuthority.includes("@")) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.onlyHttpsUrlsWithoutCredentialsAre"));
  const rawHost = rawAuthority.startsWith("[") ? rawAuthority.slice(1, rawAuthority.indexOf("]")) : rawAuthority.replace(/:\d+$/, "").replace(/\.$/, "").toLowerCase();
  if (!net.isIP(rawHost) && numericHost(rawHost)) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.ambiguousNumericDestinationIsNotAllowed"));
  const url = new URL(input);
  const host = url.hostname.replace(/^\[|\]$/g, "").replace(/\.$/, "").toLowerCase();
  if (url.protocol !== "https:" || url.username || url.password || url.hash || host === "localhost" || host.endsWith(".localhost") || net.isIP(host) && !publicAddress(host)) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.destinationIsNotPubliclyRoutable"));
  if (!origins.has(normalizeOrigin(url.origin))) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.destinationIsNotInThisBundle"));
  return url;
}
function selectedHeaders(headers, allowedNames) {
  const result = Object.create(null);
  const hop = new Set(String(headers.connection || headers.Connection || "").split(",").map(name => name.trim().toLowerCase()));
  for (const [name, value] of Object.entries(headers || {})) if (allowedNames.has(name.toLowerCase()) && !hop.has(name.toLowerCase())) result[name.toLowerCase()] = Array.isArray(value) ? value.join(", ") : String(value);
  return result;
}
async function exchange(url, method, headers, body, signal, authorize) {
  const host = url.hostname.replace(/^\[|\]$/g, "");
  const addresses = net.isIP(host) ? [{address:host, family:net.isIP(host)}] : await new Promise((resolve, reject) => {
    const aborted = () => reject(new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.theRelayTimedOut")));
    if (signal.aborted) { aborted(); return; }
    signal.addEventListener("abort", aborted, {once:true});
    dns.lookup(host, {all:true, verbatim:true}).then(resolve, reject).finally(() => signal.removeEventListener("abort", aborted));
  });
  if (!addresses.length || addresses.some(({address}) => !publicAddress(address))) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.destinationDnsIncludesANonPublic"));
  addresses.sort((left, right) => left.family - right.family);
  const chosen = addresses[0];
  authorize(url, headers); // After all DNS answers pass, immediately before contact.
  return new Promise((resolve, reject) => {
    const request = https.request(url, {method, headers, signal, agent:outboundAgent, family:chosen.family, autoSelectFamily:false, maxHeaderSize:65536,
      // DNS answers were checked once; the socket is pinned to that literal.
      lookup(_hostname, _options, callback) { callback(null, chosen.address, chosen.family); }
    }, response => resolve(response));
    request.on("error", reject);
    if (body.length) request.write(body);
    request.end();
  });
}
async function decodedBody(response) {
  let stream = response;
  const encoding = String(response.headers["content-encoding"] || "").toLowerCase().trim();
  if (encoding === "gzip") stream = response.pipe(zlib.createGunzip());
  else if (encoding === "deflate") stream = response.pipe(zlib.createInflate());
  else if (encoding && encoding !== "identity") { response.destroy(); throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.unsupportedContentEncoding")); }
  response.on("error", error => stream.destroy(error));
  const chunks = []; let length = 0;
  try { for await (const chunk of stream) { length += chunk.length; if (length > 4194304) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.decodedResponseExceedsTheRelayByte")); chunks.push(chunk); } }
  catch (error) { response.destroy(); stream.destroy(); throw error; }
  return Buffer.concat(chunks);
}
async function gate(input, origins = allowed, authorize = () => {}) {
  let url = checkURL(input.url, origins);
  let method = input.method || "GET";
  if (!["GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"].includes(method)) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.unsupportedRelayMethod"));
  if (typeof input.body_base64 !== "string" || !/^(?:[A-Za-z0-9+/]{4})*(?:[A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?$/.test(input.body_base64)) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.invalidRelayBody"));
  let body = Buffer.from(input.body_base64, "base64");
  const inputHeaders = input.headers ?? {};
  if (body.length > 1048576 || typeof inputHeaders !== "object" || Array.isArray(inputHeaders) || Object.keys(inputHeaders).length > 64) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.relayRequestExceedsItsLimit"));
  const baseHeaders = selectedHeaders(inputHeaders, requestHeaders);
  if (Object.entries(baseHeaders).reduce((length, [name, value]) => length + Buffer.byteLength(name) + Buffer.byteLength(value) + 4, 0) > 65536) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.relayHeadersExceedTheirByteLimit"));
  const controller = new AbortController();
  const timeout = setTimeout(() => controller.abort(), 15000);
  timeout.unref?.();
  try {
    for (let hop = 0; ; hop++) {
      url = checkURL(url.href, origins);
      const headers = {...baseHeaders, "user-agent":"Jigsmith-Relay/1", "accept-encoding":"gzip, deflate"};
      const response = await exchange(url, method, headers, body, controller.signal, authorize);
      if ([301, 302, 303, 307, 308].includes(response.statusCode) && response.headers.location) {
        response.destroy();
        if (hop >= 5) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.tooManyRedirects"));
        const location = response.headers.location;
        if (/^https:\/\//i.test(location) || location.startsWith("//")) checkURL(location.startsWith("//") ? "https:" + location : location.split("#")[0], origins);
        const next = new URL(location, url); next.hash = "";
        url = next;
        if (response.statusCode === 303 && method !== "HEAD" || [301, 302].includes(response.statusCode) && method === "POST") { method = "GET"; body = Buffer.alloc(0); delete baseHeaders["content-type"]; }
        continue;
      }
      const noBody = method === "HEAD" || [204, 304].includes(response.statusCode);
      if (noBody) response.resume();
      const data = noBody ? Buffer.alloc(0) : await decodedBody(response);
      return {status:response.statusCode, status_text:http.STATUS_CODES[response.statusCode] || "", headers:selectedHeaders(response.headers, responseHeaders), body_base64:data.toString("base64"), url:url.href};
    }
  } finally { clearTimeout(timeout); }
}

function credentialHeader(header) {
  const name = String(header || "").toLowerCase();
  return /^[a-z0-9-]{1,128}$/.test(name) && !/^(proxy-|sec-|x-forwarded-)/.test(name) && !["cookie", "set-cookie", "host", "origin", "referer", "connection", "content-length", "transfer-encoding", "te", "trailer", "upgrade", "accept-encoding", "user-agent"].includes(name);
}
function safeAccessPath(value) {
  for (let attempt = 0; attempt < 4; attempt++) {
    if (value.includes("\\") || value.split("/").some(part => [".", ".."].includes(part))) return false;
    let decoded;
    try { decoded = decodeURIComponent(value); } catch { return false; }
    if (decoded === value) return true;
    value = decoded;
  }
  return false;
}
function validateLimits(connection) {
  for (const name of ["daily_limit", "cache_minutes"]) if (connection[name] !== undefined && (!Number.isSafeInteger(connection[name]) || connection[name] < 0)) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.enterWholeNonnegativeRequestAndResponse"));
  if ((connection.cache_minutes || 0) > 525600) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.responseReuseCannotExceed525600Minutes"));
}
function prepareConnection(input) {
  const connection = {...input};
  if (connection.access_url) {
    try {
      const value = String(connection.access_url).trim();
      const rawPath = /^https:\/\/[^/?#]+([^?#]*)/.exec(value)?.[1] || "";
      const access = new URL(value);
      if (value.length > 8192 || connection.kind !== "basic" || access.protocol !== "https:" || !access.username || !access.password || access.search || access.hash || !safeAccessPath(rawPath)) throw new Error();
      const origin = normalizeOrigin(access.origin);
      if (connection.origin && connection.origin !== origin) throw new Error();
      connection.origin = origin;
      connection.username = decodeURIComponent(access.username);
      connection.password = decodeURIComponent(access.password);
      connection.base_path = decodeURIComponent(access.pathname).replace(/\/+$/, "");
      delete connection.access_url;
    } catch { throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.enterAnHttpsBasicAccessUrl")); }
  }
  if (connection.origin !== normalizeOrigin(connection.origin) || !connection.origin.startsWith("https:") || !allowed.has(connection.origin)) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.connectionRequiresAnAllowedHttpsOrigin"));
  if (connection.kind === "bearer" && !connection.secret || connection.kind === "api-key" && (!connection.secret || !credentialHeader(connection.header)) || connection.kind === "basic" && (!connection.username || !connection.password || connection.username.includes(":")) || !["bearer", "api-key", "basic"].includes(connection.kind)) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.enterTheRequiredCredentialsForA"));
  if (/[\r\n]/.test((connection.secret || "") + (connection.username || "") + (connection.password || ""))) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.credentialsCannotContainLineBreaks"));
  validateLimits(connection);
  delete connection.data_origins; // Ignored legacy metadata, never a credential scope.
  return connection;
}
function scrubResponse(connection, response) {
  const values = [connection.secret,connection.username,connection.password];
  if (connection.username || connection.password) values.push(connection.username + ":" + connection.password, Buffer.from(connection.username + ":" + connection.password).toString("base64"));
  values.sort((left, right) => (right || "").length - (left || "").length);
  const scrub = buffer => {
    let data = buffer.toString("latin1");
    for (const value of values) if (value) for (const variation of [value, encodeURIComponent(value), new URLSearchParams({value}).toString().slice(6), JSON.stringify(value).slice(1,-1)]) data = data.split(Buffer.from(variation).toString("latin1")).join(Buffer.byteLength(variation) < 21 ? "*" : "[credential redacted]");
    if (connection.base_path) {
      const escapedPath = connection.base_path.split("/").map(encodeURIComponent).join("/");
      for (const value of [connection.base_path,escapedPath,encodeURIComponent(connection.base_path),new URLSearchParams({value:connection.base_path}).toString().slice(6)]) {
        const jsonValue = JSON.stringify(value).slice(1,-1).replace(/[<>&]/g, char => "\\u" + char.charCodeAt(0).toString(16).padStart(4,"0"));
        for (const variation of [value,jsonValue,value.replaceAll("/","\\/"),jsonValue.replaceAll("/","\\/")]) data = data.split(Buffer.from(variation).toString("latin1")).join("");
      }
    }
    return Buffer.from(data,"latin1");
  };
  response.body_base64 = scrub(Buffer.from(response.body_base64,"base64")).toString("base64");
  response.url = scrub(Buffer.from(response.url)).toString();
  for (const [name,value] of Object.entries(response.headers)) response.headers[name] = scrub(Buffer.from(value)).toString();
}
function clearConnectionCache(origin) {
  for (const [key,saved] of cache) if (saved.origin === origin) cache.delete(key);
}
for (const input of JSON.parse(setting("CONNECTIONS") || "[]")) { const connection = prepareConnection(input); connections.set(connection.origin, connection); }

const escape = value => String(value ?? "").replace(/[&<>"']/g, char => ({"&":"&amp;", "<":"&lt;", ">":"&gt;", '"':"&quot;", "'":"&#39;"}[char]));
const json = value => JSON.stringify(value).replace(/</g, "\\u003c").replace(/>/g, "\\u003e").replace(/&/g, "\\u0026");
// Jigsmith's own chrome — the toolbar and the Connections form — wears the look
// the export resolved. The neutral tokens keep an unexported copy of this file
// legible; themeCSS is the one build-time placeholder, replaced at ZIP creation
// with that look's canonical CSS as a single JSON string. It comes last because
// the placeholder is only dropped by CSS parsing when it trails the stylesheet.
// The artifact frame keeps a plain white backing: a document that predates the
// design system was authored against a light ground, so the frame is not themed.
const neutralTokens = "@layer jigsmith-ui{:where(.jigsmith-ui-v1){--ex-surface:#f6f7f8;--ex-surface-2:#ffffff;--ex-ink:#172126;--ex-muted:#5c676c;--ex-accent:#146350;--ex-on-accent:#ffffff;--ex-border:#dce0e1;--ex-focus:#146350}}";
const themeCSS = "__JIGSMITH_THEME_CSS__";
const hostStyle = neutralTokens + ":where(.jigsmith-ui-v1){color-scheme:light dark}html,body{height:100%;margin:0;font:15px system-ui;background:var(--ex-surface);color:var(--ex-ink)}body{display:flex;flex-direction:column}header{display:flex;align-items:center;gap:20px;padding:12px 20px;border-bottom:1px solid var(--ex-border)}header strong{flex:1}a{color:var(--ex-accent)}a:focus-visible{outline:2px solid var(--ex-focus);outline-offset:2px}iframe{border:0;width:100%;flex:1;background:white}.label{font-size:12px;color:var(--ex-muted)}" + themeCSS;
const connectStyle = neutralTokens + ":where(.jigsmith-ui-v1){color-scheme:light dark}body{margin:40px auto;padding:0 20px;max-width:720px;font:16px/1.5 system-ui;color:var(--ex-ink);background:var(--ex-surface)}a{color:var(--ex-accent)}a:focus-visible,button:focus-visible,input:focus-visible,select:focus-visible{outline:2px solid var(--ex-focus);outline-offset:2px}form{padding:24px;background:var(--ex-surface-2);border:1px solid var(--ex-border);border-radius:12px;margin:20px 0}label{display:block;margin:14px 0}input,select,button{font:inherit;padding:9px;border:1px solid var(--ex-border);border-radius:6px;max-width:100%;box-sizing:border-box}input,select{color:var(--ex-ink);background:var(--ex-surface-2)}input{display:block;width:100%}button{cursor:pointer;background:var(--ex-accent);color:var(--ex-on-accent);margin-right:8px}code{overflow-wrap:anywhere}.muted,small{font-size:14px;color:var(--ex-muted)}h2{font-size:19px;margin:0}.message{padding:12px;background:var(--ex-surface-2);border:1px solid var(--ex-border);border-radius:8px}" + themeCSS;
function connectPage(message = "") {
  const forms = requirements.map((requirement, index) => {
    const connection = connections.get(requirement.origin);
    const kind = connection?.kind || requirement.kind;
    return `<form method="post" action="/__jigsmith/connect" autocomplete="off" data-connection-form><input type="hidden" name="csrf" value="${csrf}"><input type="hidden" name="index" value="${index}"><h2>${escape(requirement.name)}</h2><code>${escape(requirement.origin)}</code><p class="muted">${escape(connection ? __JIGSMITH_MESSAGE__("runtime.bundle.connectedLocally") : __JIGSMITH_MESSAGE__("runtime.bundle.noLocalCredentials"))}</p><label>${escape(__JIGSMITH_MESSAGE__("runtime.bundle.connectionKind"))}<select name="kind">${[["bearer",__JIGSMITH_MESSAGE__("runtime.bundle.bearerToken")],["api-key",__JIGSMITH_MESSAGE__("runtime.bundle.apiKeyHeader")],["basic",__JIGSMITH_MESSAGE__("runtime.bundle.basicAuthentication")]].map(([value, name]) => `<option value="${value}" ${kind === value ? "selected" : ""}>${escape(name)}</option>`).join("")}</select></label><div data-kinds="bearer api-key"><label>${escape(__JIGSMITH_MESSAGE__("runtime.bundle.apiKeyOrBearer"))}<input type="password" name="secret" autocomplete="new-password"></label></div><div data-kinds="api-key"><label>${escape(__JIGSMITH_MESSAGE__("runtime.bundle.apiKeyHeader"))}<input name="header" value="${escape(requirement.header || "X-API-Key")}"></label></div><div data-kinds="basic"><label>${escape(__JIGSMITH_MESSAGE__("runtime.bundle.basicAccessUrl"))}<input type="password" name="access_url" autocomplete="new-password" placeholder="https://user:password@api.example/private-base"></label><p class="muted">${escape(__JIGSMITH_MESSAGE__("runtime.bundle.basicCredentialsHint"))}</p><label>${escape(__JIGSMITH_MESSAGE__("runtime.bundle.basicUsername"))}<input name="username" autocomplete="off"></label><label>${escape(__JIGSMITH_MESSAGE__("runtime.bundle.basicPassword"))}<input type="password" name="password" autocomplete="new-password"></label></div><label>${escape(__JIGSMITH_MESSAGE__("runtime.bundle.dailyLimit"))}<input type="number" name="daily_limit" min="0" step="1" value="${escape((connection?.daily_limit ?? requirement.daily_limit) || "")}"></label><label>${escape(__JIGSMITH_MESSAGE__("runtime.bundle.cacheMinutes"))}<input type="number" name="cache_minutes" min="0" max="525600" step="1" value="${escape((connection?.cache_minutes ?? requirement.cache_minutes) || "")}"></label><small>${escape(__JIGSMITH_MESSAGE__("runtime.bundle.connectionHelp"))}</small><p><button name="action" value="connect">${escape(__JIGSMITH_MESSAGE__("runtime.bundle.connect"))}</button>${connection ? `<button name="action" value="disconnect">${escape(__JIGSMITH_MESSAGE__("runtime.bundle.disconnect"))}</button>` : ""}</p></form>`;
  }).join("");
  return `<!doctype html><html lang="__JIGSMITH_LANG__" class="jigsmith-ui-v1"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>${escape(__JIGSMITH_MESSAGE__("runtime.bundle.pageTitle").replaceAll("{title}", () => manifest.title))}</title><style>${connectStyle}</style></head><body><a href="/">${escape(__JIGSMITH_MESSAGE__("runtime.bundle.back"))}</a><h1>${escape(__JIGSMITH_MESSAGE__("runtime.bundle.localConnections"))}</h1><p>${escape(__JIGSMITH_MESSAGE__("runtime.bundle.connectIntro").replaceAll("{title}", () => manifest.title))}</p><p class="muted">${escape(__JIGSMITH_MESSAGE__("runtime.bundle.allowedOrigins").replaceAll("{origins}", () => new Intl.ListFormat("__JIGSMITH_LANG__", { type: "unit" }).format([...allowed])))}</p>${message ? `<p class="message" role="status">${escape(message)}</p>` : ""}${forms || `<p>${escape(__JIGSMITH_MESSAGE__("runtime.bundle.noOrigins"))}</p>`}<script type="module">${connectScript}</script></body></html>`;
}

function send(response, status, body, type = "application/json") { response.writeHead(status, {"Content-Type":type}); response.end(body); }
function error(response, status, message) { send(response, status, JSON.stringify({error:message})); }
async function readBody(request) {
  const chunks = []; let length = 0;
  for await (const chunk of request) { length += chunk.length; if (length > 2097152) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.requestExceedsLocalRunnerByteLimit")); chunks.push(chunk); }
  return Buffer.concat(chunks);
}
function authorized(request, form) {
  if (request.headers.origin !== `http://${request.headers.host}`) return false;
  const token = request.headers["x-jigsmith-csrf"] || form?.get("csrf") || "";
  const actual = Buffer.from(String(token)); const expected = Buffer.from(csrf);
  return actual.length === expected.length && crypto.timingSafeEqual(actual, expected);
}
function persist(operation) {
  const next = Object.assign(Object.create(null), state);
  if (operation.op === "set" && typeof operation.key === "string" && typeof operation.value === "string") next[operation.key] = operation.value;
  else if (operation.op === "delete" && typeof operation.key === "string") delete next[operation.key];
  else if (operation.op === "clear") for (const key of Object.keys(next)) delete next[key];
  else throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.unknownSavedDataOperation"));
  const data = JSON.stringify(next);
  if (Buffer.byteLength(data) > 8388608 || Object.keys(next).length > 10000) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.savedDataExceedsLocalLimit"));
  fs.writeFileSync(statePath + ".tmp", data, {mode:0o600});
  fs.renameSync(statePath + ".tmp", statePath);
  state = next;
}
async function relay(input) {
  const checkPolicy = () => { if (input.policy !== framePolicy) { const failure = new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.connectionsChangedReloadingTheApp")); failure.reload = true; throw failure; } };
  checkPolicy();
  const origin = normalizeOrigin(checkURL(input.url, allowed).origin);
  const previous = connectionLocks.get(origin) || Promise.resolve();
  let release;
  const lock = new Promise(resolve => { release = resolve; });
  connectionLocks.set(origin, lock);
  await previous;
  try {
    checkPolicy();
    const permitted = allowed;
    const original = checkURL(input.url, permitted);
    const connection = connections.get(origin);
    if ((manifest.connections || []).some(requirement => requirement.origin === origin) && !connection) { const failure = new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.connectThisAppLocallyUsingConnections")); failure.status = 409; throw failure; }
    const method = input.method || "GET";
    const selected = selectedHeaders(input.headers || {}, requestHeaders);
    const key = method + " " + input.url + " " + JSON.stringify(Object.entries(selected).sort());
    const cacheable = connection?.cache_minutes > 0 && ["GET", "HEAD"].includes(method) && !input.body_base64 && !["range","if-range","if-match","if-none-match","if-modified-since","if-unmodified-since"].some(name => selected[name]) && !/no-/i.test(selected["cache-control"] || "");
    if (cacheable) { const saved = cache.get(key); if (saved && saved.expires > Date.now()) return saved.response; }
    const publicURL = input.url;
    if (connection?.base_path) {
      const rawPath = /^https:\/\/[^/?#]+([^?#]*)/.exec(input.url)?.[1] || "";
      if (!safeAccessPath(rawPath)) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.invalidPathForThisConnection"));
      original.pathname = connection.base_path + "/" + original.pathname.replace(/^\/+/, "");
      input = {...input, url:original.href};
    }
    const response = await gate(input, permitted, (url, headers) => {
      checkPolicy();
      const hopOrigin = normalizeOrigin(url.origin);
      if (!permitted.has(hopOrigin)) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.destinationIsNotApprovedForThis"));
      if (!connection) return;
      if (hopOrigin !== origin) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.connectorRedirectsMustStayAtTheir"));
      const hopPath = decodeURIComponent(url.pathname);
      if (connection.base_path && (!safeAccessPath(hopPath) || hopPath !== connection.base_path && !hopPath.startsWith(connection.base_path + "/"))) throw new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.redirectLeavesTheConnectionSPrivate"));
      const day = new Date().toISOString().slice(0, 10);
      if (connection.day !== day) { connection.day = day; connection.calls = 0; }
      if (connection.daily_limit && connection.calls >= connection.daily_limit) { const failure = new Error(__JIGSMITH_MESSAGE__("runtime.bundle.serve.thisConnectionSDailyRequestLimit")); failure.status = 429; throw failure; }
      connection.calls++;
      if (connection.kind === "bearer") headers.authorization = "Bearer " + connection.secret;
      else if (connection.kind === "basic") headers.authorization = "Basic " + Buffer.from(connection.username + ":" + connection.password).toString("base64");
      else if (connection.kind === "api-key") headers[connection.header.toLowerCase()] = connection.secret;
    });
    checkPolicy();
    if (connection?.base_path) response.url = publicURL;
    if (connection) scrubResponse(connection,response);
    if (cacheable && response.status >= 200 && response.status < 300 && response.status !== 206 && !response.headers.vary?.includes("*") && !/no-store/i.test(response.headers["cache-control"] || "")) {
      for (const [key,saved] of cache) if (saved.expires <= Date.now() || cache.size >= 128) cache.delete(key);
      cache.set(key, {response, expires:Date.now() + connection.cache_minutes * 60000, origin});
    }
    return response;
  } finally { release(); if (connectionLocks.get(origin) === lock) connectionLocks.delete(origin); }
}

const server = http.createServer(async (request, response) => {
  response.setHeader("Cache-Control", "no-store");
  response.setHeader("X-Content-Type-Options", "nosniff");
  response.setHeader("Referrer-Policy", "no-referrer");
  if (!allowedHosts.has(String(request.headers.host || "").toLowerCase())) { error(response, 403, __JIGSMITH_MESSAGE__("runtime.bundle.serve.unrecognizedLocalRunnerHost")); return; }
  try {
    const url = new URL(request.url, `http://${request.headers.host}`);
    let body, form;
    if (request.method === "POST") {
      body = await readBody(request);
      if (String(request.headers["content-type"] || "").startsWith("application/x-www-form-urlencoded")) form = new URLSearchParams(body.toString("utf8"));
      if (!authorized(request, form)) { error(response, 403, __JIGSMITH_MESSAGE__("runtime.bundle.serve.localRequestFailedItsOriginOr")); return; }
    }
    if (request.method === "GET" && ["/", "/index.html"].includes(url.pathname)) {
      response.setHeader("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; frame-src 'self'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'");
      send(response, 200, `<!doctype html><html lang="__JIGSMITH_LANG__" class="jigsmith-ui-v1"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>${escape(manifest.title)}</title><style>${hostStyle}</style></head><body><header><strong>${escape(manifest.title)}</strong><span class="label">${escape(__JIGSMITH_MESSAGE__("runtime.bundle.runnerLabel"))}</span><a href="/__jigsmith/connect" target="_blank" rel="noopener">${escape(__JIGSMITH_MESSAGE__("runtime.bundle.openConnections"))}</a></header><iframe id="jigsmith-app" title="${escape(manifest.title)}" sandbox="allow-scripts" src="/__jigsmith/render"></iframe><script type="module">${hostScript.replaceAll("__JIGSMITH_CSRF__", json(csrf))}</script></body></html>`, "text/html; charset=utf-8");
    } else if (request.method === "GET" && url.pathname === "/__jigsmith/render") {
      const origins = [...allowed].join(" ");
      response.setHeader("Content-Security-Policy", `sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline' 'unsafe-eval' blob: data: ${origins}; style-src 'unsafe-inline' ${origins}; img-src data: blob: ${origins}; font-src data: ${origins}; media-src data: blob: ${origins}; connect-src 'none'; worker-src blob: data:; frame-src 'none'; form-action 'none'; base-uri 'none'; frame-ancestors 'self'`);
      const script = "<script>" + shim.replaceAll("__JIGSMITH_STATE_JSON__", json(JSON.stringify(state))).replaceAll("__JIGSMITH_POLICY__", json(framePolicy)) + "</script>";
      const head = /<head(?:\s[^>]*)?>/i.exec(page);
      send(response, 200, head ? page.slice(0, head.index + head[0].length) + script + page.slice(head.index + head[0].length) : script + page, "text/html; charset=utf-8");
    } else if (request.method === "GET" && url.pathname === "/__jigsmith/connect") {
      response.setHeader("Referrer-Policy", "same-origin");
      response.setHeader("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'");
      send(response, 200, connectPage(), "text/html; charset=utf-8");
    } else if (request.method === "GET" && url.pathname === "/__jigsmith/connections") {
      const list = requirements.filter(requirement => connections.has(requirement.origin)).map(requirement => { const connection = connections.get(requirement.origin); return {name:requirement.name,provider:connection.kind,kind:"native",origins:[connection.origin]}; });
      send(response, 200, JSON.stringify(list));
    } else if (request.method === "POST" && url.pathname === "/__jigsmith/connect" && form) {
      const index = Number(form.get("index"));
      if (!Number.isInteger(index) || index < 0 || index >= requirements.length) { error(response, 400, __JIGSMITH_MESSAGE__("runtime.bundle.serve.unknownLocalConnection")); return; }
      const requirement = requirements[index];
      let message = __JIGSMITH_MESSAGE__("runtime.bundle.connectionRemovedFromThisRunner");
      try {
        if (form.get("action") === "disconnect") connections.delete(requirement.origin);
        else {
          const limit = name => { const value = (form.get(name) || "").trim(); return value ? Number(value) : 0; };
          const connection = prepareConnection({origin:requirement.origin, kind:form.get("kind"), header:form.get("header"), secret:form.get("secret"), username:form.get("username"), password:form.get("password"), access_url:form.get("access_url"), daily_limit:limit("daily_limit"), cache_minutes:limit("cache_minutes")});
          connections.set(requirement.origin, connection);
          message = __JIGSMITH_MESSAGE__("runtime.bundle.connectedLocallyCredentialsRemainInThe");
        }
        clearConnectionCache(requirement.origin);
        framePolicy = crypto.randomBytes(32).toString("base64url");
      } catch (failure) { message = failure.message; }
      response.setHeader("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'");
      response.setHeader("Referrer-Policy", "same-origin");
      send(response, 200, connectPage(message), "text/html; charset=utf-8");
    } else if (request.method === "POST" && url.pathname === "/__jigsmith/state") {
      persist(JSON.parse(body)); response.writeHead(204); response.end();
    } else if (request.method === "POST" && url.pathname === "/__jigsmith/relay") {
      if (active >= 8) { error(response, 429, __JIGSMITH_MESSAGE__("runtime.bundle.serve.theLocalRelayIsBusyTry")); return; }
      active++;
      try { send(response, 200, JSON.stringify(await relay(JSON.parse(body)))); }
      finally { active--; }
    } else error(response, 404, __JIGSMITH_MESSAGE__("runtime.bundle.serve.notFound"));
  } catch (failure) { if (!response.headersSent) { if (failure.reload) send(response, 409, JSON.stringify({error:failure.message,reload:true})); else error(response, failure.status || 502, failure.status ? failure.message : __JIGSMITH_MESSAGE__("runtime.bundle.theLocalRunnerRefusedOrCould")); } else response.destroy(); }
});
server.requestTimeout = 20000;
server.headersTimeout = 10000;
const port = Number(process.env.PORT || 8787);
const host = process.env.HOST || "127.0.0.1";
server.listen(port, host, () => {
  const boundPort = server.address().port;
  const displayHost = host.includes(":") ? `[${host}]` : host;
  allowedHosts.add(`${displayHost}:${boundPort}`.toLowerCase());
  if (["127.0.0.1", "::1", "0.0.0.0", "::"].includes(host)) for (const alias of ["127.0.0.1", "localhost", "[::1]"]) allowedHosts.add(`${alias}:${boundPort}`);
  const publicHost = setting("PUBLIC_HOST");
  if (publicHost) allowedHosts.add(publicHost.toLowerCase());
  const url = `http://${host === "127.0.0.1" ? "localhost" : displayHost}:${boundPort}/`;
  console.log(__JIGSMITH_MESSAGE__("runtime.bundle.runnerStarted").replace(/\{(title|url)\}/g, (_, name) => name === "title" ? JSON.stringify(manifest.title) : url));
});
