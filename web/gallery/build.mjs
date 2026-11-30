// Copies the gallery page assets (index/new/detail/edit/... .css and .js) verbatim
// into internal/api/assets/gallery, which is go:embed-ed and served from the
// app origin under /assets/gallery/. No bundling or minification: the files
// are plain hand-written CSS/JS, and copying verbatim keeps
// the served bytes greppable by the Go tests that assert on rule/function
// presence.
//
// Each .js file is syntax-checked (node --check) before copying, so a slip in
// these hand-maintained scripts fails the asset build instead of surfacing as
// a broken page at runtime.
import { copyFileSync, existsSync, mkdirSync } from "node:fs";
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import path from "node:path";

const here = path.dirname(fileURLToPath(import.meta.url));
const outDir = path.join(here, "../../internal/api/assets/gallery");

mkdirSync(outDir, { recursive: true });

const files = [
  // tokens.css/components.css/components.js are the shared layer (av-xgik,
  // av-41se) and must be linked before the page sheets/scripts that build on
  // them.
  // api.js joins them (av-5imk): it is the one credentialed API client every
  // page script calls instead of building an Authorization header itself.
  "tokens.css", "components.css", "components.js", "api.js", "api-module.js",
  "artifact-opened.js", "artifact-stars-controller.js", "app-header-controller.js", "controllers.js", "copy-field-controller.js", "floating-header-controller.js", "clerk.js", "clerk-controller.js", "clerk-client.js", "clerk-appearance.js", "clerk-menu.js", "account-deletion-controller.js", "action-menu-controller.js", "outside-press.js", "modal-controller.js", "modal.js", "filter-sheet-controller.js", "unsaved-changes-controller.js", "editor-session.js",
  "event-scope.js", "menu-focus.js", "gallery-controller.js", "gallery-space-controller.js", "space-tabs-controller.js",
  "scroll-chrome.js", "scroll-chrome-controller.js",
  "relay-host-controller.js", "relay-request.js", "connections-controller.js", "connections.css",
  "index.css", "index.js", "gallery.js", "gallery-return.js", "gallery-widgets.js", "duplicate.js",
  "new.css", "new.js",
  "detail.css", "detail.js", "direct-open.js", "pip.js", "pip-placement.js",
  // Modify mode on the owner's artifact page (Exh-64uv): the shell and the
  // four feature modules modify-services.js wires together.
  "modify-mode.js", "modify-shell.css", "modify-shell.js", "modify-shell-controller.js", "modify-services.js",
  "modify-marks.js", "modify-geometry.js",
  "modify-composer.css", "modify-composer.js", "modify-voice.js",
  "modify-conversation.css", "modify-conversation.js", "modify-session.js",
  "modify-outcome.css", "modify-outcome.js",
  // The build handoff (package A) and the History panel (package B) of
  // Exh-xj41 arrive on their own branches; see `arriving` below.
  "modify-build.js", "modify-history.js",
  // The owner's share panel (av-6xjd) — an island on the detail page, loaded
  // only where the panel renders, which is only for the artifact's owner.
  "share.js",
  "state-api.js",
  // The runtime network-permission prompt (av-kmwj, av-6xvs), shared by the
  // detail viewer and the agent chat's preview pane. Listed before both, since
  // each installs it at load.
  "network-prompt.js",
  "inference-host.js", "ai-settings.js",
  "edit.css", "edit.js", "state.js", "state-operations.js", "state-export.js", "assets.js", "assets-export.js", "storage-import.js", "download.js", "versions.js",
  "tags.js", "color-picker-controller.js", "capability-popover-controller.js",
  "notfound.css", "notfound.js",
  // The account-settings surfaces: av-utap's /admin/users and av-qo05's
  // /profile. settings.css is named for the surface rather than for either
  // page, because the shell is what the two share — but the scripts are one
  // per page, since settings.js drives the admin table /profile does not
  // have and profile.js (av-4wyq) drives a deletion /admin/users must not.
  "settings.css", "settings.js", "profile.js", "agent-grants.js", "agent-settings-controller.js",
  // The conversation's shared pieces. agent.js, agent.css and agent-resize.js
  // went with the agent workspace page (Exh-xj41): the conversation is on the
  // artifact page now, and its transcript, questions and message actions are
  // the parts still loaded there.
  "session-preparation.js", "agent-questions.js", "message-actions.js",
  // The login page (av-q30x) works without script, being the one page a
  // not-yet-authenticated visitor has to be able to use. Its only script is
  // the descent module (Exh-vsw0), loaded on the one visit that animates; it
  // never touches the form.
  "login.css",
  "login-descent.css",
  "login-descent.js",
];

// Modules another Exh-xj41 package adds on its own branch. They are listed here
// so the integration commit copies them without a second edit to this file, and
// a branch that does not have them yet still builds its own assets.
const arriving = new Set(["modify-build.js", "modify-history.js"]);

for (const f of files) {
  const src = path.join(here, f);
  if (!existsSync(src) && arriving.has(f)) {
    console.log("Skipping " + f + ": another Exh-xj41 package lands it; integration copies it.");
    continue;
  }
  if (f.endsWith(".js")) {
    execFileSync(process.execPath, ["--check", src], { stdio: "inherit" });
  }
  copyFileSync(src, path.join(outDir, f));
}

console.log("Copied gallery page assets ->", path.relative(process.cwd(), outDir));
