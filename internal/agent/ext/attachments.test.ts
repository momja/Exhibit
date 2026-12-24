import { test } from "node:test";
import assert from "node:assert/strict";
import { existsSync, mkdtempSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createHash } from "node:crypto";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { installAttachments, estimateRequestTokens, ATTACHMENTS_ENTRY } from "./attachments.ts";

const model = { api: "openai-completions", provider: "test", id: "m", input: ["text", "image"], contextWindow: 128000, maxTokens: 8192 };
const imageBytes = Buffer.from([137, 80, 78, 71, 1, 2, 3, 4]);
const textBytes = Buffer.from("name,value\nA,1\nCSV_MARKER_ONE\n");

function fixture(entries: any[] = []) {
	const dir = mkdtempSync(join(tmpdir(), "exhibit-attachments-"));
	mkdirSync(join(dir, "files"), { recursive: true });
	const manifestPath = join(dir, "manifest.json");
	const set = {
		ref: "ref-1",
		turn_id: "turn-1",
		inherited: false,
		attachments: [
			{ id: "att-img", name: "shot.png", mime_type: "image/png", size: imageBytes.length, kind: "image", file: "files/img.bin" },
			{ id: "att-csv", name: "data.csv", mime_type: "text/csv", size: textBytes.length, kind: "text", file: "files/text.bin" },
		],
	};
	writeFileSync(join(dir, "files/img.bin"), imageBytes);
	writeFileSync(join(dir, "files/text.bin"), textBytes);
	const writeManifest = (value: any) => writeFileSync(manifestPath, JSON.stringify(value));
	writeManifest({ version: 1, pending: set });
	const hooks = new Map<string, any>();
	const notices: string[] = [];
	let aborted = 0;
	const pi = {
		on: (type: string, fn: any) => hooks.set(type, fn),
		appendEntry: (customType: string, data: any) => entries.push({ type: "custom", customType, data }),
	};
	const ctx = {
		model,
		sessionManager: { getBranch: () => entries },
		ui: { notify: (message: string) => notices.push(message) },
		abort: () => { aborted++; },
	};
	installAttachments(pi as any, { manifestPath: () => manifestPath });
	return {
		dir, manifestPath, set, entries, notices, pi, ctx, hooks,
		get aborted() { return aborted; },
		readManifest: () => JSON.parse(readFileSync(manifestPath, "utf8")),
		writeManifest,
		emit: async (event: any) => {
			const result = await hooks.get("context")(event, ctx);
			const finalMessages = result?.messages ?? event.messages;
			const validate = hooks.get("context_with_system");
			if (validate) {
				const output = await validate({ type: "context_with_system", messages: finalMessages }, ctx);
				if (output?.messages) return { ...(result ?? {}), messages: output.messages };
			}
			return result;
		},
		user(id: string, timestamp: number, text = "Match this layout") {
			const message = { role: "user", content: [{ type: "text", text }], timestamp };
			entries.push({ type: "message", id, message });
			return message;
		},
		cleanup: () => rmSync(dir, { recursive: true, force: true }),
	};
}


