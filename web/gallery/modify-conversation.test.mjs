import { test } from "node:test";
import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { loadPageScript } from "./testdom.mjs";

const CONVERSATION = fileURLToPath(new URL("./modify-conversation.js", import.meta.url));

test("a mid-turn context failure advises checking saved changes in the live transcript", async () => {
  const page = loadPageScript([]);
  const mod = await page.loadModule(CONVERSATION);
  const messages = page.byId("messages");
  const transcript = mod.createTranscript({ messages });
  transcript.renderEvent({
    type: "extension_error",
    error: "attachment projection failed",
    attachment_failure: "context",
    turn_id: "turn-mid"
  });
  const error = messages.children.find(node => node.classList.contains("modify-message-error"));
  assert.ok(error, "the context failure renders a live error row");
  assert.match(error.textContent, /too large for the model’s context limit/);
  assert.match(error.textContent, /Check for saved changes before retrying with fewer files or a shorter message/);
  assert.doesNotMatch(error.textContent, /did not run/i, "an earlier request in the turn may already have run");
});
