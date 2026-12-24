import assert from "node:assert/strict";
import { test } from "node:test";
import { registerPermissions } from "./permissions.ts";

const origin = "https://api.example.com";
const reason = "Load the recipe list.";
const source = "c".repeat(64);
const sentinel = "sensitive-future-field";
const report = {
	permissions: {
		site: { approved: false, status: "ask", key: sentinel },
		downloads: { approved: true, status: "approved" },
		clipboard: { approved: false, status: "ask" },
		provider: { status: sentinel },
	},
	sites: [{ origin, decision: "undecided", direct: false, secret: sentinel }],
	reviews: ["actions", "sharing", sentinel],
	private_state: true,
	modify_actions: "private",
	state_write: sentinel,
	source_revision: source,
	version: 3,
	next_page: 1,
	accounts: [sentinel],
};

function setup(snapshot = report) {
	const tools = new Map();
	const paths = [];
	registerPermissions({ registerTool(tool) { tools.set(tool.name, tool); } }, async (method, path, body, signal) => {
		assert.equal(method, "GET");
		assert.equal(body, undefined);
		paths.push(path);
		if (snapshot instanceof Error) throw snapshot;
		return snapshot;
	}, () => "this/artifact");
	const inspect = tools.get("get_permissions");
	const request = tools.get("request_permission");
	assert.equal(inspect.exposure, "model-only");
	assert.equal(request.exposure, "model-only");
	const calls = [];
	async function ask(args, reply, signal = new AbortController().signal) {
		return request.execute("call", { reason, ...args }, signal, null, {
			ui: { input(title, raw, options) {
				calls.push({ title, payload: JSON.parse(raw), aborted: options.signal.aborted });
				return reply;
			} },
		});
	}
	return { paths, calls, ask, inspect: args => inspect.execute("call", args) };
}

test("permissions are a bounded, allowlisted projection of the session artifact", async () => {
	const { inspect, paths } = setup();
	const result = await inspect({ origin });
	assert.deepEqual(paths, ["/api/artifacts/this%2Fartifact/agent-permissions?origin=https%3A%2F%2Fapi.example.com"]);
	assert.ok(!JSON.stringify(result).includes(sentinel));
	assert.ok(!JSON.stringify(result).includes(source));
	const data = JSON.parse(result.content[0].text.split("\n\n").at(-1));
	assert.deepEqual(data.permissions.clipboard, { approved: false, status: "ask" });
	assert.equal(data.private_state, true);
	assert.equal(data.modify_actions, "private");
	assert.equal(data.next_page, 1);
	assert.deepEqual(data.reviews, ["sharing", "actions"]);
	await inspect({ page: data.next_page });
	assert.ok(paths[1].endsWith("?page=1"));
});

test("a request only reads, then waits on the exact typed suggestion and projects just the decision", async () => {
	for (const status of ["approved", "declined", "withdrawn", "reviewed"]) {
		const { paths, calls, ask } = setup();
		const result = await ask({ permission: "site", origin: "https://API.EXAMPLE.COM/" }, JSON.stringify({ status, secret: sentinel }));
		assert.equal(result.details.status, status);
		assert.equal(result.content[0].text.includes("save unfinished edits and reload"), status === "approved");
		assert.ok(!JSON.stringify(result).includes(sentinel));
		assert.ok(!JSON.stringify(result).includes(source));
		assert.equal(paths.length, 1);
		assert.deepEqual(calls, [{ title: "jigsmith:permission:v1", aborted: false, payload: {
			toolCallId: "call", permission: "site", origin, reason, sourceRevision: source, version: 3,
		} }]);
	}
});

test("no second prompt for a denied, covered, disabled, deferred or already granted decision", async () => {
	for (const status of ["denied", "deferred", "covered", "approved", "unavailable", sentinel]) {
		const { calls, ask } = setup({ ...report, permissions: { site: { status } } });
		const result = await ask({ permission: "site", origin });
		assert.ok(!JSON.stringify(result).includes(sentinel));
		assert.equal(result.details.status, status === sentinel ? "unavailable" : status);
		assert.equal(calls.length, 0);
	}
});

test("a handoff, an absent reply, cancellation and malformed replies never assert approval", async () => {
	const { ask, calls } = setup();
	for (const reply of [undefined, "Allow", "{}", "true", '{"status":"approved"}', '{"status":"unexpected"}']) {
		assert.equal((await ask({ permission: "sharing" }, reply)).details.status, "cancelled");
	}
	const abort = new AbortController();
	abort.abort();
	assert.equal((await ask({ permission: "clipboard" }, '{"status":"approved"}', abort.signal)).details.status, "cancelled");
	assert.equal(calls.length, 6);
	assert.ok(calls.every(call => call.payload.reviewOnly === true));
	assert.equal((await ask({ permission: "schedules" })).details.status, "unavailable");
	assert.equal(calls.length, 6);
});

test("invalid targets, unsafe reasons and API failures stay out of the dialog and errors", async () => {
	const { inspect, ask, paths, calls } = setup();
	for (const bad of ["", "https://*.example.org", "https://name:key@example.com", origin + "/secret", origin + "#", origin + "?secret", "file:///"]) {
		await assert.rejects(inspect({ origin: bad }), /exact origin/);
	}
	for (const args of [{ page: 0 }, { page: 1.5 }, { page: -1 }, { page: 1, origin }]) await assert.rejects(inspect(args));
	for (const args of [{ permission: "site" }, { permission: "ai", origin }, { permission: "network_unrestricted" },
		{ permission: "private_state" }, { permission: "clipboard", reason: "token=" + sentinel }, { permission: "site", origin, reason: "<script>" }]) {
		await assert.rejects(ask(args), error => !error.message.includes(sentinel));
	}
	assert.equal(paths.length, 0);
	assert.equal(calls.length, 0);
	await assert.rejects(setup(new Error(sentinel)).inspect({}), error => !error.message.includes(sentinel));
});

test("empty permission pages retain a bounded continuation without exposing omitted destinations", async () => {
	const { inspect, paths } = setup({ ...report, sites: [], omitted: true, next_page: 7 });
	const { content } = await inspect({});
	const page = JSON.parse(content[0].text.split("\n\n").at(-1));
	assert.equal(page.omitted, true);
	assert.deepEqual(page.sites, []);
	assert.equal(page.next_page, 7);
	await inspect({ page: page.next_page });
	assert.ok(paths[1].endsWith("?page=7"));
});