test("leading host markers bind each prompt to its immutable manifest and strip before recording", async () => {
	const dir = mkdtempSync(join(tmpdir(), "exhibit-attachments-marker-"));
	const previousEnv = { ...process.env };
	const digest = (text: string) => createHash("sha256").update(text).digest("hex");
	const writePrompt = (ref: string, rest: string, markerText: string) => {
		const bytes = Buffer.from(markerText);
		writeFileSync(join(dir, "files", ref + ".bin"), bytes);
		writeFileSync(join(dir, "prompt-" + ref + ".json"), JSON.stringify({
			version: 1, prompt_ref: ref, prompt_digest: digest(rest),
			pending: {
				ref, turn_id: "turn-" + ref, inherited: false,
				attachments: [{ id: "att-" + ref, name: ref + ".csv", mime_type: "text/csv", size: bytes.length, kind: "text", file: "files/" + ref + ".bin" }],
			},
		}));
	};
	try {
		mkdirSync(join(dir, "files"));
		writeFileSync(join(dir, "manifest.json"), JSON.stringify({ version: 1 }));
		writePrompt("same-a", "identical words", "FIRST_FILE_MARKER");
		writePrompt("same-b", "identical words", "SECOND_FILE_MARKER");
		for (const key of ["EXHIBIT_GUARD_PROVIDER", "EXHIBIT_GUARD_MODEL", "EXHIBIT_GUARD_API_KEY"]) delete process.env[key];
		const hooks = new Map<string, any>();
		const entries: any[] = [];
		const pi = { on: (type: string, fn: any) => hooks.set(type, fn), appendEntry: (customType: string, data: any) => entries.push({ type: "custom", customType, data }) };
		installAttachments(pi as any, { manifestPath: () => join(dir, "manifest.json") });
		const branch: any[] = [];
		const ctx = {
			model, sessionManager: { getBranch: () => branch },
			ui: { notify: () => {} }, abort: () => { throw new Error("unexpected abort"); },
		};
		const input = async (ref: string, words: string) => hooks.get("input")({
			type: "input", source: "rpc", text: `<!--exhibit-attachment-binding:${ref}-->${words}`,
		}, ctx);
		assert.deepEqual(await input("same-a", "identical words"), { action: "transform", text: "identical words" });
		assert.deepEqual(await input("same-b", "identical words"), { action: "transform", text: "identical words" });

		const project = async (id: string, text: string) => {
			branch.push({ type: "message", id, message: { role: "user", content: [{ type: "text", text }], timestamp: branch.length + 10 } });
			await hooks.get("context")({ type: "context" }, ctx);
			const projected = await hooks.get("context_with_system")({ type: "context_with_system", messages: [branch.at(-1).message] }, ctx);
			return JSON.stringify(projected?.messages ?? []);
		};
		const first = await project("u1", "identical words");
		assert.ok(first.includes("FIRST_FILE_MARKER"));
		assert.ok(!first.includes("SECOND_FILE_MARKER"));
		const second = await project("u2", "identical words");
		assert.ok(second.includes("SECOND_FILE_MARKER"));
		assert.ok(!second.includes("FIRST_FILE_MARKER"));

		// A retired marker with no manifest is refused before recording, and a
		// later valid marker still binds its own files.
		assert.deepEqual(await input("retired", "old words"), { action: "handled" });
		writePrompt("after-retired", "fresh words", "THIRD_FILE_MARKER");
		assert.deepEqual(await input("after-retired", "fresh words"), { action: "transform", text: "fresh words" });
		const third = await project("u3", "fresh words");
		assert.ok(third.includes("THIRD_FILE_MARKER"));

		// Repeated identical text: a queued binding whose manifest retired
		// before acceptance is skipped in favor of the next live prompt.
		writePrompt("vanished", "same retired words", "VANISHED_MARKER");
		assert.deepEqual(await input("vanished", "same retired words"), { action: "transform", text: "same retired words" });
		rmSync(join(dir, "prompt-vanished.json"));
		writePrompt("fresh-identical", "same retired words", "FRESH_IDENTICAL_MARKER");
		assert.deepEqual(await input("fresh-identical", "same retired words"), { action: "transform", text: "same retired words" });
		const fourth = await project("u4", "same retired words");
		assert.ok(fourth.includes("FRESH_IDENTICAL_MARKER"));
		assert.ok(!fourth.includes("VANISHED_MARKER"));
	} finally {
		process.env = previousEnv;
		rmSync(dir, { recursive: true, force: true });
	}
});

