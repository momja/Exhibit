import { apiFetch } from './api-module.js';
import { msg } from './messages.js';

// Delivery and lifecycle belong here. Individual interaction controllers own
// their draft inputs; the server owns all durable state and rendered markup.
const messages = document.getElementById('messages');
const loadError = document.getElementById('interaction-load-error');
const loads = new Map();
const failedLoads = new Map();
const submissions = new Set();
const focusAfterResponse = new Set();
const controllers = new Set();
let activeSessionId;
let sessionGeneration = 0;

function isCurrent(sessionId, generation) {
  return sessionId === activeSessionId && generation === sessionGeneration;
}

function interactionCard(requestId) {
  return document.getElementById('agent-interaction-' + requestId);
}

// An owner reply and its stream event can arrive in either order, or one
// can be lost. Only the first transition to a saved result updates the
// preview. Opening a past conversation must not replay old decisions.
function notifySavedPermission(previous, current) {
  if (!previous || current?.dataset.interactionKind !== 'permission' ||
      previous.dataset.sessionId !== current.dataset.sessionId) return;
  const selector = '[data-permission][data-decision-committed]';
  const result = current.querySelector(selector);
  if (!result || previous.querySelector(selector)) return;
  // Stop can retire a waiter after the save. Reconciliation can instead
  // report that the owner has since withdrawn the permission.
  const state = current.dataset.interactionState;
  const detail = { permission: result.dataset.permission, approved: state === 'completed' || state === 'expired' };
  document.dispatchEvent(new CustomEvent('jigsmith:permission-saved', { detail }));
}

// Linking changes what the artifact may reach. Like a saved permission, only
// the first transition to it counts, however the result arrived.
function notifyLinkedConnection(previous, current) {
  if (!previous || current?.dataset.interactionKind !== 'api-connector' ||
      previous.dataset.sessionId !== current.dataset.sessionId) return;
  if (!current.querySelector('[data-connected]') || previous.querySelector('[data-connected]')) return;
  document.dispatchEvent(new CustomEvent('jigsmith:connection-linked'));
}

function changeSession(sessionId) {
  if (sessionId === activeSessionId) return;
  const previous = activeSessionId;
  activeSessionId = sessionId;
  sessionGeneration++;
  controllers.forEach(controller => controller.abort());
  controllers.clear();
  loads.clear();
  failedLoads.clear();
  focusAfterResponse.clear();
  if (loadError) loadError.hidden = true;
  if (previous) messages.querySelectorAll('[data-interaction-id]').forEach(card => {
    if (card.dataset.sessionId !== previous || card.dataset.pending !== 'true') return;
    card.dataset.pending = 'false';
    card.querySelectorAll('input[type="password"]').forEach(field => { field.value = ''; });
    card.querySelectorAll('input, textarea, button').forEach(field => { field.disabled = true; });
    card.querySelector('.interaction-status').textContent = msg('agentInteractions.conversationEnded');
  });
}

document.addEventListener('jigsmith:agent-session-changed', event => changeSession(event.detail.sessionId));
document.addEventListener('htmx:before:swap', event => {
  const request = event.detail?.ctx?.interactionRequest;
  if (request && !isCurrent(request.sessionId, request.generation)) event.preventDefault();
});

function requestPath(sessionId, requestId) {
  return '/api/agent/sessions/' + encodeURIComponent(sessionId) + '/interactions/' + encodeURIComponent(requestId);
}

