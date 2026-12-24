# Product messages

Every first-party word a person reads (page copy, accessibility text, page
metadata, prompts, notices and error messages) comes from a message catalog.
English (US) is the only catalog today, and every surface is already written
the way a translation needs: one whole message per sentence, a locale passed
in, and no number, date, list or plural formatted by hand.

## Catalogs

The catalogs are plain JSON data, not code: a translator, or a translation
tool, can read and write them without knowing Go or JavaScript. They are split
by who renders the message, because each reader loads its catalog differently.

| File | Prefix | What it holds | Read by |
|------|--------|---------------|---------|
| `internal/messages/en.templates.json` | `templates.` | Server-rendered page copy: headings, labels, buttons, dialogs, accessibility text | Go `html/template` pages and partials, through `msg`/`msgHTML` |
| `internal/messages/en.server.json` | `server.` | Text Go code produces at request time: API errors, notices, page titles, values a template shows | Go handlers and packages, through `messages.Text`/`HTML` |
| `internal/messages/en.runtime.json` | `runtime.` | Text in JavaScript the server writes into documents it serves: the render preamble inside an artifact (permission and storage errors an artifact's code sees), the portable runner and its README, export instructions | The server, which replaces `__JIGSMITH_MESSAGE__("key")` with the message when it embeds the script |
| `internal/messages/en.cli.json` | `cmd.` | Operator command output | `cmd/server` subcommands |
| `web/gallery/messages-en.json` | the page area | Copy that page scripts set after load: statuses, confirmations, errors | Gallery and editor page scripts, through `msg` in `web/gallery/messages.js`, which imports the file as a JSON module |

The four `internal/messages` files are embedded in the binary. The page-script
catalog is served from the app origin beside the scripts that read it, so a
page loads only browser copy and the server's copy never reaches the browser.

Keys are dotted lowerCamel segments: the area, then what the message says
(`server.api.profile.artifactCount`). Each file holds only its own prefix.

## Entries

Every entry is an object with a `description` for its translator, saying who
reads the message, where it appears, and what each value is. The description
names every placeholder as written, `{name}`. A key and an
English sentence cannot say whether "Open" is a button or a status, or whether
`{name}` is a person or a file; the description does.

```json
"templates.agentAPIConnector.trust": {
  "message": "I trust {origin} with my key.",
  "description": "Checkbox the person ticks before approving. {origin} is the destination web address, shown in bold."
}
```

A description is required in the English catalogs, which are the source a
translation starts from. A translated catalog holds the same keys and may
leave descriptions out.

Product terms keep one translation everywhere. Descriptions use them as
defined here:

| Term | Meaning |
|------|---------|
| artifact | A self-contained web page saved in a library. Reserve “tool” for software tools, such as those an agent calls. |
| library | One person's collection of artifacts. |
| gallery | The pages that list artifacts as cards. |
| glance | An artifact’s read-only preview on its gallery card or in a public embed. Use “vista rápida” in Spanish. Keep API identifiers such as `widget_conflict` unchanged. |
| Home Screen widget | An artifact’s widget on an iPhone or iPad Home Screen. Use “widget” when the platform is clear. |
| saved data | What an artifact stores for itself (its `localStorage`), kept on the server. |
| action, app action | A named change to an artifact's saved data that runs on the server once the owner approves it. |
| device | A phone or tablet paired with a Jigsmith server through the Jigsmith app. |
| Modify | The built-in agent chat on an artifact's page. A feature name that is also its button label. |
| share, public link | Access given to named accounts, or to anyone holding one link. |
| connection, connector | A person's account at another service that Jigsmith can use for an artifact. |
| relay | Jigsmith making an approved web request on an artifact’s behalf. |
| Jigsmith | The product name. Not translated. |

## Writing a message

- **A message is a whole sentence, or a whole label.** Never build copy by
  joining messages, by appending punctuation, or by putting one message
  inside another. Word order, agreement and punctuation differ between
  languages, so a translator must see the sentence whole.
- **Values are named placeholders**, `{title}`, never printf verbs. The caller
  passes them by name, so a translation can reorder them.
- **Wording that changes with a value is separate messages.** When the text
  changes with a word rather than a number (camera or microphone, saved data
  or assets), write one whole message per case and choose between them in
  code. A server-rendered prompt whose case is known only in the browser
  renders every variant and lets the script show one (`hidden`).
- **Counts are plural entries**, not `== 1` checks at the call site. Their
  forms replace `message`:

  ```json
  "server.api.profile.artifactCount": {
    "=0": "no artifacts",
    "one": "{count} artifact",
    "other": "{count} artifacts",
    "description": "In the Account section of Settings, how many artifacts the account holds. {count} is the number."
  }
  ```

  The forms are CLDR plural categories (`zero`, `one`, `two`, `few`, `many`,
  `other`), and `other` is required. `=N` matches one exact value first, as
  in ICU MessageFormat. A plural entry needs a `{count}` value, which is
  formatted with the locale's digit grouping.
- **Markup inside a sentence** goes in the value, not the message. A message
  may contain only `<em>`, `<strong>` and `<br>`. In templates, render it with
  `msgHTML` and pass elements built with `tag` or a partial with `render`;
  in page scripts, use `msgFragment` with DOM nodes as values.
- **Quoted values.** Plain-text output (errors, CLI lines) that names a
  value someone else chose, such as a title, path or URI, passes it through
  `strconv.Quote`, as `%q` did, so a newline or quotation mark in it cannot
  forge a line. The message does not add its own quotation marks, and its
  description says the value arrives quoted.
- **Lists, numbers, sizes, money and dates** are formatted by the locale:
  `messages.List`, `Number`, `Bytes`, `Dollars` and `Date` (pick a
  `DateStyle`, never a layout) in Go, and `number` for a quantity a
  template shows, inside or outside a message; `formatList`,
  `formatNumber` (which takes `Intl.NumberFormat` options for decimals or
  percent) and `formatDateTime` in page scripts. For anything a person
  reads, never `toFixed` or `toLocaleString()` with the browser's default
  locale.

## Using a message

Go templates:

```gotemplate
<h2>{{msg "templates.profile.deleteAccount"}}</h2>
<p>{{msgHTML "templates.profile.accountHolds" "count" .Account.ArtifactCount}}</p>
```

Go code passes a locale first: `requestLocale(r)` in a handler, and
`messages.EnglishUS` where no request is in scope:

```go
messages.Text(requestLocale(r), "server.api.oauth.signInToConnect")
messages.Text(loc, "server.api.gallery.shareLabelGranted", "count", grants)
```

Page scripts import from `web/gallery/messages.js`:

```js
import { msg, msgFragment, formatList } from './messages.js';
status.textContent = msg('state.summary', { count: live });
status.replaceChildren(msgFragment('new.saved', { link }));
```

The locale comes from the page's `<html lang>`, which every page renders with
`{{lang}}` (`en-US` today). The runner's pages do the same.

## What is not a product message

User-authored content, protocol identifiers (header names, confirmation
phrases the server compares), log lines, and internal error text that is
mapped to a message before anyone reads it.

Text written for a model rather than a person is not catalogued either: the
agent's system prompts and tool descriptions, and what the MCP server returns
to a connected agent. It is an instruction, and translating it changes what
the model does rather than what a person reads. The model already answers the
person in their own language, whatever language its tools speak. Where an MCP
result passes on an API error, that error is a `server.` message in the
request's locale, which for an agent is the default.

## Tests

`internal/messages/catalog_test.go` reads every Go call, template and embedded
script. It fails on an entry with no description, a description that does not
name each placeholder, a key that does not exist, a placeholder that is not
passed or one that is passed and never used, a plural entry used without
`count`, markup rendered as plain text, a key named for a piece of a sentence
(`…Prefix`, `…Suffix`), a message that starts or ends with a space, a printf
verb, a key nothing uses, and a key in the wrong file. Keys and value names
must be string literals so the test can read them.

`web/gallery/messages.test.mjs` holds the page-script catalog to the same
rules, including both keys of a `cond ? 'a' : 'b'` call. A key it cannot
read, such as one held in a variable, fails rather than going unchecked.