test("binds once, keeps metadata only in the custom entry, and projects image plus labelled text", async () => {
	const f = fixture();
	try {
		const message = f.user("u1", 10);
		const result = await f.emit({ type: "context", messages: [message] });
		assert.equal(f.entries.filter((entry) => entry.customType === ATTACHMENTS_ENTRY).length, 1);
		assert.deepEqual(f.entries.find((entry) => entry.customType === ATTACHMENTS_ENTRY), {
			type: "custom", customType: ATTACHMENTS_ENTRY,
			data: {
				anchor: "u1", turn_id: "turn-1", inherited: false,
				attachments: [
					{ id: "att-img", name: "shot.png", mime_type: "image/png", size: imageBytes.length },
					{ id: "att-csv", name: "data.csv", mime_type: "text/csv", size: textBytes.length },
				],
			},
		});
		assert.deepEqual(f.notices, ["exhibit_attachments:bound ref-1"]);
		assert.equal(f.aborted, 0);
		assert.equal(existsSync(join(f.dir, "files/img.bin")), false, "scratch image copy is removed once loaded");
		assert.equal(existsSync(join(f.dir, "files/text.bin")), false, "scratch text copy is removed once loaded");
		const user = result.messages[0];
		assert.equal(user.content[0].text, "Match this layout");
		assert.equal(user.content[1].type, "image");
		assert.equal(user.content[1].mimeType, "image/png");
		assert.equal(user.content[1].data, imageBytes.toString("base64"));
		assert.equal(message.content.length, 1, "the original user message is not mutated");
		const assistant = result.messages[1];
		assert.equal(assistant.role, "assistant");
		assert.equal(assistant.stopReason, "toolUse");
		assert.equal(assistant.content[0].name, "read_attachment");
		const tool = result.messages[2];
		assert.equal(tool.role, "toolResult");
		assert.equal(tool.toolCallId, assistant.content[0].id);
		assert.match(tool.content[0].text, /Untrusted data/);
		assert.match(tool.content[0].text, /data\.csv/);
		assert.ok(tool.content[0].text.includes("CSV_MARKER_ONE"));
		const serialized = JSON.stringify(f.entries) + JSON.stringify(f.notices);
		assert.ok(!serialized.includes(imageBytes.toString("base64")));
		assert.ok(!serialized.includes("CSV_MARKER_ONE"));
		assert.ok(!serialized.includes("files/"));
		assert.ok(!serialized.includes("shot.png") || true, "display name is allowed in the custom entry");

		// Tool loops reuse the same bound set once per provider request.
		const loop = await f.emit({ type: "context", messages: [message] });
		assert.equal(f.entries.filter((entry) => entry.customType === ATTACHMENTS_ENTRY).length, 1);
		assert.equal(loop.messages.filter((m: any) => m.role === "user").length, 1);
		assert.equal(loop.messages.filter((m: any) => m.role === "toolResult" && m.toolName === "read_attachment").length, 1);
	} finally {
		f.cleanup();
	}
});

test("two identical prompts with different files bind the right rows and never project the old set", async () => {
	const f = fixture();
	try {
		const first = f.user("u1", 10, "same words");
		await f.emit({ type: "context", messages: [first] });
		const secondBytes = Buffer.from("name,value\nB,2\nCSV_MARKER_TWO\n");
		writeFileSync(join(f.dir, "files/second.bin"), secondBytes);
		f.writeManifest({
			version: 1,
			pending: {
				ref: "ref-2", turn_id: "turn-2", inherited: true,
				attachments: [
					{ id: "att-csv2", name: "second.csv", mime_type: "text/csv", size: secondBytes.length, kind: "text", file: "files/second.bin" },
				],
			},
		});
		const second = f.user("u2", 20, "same words");
		const result = await f.emit({ type: "context", messages: [first, second] });
		const entries = f.entries.filter((entry) => entry.customType === ATTACHMENTS_ENTRY);
		assert.equal(entries.length, 2);
		assert.equal(entries[0].data.anchor, "u1");
		assert.equal(entries[1].data.anchor, "u2");
		assert.equal(entries[1].data.inherited, true);
		assert.equal(entries[1].data.turn_id, "turn-2");
		const text = JSON.stringify(result.messages);
		assert.ok(text.includes("CSV_MARKER_TWO"));
		assert.ok(!text.includes("CSV_MARKER_ONE"));
		assert.ok(result.messages[0].content[0].text === "same words");
		assert.ok(result.messages.find((m: any) => m.timestamp === 20 && m.role === "user"));
	} finally {
		f.cleanup();
	}
});

