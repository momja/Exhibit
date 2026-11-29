import { connectInferenceHost } from './inference-host.js';
import { networkPrompt } from './network-prompt.js';
import { apiFetch, apiEventSource } from './api-module.js';
import { createSessionPreparation, createTypingPreparation } from './session-preparation.js';

/* Agent chat surface script (Exh-jlbt). Served from the app origin at
 * /assets/gallery/agent.js. The page's inline bootstrap <script> defines the
 * per-request globals this file reads (and reassigns) before it loads:
 *   TOKEN / READ_ONLY - this visitor's API credential, decided server-side
 *                   per request (av-5imk); spent via api.js's apiFetch
 *   BYOK          - whether this instance asks owners for their own key, or
 *                   supplies one (av-siqf); false means never ask the key route
 *   artifact      - {id,title} when opened in modify mode, else null (mutable)
 *
 * The preview pane's markup (title, links, iframe) is not built here: it is a
 * server-rendered fragment htmx swaps in after every agent save (av-6m3e), so
 * the render-origin URLs are composed server-side.
 */
const chatEl = document.getElementById('pane-chat');
let sessionId = null;
// An Activity link observes a session owned by another open agent panel.
// Closing this observer must not terminate that panel's running work.
let observingSession = false;
let observedSessionId = chatEl.dataset?.agentLiveSession || null;
let eventSource = null;
let streaming = false;
const pendingQuestions = new Set();
let sendingQuestionMessage = false;
let keyConfigured = false;
let pendingSnippets = [];   // [{image:{data,mimeType}, descriptor, thumbUrl}]
let snippetMode = false;

const messagesEl = document.getElementById('messages');
const inputEl = document.getElementById('input');

// The preview pane is a server-rendered fragment htmx swaps in after every
// agent save (av-6m3e), so #pv-frame is a *new element* each time — a cached
// reference would go stale on the first swap and silently break the state
// bridge and snippet mode. Always look it up on use.
function previewFrame() { return document.getElementById('pv-frame'); }

function el(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}
// The thinking spinner is Phosphor's circle-notch drawn as a path rather than
// the webfont glyph (av-c7hu). Browsers snap a glyph's baseline to whole device
// pixels, which left the ring up to 0.2px off the box center it rotates about,
// so it wobbled as it turned. A path is never snapped: its ring is centered in
// the viewBox, so the box center is the ring's center at any pixel ratio.
const CIRCLE_NOTCH_PATH = 'M232,128a104,104,0,0,1-208,0c0-41,23.81-78.36,60.66-95.27a8,8,0,0,1,6.68,14.54C60.15,61.59,40,93.27,40,128a88,88,0,0,0,176,0c0-34.73-20.15-66.41-51.34-80.73a8,8,0,0,1,6.68-14.54C208.19,49.64,232,87,232,128Z';
function spinnerIcon() {
  const ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg');
  svg.setAttribute('class', 'thinking-spinner');
  svg.setAttribute('viewBox', '0 0 256 256');
  svg.setAttribute('aria-hidden', 'true');
  const path = document.createElementNS(ns, 'path');
  path.setAttribute('fill', 'currentColor');
  path.setAttribute('d', CIRCLE_NOTCH_PATH);
  svg.appendChild(path);
  return svg;
}
function addMsg(cls, text) {
  // The server owns the message shell and action markup. Streaming text is
  // browser-local state until the first server-rendered Markdown snapshot.
  const message = cls === 'assistant'
    ? document.getElementById('agent-message-template').content.firstElementChild.cloneNode(true)
    : el('div', 'msg ' + cls);
  const m = cls === 'assistant' ? message.querySelector('[data-message-content]') : message;
  m.textContent = text;
  messagesEl.appendChild(message);
  messagesEl.scrollTop = messagesEl.scrollHeight;
  return m;
}

// --- Key status ----------------------------------------------------------
// Setup itself is in Settings → Agent (Exh-mwgn); this page only needs to know
// whether a key exists, so that Send can point at Settings instead of dialling
// a provider that has no credential.
//
// All of it is BYOK-only (av-siqf). In platform mode the instance supplies the
// credential and the key route does not exist, so nothing is asked: a key is
// configured as far as this page is concerned, and boot must not stop at a
// question nobody here can answer.
const KEY_SETTINGS_URL = '/settings#agent';

// What the key route last said about the stored settings, as one comparable
// string. The page can be open while its owner is in Settings — in this tab
// (the missing-key link, then Back) or in another one — so a re-check has to
// tell "still what I already knew" from "someone changed this behind me".
let keyStatusSignature = null;

function keyStatusSignatureOf(saved) {
  if (!BYOK) return 'platform';
  return JSON.stringify([!!saved.configured, saved.provider || '',
    saved.model || '', saved.thinking_level || '', saved.key_hint || '']);
}

// Reads the key route and reports whether there is a usable key. Called at boot
// and again whenever the page may have missed a change: coming back from
// Settings (pageshow, cached or reloaded) and the tab becoming visible again.
async function refreshKeyStatus() {
  let saved = {configured: true};
  if (BYOK) {
    try {
      const response = await apiFetch('/api/agent/key');
      // A refused check (an expired session cookie on a tab coming back, a
      // server error) says nothing about the key: keep what the page knew.
      if (!response.ok) return keyConfigured;
      saved = await response.json().catch(() => ({}));
    } catch {
      // Offline. What this page last knew still stands, and Send will retry.
      return keyConfigured;
    }
  }
  keyConfigured = !!saved.configured;
  const signature = keyStatusSignatureOf(saved);
  const changed = keyStatusSignature !== null && signature !== keyStatusSignature;
  keyStatusSignature = signature;
  if (changed) keyStatusChanged();
  return keyConfigured;
}

// A key, provider, model or thinking level that changed while this page was
// open belongs to the conversations started from now on: the session already on
// screen was started with the old settings and stays as it is. A session that
// is only *prepared* is a different matter — nothing has been said in it, and it
// carries the settings that no longer apply — so it is discarded and the next
// Send prepares one under the new settings.
function keyStatusChanged() {
  if (sessionId || observedSessionId) {
    // A removed key stops the agent here too (Send checks it), so say that
    // rather than promising the change only reaches new conversations.
    if (!keyConfigured) promptKeySetup('Your API key was removed.');
    else addMsg('sys', 'Your agent settings changed. They apply to new conversations.');
    return;
  }
  invalidatePreparation();
}

