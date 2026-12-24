/**
 * Tests for the usage-policy guardrail (av-gust): config parsing, the
 * user-words cut, both screening paths against a stubbed model registry, the
 * fail-closed cases, and the input hook's contract with the host.
 */
import { describe, it } from "node:test";
import assert from "node:assert/strict";
import guard, { configFromEnv, userWords, attachedText, screen, GUARD_SIGNAL, CLASSIFIER_BLOCK_THRESHOLD } from "./guard.ts";
import { mkdtempSync, mkdirSync, readFileSync, rmSync, unlinkSync, writeFileSync } from "node:fs";
import { createHash } from "node:crypto";
import { tmpdir } from "node:os";
import { join } from "node:path";

const FENCE = "-----BEGIN EXHIBIT UNTRUSTED DATA abc123-----";

const cfg = { provider: "p", model: "m", apiKey: "guard-key", dataFence: FENCE, policy: "POLICY" };

const USAGE = { input: 120, output: 1, cacheRead: 0, cacheWrite: 0, totalTokens: 121, cost: { input: 0.000005, output: 0, cacheRead: 0, cacheWrite: 0, total: 0.000005 } };

function chatRegistry(replyText: string | null, { stopReason = "stop", usage = undefined as any } = {}) {
	const calls: any[] = [];
	return {
		calls,
		getModelOfType: () => undefined,
		find: (provider: string, model: string) => (provider === "p" && model === "m" ? { id: "m" } : undefined),
		classify: async () => { throw new Error("classify must not be called for a chat model"); },
		complete: async (model: any, context: any, options: any) => {
			calls.push({ model, context, options });
			return { stopReason, usage, content: replyText === null ? [] : [{ type: "text", text: replyText }] };
		},
	};
}

function classifierRegistry(result: any) {
	const calls: any[] = [];
	return {
		calls,
		getModelOfType: (type: string, provider: string, model: string) =>
			type === "classifier" && provider === "p" && model === "m" ? { id: "jev" } : undefined,
		find: () => { throw new Error("find must not be called for a classifier model"); },
		classify: async (model: any, context: any, options: any) => {
			calls.push({ model, context, options });
			return result;
		},
		complete: async () => { throw new Error("complete must not be called for a classifier model"); },
	};
}

describe("configFromEnv", () => {
	it("returns null when nothing is set", () => {
		assert.equal(configFromEnv({}), null);
	});
	it("reads all three values", () => {
		const c = configFromEnv({ EXHIBIT_GUARD_PROVIDER: " typesafe ", EXHIBIT_GUARD_MODEL: "jev-latest", EXHIBIT_GUARD_API_KEY: "k" });
		assert.equal(c?.provider, "typesafe");
		assert.equal(c?.model, "jev-latest");
		assert.equal(c?.apiKey, "k");
	});
});

describe("userWords", () => {
	it("cuts the message at the first data block", () => {
		assert.equal(userWords(`make it green\n\n${FENCE}\nlabel: x\n\nsexually explicit body text`, FENCE), "make it green\n");
	});
	it("keeps the whole message when there is no block", () => {
		assert.equal(userWords("make it green", FENCE), "make it green");
	});
	it("returns everything when no fence is configured", () => {
		assert.equal(userWords(`a\n${FENCE}\nb`, ""), `a\n${FENCE}\nb`);
	});
});

describe("screen with a chat model", () => {
	it("allows on ALLOW and passes the guard's own key", async () => {
		const reg = chatRegistry(" allow\n");
		const v = await screen(reg, cfg, "build a todo list");
		assert.equal(v.allowed, true);
		assert.equal(reg.calls[0].options.apiKey, "guard-key");
		// The message travels JSON-encoded as data, never spliced into the instruction.
		assert.equal(reg.calls[0].context.messages[0].content, JSON.stringify({ message: "build a todo list" }));
		assert.match(reg.calls[0].context.systemPrompt, /POLICY/);
	});
	it("blocks on BLOCK", async () => {
		const v = await screen(chatRegistry("BLOCK"), cfg, "x");
		assert.equal(v.allowed, false);
	});
	it("throws on an unparseable reply", async () => {
		await assert.rejects(screen(chatRegistry("Sure! Here's a story"), cfg, "x"), /unparseable/);
	});
	it("throws on a provider error", async () => {
		await assert.rejects(screen(chatRegistry(null, { stopReason: "error" }), cfg, "x"), /error/);
	});
	it("throws on an unknown model", async () => {
		await assert.rejects(screen(chatRegistry("ALLOW"), { ...cfg, model: "nope" }, "x"), /unknown guardrail model/);
	});
});