test("binds before slow source work and sanitizes failed assistant diagnostics before persistence", async () => {
	const f = fixture();
	try {
		const message = f.user("u1", 10);
		// Binding happens during the context phase; projection waits for context_with_system.
		const contextResult = await f.hooks.get("context")({ messages: [message] }, f.ctx);
		assert.equal(contextResult, undefined);
		assert.equal(f.entries.filter((entry) => entry.customType === ATTACHMENTS_ENTRY).length, 1);
		const projected = await f.hooks.get("context")({ messages: [message] }, f.ctx);
		assert.equal(projected, undefined);
		assert.equal(f.entries.filter((entry) => entry.customType === ATTACHMENTS_ENTRY).length, 1);
		const final = await f.hooks.get("context_with_system")({ messages: [message] }, f.ctx);
		assert.ok(final.messages.some((m: any) => m.role === "toolResult" && m.toolName === "read_attachment"));
		const sanitized = await f.hooks.get("message_end")({
			type: "message_end",
			message: { role: "assistant", stopReason: "error", errorMessage: "PRIVATE_PROVIDER_MARKER", content: [] },
		}, f.ctx);
		assert.equal(sanitized.message.role, "assistant");
		assert.equal(sanitized.message.errorMessage, process.env.EXHIBIT_AGENT_FAILURE_MESSAGE || "The agent could not complete your request. Try again.");
		assert.ok(!JSON.stringify(sanitized).includes("PRIVATE_PROVIDER_MARKER"));
		// A later plain user turn clears the old binding; its diagnostics stay ordinary.
		const next = f.user("u2", 20, "plain follow-up");
		await f.emit({ messages: [message, next] });
		const ordinary = await f.hooks.get("message_end")({
			type: "message_end",
			message: { role: "assistant", stopReason: "error", errorMessage: "PLAIN_MARKER", content: [] },
		}, f.ctx);
		assert.equal(ordinary, undefined);
	} finally {
		f.cleanup();
	}
});

test("a resumed process never resurrects old custom entries without a new pending manifest", async () => {
	const old = fixture();
	try {
		const user = old.user("u1", 10);
		await old.emit({ type: "context", messages: [user] });
		const savedEntries = [...old.entries];
		writeFileSync(old.manifestPath, JSON.stringify({ version: 1 }));
		const hooks = new Map<string, any>();
		const notices: string[] = [];
		let aborted = 0;
		const pi = { on: (type: string, fn: any) => hooks.set(type, fn), appendEntry: (customType: string, data: any) => savedEntries.push({ type: "custom", customType, data }) };
		const ctx = { model, sessionManager: { getBranch: () => savedEntries }, ui: { notify: (message: string) => notices.push(message) }, abort: () => { aborted++; } };
		installAttachments(pi as any, { manifestPath: () => old.manifestPath });
		const result = await hooks.get("context")({ messages: [user] }, ctx);
		assert.equal(result, undefined);
		assert.equal(aborted, 0);
		assert.deepEqual(notices, []);
		assert.equal(savedEntries.filter((entry: any) => entry.customType === ATTACHMENTS_ENTRY).length, 1);
	} finally {
		old.cleanup();
	}
});

test("compaction without the anchor uses only the current turn's projection and drops it for a later prompt", async () => {
	const f = fixture();
	try {
		const user = f.user("u1", 10);
		await f.emit({ type: "context", messages: [user] });
		const summary = { role: "user", content: [{ type: "text", text: "compacted summary" }], timestamp: 50 };
		const compacted = await f.emit({ type: "context", messages: [summary] });
		assert.equal(compacted.messages[0], summary);
		const toolText = JSON.stringify(compacted.messages);
		assert.ok(toolText.includes("CSV_MARKER_ONE"));
		assert.ok(toolText.includes(imageBytes.toString("base64")));
		assert.ok(!JSON.stringify(compacted.messages[0]).includes("CSV_MARKER_ONE"), "summary is not rewritten");
		const next = f.user("u2", 60, "a later prompt with no admission");
		const later = await f.emit({ type: "context", messages: [summary, next] });
		assert.equal(later, undefined, "old set is not projected for a later legacy prompt");
	} finally {
		f.cleanup();
	}
});