// The missing-key state: a chat message with the way to fix it. It is a
// message rather than a dialog because the dialog it replaced was the setup
// surface, and that now lives on another page — so what is left here is the
// sentence saying where it went and a link to it.
function promptKeySetup(reason = 'The agent needs your own API key.') {
  const message = addMsg('sys', reason + ' ');
  const link = el('a', null, 'Set it up in Settings');
  link.href = KEY_SETTINGS_URL;
  message.appendChild(link);
  message.appendChild(el('span', null, '.'));
  return message;
}

// --- Session + SSE --------------------------------------------------------
let lifecycle = 0;
let switchingConversation = null;
let sending = null;
let leaving = false;
const preparation = createSessionPreparation({
  async start() {
    if (observedSessionId) {
      const id = observedSessionId;
      const response = await apiFetch('/api/agent/sessions/' + encodeURIComponent(id) + '/ticket', {method: 'POST'});
      if (!response.ok) throw new Error('Could not connect to this agent. Try again, or return to Activity and refresh.');
      const data = await response.json();
      return {id, sse_ticket: data.sse_ticket, observed: true};
    }
    const body = artifact ? {artifact_id: artifact.id} : {};
    const r = await apiFetch('/api/agent/sessions', {method: 'POST', body: JSON.stringify(body)});
    const d = await r.json().catch(() => ({}));
    if (!r.ok) {
      const error = new Error(d.error || 'Could not start an agent session.');
      error.status = r.status;
      throw error;
    }
    return d;
  },
  close(session) {
    if (session.observed) return;
    apiFetch('/api/agent/sessions/' + encodeURIComponent(session.id),
      {method: 'DELETE', keepalive: leaving}).catch(() => {});
  }
});
const typingPreparation = createTypingPreparation({
  prepare: preparation.prepare,
  ready: () => keyConfigured && !sessionId && !observedSessionId && !sending && !switchingConversation && !leaving
    && !document.getElementById('pane-chat').classList.contains('history-open')
});
function invalidatePreparation() {
  lifecycle++;
  sending = null;
  typingPreparation.reset();
  preparation.discard();
  if (switchingConversation) cancelHistoryContinuation(switchingConversation);
}
function setSession(id) {
  if (id === sessionId) return;
  const previousSessionId = sessionId;
  sessionId = id;
  pendingQuestions.clear();
  document.dispatchEvent(new CustomEvent('exhibit:agent-session-changed', {detail: {sessionId: id, previousSessionId}}));
  updateComposer();
}

function resetSession({keepObservedSession = false} = {}) {
  invalidatePreparation();
  closeEvents();
  if (sessionId && !observingSession) { apiFetch('/api/agent/sessions/' + sessionId, {method:'DELETE', keepalive: leaving}).catch(()=>{}); }
  if (!keepObservedSession) observedSessionId = null;
  observingSession = false;
  setSession(null);
  setStreaming(false);
}
window.addEventListener('pagehide', () => { leaving = true; resetSession({keepObservedSession: true}); });
window.addEventListener('pageshow', async (event) => {
  leaving = false;
  // A page restored from the back/forward cache, or reloaded after a trip to
  // Settings, may have been away while the key was added.
  await refreshKeyStatus();
  if (event.persisted && observedSessionId) return ensureSession();
});
// The same trip in another tab: Settings is a different page, so nothing this
// one is looking at changes until it looks again.
document.addEventListener('visibilitychange', () => {
  if (document.visibilityState === 'visible') refreshKeyStatus();
});

async function ensureSession() {
  if (leaving) return false;
  if (sessionId) return true;
  const current = lifecycle;
  try {
    const d = await preparation.claim();
    if (!d || current !== lifecycle) return false;
    preparation.release();
    // Boot and Send may both be waiting for the same Activity connection.
    if (sessionId === d.id) return true;
    observingSession = !!d.observed;
    setSession(d.id);
    connectEvents(d.sse_ticket);
    return true;
  } catch (error) {
    if (current !== lifecycle) return false;
    // 412 is the server saying there is no usable key: the fix is in Settings,
    // so that is the whole message. Anything else is the session's own failure.
    if (error.status === 412) promptKeySetup();
    else addMsg('err', error.message);
    return false;
  }
}

// api.js credentials the stream: a single-use, seconds-lived, session-bound
// ticket on a single-user instance — never the service token, which a URL would
// leak into request logs, proxy logs, and history (av-rgp1) — and nothing at all
// when a session cookie authenticates it.
//
// Because a ticket is spent on connect, EventSource's own automatic retry
// cannot reconnect us: it would replay a URL whose ticket is already gone. So
// we drive reconnection ourselves, minting a ticket per attempt. The session's
// backlog replay makes that lossless.
const EVENTS_RETRY_MS = 1000;
const EVENTS_RETRY_MAX_MS = 15000;
const TICKET_REFRESH_TIMEOUT_MS = 10000;
let eventsRetryMs = EVENTS_RETRY_MS;
let eventsRetryTimer = null;
let ticketRefreshController = null;

function closeEvents() {
  if (eventsRetryTimer) { clearTimeout(eventsRetryTimer); eventsRetryTimer = null; }
  if (ticketRefreshController) { ticketRefreshController.abort(); ticketRefreshController = null; }
  if (eventSource) { eventSource.close(); eventSource = null; }
}

function connectEvents(ticket) {
  if (observingSession) {
    // Each subscription replays the backlog. Rebuild the observed transcript
    // from that stream, including after a cached page or lost connection returns.
    messagesEl.replaceChildren();
    curAssistantEl = null;
    thinkingEl = null;
    toolChips = {};
    setStreaming(false);
  }
  const watching = sessionId;
  const source = apiEventSource(
    '/api/agent/sessions/' + encodeURIComponent(watching) + '/events', ticket);
  eventSource = source;
  const current = () => eventSource === source && sessionId === watching;
  source.onopen = () => { if (current()) eventsRetryMs = EVENTS_RETRY_MS; };
  source.onmessage = (e) => {
    if (!current()) return;
    let ev;
    try { ev = JSON.parse(e.data); } catch { return; }
    handleAgentEvent(ev);
  };
  source.onerror = () => { if (current()) reconnectEvents(); };
}

