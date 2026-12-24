import { msg } from './messages.js';
import { renderAttachmentGroup } from './modify-attachments.js';

/* The Modify conversation's transcript (Exh-64uv, package D).
 *
 * Renders the ordered exchange into #messages from the session's SSE events:
 * the person's own prompts as the server echoes them (never drawn
 * optimistically), the assistant's server-rendered Markdown, quiet one-line
 * rows for tool steps, and short system notices. The shells come from A's Go
 * templates (#modify-user-message, #agent-message-template,
 * #modify-tool-message), so this module fills markup the server owns instead
 * of building page structure in script. A page without a template — a partial
 * render, or the test harness — falls back to a bare div carrying the same
 * stable classes.
 *
 * Assistant text is only ever the authenticated server's `exhibitMessageHTML`,
 * handed to htmx, so the server's renderer is the only one. Every
 * other string here — prompts, tool labels, notices — reaches the DOM through
 * textContent, so neither model output nor artifact data can become markup.
 */

const SHELL_TEMPLATE_IDS = {
  user: 'modify-user-message',
  assistant: 'agent-message-template',
  tool: 'modify-tool-message'
};

// Tool status labels are deliberately flat: a quiet row says what the agent is
// doing, in the person's words for the artifact, and never quotes model prose
// or artifact text into the transcript.
const TOOL_LABELS = {
  codemode: msg('modify.conversation.computing'),
  list_connections: msg('modify.conversation.checkingConnections'),
  get_permissions: msg('modify.conversation.checkingPermissions'),
  request_permission: msg('modify.conversation.requestingPermission'),
  request_connection: msg('modify.conversation.suggestingConnection'),
  get_selection: msg('modify.conversation.readingSelection'),
  get_diagnostics: msg('modify.conversation.readingDiagnostics'),
  get_current_time: msg('modify.conversation.checkingTime'),
  get_artifact: msg('modify.conversation.readingArtifactSource'),
  write_artifact: msg('modify.conversation.writingArtifact'),
  edit_artifact: msg('modify.conversation.editingArtifact'),
  create_artifact: msg('modify.conversation.creatingArtifact'),
  get_widget: msg('modify.conversation.readingCardWidget'),
  set_widget: msg('modify.conversation.savingCardWidget'),
  get_home_widget: msg('modify.conversation.readingHomeWidget'),
  set_home_widget: msg('modify.conversation.savingHomeWidget'),
  edit_widget: msg('modify.conversation.editingCardWidget'),
  get_state: msg('modify.conversation.readingSavedData'),
  set_state: args => args.key ? msg('modify.conversation.savingKey', { key: args.key }) : msg('modify.conversation.savingData'),
  delete_state: args => args.key ? msg('modify.conversation.deletingKey', { key: args.key }) : msg('modify.conversation.erasingSavedData')
};

// Tools whose progress the transcript must not draw: ask_user and choose_theme
// open cards, which are their own surfaces.
const SILENT_TOOLS = new Set(['ask_user', 'choose_theme']);

export function toolStatusLabel(toolName, args = {}) {
  if (SILENT_TOOLS.has(toolName)) return null;
  const label = TOOL_LABELS[toolName];
  if (!label) return msg("modify.conversation.working");
  return typeof label === 'function' ? label(args) : label;
}

// The assistant's Markdown snapshot is rendered by the server; htmx swaps it in
// because a fragment of HTML is not text. A page without htmx (the transcript
// is then not interactive anyway) keeps the streamed plain text it already has.
// A persisted or live attachment failure carries one closed category. The
// category never contains provider text or attachment content.
export function attachmentFailureMessage(code) {
  switch (String(code || '')) {
    case 'image': return msg('modify.conversation.attachmentImageUnsupported');
    case 'context': return msg('modify.conversation.attachmentContextTooLarge');
    default: return msg('modify.conversation.attachmentProjectionFailed');
  }
}

function swapAssistantHTML(bubble, ev) {
  if (typeof ev.exhibitMessageHTML === 'string' && typeof window.htmx?.swap === 'function') {
    window.htmx.swap({ sourceElement: bubble.node, target: bubble.content,
      text: ev.exhibitMessageHTML, swap: 'innerHTML settle:0' });
    return;
  }
  if (typeof ev.exhibitMessageText === 'string') bubble.content.textContent = ev.exhibitMessageText;
}