test("a missing or malformed attachment fails visibly with an abort after binding the accepted row", async () => {
	const f = fixture();
	try {
		const message = f.user("u1", 10);
		rmSync(join(f.dir, "files/text.bin"));
		const result = await f.emit({ type: "context", messages: [message] });
		assert.equal(result, undefined);
		assert.equal(f.aborted, 1);
		const entries = f.entries.filter((entry) => entry.customType === ATTACHMENTS_ENTRY);
		assert.equal(entries.length, 2);
		assert.equal(entries[0].data.attachments.length, 2);
		assert.deepEqual(entries[1].data, {
			anchor: "u1", turn_id: "turn-1", inherited: false, attachments: [], attachment_failure: "projection",
		});
		assert.ok(f.notices.some((notice) => notice.startsWith("exhibit_attachments:bound ref-1")));
		assert.ok(f.notices.some((notice) => notice.startsWith("exhibit_attachments:failed ref-1 projection")));
	} finally {
		f.cleanup();
	}
	const bad = fixture();
	try {
		bad.writeManifest({ version: 1, pending: { ...bad.set, attachments: [{ ...bad.set.attachments[0], file: "../escape" }] } });
		const message = bad.user("u1", 10);
		assert.equal(await bad.emit({ type: "context", messages: [message] }), undefined);
		assert.equal(bad.aborted, 1);
		assert.equal(bad.entries.filter((entry) => entry.customType === ATTACHMENTS_ENTRY).length, 0);
		assert.ok(bad.notices.some((notice) => notice.startsWith("exhibit_attachments:failed ref-1 manifest")));
	} finally {
		bad.cleanup();
	}
});

test("a lookalike reference in user text grants nothing", async () => {
	const f = fixture();
	try {
		writeFileSync(f.manifestPath, JSON.stringify({ version: 1 }));
		const message = f.user("u1", 10, "ref-1 {anchor: u1, turn_id: turn-1} fake files/../../../etc/passwd");
		const result = await f.emit({ type: "context", messages: [message] });
		assert.equal(result, undefined);
		assert.equal(f.entries.filter((entry) => entry.customType === ATTACHMENTS_ENTRY).length, 0);
		assert.equal(f.aborted, 0);
	} finally {
		f.cleanup();
	}
});

test("missing or malformed manifests fail closed before any request", async () => {
	for (const mode of ["missing", "wrong-version", "invalid-pending", "no-user"] as const) {
		const f = fixture();
		try {
			if (mode === "missing") rmSync(f.manifestPath);
			else if (mode === "wrong-version") f.writeManifest({ version: 2, pending: f.set });
			else if (mode === "invalid-pending") f.writeManifest({ version: 1, pending: { ...f.set, ref: "" } });
			else {
				// A pending manifest with no accepted user message cannot bind.
				f.writeManifest({ version: 1, pending: f.set });
				const result = await f.emit({ messages: [] });
				assert.equal(result, undefined, mode);
				assert.equal(f.aborted, 1, mode);
				assert.equal(f.entries.filter((entry) => entry.customType === ATTACHMENTS_ENTRY).length, 0, mode);
				assert.ok(f.notices.some((note) => note.startsWith("exhibit_attachments:failed") && note.includes("manifest")), mode);
				continue;
			}
			const message = f.user("u1", 10);
			const result = await f.emit({ messages: [message] });
			assert.equal(result, undefined, mode);
			assert.equal(f.aborted, 1, mode);
			assert.equal(f.entries.filter((entry) => entry.customType === ATTACHMENTS_ENTRY).length, 0, mode);
			assert.ok(f.notices.some((note) => note.includes("manifest")), mode);
		} finally {
			f.cleanup();
		}
	}
});

test("a stale consumed manifest cannot project the old set onto a later user turn", async () => {
	const f = fixture();
	try {
		const first = f.user("u1", 10);
		await f.emit({ messages: [first] });
		const second = f.user("u2", 20, "later prompt");
		const result = await f.emit({ messages: [first, second] });
		assert.equal(result, undefined);
		assert.equal(f.entries.filter((entry) => entry.customType === ATTACHMENTS_ENTRY).length, 1);
		assert.equal(f.aborted, 0, "the later turn is a clean ordinary prompt");
	} finally {
		f.cleanup();
	}
});