export function refreshInteraction(sessionId, requestId, revision = 0) {
  const generation = sessionGeneration;
  if (!isCurrent(sessionId, generation)) return Promise.resolve();
  const key = sessionId + '/' + requestId;
  const task = (loads.get(key) || Promise.resolve()).then(async () => {
    if (!isCurrent(sessionId, generation)) return;
    const existing = interactionCard(requestId);
    // A replay must not replace a draft or revive a resolved form. Revision 0
    // forces reconciliation after POST, including when its SSE event is lost.
    if (revision && existing && Number(existing.dataset.revision) >= revision) return;
    const restoreFocus = existing?.contains(document.activeElement) || focusAfterResponse.has(key);
    const controller = new AbortController();
    controllers.add(controller);
    try {
      await htmx.ajax('GET', requestPath(sessionId, requestId), {
        source: messages,
        interactionRequest: { sessionId, generation },
        target: existing || messages,
        swap: existing ? 'outerHTML' : 'beforeend',
        async fetch(path, options) {
          const response = await apiFetch(path, { ...options, signal: controller.signal });
          if (!isCurrent(sessionId, generation)) throw new Error('Conversation ended');
          if (!response.ok) throw new Error('Interaction unavailable');
          return response;
        }
      });
      if (!isCurrent(sessionId, generation)) return;
      failedLoads.delete(key);
      if (loadError) loadError.hidden = failedLoads.size === 0;
      const updated = interactionCard(requestId);
      notifySavedPermission(existing, updated);
      notifyLinkedConnection(existing, updated);
      if (!existing) updated?.scrollIntoView({ block: 'start' });
      // A recovery refresh may replace a still-pending private form. Keep
      // focus on its card unless the person moved to another part of the page.
      if (restoreFocus && (!document.activeElement || document.activeElement === document.body || existing?.contains(document.activeElement))) {
        updated?.focus({ preventScroll: true });
      }
      focusAfterResponse.delete(key);
    } finally {
      controllers.delete(controller);
    }
  }).catch(() => {
    if (isCurrent(sessionId, generation)) {
      failedLoads.set(key, { sessionId, requestId });
      if (loadError) loadError.hidden = false;
    }
  }).finally(() => { if (loads.get(key) === task) loads.delete(key); });
  loads.set(key, task);
  return task;
}

document.addEventListener('jigsmith:agent-event', event => {
  const { event: agentEvent, sessionId } = event.detail;
  if (activeSessionId === undefined && sessionId) changeSession(sessionId);
  if (sessionId !== activeSessionId) return;
  if (agentEvent.type === 'jigsmith_interaction' && sessionId) {
    return refreshInteraction(sessionId, agentEvent.requestId, agentEvent.revision);
  }
  if (agentEvent.type === 'jigsmith_session_closed') changeSession(null);
});

document.getElementById('interaction-retry')?.addEventListener('click', () => {
  return Promise.all([...failedLoads.values()].map(item => refreshInteraction(item.sessionId, item.requestId)));
});

// Every type uses the same owner-authenticated action path. Only a type's
// controller decides which typed action to submit; free text is not approval.
function announceThemeSaved(kind, body, requestId) {
  if (kind !== 'theme' || body?.action !== 'choose') return;
  document.body?.dispatchEvent(new CustomEvent('jigsmith:library-look-changed', { detail: { requestId } }));
}

