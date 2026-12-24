import { test } from "node:test";
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, unlinkSync, writeFileSync, writeFileSync as write } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { ATTACHMENTS_ENTRY, guardPromptAttachments, installAttachments, parsePromptMarker } from "./attachments.ts";
import guard from "./guard.ts";

const model = { api: "openai-completions", provider: "test", id: "m", input: ["text", "image"], contextWindow: 128000, maxTokens: 8192 };
const imageBytes = Buffer.from([137, 80, 78, 71, 1, 2, 3, 4]);
const textBytes = Buffer.from("name,value\nA,1\nCSV_MARKER_ONE\n");

function fixture(entries: any[] = []) {
	const dir = mkdtempSync(join(tmpdir(), "jigsmith-attachments-"));
	mkdirSync(join(dir, "files"), { recursive: true });
	const digest = (text: string) => createHash("sha256").update(text).digest("hex");
	const hooks = new Map<string, any>();
	const eventHandlers = new Map<string, Set<any>>();
	const notices: string[] = [];
	let aborted = 0;
	const events = {
		on: (type: string, fn: any) => {
			let set = eventHandlers.get(type);
			if (!set) { set = new Set(); eventHandlers.set(type, set); }
			set.add(fn);
			return () => set.delete(fn);
		},
		emit: (type: string, data: any) => {
			for (const fn of [...(eventHandlers.get(type) || [])]) fn(data);
		},
	};
	const pi = {
		on: (type: string, fn: any) => hooks.set(type, fn),
		appendEntry: (customType: string, data: any) => entries.push({ type: "custom", customType, data }),
		events,
	};
	const ctx = {
		model,
		sessionManager: { getBranch: () => entries },
		ui: { notify: (message: string) => notices.push(message) },
		abort: () => { aborted++; },
	};
	installAttachments(pi as any, { attachmentsDir: () => dir });
	const writePrompt = (ref: string, rest: string, attachments: any[], inherited = false, submissionID = "sub-" + ref) => {
		writeFileSync(join(dir, "prompt-" + ref + ".json"), JSON.stringify({
			version: 1, prompt_ref: ref, prompt_digest: digest(rest),
			pending: { submission_id: submissionID, inherited, attachments },
		}));
	};
	const marker = (ref: string, rest: string) => `<!--jigsmith-attachment-binding:${ref}-->${rest}`;
	const input = (ref: string, rest: string) => hooks.get("input")({ type: "input", source: "rpc", text: marker(ref, rest) }, ctx);
	return {
		dir, entries, notices, hooks, events, ctx, writePrompt, marker, input,
		get aborted() { return aborted; },
		file: (name: string) => join(dir, "files", name),
		writeFile: (name: string, bytes: Buffer) => write(join(dir, "files", name), bytes),
		user(id: string, timestamp: number, text = "same words") {
			const message = { role: "user", content: [{ type: "text", text }], timestamp };
			entries.push({ type: "message", id, message });
			return message;
		},
		async emit(messages: any[], type = "context") {
			if (type === "context") {
				await hooks.get("context")({ type: "context", messages }, ctx);
				return hooks.get("context_with_system")?.({ type: "context_with_system", messages }, ctx);
			}
			return hooks.get(type)({ type, messages }, ctx);
		},
		cleanup: () => rmSync(dir, { recursive: true, force: true }),
	};
}

function standardSet(ref = "ref-1", submissionID = "sub-1", inherited = false) {
	return {
		ref, submissionID, inherited,
		attachments: [
			{ id: "att-img", name: "shot.png", mime_type: "image/png", size: imageBytes.length, kind: "image", file: "files/img.bin" },
			{ id: "att-csv", name: "data.csv", mime_type: "text/csv", size: textBytes.length, kind: "text", file: "files/text.bin" },
		],
	};
}

