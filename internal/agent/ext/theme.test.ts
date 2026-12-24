import { test } from "node:test";
import assert from "node:assert/strict";
import { registerTheme } from "./theme.ts";

function themeTool() {
	let tool;
	registerTheme({ registerTool(def) { tool = def; } });
	return tool;
}

test("choose_theme shows the settings card and returns the selected canonical theme", async () => {
	const tool = themeTool();
	const controller = new AbortController();
	const pending = tool.execute("call-1", {}, controller.signal, null, {
		ui: { input(title, payload, { signal }) {
			assert.equal(title, "exhibit:theme:v1");
			assert.deepEqual(JSON.parse(payload), { toolCallId: "call-1" });
			assert.equal(signal, controller.signal);
			return Promise.resolve(JSON.stringify({ status: "selected", theme: "studio" }));
		} }
	});
	const result = await pending;
	assert.equal(result.details.exhibit, "theme_chosen");
	assert.equal(result.details.status, "selected");
	assert.equal(result.details.theme, "studio");
	assert.equal(result.details.cancelled, false);
	assert.match(result.content[0].text, /studio theme/);
});

test("cancel, abort and malformed replies leave the theme unchanged", async () => {
	for (const [reply, aborted, expired] of [[JSON.stringify({ status: "cancelled" }), false, false], [undefined, true, true], ["not json", false, false], [JSON.stringify({ status: "selected", theme: "not a theme" }), false, false]]) {
		const tool = themeTool();
		const controller = new AbortController();
		if (aborted) controller.abort();
		const result = await tool.execute("call-1", {}, controller.signal, null, {
			ui: { input: async () => reply }
		});
		assert.equal(result.details.exhibit, "theme_chosen");
		assert.equal(result.details.status, "cancelled");
		assert.equal(result.details.theme, "");
		assert.equal(result.details.cancelled, true);
		assert.equal(result.details.expired, expired);
		assert.match(result.content[0].text, /theme is unchanged/);
	}
});