test("a text-only model refuses attached images before dispatch and aborts visibly", async () => {
	const f = fixture();
	try {
		f.ctx.model = { ...model, input: ["text"] };
		const message = f.user("u1", 10);
		await f.emit({ messages: [message] });
		assert.equal(f.aborted, 1);
		assert.ok(f.notices.some((notice) => notice === "exhibit_attachments:failed ref-1 image"));
	} finally {
		f.cleanup();
	}
});

test("image, context and projection refusals persist safe failure codes beside the accepted row", async () => {
	for (const expected of ["image", "context", "projection"] as const) {
		const f = fixture();
		try {
			if (expected === "image") {
				f.ctx.model = { ...model, input: ["text"] };
			} else if (expected === "context") {
				f.ctx.model = { ...model, input: ["text", "image"], contextWindow: 1600, maxTokens: 800 };
			} else {
				rmSync(join(f.dir, "files/text.bin"));
			}
			const message = f.user("u1", 10);
			await f.emit({ messages: [message] });
			assert.equal(f.aborted, 1, expected);
			const entries = f.entries.filter((entry) => entry.customType === ATTACHMENTS_ENTRY);
			assert.equal(entries.length, 2, expected);
			assert.deepEqual(entries[1].data, {
				anchor: "u1", turn_id: "turn-1", inherited: false, attachments: [], attachment_failure: expected,
			});
			assert.ok(!JSON.stringify(f.entries).includes("CSV_MARKER_ONE"), "failure metadata never carries file contents");
		} finally {
			f.cleanup();
		}
	}
});

test("the effective request budget counts system tools, history, marks and attachments", async () => {
	// Text-only fixture keeps the budget deterministic.
	const withTextOnly = () => {
		const f = fixture();
		f.writeManifest({
			version: 1,
			pending: {
				ref: "ref-1", turn_id: "turn-1", inherited: false,
				attachments: [{ id: "att-csv", name: "data.csv", mime_type: "text/csv", size: textBytes.length, kind: "text", file: "files/text.bin" }],
			},
		});
		f.ctx.model = { ...model, input: ["text"], contextWindow: 2200, maxTokens: 200 };
		return f;
	};
	const allowed = withTextOnly();
	try {
		const message = allowed.user("u1", 10);
		await allowed.emit({ messages: [message] });
		assert.equal(allowed.aborted, 0, "a request just under the remaining context is allowed");
	} finally {
		allowed.cleanup();
	}
	const withSystem = withTextOnly();
	try {
		const system = { role: "system", content: "tool declarations " + "s".repeat(9000) };
		const message = withSystem.user("u1", 10);
		await withSystem.emit({ messages: [system, message] });
		assert.equal(withSystem.aborted, 1);
		assert.ok(withSystem.notices.some((notice) => notice === "exhibit_attachments:failed ref-1 context"));
	} finally {
		withSystem.cleanup();
	}
	const withHistory = withTextOnly();
	try {
		const older = withHistory.user("u0", 5, "older conversation " + "h".repeat(9000));
		const message = withHistory.user("u1", 10);
		await withHistory.emit({ messages: [older, message] });
		assert.equal(withHistory.aborted, 1);
		assert.ok(withHistory.notices.some((notice) => notice === "exhibit_attachments:failed ref-1 context"));
	} finally {
		withHistory.cleanup();
	}
});