// The plain text of one Pi message: `content` is a string, or parts of which
// only text parts are words (the saved transcript is read the same way).
//
// The session appends fixed notes to a prompt for the model — a selection notice,
// and a resume notice on a continued conversation — and this page appends one of
// its own when a marked request had to leave some context out. A tab that only
// has the server's echo, such as one watching a live run, shows the person's
// words without any of them. The server's transcripts and titles strip the same
// notes (internal/agent/prompt.go).
//
// The selection notice's second sentence about numbered marks is optional because
// a conversation kept before it existed still ends at "get_selection.". A note
// and a notice can sit on top of one another (the page's note precedes the
// server's), so they are stripped until nothing more comes off.
const HOST_NOTES = [
  /\n\n\(The user attached the linked service "[^\n]*" to this message\.\)\s*$/,
  /\n\n\(This conversation is being continued\.[^()]*\)\s*$/,
  /\n\n\(The user selected \d+ elements? in the artifact preview — read (?:it|them) with get_selection(?:\. The marks are numbered, so make small targeted edits)?\.\)\s*$/,
  /\n\n\(Some marked context was trimmed to fit this request\.\)\s*$/
];

export function withoutHostNotes(text) {
  let out = String(text || '');
  for (let pass = 0; pass <= HOST_NOTES.length; pass++) {
    const before = out;
    for (const note of HOST_NOTES) out = out.replace(note, '');
    if (out === before) break;
  }
  return out;
}

export function messageTextOf(message) {
  const content = message?.content;
  if (typeof content === 'string') return content;
  if (!Array.isArray(content)) return '';
  return content.filter(part => part?.type === 'text').map(part => part.text || '').join('\n');
}

const NO_TRANSCRIPT = {
  renderEvent() {}, addNotice() {}, addError() {}, clear() {}, seed() {},
  installRows: () => [], replaceRows: () => [], dropOpenAssistant() {}, assistantOpen: () => false,
  anchor: () => null, dispose() {}
};