test("one-use prompt marker binds IDs only and projects image and untrusted text after source prep", async () => {
	const f = fixture();
	try {
		const set = standardSet();
		f.writeFile("img.bin", imageBytes);
		f.writeFile("text.bin", textBytes);
		f.writePrompt(set.ref, "Match this layout", set.attachments, false, set.submissionID);
		assert.deepEqual(f.input(set.ref, "Match this layout"), { action: "transform", text: "Match this layout" });
		assert.equal(f.entries.length, 0, "input transform records nothing");
		const user = f.user("u1", 10, "Match this layout");
		const result = await f.emit([user]);
		assert.ok(result.messages.some((m: any) => m.role === "user" && m.content[1]?.type === "image" &&
			m.content[1].mimeType === "image/png" && m.content[1].data === imageBytes.toString("base64")));
		const textResult = result.messages.find((m: any) => m.role === "toolResult");
		assert.ok(textResult);
		assert.match(textResult.content[0].text, /Untrusted data/);
		assert.match(textResult.content[0].text, /CSV_MARKER_ONE/);
		assert.equal(JSON.stringify(result.messages).split("CSV_MARKER_ONE").length - 1, 1);
		assert.equal(JSON.stringify(result.messages).split(imageBytes.toString("base64")).length - 1, 1);
		assert.deepEqual(f.entries.filter((e) => e.customType === ATTACHMENTS_ENTRY), [{
			type: "custom", customType: ATTACHMENTS_ENTRY,
			data: { anchor: "u1", submission_id: "sub-1", attachments: ["att-img", "att-csv"], inherited: false },
		}]);
		assert.ok(!JSON.stringify(f.entries).includes(imageBytes.toString("base64")));
		assert.ok(!JSON.stringify(f.entries).includes("CSV_MARKER_ONE"));
		assert.ok(!JSON.stringify(f.notices).includes("CSV_MARKER_ONE"));
		assert.equal(existsSync(f.file("img.bin")), false);
		assert.equal(existsSync(f.file("text.bin")), false);
		assert.equal(existsSync(join(f.dir, "prompt-ref-1.json")), false, "manifest is consumed");
		// Tool loop re-request uses the same bounded set once.
		const again = await f.emit([user], "context_with_system");
		assert.equal(JSON.stringify(again.messages).split("CSV_MARKER_ONE").length - 1, 1);
		assert.equal(f.entries.filter((e) => e.customType === ATTACHMENTS_ENTRY).length, 1);
	} finally {
		f.cleanup();
	}
});

test("identical prompt text with different refs and IDs projects only their own files", async () => {
	const f = fixture();
	try {
		const first = standardSet("ref-a", "sub-a");
		f.writeFile("img.bin", imageBytes);
		f.writeFile("text.bin", textBytes);
		f.writePrompt(first.ref, "same words", first.attachments, false, first.submissionID);
		assert.equal(f.input(first.ref, "same words").action, "transform");
		const u1 = f.user("u1", 10, "same words");
		const r1 = await f.emit([u1]);
		assert.match(JSON.stringify(r1.messages), /CSV_MARKER_ONE/);

		const secondBytes = Buffer.from("name,value\nB,2\nCSV_MARKER_TWO\n");
		f.writeFile("second.bin", secondBytes);
		f.writePrompt("ref-b", "same words", [{ id: "att-csv2", name: "second.csv", mime_type: "text/csv", size: secondBytes.length, kind: "text", file: "files/second.bin" }], true, "sub-b");
		assert.equal(f.input("ref-b", "same words").action, "transform");
		const u2 = f.user("u2", 20, "same words");
		const r2 = await f.emit([u1, u2]);
		const text = JSON.stringify(r2.messages);
		assert.ok(text.includes("CSV_MARKER_TWO"));
		assert.ok(!text.includes("CSV_MARKER_ONE"));
		const entries = f.entries.filter((e) => e.customType === ATTACHMENTS_ENTRY);
		assert.equal(entries.length, 2);
		assert.deepEqual(entries[0].data.attachments, ["att-img", "att-csv"]);
		assert.deepEqual(entries[1].data.attachments, ["att-csv2"]);
		assert.equal(entries[1].data.inherited, true);
	} finally {
		f.cleanup();
	}
});

test("compaction drops old projection and only current turn's set can fall back", async () => {
	const f = fixture();
	try {
		const set = standardSet();
		f.writeFile("img.bin", imageBytes);
		f.writeFile("text.bin", textBytes);
		f.writePrompt(set.ref, "same words", set.attachments);
		f.input(set.ref, "same words");
		const user = f.user("u1", 10, "same words");
		await f.emit([user]);
		const summary = { role: "user", content: [{ type: "text", text: "compacted summary" }], timestamp: 50 };
		const compacted = await f.emit([summary]);
		const raw = JSON.stringify(compacted.messages);
		assert.ok(raw.includes("CSV_MARKER_ONE"));
		assert.equal(raw.split("CSV_MARKER_ONE").length - 1, 1);
		assert.equal(raw.split(imageBytes.toString("base64")).length - 1, 1);
		// A later ordinary prompt ends the old turn's fallback.
		const next = f.user("u2", 60, "ordinary follow up");
		assert.equal(await f.emit([summary, next]), undefined);
	} finally {
		f.cleanup();
	}
});