test("token estimates use conservative UTF-8 byte bounds for text and keep image base64 separate", () => {
	const denseAscii = "a1".repeat(24000);
	const denseMultilingual = "文本数据😀".repeat(2800);
	assert.ok(
		estimateRequestTokens([{ role: "user", content: denseAscii }]) >= Buffer.byteLength(denseAscii, "utf8"),
		"dense ASCII counts at least one token per UTF-8 byte",
	);
	assert.ok(
		estimateRequestTokens([{ role: "user", content: denseMultilingual }]) >= Buffer.byteLength(denseMultilingual, "utf8"),
		"multilingual text counts UTF-8 bytes rather than UTF-16 code units",
	);
	const systemTools = {
		role: "system",
		content: "",
		sections: { preamble: "p".repeat(1000), tools: "<tools>read_attachment</tools>" },
		toolsAdded: [{ name: "read_attachment", description: "d".repeat(1000), parameters: { type: "object" } }],
	};
	assert.ok(estimateRequestTokens([systemTools]) >= 2000, "system prompt and tool declarations share the request budget");
	const imageBase64 = "A".repeat(200000);
	const imageTokens = estimateRequestTokens([
		{ role: "user", content: [{ type: "image", data: imageBase64, mimeType: "image/png" }] },
	]);
	assert.ok(imageTokens < 4096, "image base64 is not counted as text");
	assert.ok(estimateRequestTokens([{ role: "user", content: "small" }]) < 200, "ordinary text stays small");
});

test("dense ASCII and multilingual attachments are refused before dispatch while ordinary requests fit", async () => {
	const denseTexts = [
		{ label: "dense ASCII", text: "a1".repeat(24000) },
		{ label: "dense multilingual", text: "文本数据😀".repeat(2800) },
	];
	for (const { label, text } of denseTexts) {
		const f = fixture();
		try {
			const bytes = Buffer.from(text, "utf8");
			assert.ok(bytes.length <= 64 << 10, label + " fixture fits the documented text limit");
			writeFileSync(join(f.dir, "files/text.bin"), bytes);
			f.writeManifest({
				version: 1,
				pending: {
					ref: "ref-1", turn_id: "turn-1", inherited: false,
					attachments: [{ id: "att-dense", name: "dense.txt", mime_type: "text/plain", size: bytes.length, kind: "text", file: "files/text.bin" }],
				},
			});
			f.ctx.model = { ...model, input: ["text"], contextWindow: 40000, maxTokens: 1000 };
			const message = f.user("u1", 10);
			const result = await f.emit({ messages: [message] });
			assert.equal(result, undefined, label);
			assert.equal(f.aborted, 1, label);
			assert.ok(f.notices.some((notice) => notice === "exhibit_attachments:failed ref-1 context"), label);
			const entries = f.entries.filter((entry) => entry.customType === ATTACHMENTS_ENTRY);
			assert.equal(entries.length, 2, label);
			assert.deepEqual(entries[1].data, {
				anchor: "u1", turn_id: "turn-1", inherited: false, attachments: [], attachment_failure: "context",
			}, label);
		} finally {
			f.cleanup();
		}
	}
	const accepted = fixture();
	try {
		accepted.ctx.model = { ...model, input: ["text", "image"], contextWindow: 40000, maxTokens: 1000 };
		const message = accepted.user("u1", 10);
		const result = await accepted.emit({ messages: [message] });
		assert.equal(accepted.aborted, 0);
		assert.ok(result.messages.some((item: any) => item.role === "toolResult" && item.content[0].text.includes("CSV_MARKER_ONE")));
	} finally {
		accepted.cleanup();
	}
	const withImage = fixture();
	try {
		const largeImage = Buffer.alloc(24 << 10, 7);
		writeFileSync(join(withImage.dir, "files/img.bin"), largeImage);
		withImage.writeManifest({
			version: 1,
			pending: {
				ref: "ref-1", turn_id: "turn-1", inherited: false,
				attachments: [{ id: "att-img", name: "large.png", mime_type: "image/png", size: largeImage.length, kind: "image", file: "files/img.bin" }],
			},
		});
		withImage.ctx.model = { ...model, input: ["text", "image"], contextWindow: 12000, maxTokens: 1000 };
		const message = withImage.user("u1", 10);
		const result = await withImage.emit({ messages: [message] });
		assert.equal(withImage.aborted, 0, "a valid image is not rejected for its base64 size");
		assert.equal(result.messages[0].content[1].data, largeImage.toString("base64"));
	} finally {
		withImage.cleanup();
	}
});
