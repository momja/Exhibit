import { test } from "node:test";
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, unlinkSync, writeFileSync, writeFileSync as write } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { ATTACHMENTS_ENTRY, guardPromptAttachments, installAttachments, parsePromptMarker } from "./attachments.ts";

const model = { api: "openai-completions", provider: "test", id: "m", input: ["text", "image"], contextWindow: 128000, maxTokens: 8192 };
const imageBytes = Buffer.from([137, 80, 78, 71, 1, 2, 3, 4]);
const textBytes = Buffer.from("name,value\nA,1\nCSV_MARKER_ONE\n");

function fixture(entries: any[] = []) {
	const dir = mkdtempSync(join(tmpdir(), "exhibit-attachments-"));
	mkdirSync(join(dir, "files"), { recursive: true });
	const digest = (text: string) => createHash("sha256").update(text).digest("hex");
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
	installAttachments(pi as any, { attachmentsDir: () => dir });
	const writePrompt = (ref: string, rest: string, attachments: any[], inherited = false, submissionID = "sub-" + ref) => {
		writeFileSync(join(dir, "prompt-" + ref + ".json"), JSON.stringify({
			version: 1, prompt_ref: ref, prompt_digest: digest(rest),
			pending: { submission_id: submissionID, inherited, attachments },
		}));
	};
	const marker = (ref: string, rest: string) => `<!--exhibit-attachment-binding:${ref}-->${rest}`;
	const input = (ref: string, rest: string) => hooks.get("input")({ type: "input", source: "rpc", text: marker(ref, rest) }, ctx);
	return {
		dir, entries, notices, hooks, ctx, writePrompt, marker, input,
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
		assert.ok(f.notices.some((n) => n === "exhibit_attachments:failed ref-1 image"));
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
		process.env.EXHIBIT_ATTACHMENTS_DIR = f.dir;
		const inspected = guardPromptAttachments(f.marker(set.ref, "screen me"));
		assert.equal(inspected?.rest, "screen me");
		assert.match(inspected?.attachedText ?? "", /Attached file data.csv/);
		assert.match(inspected?.attachedText ?? "", /CSV_MARKER_ONE/);
		assert.ok(!inspected?.attachedText?.includes(imageBytes.toString("base64")));
		delete process.env.EXHIBIT_ATTACHMENTS_DIR;
		const resumed = fixture(f.entries);
		try {
			await resumed.hooks.get("context")({ type: "context" }, resumed.ctx);
			assert.equal(resumed.entries.filter((e) => e.customType === ATTACHMENTS_ENTRY).length, 0);
			assert.equal(resumed.aborted, 0);
		} finally {
			resumed.cleanup();
		}
	} finally {
		delete process.env.EXHIBIT_ATTACHMENTS_DIR;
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
	assert.throws(() => parsePromptMarker("<!--exhibit-attachment-binding:../x-->hi"), /manifest/);
	const f = fixture();
	try {
		f.writePrompt("ref-1", "exact words", []);
		assert.throws(() => guardPromptAttachments("<!--exhibit-attachment-binding:ref-1-->other words"), /manifest/);
		assert.equal(parsePromptMarker("<!--exhibit-attachment-binding:ref-1-->exact words")?.rest, "exact words");
	} finally {
		f.cleanup();
	}
});

// Keep the imports used by helper references visible to strict tooling.
void [readFileSync, statSync, unlinkSync];