function reconnectEvents() {
  if (!sessionId || eventsRetryTimer) return;
  closeEvents();
  const wait = eventsRetryMs;
  eventsRetryMs = Math.min(eventsRetryMs * 2, EVENTS_RETRY_MAX_MS);
  eventsRetryTimer = setTimeout(async () => {
    eventsRetryTimer = null;
    if (!sessionId) return;
    const watching = sessionId;
    const controller = new AbortController();
    ticketRefreshController = controller;
    const timeout = setTimeout(() => controller.abort(), TICKET_REFRESH_TIMEOUT_MS);
    let r = null;
    try {
      r = await apiFetch('/api/agent/sessions/' + encodeURIComponent(watching) + '/ticket',
        {method:'POST', signal: controller.signal});
    } catch { /* offline, timed out, or aborted — fall through to another retry */ }
    clearTimeout(timeout);
    if (ticketRefreshController === controller) ticketRefreshController = null;
    if (sessionId !== watching) return;   // session was reset while we waited
    if (!r || !r.ok) {
      // 404 means the session is gone (closed or reaped): stop retrying.
      if (r && r.status === 404) { handleAgentEvent({type: 'exhibit_session_closed'}); return; }
      reconnectEvents();
      return;
    }
    const d = await r.json().catch(() => ({}));
    if (d.sse_ticket) connectEvents(d.sse_ticket);
    else reconnectEvents();
  }, wait);
}

// Streaming display state
let curAssistantEl = null;   // bubble receiving text deltas
let thinkingEl = null;
let toolChips = {};          // toolCallId -> chip element

function handleAgentEvent(ev) {
  document.dispatchEvent(new CustomEvent('exhibit:agent-event', {detail: {event: ev, sessionId}}));
  if (typeof ev.exhibitMessageHTML === 'string' || typeof ev.exhibitMessageText === 'string') {
    removeThinking();
    if (!curAssistantEl) curAssistantEl = addMsg('assistant', '');
    // Only server-rendered partials cross this boundary. Model text is never
    // inserted as HTML; oversized or malformed events stay plain text.
    if (typeof ev.exhibitMessageHTML === 'string') {
      window.htmx.swap({ sourceElement: curAssistantEl, target: curAssistantEl,
        text: ev.exhibitMessageHTML, swap: 'innerHTML settle:0' });
    } else {
      curAssistantEl.textContent = ev.exhibitMessageText;
    }
    messagesEl.scrollTop = messagesEl.scrollHeight;
  }
  switch (ev.type) {
    case 'message_end':
      if (observingSession && ev.message?.role === 'user') {
        const content = ev.message.content;
        const text = typeof content === 'string' ? content
          : Array.isArray(content) ? content.filter(part => part.type === 'text').map(part => part.text).join('\n') : '';
        if (text) addMsg('user', text);
      }
      break;
    case 'exhibit_questions':
      if (ev.pending) pendingQuestions.add(ev.requestId);
      else pendingQuestions.delete(ev.requestId);
      updateComposer();
      break;
    case 'agent_start':
      setStreaming(true);
      break;
    case 'agent_end': {
      // Failed messages may be retried automatically. Only surface the final
      // failure; agent_settled still owns the composer's streaming lifecycle.
      if (ev.willRetry) break;
      const message = ev.messages?.findLast(m => m.role === 'assistant');
      if (message?.stopReason === 'error') {
        removeThinking();
        curAssistantEl = null;
        addMsg('err', providerFailureMessage(message.errorMessage));
      }
      break;
    }
    case 'agent_settled':
      setStreaming(false);
      curAssistantEl = null;
      removeThinking();
      break;
    case 'message_update': {
      const d = ev.assistantMessageEvent;
      if (!d || ev.exhibitMessagePending) break;
      if (d.type === 'text_delta' || (d.type === 'text_end' && (curAssistantEl || typeof ev.exhibitMessageHTML === 'string'))) {
        removeThinking();
        if (!curAssistantEl) curAssistantEl = addMsg('assistant', '');
        if (typeof ev.exhibitMessageHTML !== 'string' && typeof ev.exhibitMessageText !== 'string') {
          const source = curAssistantEl.querySelector('[data-message-source]')?.dataset.messageSource ?? curAssistantEl.textContent;
          if (d.type === 'text_delta') curAssistantEl.textContent = source + d.delta;
          else if (typeof d.content === 'string') curAssistantEl.textContent = d.content;
        }
        messagesEl.scrollTop = messagesEl.scrollHeight;
        if (d.type === 'text_end') curAssistantEl = null;
      } else if (d.type === 'thinking_start' && !thinkingEl) {
        thinkingEl = el('div', 'thinking');
        thinkingEl.appendChild(spinnerIcon());
        thinkingEl.appendChild(document.createTextNode('thinking…'));
        messagesEl.appendChild(thinkingEl);
      } else if (d.type === 'text_end') {
        curAssistantEl = null;   // next text block gets its own bubble
      }
      break;
    }
    case 'tool_execution_start': {
      removeThinking();
      if (ev.toolName === 'ask_user') break;
      const chip = el('div', 'tool-chip');
      const label = toolLabel(ev.toolName, ev.args);
      chip.dataset.label = label;
      chip.innerHTML = '<i class="ph ph-gear"></i> ';
      chip.appendChild(document.createTextNode(label + '…'));
      toolChips[ev.toolCallId] = chip;
      messagesEl.appendChild(chip);
      messagesEl.scrollTop = messagesEl.scrollHeight;
      break;
    }
    case 'tool_execution_end': {
      const chip = toolChips[ev.toolCallId];
      if (chip) {
        chip.className = 'tool-chip ' + (ev.isError ? 'fail' : 'done');
        // The end event carries no args; reuse the label captured at start.
        const label = chip.dataset.label || toolLabel(ev.toolName, ev.args);
        chip.innerHTML = (ev.isError ? '<i class="ph ph-x-circle"></i> ' : '<i class="ph ph-check-circle"></i> ');
        chip.appendChild(document.createTextNode(label));
        if (ev.isError) {
          const detail = (ev.result && ev.result.content && ev.result.content[0] && ev.result.content[0].text) || '';
          if (detail) addMsg('err', detail.slice(0, 400));
        }
      }
      break;
    }
    case 'exhibit_artifact_saved': {
      // The server-side hook behind this event (Session.noteArtifactSaved)
      // fires once create_artifact/write_artifact has landed, which makes it
      // the trigger for re-rendering the preview pane.
      artifact = {id: ev.artifactId, title: ev.title || 'Artifact'};
      if (ev.action === 'created' && sessionId && !observingSession) {
        // Bind the current history entry without touching the live session.
        // On reload the server can show whatever it has saved of this chat.
        const url = new URL(window.location.href);
        url.searchParams.set('artifact', artifact.id);
        url.searchParams.set('saved_session', sessionId);
        window.history.replaceState(window.history.state, '', url);
      }
      refreshPreview();
      nudgePreview();
      let note = ev.action === 'created' ? 'Artifact created.' : 'Artifact updated.';
      if (ev.footprint && ev.footprint.length) {
        note += ' Network access to ' + ev.footprint.join(', ') + ' stays blocked until you approve it.';
      }
      if (ev.warnings && ev.warnings.length) note += ' Review the network warnings below before allowing access.';
      addMsg('sys', note);
      break;
    }
    case 'exhibit_connection_requested': {
      if (!artifact || artifact.id !== ev.artifactId) break;
      document.body.dispatchEvent(new CustomEvent('exhibit:connection-requested'));
      break;
    }
    case 'exhibit_state_changed': {
      // State edits are inlined into the document at render time, so the
      // preview iframe is stale until something re-renders it — reuse the
      // same htmx swap a save uses rather than a second refresh mechanism.
      if (!artifact || artifact.id !== ev.artifactId) {
        artifact = {id: ev.artifactId, title: artifact ? artifact.title : 'Artifact'};
      }
      refreshPreview();
      nudgePreview();
      const label = ev.action === 'cleared_all' ? 'Erased current saved data'
        : ev.action === 'deleted_key' ? 'Deleted saved data key "' + ev.key + '"'
        : 'Set saved data key "' + ev.key + '"';
      addMsg('sys', label + (mobileQuery.matches ? ' — tap Preview to see it.' : ' — preview refreshed.'));
      break;
    }
    case 'exhibit_widget_saved': {
      // The body is unchanged. Let htmx select and swap only the tile from
      // the same preview partial, preserving the live artifact frame.
      if (!artifact) artifact = {id: ev.artifactId, title: 'Artifact'};
      refreshPreview('widget');
      let note = 'Card widget saved. It now appears in your Gallery.';
      if (ev.unapproved && ev.unapproved.length) {
        note += ' It references ' + ev.unapproved.join(', ') + ', which are blocked until you allow them under Edit → Permissions.';
      }
      addMsg('sys', note);
      break;
    }
    case 'exhibit_guard_blocked':
      // The usage-policy guardrail (av-gust) refused the message before the
      // agent saw it. The text is the server's fixed reply, never model output.
      addMsg('sys', ev.message);
      break;
    case 'exhibit_spend_cap':
      // The server stopped the run at a spend limit (av-99f4). The message
      // is the canned wording naming the limit and when it resets; a turn
      // refused before it started arrives as the prompt's error instead.
      addMsg('err', ev.message || 'Agent spend limit reached.');
      setStreaming(false);
      break;
    case 'exhibit_source_prepared':
      break;
    case 'extension_error':
      addMsg('err', 'The agent encountered an error. Try again.');
      break;
    case 'exhibit_session_closed': {
      const ended = sessionId;
      if (ended && switchingConversation?.candidateId === ended) {
        cancelHistoryContinuation(switchingConversation,
          switchingConversation.restoring ? RESTORE_UNCERTAINTY : 'The agent session ended. The conversation was not continued.');
      }
      setStreaming(false);
      if (ended) addMsg('sys', 'Agent session ended. Your next message starts a new one.');
      closeEvents();
      observingSession = false;
      if (observedSessionId === ended) observedSessionId = null;
      setSession(null);
      break;
    }
    case 'auto_retry_start':
      addMsg('sys', 'The AI provider didn’t respond. Retrying (' + ev.attempt + '/' + ev.maxAttempts + ')…');
      break;
  }
}

