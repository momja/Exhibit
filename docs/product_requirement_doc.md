# Jigsmith product requirements

## 1. Objective

Jigsmith is a personal library for small web tools. A self-contained tool made in
a chat today should still open years later without the chat, generator or site.

## 2. Ownership

People control their files, saved data, permissions and audience. They can inspect
and edit source, clear data, revoke access and take the tool out of Jigsmith.

## 3. Scope

An artifact is one HTML file with CSS and JavaScript. It runs in the visitor's
browser. Jigsmith hosts no per-artifact server, database or build pipeline.
External services remain dependencies of tools that use them.

## 4. Service

**4.1 Single write path.** Clients and agents change the library through the
[HTTP API](api.md#artifacts). Apply the same ownership checks and origin normalization
regardless of how a tool enters the library.

## 5. Saved data

Sync `localStorage` across devices without requiring artifact changes. Provide
saved data on the first synchronous read. Install storage support unconditionally
before scripts run. Keep `sessionStorage` separate and ephemeral.
Jigsmith does not sync the tool's external backend.

For ordinary storage the last write to a key wins. Two people editing a list stored under one key
can overwrite each other. Avoid promising collaborative editing.

[Hosted actions](hosted-actions.md) let an owner protect an app. Require
approval for the exact code and each agent. Apply one declared record change,
guard the commit with a revision, and return a conflict to the caller if the
data changed. Keep the same business rules usable in an exported HTML file.

## 6. Security model

- **6.1 Isolation.** Run untrusted tools on a separate origin in a sandboxed
  frame without access to the app session.
- **6.2 Network.** Scan for sites at import. Enforce per-tool approval with CSP.
  Block unknown sites before asking in Jigsmith's UI. Keep violation reports
  local and exempt non-network resources from approval. Warn that **Any site**
  can expose saved data. Only the owner can enable it.
- **6.3 Capabilities.** Ask separately at first use for downloads, clipboard, links,
  camera, microphone and location. Owners can revoke each permission.
  [AI calls](inference.md#who-may-call-and-who-pays) require owner approval
  and the paying viewer's consent. [Experimental connections](relay-connectors.md#using-a-connection)
  use each viewer's own account. Sharing results never shares credentials.
- **6.4 Residual risk.** A tool can imitate a login screen or send saved data to
  approved sites. Keep [permission prompts](security.md#21-the-runtime-permission-prompt-av-kmwj)
  outside the tool.

## 7. Sharing and export

- Named recipients can run the tool and save data. Only the owner edits the
  tool or its permissions. Each recipient gets separate data by default.
  In shared mode, all recipients can edit the owner's data. Switching back
  restores each person's separate data.
- Anyone holding the public link can view the tool and the owner's saved data
  without signing in. The public view cannot save changes. Only the link ID grants
  public access. Replacing the link invalidates the old one.
- Owners can download a single `.html` file with assets and no saved data.
  [Portable ZIP exports](relay-connectors.md#portable-exports) include saved
  data, which can contain private results from connected accounts.

## 8. User flows

- **8.1 Capture.** Upload or paste HTML, or snapshot a URL with optional asset
  vendoring. Refetch only on request. Failure leaves the tool unchanged.
- **8.2 Rediscover.** Organize with collections and tags. Search titles,
  visible source text and tags. Optional [widgets](widgets.md#what-a-widget-is) show read-only
  summaries. Clicking the card opens the tool.
- **8.3 Resume.** Save on a phone. Notify the tool open on a laptop through
  `storage` events. Offer a reload if needed. Never silently discard input.
- **8.4 Audit access.** Mark sharing on gallery cards. List and revoke named
  grants and the public link independently. Neither expires automatically.
- **8.5 Restore.** Version every source or widget change. Preview earlier code
  with the data it left behind. Warn that preview edits disappear. Confirm
  before restoring both as a new version. Preserve history and current permissions.
- **8.6 Built-in agent.** Start fresh by default. Reading History starts no session.
  To resume after the tool changes, offer a preview and make **Restore and
  continue** the primary choice. Also allow continuing with the current version.
- **8.7 Connect an agent.** [MCP](agent.md#external-agents-mcp) can edit owned
  tools and read saved data. Only approved actions can change data. Deleting
  tools and sharing stay outside its scope. Revocation stops the next request.