export async function respondToInteraction(sessionId, requestId, responseBody) {
  const generation = sessionGeneration;
  if (!isCurrent(sessionId, generation)) return false;
  const key = sessionId + '/' + requestId;
  const card = interactionCard(requestId);
  if (!card || card.dataset.pending !== 'true' || submissions.has(key)) return false;
  submissions.add(key);
  const focusedField = document.activeElement;
  if (card.contains(focusedField)) focusAfterResponse.add(key);
  const status = card.querySelector('.interaction-status');
  const kind = card.dataset.interactionKind;
  const fields = [...card.querySelectorAll('input, textarea, button')];
  const enabledFields = fields.filter(field => !field.disabled);
  fields.forEach(field => { field.disabled = true; });
  card.setAttribute('aria-busy', 'true');
  status.textContent = msg('agentInteractions.sending');
  let failureMessage = msg('agentInteractions.sendFailed');
  try {
    const retryStream = kind === 'questions' && card.dataset.retryStream;
    const response = retryStream ? null : await apiFetch(requestPath(sessionId, requestId), {
      method: 'POST', body: JSON.stringify({ ...responseBody, revision: Number(card.dataset.revision) })
    });
    if (!isCurrent(sessionId, generation)) return false;
    if (!response?.ok) {
      const data = response ? await response.json().catch(() => ({})) : {};
      if (!isCurrent(sessionId, generation)) return false;
      if (retryStream || (kind === 'questions' && data.code === 'question_paused' && data.request_id === requestId)) {
        const detail = { sessionId, requestId, streamId: retryStream || data.stream_id, responseBody,
          questions: [...card.querySelectorAll('[data-question-id]')].map(field => ({
            id: field.dataset.questionId, question: field.querySelector('legend').textContent,
            options: [...field.querySelectorAll('[data-question-choice]')].map(choice => ({
              label: choice.value, description: choice.querySelector?.('.question-option-description')?.textContent
            }))
          })) };
        document.dispatchEvent(new CustomEvent('jigsmith:resume-question', { detail }));
        if (detail.response) {
          const result = await detail.response;
          if (!isCurrent(sessionId, generation)) return false;
          if (!result.ok) {
            if (result.retired) card.dataset.pending = 'false';
            if (result.retryStream) card.dataset.retryStream = result.retryStream;
            failureMessage = result.message || failureMessage;
            throw new Error(failureMessage);
          }
          focusAfterResponse.delete(key);
          card.dataset.pending = 'false';
          status.textContent = msg('agentInteractions.responseSent');
          return true;
        }
      }
      const retired = ['interaction_stale', 'interaction_closed', 'interaction_stopping'].includes(data.code);
      if (retired || !response || response.status === 404) {
        card.dataset.pending = 'false';
        status.textContent = msg('agentInteractions.noLongerWaiting');
        resolved(sessionId, requestId);
        if (response && response.status !== 404) await refreshInteraction(sessionId, requestId);
        return false;
      }
      if (data.code === 'interaction_delivery_pending') {
        // The decision is saved. Never re-enable a credential form as though
        // approval failed; canonical markup offers explicit redelivery.
        status.textContent = msg('agentInteractions.decisionSaved');
        announceThemeSaved(kind, responseBody, requestId);
        await refreshInteraction(sessionId, requestId);
        return false;
      }
      if (data.code === 'permission_changed') {
        // A new disclosure needs a new click. Do not resubmit or leave
        // the obsolete Allow button enabled while the refresh is pending.
        status.textContent = data.error || failureMessage;
        await refreshInteraction(sessionId, requestId);
        const updated = interactionCard(requestId);
        if (isCurrent(sessionId, generation) && updated?.querySelector('button[value="allow"]')) {
          updated.querySelector('.interaction-status').textContent = status.textContent;
          // The new warning may be taller. Start at the disclosure again
          // unless the owner moved elsewhere while it was loading.
          if (updated.contains(document.activeElement)) updated.scrollIntoView({ block: 'start' });
        }
        return false;
      }
      failureMessage = data.error || failureMessage;
      throw new Error(failureMessage);
    }
    card.dataset.pending = 'false';
    status.textContent = msg('agentInteractions.responseSent');
    announceThemeSaved(kind, responseBody, requestId);
    resolved(sessionId, requestId);
    await refreshInteraction(sessionId, requestId);
    return true;
  } catch (error) {
    if (!isCurrent(sessionId, generation)) return false;
    status.textContent = failureMessage;
    focusAfterResponse.delete(key);
    if (card.dataset.pending === 'true') {
      enabledFields.forEach(field => { field.disabled = false; });
      if (focusedField?.isConnected && card.contains(focusedField) &&
          (!document.activeElement || document.activeElement === document.body || card.contains(document.activeElement))) {
        focusedField.focus();
      }
    }
    return false;
  } finally {
    submissions.delete(key);
    card.removeAttribute('aria-busy');
  }
}

function resolved(sessionId, requestId) {
  document.dispatchEvent(new CustomEvent('jigsmith:interaction-resolved', { detail: { sessionId, requestId } }));
}