describe("screen reports usage", () => {
	it("reports the chat model's usage", async () => {
		const seen: unknown[] = [];
		await screen(chatRegistry("ALLOW", { usage: USAGE }), cfg, "x", undefined, (u) => seen.push(u));
		assert.deepEqual(seen, [USAGE]);
	});
	it("reports usage even when the reply is unparseable", async () => {
		const seen: unknown[] = [];
		await assert.rejects(screen(chatRegistry("hmm", { usage: USAGE }), cfg, "x", undefined, (u) => seen.push(u)));
		assert.deepEqual(seen, [USAGE], "the screen spent money before it answered garbage");
	});
	it("reports the classifier's usage", async () => {
		const seen: unknown[] = [];
		await screen(classifierRegistry({ stopReason: "stop", usage: USAGE, answers: { violates: { type: "bool", probability: 0.1 } } }),
			cfg, "x", undefined, (u) => seen.push(u));
		assert.deepEqual(seen, [USAGE]);
	});
	it("reports nothing when the provider returned no usage", async () => {
		const seen: unknown[] = [];
		await screen(chatRegistry("ALLOW"), cfg, "x", undefined, (u) => seen.push(u));
		assert.deepEqual(seen, []);
	});
});

describe("screen with a classifier model", () => {
	const answer = (probability: number) => ({ stopReason: "stop", answers: { violates: { type: "bool", probability } } });

	it("allows below the threshold", async () => {
		const reg = classifierRegistry(answer(CLASSIFIER_BLOCK_THRESHOLD - 0.01));
		const v = await screen(reg, cfg, "hello");
		assert.equal(v.allowed, true);
		assert.deepEqual(reg.calls[0].context.state, { message: "hello" });
		assert.equal(reg.calls[0].context.questions.violates.type, "bool");
		assert.equal(reg.calls[0].options.apiKey, "guard-key");
	});
	it("blocks at the threshold", async () => {
		const v = await screen(classifierRegistry(answer(CLASSIFIER_BLOCK_THRESHOLD)), cfg, "x");
		assert.equal(v.allowed, false);
	});
	it("throws when the classifier fails", async () => {
		await assert.rejects(screen(classifierRegistry({ stopReason: "error", errorMessage: "503" }), cfg, "x"), /classifier failed/);
	});
	it("throws when the answer carries no probability", async () => {
		await assert.rejects(screen(classifierRegistry({ stopReason: "stop", answers: {} }), cfg, "x"), /no probability/);
	});
	it("rejects out-of-range verdicts and passes through the configured retry limit", async () => {
		for (const value of [-0.1, 1.1, NaN, Infinity]) {
			const reg = classifierRegistry(answer(value));
			await assert.rejects(screen(reg, { ...cfg, maxRetries: 0 }, "hello"), /outside/);
			assert.equal(reg.calls[0].options.maxRetries, 0);
		}
	});
});