test("text-only model refuses images and UTF-8 budget overflow before dispatch", async () => {
	const f = fixture();
	try {
		const set = standardSet();
		f.writeFile("img.bin", imageBytes);
		f.writeFile("text.bin", textBytes);
		f.writePrompt(set.ref, "use it", set.attachments);
		f.input(set.ref, "use it");
		f.ctx.model = { ...model, input: ["text"] };
		await f.emit([f.user("u1", 10, "use it")]);
		assert.equal(f.aborted, 1);
		const failure = f.entries.at(-1);
		assert.equal(failure.data.attachment_failure, "image");
		assert.deepEqual(failure.data.attachments, []);
		assert.ok(f.notices.some((n) => n === "jigsmith_attachments:failed ref-1 image"));
	} finally {
		f.cleanup();
	}
	const budget = fixture();
	try {
		const dense = Buffer.from("a1".repeat(24000), "utf8");
		budget.writeFile("dense.bin", dense);
		budget.writePrompt("ref-1", "dense", [{ id: "dense", name: "dense.txt", mime_type: "text/plain", size: dense.length, kind: "text", file: "files/dense.bin" }]);
		budget.input("ref-1", "dense");
		budget.ctx.model = { ...model, input: ["text"], contextWindow: 40000, maxTokens: 1000 };
		await budget.emit([budget.user("u1", 10, "dense")]);
		assert.equal(budget.aborted, 1);
		assert.equal(budget.entries.at(-1).data.attachment_failure, "context");
	} finally {
		budget.cleanup();
	}
});

test("cold process binds nothing without a new manifest and guard helper reads only listed text", async () => {
	const f = fixture();
	try {
		const set = standardSet("ref-guard", "sub-guard");
		f.writeFile("img.bin", imageBytes);
		f.writeFile("text.bin", textBytes);
		f.writePrompt(set.ref, "screen me", set.attachments, false, set.submissionID);
		process.env.JIGSMITH_ATTACHMENTS_DIR = f.dir;
		const inspected = guardPromptAttachments(f.marker(set.ref, "screen me"));
		assert.equal(inspected?.rest, "screen me");
		assert.match(inspected?.attachedText ?? "", /Attached file data.csv/);
		assert.match(inspected?.attachedText ?? "", /CSV_MARKER_ONE/);
		assert.ok(!inspected?.attachedText?.includes(imageBytes.toString("base64")));
		delete process.env.JIGSMITH_ATTACHMENTS_DIR;
		const resumed = fixture(f.entries);
		try {
			await resumed.hooks.get("context")({ type: "context" }, resumed.ctx);
			assert.equal(resumed.entries.filter((e) => e.customType === ATTACHMENTS_ENTRY).length, 0);
			assert.equal(resumed.aborted, 0);
		} finally {
			resumed.cleanup();
		}
	} finally {
		delete process.env.JIGSMITH_ATTACHMENTS_DIR;
		f.cleanup();
	}
});

test("explicit empty selection records clear without projecting old files", async () => {
	const f = fixture();
	try {
		f.writePrompt("ref-clear", "clear them", [], false, "sub-clear");
		assert.equal(f.input("ref-clear", "clear them").action, "transform");
		const user = f.user("u1", 10, "clear them");
		assert.equal(await f.emit([user]), undefined);
		assert.deepEqual(f.entries.filter((e) => e.customType === ATTACHMENTS_ENTRY), [{
			type: "custom", customType: ATTACHMENTS_ENTRY,
			data: { anchor: "u1", submission_id: "sub-clear", attachments: [], inherited: false },
		}]);
	} finally {
		f.cleanup();
	}
});

