import { test } from "node:test";
import assert from "node:assert/strict";
import { registerTheme } from "./theme.ts";

function themeTool() {
	let tool;
	const entries = [];
	registerTheme({
		registerTool(def) { tool = def; },
		appendEntry(customType, data) { entries.push({ customType, data }); }
	});
	return { tool, entries };
}

test("choose_theme records the call occurrence and shows the settings card", async () => {
	const { tool, entries } = themeTool();
	const controller = new AbortController();
	let token;
	const pending = tool.execute("call-1", {}, controller.signal, null, {
		ui: { input(title, payload, { signal }) {
			assert.equal(title, "jigsmith:theme:v1");
			const body = JSON.parse(payload);
			token = body.token;
			assert.equal(body.toolCallId, "call-1");
			assert.match(token, /^[0-9a-f-]{36}$/);
			assert.deepEqual(entries, [{ customType: "exhibit_theme_request", data: { toolCallId: "call-1", token } }]);
			assert.equal(signal, controller.signal);
			return Promise.resolve(JSON.stringify({ status: "selected", theme: "studio" }));
		} }
	});
	const result = await pending;
	assert.equal(result.details.jigsmith, "theme_chosen");
	assert.equal(result.details.exhibit, "theme_chosen");
	assert.equal(result.details.status, "selected");
	assert.equal(result.details.theme, "studio");
	assert.equal(result.details.cancelled, false);
	assert.match(result.content[0].text, /studio theme/);
});

test("cancel, abort and malformed replies leave the theme unchanged", async () => {
	for (const [reply, aborted, expired] of [[JSON.stringify({ status: "cancelled" }), false, false], [undefined, true, true], ["not json", false, false], [JSON.stringify({ status: "selected", theme: "not a theme" }), false, false]]) {
		const { tool } = themeTool();
		const controller = new AbortController();
		if (aborted) controller.abort();
		const result = await tool.execute("call-1", {}, controller.signal, null, {
			ui: { input: async () => reply }
		});
		assert.equal(result.details.jigsmith, "theme_chosen");
		assert.equal(result.details.exhibit, "theme_chosen");
		assert.equal(result.details.status, "cancelled");
		assert.equal(result.details.theme, "");
		assert.equal(result.details.cancelled, true);
		assert.equal(result.details.expired, expired);
		if (expired) assert.match(result.content[0].text, /interrupted before its result was confirmed/);
		else assert.match(result.content[0].text, /theme is unchanged/);
	}
});
