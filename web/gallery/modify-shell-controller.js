import { Controller } from '../stimulus/stimulus.js';
import { connectModifyShell, parseModifyEntry, modifyEntryURL } from './modify-shell.js';
import { createModifyServices, enterModifyFromEntry } from './modify-services.js';
import { connectModifyHistory } from './modify-history.js';
import { startModifyBuild } from './modify-build.js';

/* Modify mode's Stimulus controller (Exh-64uv, Exh-xj41). Registered as
 * `modify-shell` and mounted by #modify-mode on the owner's artifact page.
 *
 * Three things happen here, in this order, because each depends on the one
 * before it:
 *
 *  1. The shell connects first, so the four feature modules can be handed
 *     callbacks that point back at it — the session's onRun is the shell's run
 *     state, its onQuestionReady is the shell's focus. modify-services.js is
 *     the one file that knows that wiring; the shell only knows the interfaces
 *     (design §5).
 *  2. The entry is read once. The detail page is reachable at ?modify=1,
 *     ?modify=1&build=1, ?conversation=SID and ?live=SID, and the old agent
 *     workspace's four jobs became those four addresses (Exh-xj41). Parsing
 *     happens here rather than in the shell so a layout transition can never
 *     re-read the URL, and the transient flags are deleted before anything is
 *     awaited, so a reload in Use stays in Use while a conversation link stays
 *     bookmarkable.
 *  3. The parsed entry is handed to the modules that do the work.
 *
 * Only this page renders the shell, so reaching here is the successful owner
 * initialization the query waits for. Nothing in this file talks to a session,
 * draws a mark or reloads the frame itself.
 */
export default class extends Controller {
  connect() {
    const root = this.element;
    this.shell = connectModifyShell({ root, services: null });
    this.services = createModifyServices({
      root,
      frame: root.querySelector('#modify-stage iframe'),
      artifactId: root.dataset.artifactId,
      shell: this.shell
    });
    this.shell.attachServices(this.services);
    this.history = connectModifyHistory({
      root,
      artifactId: root.dataset.artifactId,
      shell: this.shell,
      session: this.services.session,
      reuseAttachments: (conversationId, summaries) => this.services.reuseAttachments(conversationId, summaries)
    });
    this.services.attachHistory(this.history);
    this.shell.attachHistory(this.history);
    this.enterFromLocation();
  }

  // The URL's entry, spent once. A live id is only watched when the server has
  // already said it belongs here (data-modify-live-session); the raw `live` is
  // otherwise a transcript name, which is what a link to a settled run should
  // open.
  async enterFromLocation() {
    const location = window.location;
    const entry = parseModifyEntry(location?.search, {
      liveSession: this.element.dataset.modifyLiveSession || '',
      reloadSession: this.element.dataset.modifyReloadSession === 'true'
    });
    if (entry.kind === 'none') return;
    window.history?.replaceState?.(window.history.state, '', modifyEntryURL(location, entry));
    try {
      await enterModifyFromEntry({
        root: this.element,
        artifactId: this.element.dataset.artifactId,
        shell: this.shell,
        services: this.services,
        history: this.history,
        build: startModifyBuild,
        entry
      });
    } catch (error) {
      // Reading is best effort. A failed entry must leave the artifact usable,
      // and there is no chrome built for a load-time failure here: the
      // conversation panel reports its own "could not load" state.
      console.error('Could not open the conversation', error);
    }
  }

  disconnect() {
    this.history?.dispose?.();
    this.services?.dispose?.();
    this.shell?.dispose();
    this.shell = null;
    this.services = null;
    this.history = null;
  }
}