function providerFailureMessage(detail) {
  if (!BYOK) return 'The agent could not complete your request. Please try again.';
  detail = detail || 'The AI provider could not complete the request.';
  const rejectedKey = /\b401\b|(?:invalid|expired|revoked) api key|api key.*(?:invalid|expired|revoked)/i.test(detail);
  if (rejectedKey) {
    return 'Your AI provider rejected the API key. Update it in Settings, then try again.';
  }
  return 'Agent request failed: ' + detail;
}

function toolLabel(name, args) {
  args = args || {};
  switch (name) {
    case 'create_artifact': return 'Creating "' + (args.title || 'artifact') + '"';
    case 'write_artifact': return 'Writing artifact';
    case 'edit_artifact': return 'Editing artifact';
    case 'edit_widget': return 'Editing widget';
    case 'get_artifact': return 'Reading artifact source';
    case 'set_widget': return 'Saving widget';
    case 'get_widget': return 'Reading widget';
    case 'get_selection': return 'Reading selected elements';
    case 'ask_user': return 'Asking you';
    case 'get_state': return 'Reading saved data';
    case 'set_state': return 'Setting saved data key "' + (args.key || '') + '"';
    case 'delete_state': return args.key ? 'Deleting saved data key "' + args.key + '"' : 'Erasing saved data';
    default: return name;
  }
}

function removeThinking() {
  if (thinkingEl) { thinkingEl.remove(); thinkingEl = null; }
}

function setStreaming(on) {
  streaming = on;
  if (!on) pendingQuestions.clear();
  updateComposer();
  document.getElementById('stop-btn').style.display = on ? '' : 'none';
}

async function stopAgent() {
  if (!sessionId) return;
  await apiFetch('/api/agent/sessions/' + sessionId + '/abort', {method:'POST'});
}