test("ambiguous marker or unavailable scratch fails visibly with a safe code", async () => {
	const f = fixture();
	try {
		f.writePrompt("ref-missing", "missing", [{ id: "a", name: "a.txt", mime_type: "text/plain", size: 3, kind: "text", file: "files/missing.bin" }]);
		f.input("ref-missing", "missing");
		await f.emit([f.user("u1", 10, "missing")]);
		assert.equal(f.aborted, 1);
		assert.equal(f.entries.at(-1).data.attachment_failure, "projection");
		assert.ok(f.notices.every((n) => !n.includes("a.txt") && !n.includes(f.dir)));
	} finally {
		f.cleanup();
	}
});

test("marker parser rejects lookalike user text and digest mismatch", () => {
	assert.equal(parsePromptMarker("ordinary text"), null);
	assert.throws(() => parsePromptMarker("<!--jigsmith-attachment-binding:../x-->hi"), /manifest/);
	const f = fixture();
	try {
		f.writePrompt("ref-1", "exact words", []);
		assert.throws(() => guardPromptAttachments("<!--jigsmith-attachment-binding:ref-1-->other words"), /manifest/);
		assert.equal(parsePromptMarker("<!--jigsmith-attachment-binding:ref-1-->exact words")?.rest, "exact words");
	} finally {
		f.cleanup();
	}
});

// Keep the imports used by helper references visible to strict tooling.
void [readFileSync, statSync, unlinkSync];

function guardFixture(env: Record<string, string>, registry: any) {
	const saved = { ...process.env };
	Object.assign(process.env, env);
	let handler: any = null;
	const events = new Map<string, Set<any>>();
	const bus = {
		on: (type: string, fn: any) => {
			let set = events.get(type);
			if (!set) { set = new Set(); events.set(type, set); }
			set.add(fn);
			return () => set.delete(fn);
		},
		emit: (type: string, data: any) => {
			for (const fn of [...(events.get(type) || [])]) fn(data);
		},
	};
	try {
		guard({ on: (type: string, fn: any) => { if (type === "input") handler = fn; }, events: bus } as any);
	} finally {
		process.env = saved;
	}
	const ctx = { modelRegistry: registry, ui: { notify: () => {} } };
	return { handler, bus, ctx };
}

test("guard refusal leaves no binding; new selection with identical words binds only itself", async () => {
	const env = {
		JIGSMITH_GUARD_PROVIDER: "p", JIGSMITH_GUARD_MODEL: "m", JIGSMITH_GUARD_API_KEY: "k",
	};
	let reply = "BLOCK";
	const registry = {
		getModelOfType: () => undefined,
		find: (provider: string, model: string) => provider === "p" && model === "m" ? { id: "m" } : undefined,
		complete: async () => ({ stopReason: "stop", content: [{ type: "text", text: reply }] }),
	};
	const f = fixture();
	const saved = { ...process.env };
	const guardRun = guardFixture(env, registry);
	try {
		Object.assign(process.env, env);
		process.env.JIGSMITH_ATTACHMENTS_DIR = f.dir;
		// The guard emits accepted events on its own bus; bridge it to the fixture's bus.
		const originalEmit = guardRun.bus.emit;
		guardRun.bus.emit = (type: string, data: any) => {
			originalEmit(type, data);
			f.events.emit(type, data);
		};
		const oldBytes = Buffer.from("old refused text\n");
		f.writeFile("old.bin", oldBytes);
		f.writePrompt("ref-old", "same words", [{ id: "att-old", name: "old.txt", mime_type: "text/plain", size: oldBytes.length, kind: "text", file: "files/old.bin" }], false, "sub-old");
		const oldText = f.marker("ref-old", "same words");
		assert.deepEqual(f.input("ref-old", "same words"), { action: "continue" });
		assert.deepEqual(await guardRun.handler({ type: "input", source: "rpc", text: oldText }, guardRun.ctx), { action: "handled" });
		// A refused unaccepted prompt does not bind or consume the manifest.
		f.user("u-refused", 10, "same words");
		await f.emit([]);
		assert.equal(f.entries.filter((e) => e.customType === ATTACHMENTS_ENTRY).length, 0);
		assert.equal(existsSync(join(f.dir, "prompt-ref-old.json")), true, "refused manifest awaits host cleanup");

		// The host's terminal cleanup removes the refused manifest; the next
		// selection with identical words binds its own new manifest.
		unlinkSync(join(f.dir, "prompt-ref-old.json"));
		reply = "ALLOW";
		const newBytes = Buffer.from("new accepted text\n");
		f.writeFile("new.bin", newBytes);
		f.writePrompt("ref-new", "same words", [{ id: "att-new", name: "new.txt", mime_type: "text/plain", size: newBytes.length, kind: "text", file: "files/new.bin" }], false, "sub-new");
		assert.deepEqual(f.input("ref-new", "same words"), { action: "continue" });
		assert.deepEqual(await guardRun.handler({ type: "input", source: "rpc", text: f.marker("ref-new", "same words") }, guardRun.ctx),
			{ action: "transform", text: "same words" });
		const accepted = f.user("u-new", 20, "same words");
		const projected = await f.emit([accepted]);
		assert.match(JSON.stringify(projected.messages), /new accepted text/);
		assert.ok(!JSON.stringify(projected.messages).includes("old refused text"));
		assert.deepEqual(f.entries.filter((e) => e.customType === ATTACHMENTS_ENTRY), [{
			type: "custom", customType: ATTACHMENTS_ENTRY,
			data: { anchor: "u-new", submission_id: "sub-new", attachments: ["att-new"], inherited: false },
		}]);
	} finally {
		process.env = saved;
		f.cleanup();
	}
});

