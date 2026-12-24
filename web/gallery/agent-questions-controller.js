import { Controller } from '../stimulus/stimulus.js';
import { respondToInteraction } from './agent-interactions.js';
import { formatNumber, msg } from './messages.js';

function answerTo(question) {
  return {
    id: question.dataset.questionId,
    selected: [...question.querySelectorAll('[data-question-choice][aria-pressed="true"]')].map(button => button.value),
    text: question.querySelector('textarea').value.trim()
  };
}

function isAnswered(question) {
  const answer = answerTo(question);
  return answer.selected.length > 0 || answer.text !== '';
}

// One question shows at a time. Which one is kept in the markup alone, so the
// card keeps its place when the conversation moves it.
export default class extends Controller {
  static targets = ['question', 'progress', 'status', 'back', 'next', 'send', 'skipConfirmation', 'skipTrigger'];

  get position() { return this.questionTargets.findIndex(question => !question.hidden); }

  choose(event) {
    const choice = event.currentTarget;
    const question = choice.closest('[data-question-id]');
    const multi = question.dataset.multiSelect === 'true';
    const selected = choice.getAttribute('aria-pressed') !== 'true';
    if (!multi) {
      question.querySelectorAll('[data-question-choice]').forEach(button => button.setAttribute('aria-pressed', 'false'));
      question.querySelector('textarea').value = '';
      question.querySelector('details').open = false;
    }
    choice.setAttribute('aria-pressed', String(selected));
    this.edited();
  }

  edit(event) {
    const question = event.target.closest('[data-question-id]');
    if (question.dataset.multiSelect !== 'true') {
      question.querySelectorAll('[data-question-choice]').forEach(button => button.setAttribute('aria-pressed', 'false'));
    }
    this.edited();
  }

  edited() {
    this.statusTarget.textContent = '';
    this.questionTargets.forEach(question => question.removeAttribute('aria-invalid'));
    this.keepAnswering(false);
  }

  // The primary button and its shortcut: the next question, or after the last
  // one, the whole set.
  advance(event) {
    event.preventDefault();
    const position = this.position;
    const question = this.questionTargets[position];
    if (!isAnswered(question)) {
      this.statusTarget.textContent = msg('agentQuestions.unanswered');
      question.setAttribute('aria-invalid', 'true');
      question.querySelector('button, textarea').focus();
      return;
    }
    if (position < this.questionTargets.length - 1) return this.show(position + 1);
    return this.respond({ action: 'answer', answers: this.questionTargets.map(answerTo) });
  }

  back() { this.show(this.position - 1); }

  show(position) {
    const last = this.questionTargets.length - 1;
    this.edited();
    this.questionTargets.forEach((question, index) => { question.hidden = index !== position; });
    this.backTarget.hidden = position === 0;
    this.nextTarget.hidden = position === last;
    this.sendTarget.hidden = position !== last;
    this.progressTarget.textContent = msg('agentQuestions.position', {
      position: formatNumber(position + 1), total: formatNumber(last + 1),
    });
    // The whole card where it fits, and the start of the question regardless.
    // "Nearest" leaves an element taller than the view where it is, so the
    // short line at the top of the card is what brings a long question's start in.
    this.questionTargets[position].querySelector('legend').focus({ preventScroll: true });
    this.element.scrollIntoView({ block: 'nearest' });
    this.progressTarget.scrollIntoView({ block: 'nearest' });
  }

  keyDown(event) {
    if (event.isComposing || event.keyCode === 229) return;
    // Plain Enter writes a newline. The explicit shortcut is the primary button,
    // once per press: a held key must not run on through the set and send it.
    if (event.key !== 'Enter' || !(event.ctrlKey || event.metaKey)) return;
    event.preventDefault();
    if (!event.repeat) return this.advance(event);
  }

  skip() {
    if (this.questionTargets.some(isAnswered)) {
      this.skipConfirmationTarget.hidden = false;
      this.skipTriggerTarget.hidden = true;
      this.skipConfirmationTarget.querySelector('button').focus();
      return;
    }
    return this.confirmSkip();
  }

  confirmSkip() { return this.respond({ action: 'skip' }); }

  keepAnswering(focus = true) {
    this.skipConfirmationTarget.hidden = true;
    this.skipTriggerTarget.hidden = false;
    if (focus) this.skipTriggerTarget.focus();
  }

  focusOther(event) {
    if (event.target.open) event.target.querySelector('textarea').focus();
  }

  respond(body) {
    const card = this.element.closest('[data-interaction-id]');
    return respondToInteraction(card.dataset.sessionId, card.dataset.interactionId, body);
  }
}

// Chat redirection is a question-specific action, never a generic approval.
document.addEventListener('jigsmith:question-message', event => {
  const { sessionId, requestId, message, images, snippets } = event.detail;
  const card = document.getElementById('agent-interaction-' + requestId);
  if (card?.dataset.interactionKind !== 'questions') return;
  event.detail.response = respondToInteraction(sessionId, requestId, { action: 'message', message, images, snippets });
});