// --- Sending ---------------------------------------------------------------
async function send() {
  if (sendingQuestionMessage) return;
  const text = inputEl.value.trim();
  if (!text || sending || switchingConversation || leaving) return;
  if (pendingQuestions.size) {
    const attached = [...pendingSnippets];
    const images = attached.filter(s => s.image).map(s => ({data: s.image.data, mime_type: s.image.mimeType}));
    const snippets = attached.map(s => describeSnippet(s.descriptor));
    const detail = { sessionId, requestId: pendingQuestions.values().next().value, message: text, images, snippets };
    document.dispatchEvent(new CustomEvent('exhibit:question-message', { detail }));
    if (!detail.response) return;
    sendingQuestionMessage = true;
    updateComposer();
    try {
      if (await detail.response) {
        if (inputEl.value.trim() === text) inputEl.value = '';
        pendingSnippets = pendingSnippets.filter(snippet => !attached.includes(snippet));
        renderSnippetChips();
      }
    } finally {
      sendingQuestionMessage = false;
      updateComposer();
    }
    return;
  }
  if (!keyConfigured) {
    // The key may have been added since this page last looked — in this tab on
    // the way back from Settings, or in another one. Ask once before telling
    // the person where setup lives.
    await refreshKeyStatus();
    if (!keyConfigured) { promptKeySetup(); return; }
    if (sending || switchingConversation || leaving) return;
  }
  const sendingAttempt = {};
  sending = sendingAttempt;
  typingPreparation.reset();
  const acceptedSnippets = pendingSnippets.slice();
  const current = lifecycle;
  const settingsAtSend = keyStatusSignature;
  try {
    if (!(await ensureSession()) || current !== lifecycle) {
      // A settings change discards the session this Send was waiting for. The
      // words are still in the composer; say why nothing went. Leaving the
      // page, History and switching conversations also end the wait, and say
      // nothing, because they are the person's own doing.
      if (!leaving && keyStatusSignature !== settingsAtSend) {
        addMsg('sys', 'Your agent settings changed while sending. Your message is still here; send it again.');
      }
      return;
    }
    const acceptedSession = sessionId;

    const images = acceptedSnippets.filter(s => s.image).map(s => ({data: s.image.data, mime_type: s.image.mimeType}));
    // A snippet descriptor carries the picked element's outerHTML — artifact
    // content, i.e. untrusted. It travels as its own field so the server can
    // hand it to the model as a tool result (av-5s7g); splicing it into `message`
    // here would hand it to the model as part of the user's instruction.
    const snippets = acceptedSnippets.map(s => describeSnippet(s.descriptor));

    const observed = observingSession;
    // An observer receives all user messages through SSE, including its own
    // replies. Only the panel that owns the session needs a local echo.
    if (!observed) {
      const bubble = addMsg('user', text);
      acceptedSnippets.forEach(s => {
        if (s.thumbUrl) {
          const img = document.createElement('img');
          img.className = 'snip-thumb';
          img.src = s.thumbUrl;
          bubble.appendChild(img);
        }
      });
    }
    function clearAcceptedDraft() {
      pendingSnippets = pendingSnippets.filter(s => !acceptedSnippets.includes(s));
      renderSnippetChips();
      if (inputEl.value.trim() === text) inputEl.value = '';
      updateComposer();
    }
    if (!observed) clearAcceptedDraft();

    const r = await apiFetch('/api/agent/sessions/' + acceptedSession + '/prompt', {
      method: 'POST',
      body: JSON.stringify({message: text, images, snippets})
    });
    // The brief is spent when its message is accepted. Anything short of that
    // leaves it in storage, so a refusal can be retried after setup.
    if (r.ok) discardBrief();
    if (!r.ok && current === lifecycle) {
      const d = await r.json().catch(() => ({}));
      if (current === lifecycle) addMsg('err', d.error || 'The agent rejected the message.');
    }
    if (r.ok && observed && current === lifecycle) clearAcceptedDraft();
  } catch (error) {
    if (current === lifecycle) addMsg('err', error.message || 'Could not send the message.');
  } finally {
    if (sending === sendingAttempt) sending = null;
  }
}

function describeSnippet(d) {
  if (!d) return '(no descriptor)';
  const lines = [
    'selector: ' + d.selector,
    'tag: <' + d.tag + '>' + (d.id ? ' id="' + d.id + '"' : '') + (d.classes && d.classes.length ? ' class="' + d.classes.join(' ') + '"' : ''),
  ];
  if (d.text) lines.push('text: ' + JSON.stringify(d.text));
  if (d.rect) lines.push('size: ' + Math.round(d.rect.width) + 'x' + Math.round(d.rect.height) + 'px');
  if (d.outerHTML) lines.push('outerHTML:\n' + d.outerHTML);
  return lines.join('\n');
}

inputEl.addEventListener('keydown', (e) => {
  if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); send(); }
});
function updateComposer() {
  const waiting = pendingQuestions.size > 0;
  inputEl.disabled = false;
  document.getElementById('send-btn').disabled = sendingQuestionMessage || !inputEl.value.trim();
  document.getElementById('hint').hidden = waiting;
  inputEl.style.height = 'auto';
  inputEl.style.height = Math.min(inputEl.scrollHeight, 140) + 'px';
}
inputEl.addEventListener('input', () => { updateComposer(); typingPreparation.update(inputEl.value); });
document.addEventListener('exhibit:question-resolved', event => {
  if (event.detail.sessionId !== sessionId) return;
  pendingQuestions.delete(event.detail.requestId);
  updateComposer();
});

// --- Mobile panes (av-td4y) ------------------------------------------------
// Below 640px the chat and the preview each take the whole screen and the
// segmented control picks between them. Desktop exposes two named regions,
// not tab panels controlled by a hidden tablist.
const mobileQuery = window.matchMedia('(max-width:640px)');
const tabChatEl = document.getElementById('tab-chat');
const tabPreviewEl = document.getElementById('tab-preview');
const nudgeEl = document.getElementById('pv-nudge');

function showPane(pane) {
  const preview = pane === 'preview';
  const changed = document.body.classList.contains('show-preview') !== preview;
  document.body.classList.toggle('show-preview', preview);
  tabChatEl.setAttribute('aria-selected', String(!preview));
  tabPreviewEl.setAttribute('aria-selected', String(preview));
  tabChatEl.tabIndex = preview ? -1 : 0;
  tabPreviewEl.tabIndex = preview ? 0 : -1;
  syncPaneSemantics();
  // A nudge or history link can hide its own pane. Keep focus on a visible
  // control. Same-pane actions (such as toggling snippet mode) keep focus,
  // and desktop never moves it into the hidden mobile tab strip.
  if (mobileQuery.matches && changed) (preview ? tabPreviewEl : tabChatEl).focus({preventScroll: true});
  if (preview) clearPreviewNudge();
}

// Automatic activation: both panels are already loaded, so arrow keys can
// select immediately. Tab leaves the strip for the selected panel's content.
for (const tab of [tabChatEl, tabPreviewEl]) {
  tab.addEventListener('keydown', event => {
    let pane;
    switch (event.key) {
      case 'ArrowLeft':
      case 'ArrowRight': pane = tab === tabChatEl ? 'preview' : 'chat'; break;
      case 'Home': pane = 'chat'; break;
      case 'End': pane = 'preview'; break;
      default: return;
    }
    event.preventDefault();
    showPane(pane);
  });
}