export function createTranscript({ messages, attachmentViews = null, sessionId = () => null }) {
  if (!messages) return NO_TRANSCRIPT;
  const shells = new Set();          // every node this module appended
  const toolRows = new Map();        // toolCallId -> { node, content, label, done }
  const echoedPrompts = new Set();   // stable keys of prompts already shown
  const userBubbles = new Map();     // turn id or timestamp+text -> the one user bubble
  let assistant = null;              // the bubble streamed text is going into
  let serial = 0;
  let anchor = null;                 // the last node this render touched

  function contentOf(node) {
    return node.querySelector?.('[data-message-content]') || node;
  }

  function append(kind, text) {
    const template = SHELL_TEMPLATE_IDS[kind] && document.getElementById(SHELL_TEMPLATE_IDS[kind]);
    const node = template?.content?.firstElementChild?.cloneNode(true) || document.createElement('div');
    node.classList.add('modify-message', 'modify-message-' + kind);
    node.id = 'modify-message-' + (++serial);
    const content = contentOf(node);
    if (text !== undefined) content.textContent = text;
    shells.add(node);
    anchor = node.id;
    messages.appendChild(node);
    return { node, content, id: node.id };
  }

  function sealAssistant() { assistant = null; }

  function assistantBubble() {
    if (!assistant) assistant = append('assistant', '');
    return assistant;
  }

  // A replayed backlog repeats the same echoed prompt. The echo's own timestamp
  // is the one stable identity Pi gives a message, so it is the replay key.
  function echoKey(message, text) {
    const stamp = typeof message?.timestamp === 'number' ? message.timestamp : 'none';
    return stamp + '\u0000' + text;
  }

  function attachmentInto(entry, message) {
    if (!Array.isArray(message?.attachments)) return;
    for (const old of Array.from(entry.content?.children || []).filter(child => child.classList?.contains('modify-attachments'))) old.remove?.();
    entry.attachments = renderAttachmentGroup(message.attachments, {
      inherited: Boolean(message.inherited),
      turnId: message.turn_id || ''
    });
    if (!entry.attachments) return;
    entry.content?.appendChild?.(entry.attachments);
    attachmentViews?.hydrate?.(entry.attachments, sessionId());
  }

  function echoUser(message, displayText) {
    const text = withoutHostNotes(messageTextOf(message));
    if (!text) return;
    const key = message?.turn_id ? 'turn:' + String(message.turn_id) : echoKey(message, text);
    const legacyKey = echoKey(message, text);
    const existing = userBubbles.get(key);
    if (existing) {
      attachmentInto(existing, message);
      anchor = existing.id || anchor;
      return;
    }
    if (echoedPrompts.has(legacyKey)) {
      // A replay without a turn id still names the same echoed prompt. If it
      // now carries accepted attachment metadata, draw it on the one bubble
      // rather than adding a second one.
      const match = [...userBubbles.values()].find(entry => entry.legacyKey === legacyKey);
      if (match) attachmentInto(match, message);
      return;
    }
    echoedPrompts.add(legacyKey);
    sealAssistant();
    const entry = append('user', displayText || text);
    entry.legacyKey = legacyKey;
    userBubbles.set(key, entry);
    attachmentInto(entry, message);
  }

  function renderAssistantUpdate(ev) {
    const update = ev.assistantMessageEvent;
    if (!update || ev.exhibitMessagePending) return;
    // A decorated event already carries the whole rendered message, so the
    // delta has been applied above; appending it twice would double the text.
    const decorated = typeof ev.exhibitMessageHTML === 'string' || typeof ev.exhibitMessageText === 'string';
    if (update.type === 'text_delta') {
      if (decorated) return;
      const bubble = assistantBubble();
      bubble.content.textContent += update.delta || '';
      return;
    }
    if (update.type === 'text_end') {
      if (!decorated && typeof update.content === 'string') assistantBubble().content.textContent = update.content;
      sealAssistant();
    }
  }

  function startTool(ev) {
    const label = toolStatusLabel(ev.toolName, ev.args);
    if (!label || !ev.toolCallId || toolRows.has(ev.toolCallId)) return;
    sealAssistant();
    const row = append('tool', label + '…');
    row.node.dataset.toolCallId = ev.toolCallId;
    if (ev.toolName === 'get_permissions') row.node.dataset.permissionCheck = '';
    toolRows.set(ev.toolCallId, { ...row, label, done: false });
  }

  function endTool(ev) {
    const row = toolRows.get(ev.toolCallId);
    if (!row || row.done) return;
    row.done = true;
    if (ev.result?.details?.exhibit === 'diagnostics_unavailable') {
      row.content.textContent = msg('modify.conversation.diagnosticsUnavailable');
      anchor = row.id;
      return;
    }
    row.node.classList.add(ev.isError ? 'is-failed' : 'is-done');
    row.content.textContent = row.label;
    anchor = row.id;
    if (!ev.isError) return;
    // Private saved data (Exh-uf6a) is the person's own choice, said in their
    // words rather than as the model-facing refusal.
    if (ev.result?.details?.exhibit === 'state_private') {
      append('notice', ev.toolName === 'get_diagnostics'
        ? msg('modify.conversation.diagnosticsPrivate') : msg('modify.conversation.savedDataPrivate'));
      return;
    }
    const detail = ev.result?.content?.[0]?.text;
    if (detail) append('error', String(detail).slice(0, 400));
  }

  function agentEndNotice(ev) {
    if (ev.willRetry) return;
    const message = ev.messages?.findLast?.(item => item.role === 'assistant');
    if (message?.stopReason !== 'error') return;
    const detail = message.errorMessage ? String(message.errorMessage).slice(0, 300) : '';
    append('error', detail ? msg("modify.conversation.couldNotFinishDetail", { detail }) : msg("modify.conversation.couldNotFinishRetry"));
  }

  function renderEvent(ev, options = {}) {
    if (typeof ev.exhibitMessageHTML === 'string' || typeof ev.exhibitMessageText === 'string') {
      const bubble = assistantBubble();
      swapAssistantHTML(bubble, ev);
      anchor = bubble.id;
    }
    switch (ev.type) {
      case 'message_end':
        if (ev.message?.role === 'user') echoUser(ev.message, options.userText);
        else if (ev.message?.role === 'assistant') sealAssistant();
        break;
      case 'agent_start':
      case 'agent_settled':
        // Providers can reuse a call ID on the next turn. Keep the
        // completed rows on screen, but only match replays within a turn.
        toolRows.clear();
        sealAssistant();
        break;
      case 'message_update':
        renderAssistantUpdate(ev);
        break;
      case 'tool_execution_start':
        startTool(ev);
        break;
      case 'tool_execution_end':
        endTool(ev);
        break;
      case 'agent_end':
        agentEndNotice(ev);
        break;
      case 'exhibit_artifact_saved':
        append('notice', ev.action === 'created' ? msg("modify.conversation.createdTheArtifact") : msg("modify.conversation.savedAChangeToTheArtifact"));
        break;
      case 'exhibit_widget_saved':
        append('notice', msg("modify.conversation.savedTheCardWidget"));
        break;
      case 'exhibit_home_widget_saved':
        append('notice', msg('modify.conversation.savedHomeWidget'));
        break;
      case 'exhibit_state_changed':
        append('notice', msg("modify.conversation.changedTheArtifactSSavedData"));
        break;
      case 'exhibit_guard_blocked':
        if (ev.message) append('notice', String(ev.message));
        break;
      case 'exhibit_spend_cap':
        append('error', ev.message || msg("modify.conversation.agentSpendLimitReached"));
        break;
      case 'extension_error':
        if (ev.attachment_failure) append('error', attachmentFailureMessage(ev.attachment_failure));
        else if (ev.error === 'attachment projection failed') append('error', attachmentFailureMessage('projection'));
        else append('error', msg("modify.conversation.theAgentEncounteredAnErrorTry"));
        break;
      case 'exhibit_transcript_unsaved':
        append('error', msg("modify.conversation.transcriptUnsaved"));
        break;
      case 'auto_retry_start':
        append('notice', msg("modify.conversation.providerRetry", { attempt: ev.attempt, maxAttempts: ev.maxAttempts }));
        break;
    }
  }

  function clear() {
    for (const node of shells) node.remove();
    shells.clear();
    toolRows.clear();
    echoedPrompts.clear();
    userBubbles.clear();
    assistant = null;
    anchor = null;
  }

  // Continuing a kept conversation starts from the messages the server already
  // rendered for History. They are the authenticated render of what was
  // persisted — escaped and sanitised there — so the transcript clones them
  // rather than rebuilding bubbles from strings this module was handed.
  function seed(container) {
    const nodes = container?.children ? [...container.children] : [];
    sealAssistant();
    for (const node of nodes) {
      const clone = node.cloneNode?.(true);
      if (!clone) continue;
      shells.add(clone);
      anchor = clone.id || anchor;
      messages.appendChild(clone);
      attachmentViews?.hydrate?.(clone, sessionId());
    }
  }

  // A live conversation's settled rows, as the server rendered them for an
  // attachment (Exh-j8wc): the prefix a ticket carried, or the authoritative
  // replacement the stream sends when retention passed that prefix's cursor.
  // They go above everything this page drew itself, and the nodes are returned
  // so a replacement can take out exactly these and keep the rest.
  function insertRows(html) {
    const before = new Set(messages.children || []);
    if (html && typeof window.htmx?.swap === 'function') {
      window.htmx.swap({ sourceElement: messages, target: messages, text: html, swap: 'afterbegin settle:0' });
    }
    const rows = [...(messages.children || [])].filter(node => !before.has(node));
    for (const row of rows) {
      shells.add(row);
      attachmentViews?.hydrate?.(row, sessionId());
    }
    return rows;
  }

  function replaceRows(rows, html) {
    for (const row of rows || []) { row.remove?.(); shells.delete(row); }
    sealAssistant();
    return insertRows(html);
  }

  // Events lost to retention may have finished the block being streamed; the
  // suffix can deliver it again whole, so the partial bubble goes.
  function dropOpenAssistant() {
    if (!assistant) return;
    assistant.node.remove?.();
    shells.delete(assistant.node);
    assistant = null;
  }

  return {
    renderEvent,
    installRows: html => { sealAssistant(); return insertRows(html); },
    replaceRows,
    dropOpenAssistant,
    assistantOpen: () => assistant !== null,
    addNotice: text => append('notice', text),
    addError: text => append('error', text),
    clear,
    seed,
    anchor: () => anchor,
    dispose() { shells.clear(); toolRows.clear(); echoedPrompts.clear(); userBubbles.clear(); }
  };
}
