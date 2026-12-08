import { msg } from './messages.js';

// The one-shot hand-off from New to Modify (Exh-xj41, package A).
//
// "Build with agent" creates an artifact first and then hands the brief to the
// artifact's own page: a visible v1 exists from the start, so a failed build,
// a question or the first turn all have a durable page to happen on, and the
// ordinary Edit/Delete recovery applies. What crosses from one page to the
// other is the person's own words, so it travels tab-locally in sessionStorage
// rather than in the URL — a URL is copied into this server's request log, the
// operator's proxy log and browser history.
//
// The record is keyed to the artifact it was collected for. A record left
// behind by an earlier attempt therefore cannot be spent on a different
// artifact, and it is removed before the prompt is admitted, so a reload or a
// back/forward cache restore cannot submit the same brief twice. Consumption is
// the whole point: one create, one send.

const BUILD_BRIEF_KEY = 'exhibit:modify-build-brief';

// The first prompt an artifact built this way travels with. It is shown as the
// person's own message and names the conversation in History, so it is said in
// their words: what to build, then the title and description verbatim. The
// agent already knows the artifact is a placeholder to replace.
const BUILD_INSTRUCTION = msg("modify.build.build_this_tool_replacing_the_placeholder");

// storeBuildBrief writes the hand-off record for one created artifact. It is
// the only writer of the key, and it may throw: the browser can refuse
// sessionStorage entirely (blocked site data, private mode, quota), and New has
// to be able to say so instead of navigating into a page with no brief on it.
export function storeBuildBrief({ artifactId, title = '', description = '' } = {}) {
  sessionStorage.setItem(BUILD_BRIEF_KEY, JSON.stringify({
    artifactId: String(artifactId ?? ''),
    title: String(title ?? ''),
    description: String(description ?? '')
  }));
}

// startModifyBuild restores a consumed brief as a draft, shows the conversation
// and submits it once through the composer's own admission gate. Its answer is
// whether a matching hand-off was consumed — the caller uses that to decide
// whether this visit is a build entry at all.
//
// Dependencies are the live shell and composer handles (design §5): the shell
// owns the surface, the composer owns the draft and the send. `build.available`
// is false when the agent cannot run here; the brief then stays untouched for a
// person to recover by hand, because an unavailable agent must never auto-send.
export async function startModifyBuild({ root, artifactId, shell, composer, build = {} } = {}) {
  if (build?.available === false) return false;
  // A page that cannot send (no agent inputs, only History) must not spend the
  // record: the brief is still the person's, and the artifact entry that can
  // use it has not been reached.
  if (!composer?.restoreDraft || !composer?.sendDraft) return false;
  const brief = takeBuildBrief(artifactId);
  if (!brief) return false;

  const find = id => root?.querySelector?.('#' + id) || document.getElementById?.(id) || null;
  const status = find('modify-build-status');
  const message = find('modify-build-message');
  const review = find('modify-build-review');

  // The draft is the brief, restored where the person can still edit it; the
  // conversation opens so the send they are about to see has somewhere to land.
  composer.restoreDraft({ text: buildPrompt(brief), marks: [] });
  shell?.openConversation?.({ source: 'build' });

  let result = null;
  try {
    result = await composer.sendDraft();
  } catch {
    result = { kind: 'rejected', message: msg("modify.build.could_not_send_your_brief_it") };
  }

  if (result?.kind === 'accepted' || result?.kind === 'queued') {
    setStatus(status, message, review, '', false);
    return true;
  }
  // Refused or uncertain: the words are still in the composer, which the
  // conversation covers. Say why here and offer the way back to them; nothing
  // is retried automatically, because the first request may already exist.
  setStatus(status, message, review,
    result?.message || msg("modify.build.your_brief_is_still_here_review"), true);
  review?.addEventListener?.('click', event => {
    event?.preventDefault?.();
    shell?.closeConversation?.();
    shell?.openComposer?.();
    setStatus(status, message, review, '', false);
  }, { once: true });
  return true;
}

// buildPrompt is the fixed instruction followed by the answers New collected.
// An empty title is left out rather than rendered as a blank line.
function buildPrompt({ title, description }) {
  const heading = title ? msg("modify.build.title", { title }) : '';
  return [BUILD_INSTRUCTION, heading, description].filter(part => part !== '').join('\n\n');
}

function setStatus(status, message, review, text, shown) {
  if (message) message.textContent = text;
  if (status) status.hidden = !shown;
  if (review) review.hidden = !shown;
}

// takeBuildBrief removes and returns the hand-off that belongs to this
// artifact, or null. A record that can never be used again — unreadable, or
// with no description to send — is dropped rather than left to be retried on
// every visit; a readable record for a different artifact is left alone,
// because it is that artifact's entry to consume.
function takeBuildBrief(artifactId) {
  let raw = null;
  try {
    raw = sessionStorage.getItem(BUILD_BRIEF_KEY);
  } catch {
    // Storage denied altogether: there is nothing to consume and nothing to
    // recover either.
    return null;
  }
  if (!raw) return null;

  let record = null;
  try {
    record = JSON.parse(raw);
  } catch {
    removeBuildBrief();
    return null;
  }
  if (!record || typeof record !== 'object') {
    removeBuildBrief();
    return null;
  }
  if (String(record.artifactId ?? '') !== String(artifactId ?? '')) return null;

  // Spent here, before the send: a reload or a cache restore must not repeat
  // the prompt, whatever the admission then decides.
  removeBuildBrief();
  const description = typeof record.description === 'string' ? record.description.trim() : '';
  if (description === '') return null;
  const title = typeof record.title === 'string' ? record.title.trim() : '';
  return { title, description };
}

function removeBuildBrief() {
  try {
    sessionStorage.removeItem(BUILD_BRIEF_KEY);
  } catch {
    /* nothing left to remove; the record cannot be read either */
  }
}