describe("attached text screening", () => {
  it("reads only the bounded pending text files, never image bytes or paths outside scratch", () => {
    const dir = mkdtempSync(join(tmpdir(), "exhibit-guard-attach-"));
    try {
      mkdirSync(join(dir, "files"));
      writeFileSync(join(dir, "files/text.bin"), "CSV_MARKER");
      writeFileSync(join(dir, "files/image.bin"), "IMAGE_BYTES");
      writeFileSync(join(dir, "manifest.json"), JSON.stringify({ version: 1, pending: { ref: "r", turn_id: "t", inherited: false, attachments: [
        { id: "1", name: "data.csv", mime_type: "text/csv", size: 10, kind: "text", file: "files/text.bin" },
        { id: "2", name: "shot.png", mime_type: "image/png", size: 11, kind: "image", file: "files/image.bin" },
        { id: "3", name: "escape.csv", mime_type: "text/csv", size: 10, kind: "text", file: "../outside" },
      ] } }));
      const text = attachedText(join(dir, "manifest.json"));
      assert.match(text, /CSV_MARKER/);
      assert.ok(!text.includes("IMAGE_BYTES"));
      assert.ok(!text.includes("outside"));
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
    assert.equal(attachedText(""), "");
    assert.equal(attachedText("/nonexistent/manifest.json"), "");
  });
  it("fails closed when a promised attachment manifest or text cannot be read", async () => {
    for (const setup of ["missing-manifest", "malformed", "wrong-version", "invalid-pending", "missing-text", "changed-size"] as const) {
      const dir = mkdtempSync(join(tmpdir(), "exhibit-guard-fail-"));
      const manifest = join(dir, "manifest.json");
      const previous = process.env.EXHIBIT_ATTACHMENTS_FILE;
      const previousEnv = { ...process.env };
      try {
        if (setup !== "missing-manifest") {
          if (setup === "malformed") {
            writeFileSync(manifest, "{");
          } else {
            let value: any = { version: 1, pending: { ref: "r", turn_id: "t", inherited: false, attachments: [
              { id: "1", name: "data.csv", mime_type: "text/csv", size: 5, kind: "text", file: "files/text.bin" },
            ] } };
            if (setup === "wrong-version") value = { version: 2, pending: value.pending };
            if (setup === "invalid-pending") value = { version: 1, pending: { ref: "r", turn_id: "t", inherited: false, attachments: "no" } };
            if (setup === "changed-size") {
              mkdirSync(join(dir, "files"), { recursive: true });
              writeFileSync(join(dir, "files/text.bin"), "x");
            }
            writeFileSync(manifest, JSON.stringify(value));
          }
        }
        Object.assign(process.env, { EXHIBIT_ATTACHMENTS_FILE: manifest, EXHIBIT_GUARD_PROVIDER: "p", EXHIBIT_GUARD_MODEL: "m", EXHIBIT_GUARD_API_KEY: "guard-key" });
        let handler: any = null;
        guard({ on: (event: string, h: any) => { if (event === "input") handler = h; } } as any);
        const registry = chatRegistry("ALLOW");
        const c = { notes: [] as string[], modelRegistry: registry, ui: { notify: (msg: string) => c.notes.push(msg) } };
        const result = await handler({ type: "input", text: "typed request", source: "rpc" }, c);
        assert.deepEqual(result, { action: "handled" }, setup);
        assert.equal(registry.calls.length, 0, `${setup} never spends a screen call`);
        assert.ok(c.notes.some((note) => note.startsWith(GUARD_SIGNAL + "error")), setup);
      } finally {
        process.env = previousEnv;
        if (previous === undefined) delete process.env.EXHIBIT_ATTACHMENTS_FILE;
        else process.env.EXHIBIT_ATTACHMENTS_FILE = previous;
        rmSync(dir, { recursive: true, force: true });
      }
    }
  });
  it("includes text attachment content in the input screen", async () => {
    const dir = mkdtempSync(join(tmpdir(), "exhibit-guard-screen-"));
    const previous = process.env.EXHIBIT_ATTACHMENTS_FILE;
    try {
      mkdirSync(join(dir, "files"));
      writeFileSync(join(dir, "files/text.bin"), "hidden attached text");
      writeFileSync(join(dir, "manifest.json"), JSON.stringify({ version: 1, pending: { ref: "r", turn_id: "t", inherited: false, attachments: [
        { id: "1", name: "data.csv", mime_type: "text/csv", size: 20, kind: "text", file: "files/text.bin" },
      ] } }));
      process.env.EXHIBIT_ATTACHMENTS_FILE = join(dir, "manifest.json");
      const registry = chatRegistry("ALLOW");
      const c = { notes: [], modelRegistry: registry, ui: { notify: (msg: string) => c.notes.push(msg) } };
      const env = { EXHIBIT_GUARD_PROVIDER: "p", EXHIBIT_GUARD_MODEL: "m", EXHIBIT_GUARD_API_KEY: "guard-key" };
      const saved = { ...process.env };
      Object.assign(process.env, env);
      let handler: any = null;
      try {
        guard({ on: (event: string, h: any) => { if (event === "input") handler = h; } } as any);
      } finally {
        Object.assign(process.env, saved);
      }
      const result = await handler({ type: "input", text: "typed request", source: "rpc" }, c);
      assert.deepEqual(result, { action: "continue" });
      assert.match(registry.calls[0].context.messages[0].content, /typed request/);
      assert.match(registry.calls[0].context.messages[0].content, /hidden attached text/);
    } finally {
      if (previous === undefined) delete process.env.EXHIBIT_ATTACHMENTS_FILE;
      else process.env.EXHIBIT_ATTACHMENTS_FILE = previous;
      rmSync(dir, { recursive: true, force: true });
    }
  });
});

describe("input hook", () => {
	function load(env: Record<string, string>) {
		const saved = { ...process.env };
		Object.assign(process.env, env);
		let handler: any = null;
		try {
			guard({ on: (event: string, h: any) => { if (event === "input") handler = h; } } as any);
		} finally {
			process.env = saved;
		}
		return handler;
	}
	const env = { EXHIBIT_GUARD_PROVIDER: "p", EXHIBIT_GUARD_MODEL: "m", EXHIBIT_GUARD_API_KEY: "guard-key" };

	function ctx(registry: any) {
		const notes: string[] = [];
		return { notes, modelRegistry: registry, ui: { notify: (msg: string) => notes.push(msg) } };
	}

	it("registers nothing without configuration", () => {
		assert.equal(load({ EXHIBIT_GUARD_PROVIDER: "", EXHIBIT_GUARD_MODEL: "", EXHIBIT_GUARD_API_KEY: "" }), null);
	});
	it("continues an allowed message silently", async () => {
		const c = ctx(chatRegistry("ALLOW"));
		const r = await load(env)({ type: "input", text: "hi", source: "rpc" }, c);
		assert.deepEqual(r, { action: "continue" });
		assert.deepEqual(c.notes, []);
	});
	it("handles a blocked message and signals the host", async () => {
		const c = ctx(chatRegistry("BLOCK"));
		const r = await load(env)({ type: "input", text: "bad", source: "rpc" }, c);
		assert.deepEqual(r, { action: "handled" });
		assert.equal(c.notes.length, 1);
		assert.ok(c.notes[0].startsWith(GUARD_SIGNAL + "blocked"));
	});
	it("fails closed when the screen errors", async () => {
		const c = ctx(chatRegistry("maybe?"));
		const r = await load(env)({ type: "input", text: "x", source: "rpc" }, c);
		assert.deepEqual(r, { action: "handled" });
		assert.ok(c.notes[0].startsWith(GUARD_SIGNAL + "error"));
	});
	it("reports usage on an allowed message, and nothing else", async () => {
		const c = ctx(chatRegistry("ALLOW", { usage: USAGE }));
		const r = await load(env)({ type: "input", text: "hi", source: "rpc" }, c);
		assert.deepEqual(r, { action: "continue" });
		assert.equal(c.notes.length, 1);
		assert.ok(c.notes[0].startsWith(GUARD_SIGNAL + "usage "));
		assert.deepEqual(JSON.parse(c.notes[0].slice((GUARD_SIGNAL + "usage ").length)), { provider: "p", model: "m", usage: USAGE });
	});
	it("reports usage before the block on a blocked message", async () => {
		const c = ctx(chatRegistry("BLOCK", { usage: USAGE }));
		await load(env)({ type: "input", text: "bad", source: "rpc" }, c);
		assert.deepEqual(c.notes.map((n) => n.split(" ")[0]), [GUARD_SIGNAL + "usage", GUARD_SIGNAL + "blocked"]);
	});
	it("skips text an extension injected", async () => {
		const c = ctx(chatRegistry("BLOCK"));
		const r = await load(env)({ type: "input", text: "x", source: "extension" }, c);
		assert.deepEqual(r, { action: "continue" });
	});
	it("ignores a late refusal from a superseded admission without touching the next one", async () => {
		const dir = mkdtempSync(join(tmpdir(), "exhibit-guard-stale-"));
		const manifestPath = join(dir, "manifest.json");
		const writePending = (ref: string) => writeFileSync(manifestPath, JSON.stringify({
			version: 1,
			pending: {
				ref, turn_id: "turn-" + ref, inherited: false,
				attachments: [{ id: "att-1", name: "data.csv", mime_type: "text/csv", size: 1, kind: "text", file: "files/text.bin" }],
			},
		}));
		mkdirSync(join(dir, "files"));
		writeFileSync(join(dir, "files/text.bin"), "x");
		writePending("ref-old");
		const previous = process.env.EXHIBIT_ATTACHMENTS_FILE;
		process.env.EXHIBIT_ATTACHMENTS_FILE = manifestPath;
		try {
			for (const [verdict, wantSignal] of [["BLOCK", "blocked"], ["maybe?", "error"]] as const) {
				let release!: () => void;
				const gate = new Promise<void>((resolve) => { release = resolve; });
				const registry = {
					...chatRegistry(verdict, { usage: USAGE }),
					complete: async () => {
						await gate;
						return { stopReason: "stop", usage: USAGE, content: [{ type: "text", text: verdict }] };
					},
				};
				const c = { notes: [] as string[], modelRegistry: registry, ui: { notify: (msg: string) => c.notes.push(msg) } };
				const pending = load(env)({ type: "input", text: "old request", source: "rpc" }, c);
				// Stop/next admission supersedes the manifest before this screen resolves.
				writePending("ref-next");
				release();
				assert.deepEqual(await pending, { action: "handled" });
				assert.ok(!c.notes.some((note) => note.startsWith(GUARD_SIGNAL + wantSignal)),
					`a superseded ${wantSignal} signal must not reach the host`);
				assert.ok(c.notes.every((note) => note.startsWith(GUARD_SIGNAL + "usage")));
				assert.equal(JSON.parse(readFileSync(manifestPath, "utf8")).pending.ref, "ref-next");
				writePending("ref-old");
			}
		} finally {
			if (previous === undefined) delete process.env.EXHIBIT_ATTACHMENTS_FILE;
			else process.env.EXHIBIT_ATTACHMENTS_FILE = previous;
			rmSync(dir, { recursive: true, force: true });
		}
	});
});


describe("prompt-bound manifests", () => {
	const digest = (text: string) => createHash("sha256").update(text).digest("hex");
	function fixture(ref: string, rest: string, markerText: string) {
		const dir = mkdtempSync(join(tmpdir(), "exhibit-guard-prompt-"));
		mkdirSync(join(dir, "files"));
		writeFileSync(join(dir, "files", ref + ".bin"), markerText);
		const manifest = {
			version: 1, prompt_ref: ref, prompt_digest: digest(rest),
			pending: {
				ref, turn_id: "turn-" + ref, inherited: false,
				attachments: [{ id: "att-" + ref, name: ref + ".csv", mime_type: "text/csv", size: Buffer.byteLength(markerText), kind: "text", file: "files/" + ref + ".bin" }],
			},
		};
		writeFileSync(join(dir, "prompt-" + ref + ".json"), JSON.stringify(manifest));
		writeFileSync(join(dir, "manifest.json"), JSON.stringify({ version: 1 }));
		return { dir, manifestPath: join(dir, "manifest.json") };
	}
	it("signals an unavailable immutable manifest for its exact admission without spending a screen", async () => {
		const dir = mkdtempSync(join(tmpdir(), "exhibit-guard-missing-prompt-"));
		const manifestPath = join(dir, "manifest.json");
		writeFileSync(manifestPath, JSON.stringify({ version: 1 }));
		const previous = { ...process.env };
		try {
			Object.assign(process.env, {
				EXHIBIT_ATTACHMENTS_FILE: manifestPath,
				EXHIBIT_GUARD_PROVIDER: "p", EXHIBIT_GUARD_MODEL: "m", EXHIBIT_GUARD_API_KEY: "guard-key",
			});
			let handler: any = null;
			guard({ on: (event: string, h: any) => { if (event === "input") handler = h; } } as any);
			const registry = chatRegistry("ALLOW");
			const notes: string[] = [];
			const ctx = { notes, modelRegistry: registry, ui: { notify: (msg: string) => notes.push(msg) } };
			const result = await handler({ type: "input", text: "<!--exhibit-attachment-binding:missing-ref-->please help", source: "rpc" }, ctx);
			assert.deepEqual(result, { action: "handled" });
			assert.equal(registry.calls.length, 0, "a missing manifest never spends a screen call");
			assert.ok(notes.includes(GUARD_SIGNAL + "error attachment manifest unavailable admission=missing-ref"));
		} finally {
			process.env = previous;
			rmSync(dir, { recursive: true, force: true });
		}
	});
	it("screens only the exact immutable manifest named by the leading marker and strips the marker", async () => {
		const env = { ...process.env };
		const a = fixture("ref-a", "A words", "A_FILE_MARKER");
		const b = fixture("ref-b", "B words", "B_FILE_MARKER");
		try {
			Object.assign(process.env, {
				EXHIBIT_ATTACHMENTS_FILE: a.manifestPath,
				EXHIBIT_GUARD_PROVIDER: "p", EXHIBIT_GUARD_MODEL: "m", EXHIBIT_GUARD_API_KEY: "guard-key",
			});
			let handler: any = null;
			guard({ on: (event: string, h: any) => { if (event === "input") handler = h; } } as any);
			const registry = chatRegistry("ALLOW");
			const notes: string[] = [];
			const ctx = { notes, modelRegistry: registry, ui: { notify: (msg: string) => notes.push(msg) } };
			const result = await handler({ type: "input", text: "<!--exhibit-attachment-binding:ref-a-->" + "A words", source: "rpc" }, ctx);
			assert.deepEqual(result, { action: "transform", text: "A words" });
			assert.match(registry.calls[0].context.messages[0].content, /A_FILE_MARKER/);
			assert.ok(!registry.calls[0].context.messages[0].content.includes("B_FILE_MARKER"));
			// A marker pointing at A's manifest cannot screen a different prompt.
			const bad = await handler({ type: "input", text: "<!--exhibit-attachment-binding:ref-a-->" + "B words", source: "rpc" }, ctx);
			assert.deepEqual(bad, { action: "handled" });
			assert.equal(registry.calls.length, 1, "a mismatched prompt digest never spends a screen call");
			assert.ok(notes.some((note) => note.startsWith(GUARD_SIGNAL + "error") && note.includes("admission=ref-a")));
			// Rebind the same path to B's own manifest for B's prompt.
			unlinkSync(join(a.dir, "prompt-ref-a.json"));
			writeFileSync(join(b.dir, "prompt-ref-b.json"), JSON.stringify({
				version: 1, prompt_ref: "ref-b", prompt_digest: digest("B words"),
				pending: { ref: "ref-b", turn_id: "turn-ref-b", inherited: false, attachments: [
					{ id: "att-ref-b", name: "ref-b.csv", mime_type: "text/csv", size: Buffer.byteLength("B_FILE_MARKER"), kind: "text", file: "files/ref-b.bin" },
				] },
			}));
			process.env.EXHIBIT_ATTACHMENTS_FILE = b.manifestPath;
			const resultB = await handler({ type: "input", text: "<!--exhibit-attachment-binding:ref-b-->" + "B words", source: "rpc" }, ctx);
			assert.deepEqual(resultB, { action: "transform", text: "B words" });
			assert.match(registry.calls[1].context.messages[0].content, /B_FILE_MARKER/);
			assert.ok(!registry.calls[1].context.messages[0].content.includes("A_FILE_MARKER"));
			// A retired admission file is gone: the old hook fails closed and is
			// never allowed to fall through to the legacy manifest.
			writeFileSync(join(b.dir, "manifest.json"), JSON.stringify({
				version: 1, pending: { ref: "ref-b", turn_id: "turn-ref-b", inherited: false, attachments: [
					{ id: "att-ref-b", name: "ref-b.csv", mime_type: "text/csv", size: Buffer.byteLength("B_FILE_MARKER"), kind: "text", file: "files/ref-b.bin" },
				] },
			}));
			const callsBefore = registry.calls.length;
			const retired = await handler({ type: "input", text: "<!--exhibit-attachment-binding:ref-a-->" + "A words", source: "rpc" }, ctx);
			assert.deepEqual(retired, { action: "handled" });
			assert.equal(registry.calls.length, callsBefore, "a retired prompt never reads the next manifest");
		} finally {
			process.env = env;
			rmSync(a.dir, { recursive: true, force: true });
			rmSync(b.dir, { recursive: true, force: true });
		}
	});
});

describe("prompt templates", () => {
	// Moving the screening prompts into prompts/*.tmpl must not change a byte
	// the screening model sees (Exh-9jcb).
	it("renders the chat and classifier prompts exactly as before", async () => {
		const { readFileSync } = await import("node:fs");
		const { chatScreenPrompt, DEFAULT_POLICY } = await import("./guard.ts");
		const golden = (n: string) => readFileSync(new URL(`../testdata/prompts/${n}.golden`, import.meta.url), "utf8");
		assert.equal(chatScreenPrompt(DEFAULT_POLICY), golden("guard-chat-screen"));
		const registry = classifierRegistry({ violates: 0 });
		await screen(registry as any, { ...cfg, policy: DEFAULT_POLICY }, "hi").catch(() => {});
		assert.equal(registry.calls[0].context.questions.violates.instructions, golden("guard-classify"));
	});
});


describe("guard diagnostics never echo private content", () => {
	const marker = "PRIVATE_ATTACHMENT_MARKER_7f3a";
	it("unparseable model replies and provider errors keep only fixed categories", async () => {
		await assert.rejects(screen(chatRegistry(`sure, the file says ${marker}`), cfg, "x"), (error: any) => {
			assert.equal(error.category, "screen reply unparseable");
			assert.ok(!String(error.message).includes(marker));
			return true;
		});
		const throwing = {
			...chatRegistry("ALLOW"),
			complete: async () => { throw new Error(`provider failed with ${marker}`); },
		};
		await assert.rejects(screen(throwing, cfg, "x"), (error: any) => {
			assert.equal(error.category, "chat provider error");
			assert.ok(!String(error.message).includes(marker));
			return true;
		});
		const failingClassifier = classifierRegistry({ stopReason: "error", errorMessage: marker });
		await assert.rejects(screen(failingClassifier, cfg, "x"), (error: any) => {
			assert.equal(error.category, "classifier failed");
			assert.ok(!String(error.message).includes(marker));
			return true;
		});
	});
	it("the input hook signal carries no provider error text", async () => {
		const dir = mkdtempSync(join(tmpdir(), "exhibit-guard-leak-"));
		const previousEnv = { ...process.env };
		try {
			mkdirSync(join(dir, "files"));
			writeFileSync(join(dir, "files/text.bin"), marker);
			writeFileSync(join(dir, "manifest.json"), JSON.stringify({ version: 1, pending: { ref: "r", turn_id: "t", inherited: false, attachments: [
				{ id: "1", name: "data.csv", mime_type: "text/csv", size: marker.length, kind: "text", file: "files/text.bin" },
			] } }));
			Object.assign(process.env, { EXHIBIT_ATTACHMENTS_FILE: join(dir, "manifest.json"), EXHIBIT_GUARD_PROVIDER: "p", EXHIBIT_GUARD_MODEL: "m", EXHIBIT_GUARD_API_KEY: "guard-key" });
			let handler: any = null;
			guard({ on: (event: string, h: any) => { if (event === "input") handler = h; } } as any);
			const registry = {
				...chatRegistry("ALLOW"),
				complete: async () => { throw new Error(`echoed ${marker}`); },
			};
			const notes: string[] = [];
			const c = { notes, modelRegistry: registry, ui: { notify: (msg: string) => notes.push(msg) } };
			const result = await handler({ type: "input", text: "typed request", source: "rpc" }, c);
			assert.deepEqual(result, { action: "handled" });
			assert.ok(notes.some((note) => note === GUARD_SIGNAL + "error chat provider error admission=r"));
			assert.ok(!notes.join("\n").includes(marker));
		} finally {
			process.env = previousEnv;
			rmSync(dir, { recursive: true, force: true });
		}
	});
});