function syncPaneSemantics() {
  const mobile = mobileQuery.matches;
  const preview = document.body.classList.contains('show-preview');
  const activeTab = preview ? tabPreviewEl : tabChatEl;
  const activePane = document.getElementById(preview ? 'pane-preview' : 'pane-chat');
  const inactivePane = document.getElementById(preview ? 'pane-chat' : 'pane-preview');
  const focused = document.activeElement;
  for (const pane of [activePane, inactivePane]) {
    pane.inert = mobile && pane === inactivePane;
    pane.setAttribute('role', mobile ? 'tabpanel' : 'region');
    pane.tabIndex = mobile ? 0 : -1;
    if (mobile) pane.setAttribute('aria-labelledby', pane.id.replace('pane-', 'tab-'));
    else pane.removeAttribute('aria-labelledby');
  }
  // Commit visibility only after capturing focus. A CSS media query could
  // otherwise blur the control before this matchMedia callback runs.
  document.body.classList.toggle('mobile-panes', mobile);
  document.body.classList.add('pane-layout-ready');
  if (mobile && focused && (inactivePane.contains(focused) || focused.id === 'agent-pane-resizer')) activeTab.focus({preventScroll: true});
  if (!mobile && (focused === tabChatEl || focused === tabPreviewEl)) activePane.focus({preventScroll: true});
}
mobileQuery.addEventListener('change', syncPaneSemantics);
syncPaneSemantics();

// An agent save the user can't see — they're on the Chat pane — lights the
// Preview segment so the new render isn't missed.
function nudgePreview() {
  if (document.body.classList.contains('show-preview')) return;
  tabPreviewEl.classList.add('has-update');
  tabPreviewEl.setAttribute('aria-label', 'Preview, updated');
  nudgeEl.hidden = false;
}
function clearPreviewNudge() {
  tabPreviewEl.classList.remove('has-update');
  tabPreviewEl.removeAttribute('aria-label');
  nudgeEl.hidden = true;
}

// --- Preview + snippet mode (Exh-edjk) -------------------------------------
// Read by the pane's hx-vals: the fragment is fetched for whichever artifact
// the session is currently bound to.
function previewArtifactId() { return artifact ? artifact.id : ''; }

// Both save events use the same server-rendered preview partial. A widget
// save swaps only its strip, so the artifact's frame and stamp stay untouched.
function refreshPreview(scope = 'artifact') {
  syncHistoryButton();
  if (scope === 'widget' && viewingVersion()) return;
  const event = scope === 'widget' && document.getElementById('pv-widget')
    ? 'exhibit:widget-saved' : 'exhibit:artifact-saved';
  document.body.dispatchEvent(new CustomEvent(event));
}

// --- History (av-y7td) -------------------------------------------------------
// The conversations kept with this artifact, in a pane that takes the place of
// the messages and the composer while it is open. Its contents are
// server-rendered fragments (agentHistory, agentTranscript) that htmx swaps
// into #history, so all that is left for script is showing and hiding it, and
// knowing when there is an artifact to have a history of.
const historyBtn = document.getElementById('history-btn');

// History is of an artifact, so there is none until the session has one: the
// button appears when the page opened on an artifact or the agent has made one.
function syncHistoryButton() { historyBtn.hidden = !artifact; }

function openHistory() {
  invalidatePreparation();
  chatEl.classList.add('history-open');
}
function closeHistory() { chatEl.classList.remove('history-open'); }

// --- Continuing a conversation (av-b4yh) ------------------------------------
// The buttons live in the server-rendered fragment (agentResume), so one
// delegated listener on the pane that fragments are swapped into serves them
// all. rollbackTo is the version to put the artifact back to, or 0 to leave it
// alone: the fragment is where the person was shown what each choice does.
document.getElementById('history').addEventListener('click', (e) => {
  const btn = e.target.closest('[data-resume]');
  if (btn) resumeConversation(btn.dataset.resume, Number(btn.dataset.rollback) || 0);
});

const RESTORE_UNCERTAINTY = 'The restore could not be confirmed and may have completed. The conversation was not continued. Check the artifact before trying again.';

function detachHistoryCandidate(attempt) {
  const candidateId = attempt.candidateId;
  attempt.candidateId = null;
  if (!candidateId || sessionId !== candidateId) return;
  closeEvents();
  setSession(null);
  setStreaming(false);
}

function cancelHistoryContinuation(attempt, message) {
  if (switchingConversation !== attempt) return;
  switchingConversation = null;
  attempt.startup.discard();
  if (attempt.restore) attempt.restore.discard();
  detachHistoryCandidate(attempt);
  if (message || attempt.restoring) attempt.report(message || RESTORE_UNCERTAINTY);
}

async function resumeConversation(conversationId, rollbackTo) {
  const statusEl = document.getElementById('resume-status');
  const say = (text) => { if (statusEl) statusEl.textContent = text; };
  if (!artifact || switchingConversation || leaving) return;
  if (streaming || sending) {
    say('The agent is still working. Stop it, or wait for it to finish, before switching conversations.');
    return;
  }
  invalidatePreparation();
  const current = lifecycle;
  const artifactId = artifact.id;
  const past = document.getElementById('history-messages');
  const pastMarkup = past ? past.innerHTML : '';
  const attempt = {
    candidateId: null, restoring: false, restore: null, report: say,
    startup: createSessionPreparation({
      async start() {
        const res = await apiFetch('/api/agent/sessions', {
          method: 'POST',
          body: JSON.stringify({artifact_id: artifactId, resume_session_id: conversationId})
        });
        const started = await res.json().catch(() => ({}));
        if (!res.ok) {
          const error = new Error(started.error || 'Could not continue this conversation.');
          error.status = res.status;
          throw error;
        }
        return started;
      },
      // Even a 201 sidecar may have been claimed by another tab before its
      // response arrives. Only the server's preparation lease can reap it safely.
      close() {}
    })
  };
  let completed = false;
  switchingConversation = attempt;
  const isCurrent = () => switchingConversation === attempt && current === lifecycle
    && artifact?.id === artifactId && !leaving;
  try {
    say('Starting…');

    // Reuse the same bounded startup lifecycle as a new conversation. The
    // request and transcript belong to this click, even while History swaps.
    const started = await attempt.startup.claim();
    if (!started || !isCurrent()) {
      attempt.startup.discard();
      return;
    }
    attempt.startup.release();
    attempt.candidateId = started.id;
    // A conversation that is already running (this page's own, or a second tab's)
    // is attached to rather than restarted; otherwise the page's live session
    // gives way to the one being continued.
    if (started.id !== sessionId) {
      const previous = sessionId;
      closeEvents();
      if (previous && !observingSession) apiFetch('/api/agent/sessions/' + previous, {method: 'DELETE'}).catch(() => {});
      observingSession = false;
      observedSessionId = null;
      setSession(started.id);
      connectEvents(started.sse_ticket);
    }

    if (rollbackTo) {
      attempt.restoring = true;
      attempt.restore = createSessionPreparation({
        async start() {
          const back = await apiFetch(
            '/api/artifacts/' + encodeURIComponent(artifactId) + '/versions/' + rollbackTo + '/restore',
            {method: 'POST'});
          if (!back.ok) {
            const why = await back.json().catch(() => ({}));
            // Only this explicit 409 means there was nothing to put back.
            if (back.status !== 409 || why.code !== 'already_current') {
              const error = new Error('Could not restore: ' + (why.error || 'HTTP ' + back.status) + ' The conversation was not continued.');
              error.restoreRefused = true;
              throw error;
            }
          }
          return {};
        },
        // A timed-out restore is an uncertain mutation, never a request to retry
        // or to terminate a sidecar another tab may have claimed.
        close() {}
      });
      const restored = await attempt.restore.claim();
      if (!restored || !isCurrent()) return;
      attempt.restore.release();
    }

    // What was said, as the fragment drew it, becomes the chat: the conversation
    // being continued, with the next message after it.
    messagesEl.innerHTML = pastMarkup;
    addMsg('sys', (rollbackTo ? 'Restored v' + rollbackTo + '. ' : '') +
      'Continuing this conversation. The agent will read the artifact again before it changes anything.');
    closeHistory();
    // The pane shows the artifact the conversation now continues on. After a
    // rollback that is a new version, and when a version was being looked at first
    // it is the artifact as it is — either way the pane re-renders, and a version
    // that was only ever looked at gives way rather than sitting beside a
    // conversation that is no longer about it.
    if (rollbackTo || viewingVersion()) refreshPreview();
    if (rollbackTo) nudgePreview();
    completed = true;
  } catch (error) {
    if (isCurrent()) {
      say(attempt.restoring && !error.restoreRefused ? RESTORE_UNCERTAINTY
        : (error.message || 'Could not continue this conversation.'));
      if (error.status === 412) promptKeySetup();
    }
  } finally {
    attempt.startup.discard();
    if (attempt.restore) attempt.restore.discard();
    if (!completed) detachHistoryCandidate(attempt);
    if (switchingConversation === attempt) switchingConversation = null;
  }
}

