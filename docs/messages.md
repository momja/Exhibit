# Product messages

Every first-party word a person reads (page copy, accessibility text, page
metadata, prompts, notices and error messages) comes from a message catalog.
English (US) is the only catalog today, and every surface is already written
the way a translation needs: one whole message per sentence, a locale passed
in, and no number, date, list or plural formatted by hand.

## Catalogs

| File | Prefix | Read by |
|------|--------|---------|
| `internal/messages/en.templates.json` | `templates.` | Go templates |
| `internal/messages/en.server.json` | `server.` | Go handlers and packages |
| `internal/messages/en.runtime.json` | `runtime.` | JavaScript the server embeds (`__EXHIBIT_MESSAGE__`), the portable runner, export instructions |
| `internal/messages/en.cli.json` | `cmd.` | Operator commands |
| `web/gallery/messages-en.js` | the page area | Gallery and editor page scripts |

Keys are dotted lowerCamel segments: the area, then what the message says
(`server.api.profile.artifactCount`). Each file holds only its own prefix.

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
- **Counts are plural entries**, not `== 1` checks at the call site:

  ```json
  "server.api.profile.artifactCount": {
    "=0": "no artifacts",
    "one": "{count} artifact",
    "other": "{count} artifacts"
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
- **Lists, numbers, sizes, money and dates** are formatted by the locale:
  `messages.List`, `Number`, `Bytes`, `Dollars` and `Date` (pick a
  `DateStyle`, never a layout) in Go; `formatList` and `formatNumber` in page
  scripts.

## Using a message

Go templates:

```gotemplate
<h2>{{msg "templates.profile.deleteAccount"}}</h2>
<p>{{msgHTML "templates.profile.accountHolds" "artifacts" (tag "strong" .Account.Artifacts)}}</p>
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
mapped to a message before anyone reads it. Text written for a model rather
than a person (the agent's tool descriptions and system prompts, MCP tool
results) is also not catalogued: it is an instruction, not copy.

## Tests

`internal/messages/catalog_test.go` reads every Go call, template and embedded
script. It fails on a key that does not exist, a placeholder that is not
passed or one that is passed and never used, a plural entry used without
`count`, markup rendered as plain text, a key named for a piece of a sentence
(`…Prefix`, `…Suffix`), a message that starts or ends with a space, a printf
verb, a key nothing uses, and a key in the wrong file. Keys and value names
must be string literals so the test can read them.

`web/gallery/messages.test.mjs` holds the page-script catalog to the same
rules, including both keys of a `cond ? 'a' : 'b'` call.