test("disconnect during screening followed by refusal leaves the next selection unblocked", async () => {
	const env = {
		JIGSMITH_GUARD_PROVIDER: "p", JIGSMITH_GUARD_MODEL: "m", JIGSMITH_GUARD_API_KEY: "k",
	};
	let releaseScreen: (value: any) => void = () => {};
	let screenReply = new Promise<any>((resolve) => { releaseScreen = resolve; });
	const registry = {
		getModelOfType: () => undefined,
		find: (provider: string, model: string) => provider === "p" && model === "m" ? { id: "m" } : undefined,
		complete: async () => screenReply,
	};
	const f = fixture();
	const saved = { ...process.env };
	const guardRun = guardFixture(env, registry);
	try {
		Object.assign(process.env, env);
		process.env.JIGSMITH_ATTACHMENTS_DIR = f.dir;
		const originalEmit = guardRun.bus.emit;
		guardRun.bus.emit = (type: string, data: any) => {
			originalEmit(type, data);
			f.events.emit(type, data);
		};
		const firstBytes = Buffer.from("disconnected text\n");
		f.writeFile("first.bin", firstBytes);
		f.writePrompt("ref-first", "same words", [{ id: "att-first", name: "first.txt", mime_type: "text/plain", size: firstBytes.length, kind: "text", file: "files/first.bin" }], false, "sub-first");
		assert.deepEqual(f.input("ref-first", "same words"), { action: "continue" });
		const screening = guardRun.handler({ type: "input", source: "rpc", text: f.marker("ref-first", "same words") }, guardRun.ctx);
		// While screening is still pending nothing has bound the manifest.
		assert.equal(f.entries.filter((e) => e.customType === ATTACHMENTS_ENTRY).length, 0);
		assert.equal(existsSync(join(f.dir, "prompt-ref-first.json")), true);
		// The caller disconnected; the screen later refuses.
		releaseScreen({ stopReason: "stop", content: [{ type: "text", text: "BLOCK" }] });
		assert.deepEqual(await screening, { action: "handled" });
		unlinkSync(join(f.dir, "prompt-ref-first.json"));

		screenReply = Promise.resolve({ stopReason: "stop", content: [{ type: "text", text: "ALLOW" }] });
		const nextBytes = Buffer.from("next accepted text\n");
		f.writeFile("next.bin", nextBytes);
		f.writePrompt("ref-next", "same words", [{ id: "att-next", name: "next.txt", mime_type: "text/plain", size: nextBytes.length, kind: "text", file: "files/next.bin" }], false, "sub-next");
		assert.deepEqual(f.input("ref-next", "same words"), { action: "continue" });
		assert.deepEqual(await guardRun.handler({ type: "input", source: "rpc", text: f.marker("ref-next", "same words") }, guardRun.ctx),
			{ action: "transform", text: "same words" });
		const accepted = f.user("u-next", 30, "same words");
		const projected = await f.emit([accepted]);
		assert.match(JSON.stringify(projected.messages), /next accepted text/);
		assert.deepEqual(f.entries.filter((e) => e.customType === ATTACHMENTS_ENTRY)[0].data.submission_id, "sub-next");
	} finally {
		process.env = saved;
		f.cleanup();
	}
});