// --- Looking at an earlier version (av-vw7r) -----------------------------------
// The History card's "View vN" swaps the version, running and with the data it
// had, into the preview pane (the versionViewer fragment). It is a look and
// nothing else: the frame is the render surface's version document, which
// persists nothing, and it is deliberately not #pv-frame — every bridge on this
// page (state, snippet picker, network prompt) listens to previewFrame() alone,
// so while a version is showing there is no artifact frame for them to hear, and
// a message the version's code sends, forged or not, is not heard by anything.
// That is a structural property of which element carries which id, and why it is
// not a flag some handler has to remember to check.
//
// All that is left for script is what "back" means here: re-render the pane for
// the artifact as it is, by the same fragment fetch an agent save uses.
function viewingVersion() { return !!document.getElementById('version-viewer'); }

document.getElementById('pane-preview').addEventListener('click', (e) => {
  if (e.target.closest('[data-action="close-version-viewer"]')) refreshPreview();
});

// A swap replaces the iframe, so the artifact reloads from scratch: any
// snippet pick in flight is against a document that no longer exists. Drop the
// mode rather than leave the button lit over a dead selection.
document.getElementById('pane-preview').addEventListener('htmx:after:swap', () => {
  if (snippetMode) endSnippetMode();
});

function toggleSnippet() {
  const frame = previewFrame();
  if (!frame) return;
  snippetMode = !snippetMode;
  document.getElementById('snip-btn').classList.toggle('active', snippetMode);
  frame.contentWindow.postMessage({__exSnippet: snippetMode ? 'activate' : 'deactivate'}, '*');
  if (snippetMode) {
    showPane('preview');   // you can't pick an element you can't see
    addMsg('sys', 'Snippet mode: click an element in the preview (Esc to cancel).');
  }
}

// Leave snippet mode without messaging the frame — used when the pick is over
// (captured, cancelled by the artifact, or invalidated by a swap).
function endSnippetMode() {
  snippetMode = false;
  const btn = document.getElementById('snip-btn');
  if (btn) btn.classList.remove('active');
}

document.addEventListener('keydown', (e) => {
  if ((e.key === 'S' || e.key === 's') && e.ctrlKey && e.shiftKey) { e.preventDefault(); toggleSnippet(); }
  if (e.key === 'Escape' && snippetMode) toggleSnippet();
});

// Network permission prompt (av-6xvs): the same dialog the detail page hosts,
// from the same shared module. This pane embeds the same render document
// behind the same sandbox on the same app origin, so it has the trusted chrome
// the prompt needs — it simply never had the prompt, and an artifact reaching
// an unapproved origin while being built here failed silently.
//
// Everything page-specific is here. The frame and the id are resolved on each
// use rather than captured, because both change: htmx replaces #pv-frame after
// every agent save, and there is no artifact at all until the agent creates
// one. reload re-renders the preview pane through that same htmx path rather
// than reassigning src, so the fragment mints a fresh render token and the
// pane keeps its one definition (av-6m3e).
networkPrompt.install({
  frame: previewFrame,
  artifactId: previewArtifactId,
  // The transcript is this page's status line. #pv-title holds the artifact's
  // name and must not be overwritten with a progress message.
  report: function (text) { addMsg('sys', text); },
  reload: refreshPreview
});

// Tell each preview frame the host is listening, so the preamble flushes the
// reports it buffered at load. The frame is a *new element* after every swap,
// so this runs again on each one — without it a violation raised before the
// page noticed the new frame would be lost, which is the failure mode the
// handshake exists to remove.
document.getElementById('pane-preview').addEventListener('htmx:after:swap', function () {
  networkPrompt.announceTo(previewFrame());
});
networkPrompt.announceTo(previewFrame());

