// Copies the gallery page assets (index/new/detail/edit/... .css and .js) verbatim
// into internal/api/assets/gallery, which is go:embed-ed and served from the
// app origin under /assets/gallery/. No bundling or minification: the files
// are plain hand-written CSS/JS, and copying verbatim keeps
// the served bytes greppable by the Go tests that assert on rule/function
// presence.
//
// Each .js file is syntax-checked (node --check), and each .json file parsed,
// before copying, so a slip in these hand-maintained files fails the asset
// build instead of surfacing as a broken page at runtime.
import { copyFileSync, mkdirSync, readFileSync } from "node:fs";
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
  // Browser message lookup and its English catalog. The catalog is plain JSON,
  // imported as a JSON module, so the helper and its data ride the same
  // relative-import rules as the page scripts and need no bundler.
  "messages.js", "messages-en.json",
  "artifact-opened.js", "artifact-stars-controller.js", "artifact-export-controller.js", "library-look-controller.js", "app-header-controller.js", "controllers.js", "copy-field-controller.js", "floating-header-controller.js", "clerk.js", "clerk-controller.js", "clerk-client.js", "clerk-appearance.js", "clerk-menu.js", "account-deletion-controller.js", "action-menu-controller.js", "action-settings-controller.js", "outside-press.js", "modal-controller.js", "modal.js", "help-tip.js", "help-tip-controller.js", "filter-sheet-controller.js", "unsaved-changes-controller.js", "editor-session.js", "focus-reveal.js", "unknown-outcome.js", "settings-navigation-controller.js",
  "event-scope.js", "request-id.js", "menu-focus.js", "gallery-controller.js", "gallery-space-controller.js", "space-tabs-controller.js",
  "scroll-chrome.js", "scroll-chrome-controller.js",
  "access-review-controller.js", "reviewed-access.js", "relay-host-controller.js", "relay-request.js", "connections-controller.js", "connection-return.js", "connection-requests.js", "connections.css", "connections-picker.css",
  "index.css", "index.js", "gallery.js", "gallery-return.js", "gallery-widgets.js", "duplicate.js",
  "themes.css", "page-theme.js",
  "theme-picker.css",
  "new.css", "new.js",
  "home-editor-controller.js", "home-editor.css", "home-templates-controller.js", "home-preview.js", "home-generation.js",
  "detail.css", "detail.js", "preview-refresh.js", "state-feed.js", "direct-open.js", "pip.js", "pip-placement.js",
  // Modify mode on the owner's artifact page (Exh-64uv): the shell and the
  // four feature modules modify-services.js wires together.
  "modify-shell.css", "modify-shell.js", "modify-shell-controller.js", "modify-services.js",
  "modify-marks.js", "modify-geometry.js",
  "modify-attachments.js",
  "modify-composer.css", "modify-composer.js", "modify-voice.js",
  "modify-conversation.css", "modify-conversation.js", "modify-session.js", "modify-privacy.js", "modify-diagnostics.js",
  "modify-outcome.css", "modify-outcome.js",
  // The build handoff from /new and the History panel (Exh-xj41).
  "modify-build.js", "modify-history.js", "modify-float.js",
  // The owner's share panel (av-6xjd) — an island on the detail page, loaded
  // only where the panel renders, which is only for the artifact's owner.
  "share.js",
  "state-api.js",
  // The runtime network-permission prompt (av-kmwj, av-6xvs), shared by the
  // detail viewer and the agent chat's preview pane. Listed before both, since
  // each installs it at load.
  "network-prompt.js",
  "inference-host.js", "complete-payload.js", "image-metadata.js", "ai-settings.js",
  "edit.css", "edit.js", "theme-update-controller.js", "theme-strip-controller.js", "state.js", "state-operations.js", "state-export.js", "assets.js", "assets-export.js", "storage-import.js", "download.js", "transfer-status.js", "versions.js",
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
  // artifact page now, and its transcript, typed interactions and message
  // actions are the parts still loaded there.
  "session-preparation.js", "agent-interactions.js", "agent-questions-controller.js", "agent-api-connector-controller.js", "agent-permission-controller.js", "agent-theme-controller.js", "message-actions.js",
  // The login page (av-q30x) works without script, being the one page a
  // not-yet-authenticated visitor has to be able to use. Its only script is
  // the descent module (Exh-vsw0), loaded on the one visit that animates; it
  // never touches the form.
  "login.css",
  "login-descent.css",
  "login-descent.js",
];

for (const f of files) {
  const src = path.join(here, f);
  if (f.endsWith(".js")) {
    execFileSync(process.execPath, ["--check", src], { stdio: "inherit" });
  }
  if (f.endsWith(".json")) {
    JSON.parse(readFileSync(src, "utf8"));
  }
  copyFileSync(src, path.join(outDir, f));
}

console.log("Copied gallery page assets ->", path.relative(process.cwd(), outDir));