// State bridge (same contract as the detail page): the sandboxed preview
// iframe can't call the API itself, so its storage shim posts writes here
// and this authenticated host forwards them.
window.addEventListener('message', (e) => {
  const d = e.data;
  if (!d || d.__avState !== true || !artifact || d.artifactId !== artifact.id) return;
  const frame = previewFrame();
  if (!frame || e.source !== frame.contentWindow) return;
  const write = (path, opts) => window.ExhibitState.write(apiFetch, path, opts, d.version)
    .then((res) => {
      if (res && res.status === 409 && frame === previewFrame() && !frame.dataset.versionChanged) {
        frame.dataset.versionChanged = 'true';
        addMsg('sys', 'The artifact changed. Reloading its current version before saving more data.');
        refreshPreview();
      }
    }).catch(() => {});
  // URL construction lives in state-api.js so this and detail.js share one
  // definition — the ".." path-traversal bug (av-hh1o) had to be fixed in
  // three copies of it.
  if (d.op === 'clear') {
    write(window.ExhibitState.deleteURL(artifact.id), { method: 'DELETE' });
  } else if (d.op === 'delete') {
    write(window.ExhibitState.deleteURL(artifact.id, d.key), { method: 'DELETE' });
  } else if (d.op === 'set' || d.op === undefined) {
    // Only a recognized write reaches the API. An unknown op used to fall
    // through to this branch, so a future typo would silently become a write.
    write(window.ExhibitState.url(artifact.id), {
      method: 'PUT',
      body: JSON.stringify({key: d.key, value: d.value})
    });
  }
});

window.addEventListener('message', (e) => {
  const d = e.data;
  if (!d || !d.__exSnippet) return;
  const frame = previewFrame();
  if (!frame || e.source !== frame.contentWindow) return;
  if (d.__exSnippet === 'captured') {
    endSnippetMode();
    const snip = {descriptor: d.descriptor, image: d.image || null, thumbUrl: null};
    if (d.image && d.image.data) {
      snip.thumbUrl = 'data:' + (d.image.mimeType || 'image/png') + ';base64,' + d.image.data;
    }
    pendingSnippets.push(snip);
    renderSnippetChips();
    // The element is attached to the composer, so the next step is typing.
    showPane('chat');
    inputEl.focus();
  } else if (d.__exSnippet === 'cancelled') {
    endSnippetMode();
  }
});

function renderSnippetChips() {
  const wrap = document.getElementById('snippet-chips');
  wrap.innerHTML = '';
  pendingSnippets.forEach((s, i) => {
    const chip = el('div', 'snippet-chip');
    if (s.thumbUrl) {
      const img = document.createElement('img');
      img.src = s.thumbUrl;
      chip.appendChild(img);
    }
    const code = document.createElement('code');
    code.textContent = s.descriptor ? s.descriptor.selector : 'element';
    chip.appendChild(code);
    const x = document.createElement('button');
    x.innerHTML = '<i class="ph ph-x"></i>';
    x.onclick = () => { pendingSnippets.splice(i, 1); renderSnippetChips(); };
    chip.appendChild(x);
    wrap.appendChild(chip);
  });
}
function clearSnippets() { pendingSnippets = []; renderSnippetChips(); }

// --- Brief handoff from /new (nw-d1dd) -------------------------------------
// /new's agent panel is a form, not a chat box, so what arrives here is a set
// of named answers rather than a sentence. It travels in sessionStorage rather
// than a query string: it is the user's own content, and a URL is copied into
// the server's request log, the operator's proxy log and browser history.
const BRIEF_KEY = 'exhibit:agent-brief';

// One entry per brief field: the key it arrives under and the label it wears
// in the opening message. Adding a field to /new's form means adding a line
// here, and that is the whole of the change on this side.
const BRIEF_FIELDS = [
  {key: 'title', label: 'Title'},
  {key: 'description', label: 'What it should do'}
];

// readBrief reads the brief this tab is carrying, without spending it. A
// brief is consumed when it is *sent*, not when it is read: boot runs again
// whenever the person follows the missing-key link to Settings and comes back,
// and a brief removed on first read would take their words with it.
function readBrief() {
  try {
    const raw = sessionStorage.getItem(BRIEF_KEY);
    return raw ? JSON.parse(raw) : null;
  } catch (e) {
    return null;   // storage refused (private mode), or holds something else
  }
}

// discardBrief spends the brief. It runs where a prompt is accepted, not where
// the brief is read: a page with no key has nothing to send yet, and its owner
// is about to leave for Settings and come back. A brief left behind after that
// would open the *next* session on a stale description.
function discardBrief() {
  try { sessionStorage.removeItem(BRIEF_KEY); } catch (e) { /* nothing stored */ }
}

// holdBrief marks a brief as one to fill in, never to send by itself again. A
// brief is sent by itself once, by the first load that reads it; if that send
// does not go through (no key, a refused start), whatever brings the person
// back (a reload, Back, a later visit in the same tab) must not spend model
// calls they did not press Send for.
function holdBrief(brief) {
  try { sessionStorage.setItem(BRIEF_KEY, JSON.stringify({...brief, held: true})); } catch (e) { /* storage refused */ }
}

// briefToMessage flattens the answers into the first chat message. Fields left
// blank are dropped rather than sent as empty labels, so an optional field the
// user skipped never reads to the model as "no title wanted".
function briefToMessage(brief) {
  const lines = BRIEF_FIELDS
    .filter(f => brief[f.key] && String(brief[f.key]).trim())
    .map(f => f.label + ': ' + String(brief[f.key]).trim());
  return lines.length ? 'Build a self-contained tool.\n\n' + lines.join('\n') : '';
}

// --- Boot -------------------------------------------------------------------
(async function boot() {
  syncHistoryButton();
  const configured = await refreshKeyStatus();
  if (chatEl.dataset?.agentConversation === 'true') return;
  if (observedSessionId) {
    await ensureSession();
    return;
  }
  const brief = readBrief();
  // A brief only opens a *new* build. In modify mode the session already has a
  // subject, and a brief that somehow survived would ask for a second one.
  const opening = (!artifact && brief) ? briefToMessage(brief) : '';
  // Into the composer first, then sent. With no key configured the text stays
  // there and in storage, held: the trip to Settings and back finds the draft
  // in the composer, waiting for the person to press Send (Exh-mwgn).
  if (opening) { inputEl.value = opening; updateComposer(); }
  // Whatever happens to this first send (no key, a refused start, a trip to
  // Settings), a later load of this tab fills the brief in and waits for Send.
  if (opening) holdBrief(brief);
  if (!configured) {
    promptKeySetup(opening ? 'Your brief is ready, but the agent needs your own API key.' : undefined);
    return;
  }
  if (opening && !brief.held) send();
})();

// Inline handlers and htmx expressions are the legacy template boundary.
Object.assign(window, {
  showPane, openHistory, closeHistory, send, stopAgent, toggleSnippet, previewArtifactId });

// window.exhibit.ai calls from the preview or a version preview (Exh-zue3).
connectInferenceHost({ artifactId: () => artifact?.id, title: () => artifact?.title });
