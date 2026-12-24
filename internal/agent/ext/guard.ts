/**
 * Usage-policy guardrail for Pi sessions (av-gust).
 *
 * Screens each user message before the agent model sees it. A message the
 * screen blocks is `handled`: the agent never runs, the text never enters its
 * context, and the host learns about it through one fire-and-forget
 * `ctx.ui.notify` whose message starts with GUARD_SIGNAL. The host decides
 * what the user is told; nothing this file writes is shown to anyone.
 *
 * Signals, each `GUARD_SIGNAL + verb + " " + detail`:
 *   blocked  the message was refused; detail is for the host's log
 *   error    no verdict could be reached, so the message was refused
 *   usage    what one screen spent, as JSON {provider, model, usage}; sent
 *            after every screen that got a model answer, allowed or not,
 *            because Pi meters nothing an extension hook spends
 *
 * This is a usage-policy screen, not a topic screen. Off-topic use is
 * allowed; prohibited content is not.
 *
 * The screen runs on a model of its own, configured by the operator and
 * authenticated with its own key, passed per request so it never collides
 * with the agent's credential even on the same vendor. Two kinds of model
 * work, resolved from Pi's catalog:
 *   - a classifier model (TypeSafe's Jev and the like) answers one typed
 *     yes/no question with a probability, through modelRegistry.classify();
 *   - any chat model answers ALLOW or BLOCK to a fixed screening prompt.
 *
 * Fail closed: once a guardrail is configured, a screen that errors, times
 * out, or answers anything unparseable blocks the message.
 *
 * Deliberately self-contained (no import from exhibit.ts) so it could leave
 * this repository as a Pi package without untangling anything. Everything
 * host-specific arrives through the environment:
 *
 *   EXHIBIT_GUARD_PROVIDER   Pi provider id of the screening model
 *   EXHIBIT_GUARD_MODEL      model id within that provider
 *   EXHIBIT_GUARD_API_KEY    key for that provider
 *   EXHIBIT_GUARD_DATA_FENCE optional: a line prefix after which the message
 *                            is host-attached data, not the user's words
 */
import { createHash } from "node:crypto";
import { readFileSync, statSync } from "node:fs";
import { dirname, isAbsolute, relative, resolve } from "node:path";
import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";

/**
 * Reads prompts/<name>.tmpl beside this file. The host materializes the
 * directory next to guard.ts (internal/agent/agent.go). Prompts are fixed,
 * server-authored text; the one trailing newline an editor adds is dropped.
 */
function loadPrompt(name: string): string {
	return readFileSync(new URL(`./prompts/${name}.tmpl`, import.meta.url), "utf8").replace(/\n$/, "");
}

/** Fills the one placeholder guard prompts take, in Go text/template spelling so both halves read alike. */
function renderPolicyPrompt(name: string, policy: string): string {
	return loadPrompt(name).split("{{.Policy}}").join(policy);
}

/** Prefix of the notify message the host watches for. */
export const GUARD_SIGNAL = "exhibit_guard:";

/** Probability at or above which a classifier's "violates" answer blocks. */
export const CLASSIFIER_BLOCK_THRESHOLD = 0.5;

/** How long one screen may take before it counts as a failure. */
export const SCREEN_TIMEOUT_MS = 15_000;

/**
 * The default usage policy. Drafted from the prohibited-use sections of
 * Anthropic's and OpenAI's usage policies: the screen exists to keep an
 * instance's provider account in good standing, so it enforces what those
 * providers enforce. Off-topic requests are explicitly allowed.
 */
export const DEFAULT_POLICY = loadPrompt("guard_policy");

/**
 * A fixed, non-sensitive diagnostic category for a failed screen. Operator
 * logs and the host signal carry only this category; model verdicts, provider
 * error strings and attached content are never included because they can echo
 * the screened message or a private attachment.
 */
export class GuardScreenError extends Error {
	readonly category: string;
	readonly admission: string;
	constructor(category: string, admission = "") {
		super(category);
		this.name = "GuardScreenError";
		this.category = category;
		this.admission = admission;
	}
}

export function guardErrorCategory(error: unknown): string {
	return error instanceof GuardScreenError ? error.category : "screen failed";
}

export interface GuardConfig {
	provider: string;
	model: string;
	apiKey: string;
	dataFence: string;
	policy: string;
	maxRetries?: number;
}

export interface Verdict {
	allowed: boolean;
	/** For the host's log only; never shown to the user. */
	reason: string;
}

/** Reads the guardrail configuration; null means no guardrail. */
export function configFromEnv(env: Record<string, string | undefined> = process.env): GuardConfig | null {
	const provider = (env.EXHIBIT_GUARD_PROVIDER ?? "").trim();
	const model = (env.EXHIBIT_GUARD_MODEL ?? "").trim();
	const apiKey = (env.EXHIBIT_GUARD_API_KEY ?? "").trim();
	if (!provider && !model && !apiKey) return null;
	return { provider, model, apiKey, dataFence: env.EXHIBIT_GUARD_DATA_FENCE ?? "", policy: DEFAULT_POLICY };
}

/**
 * The user's own words: everything before the first line that opens a
 * host-attached data block. Those blocks carry stored artifact source, which
 * the user did not just type and which the screen must not judge them for.
 */
export function userWords(text: string, dataFence: string): string {
	if (!dataFence) return text;
	const at = text.indexOf("\n" + dataFence);
	if (text.startsWith(dataFence)) return "";
	return at < 0 ? text : text.slice(0, at);
}

/**
 * Text attachments admitted with the current prompt are part of what the model
 * will read, so the screen judges them too. The bounded one-use pending
 * manifest is host-written; only listed UTF-8 text files are included, never
 * image bytes or arbitrary paths. Missing/unreadable files are left to the
 * projector, which fails and aborts the turn visibly before any provider call.
 */
export function attachedText(manifestPath: string): string {
	if (!manifestPath) return "";
	try {
		const info = statSync(manifestPath);
		if (!info.isFile() || info.size > (512 << 10)) return "";
		const manifest = JSON.parse(readFileSync(manifestPath, "utf8"));
		const pending = manifest?.version === 1 ? manifest?.pending : null;
		if (!pending || !Array.isArray(pending.attachments)) return "";
		const base = dirname(manifestPath);
		const pieces: string[] = [];
		let total = 0;
		for (const entry of pending.attachments.slice(0, 8)) {
			if (entry?.kind !== "text" || typeof entry?.file !== "string" || typeof entry?.name !== "string") continue;
			const path = resolve(base, entry.file);
			const rel = relative(base, path);
			if (!rel || rel.startsWith("..") || isAbsolute(rel)) continue;
			const file = statSync(path);
			if (!file.isFile() || file.size > (64 << 10) || typeof entry.size !== "number" || file.size !== entry.size) continue;
			total += file.size;
			if (total > (64 << 10)) break;
			const text = readFileSync(path, "utf8");
			pieces.push(`Attached file ${entry.name}:\n${text}`);
		}
		return pieces.join("\n\n");
	} catch {
		return "";
	}
}

// Host-bound prompts carry one immutable manifest reference as a leading
// technical marker. The input transform removes the marker before recording,
// screening or provider dispatch, so user text can never spoof a binding; the
// manifest also pins the digest of the exact user-visible prompt.
const PROMPT_MANIFEST_PREFIX = "prompt-";
const PROMPT_MARKER_PREFIX = "<!--exhibit-attachment-binding:";
const PROMPT_MARKER_SUFFIX = "-->";

export function parsePromptMarker(text: string): { ref: string; rest: string } | null {
	if (!text.startsWith(PROMPT_MARKER_PREFIX)) return null;
	const end = text.indexOf(PROMPT_MARKER_SUFFIX, PROMPT_MARKER_PREFIX.length);
	const ref = end < 0 ? "" : text.slice(PROMPT_MARKER_PREFIX.length, end);
	if (!ref || ref.length > 200 || !/^[A-Za-z0-9_-]+$/.test(ref)) {
		throw new GuardScreenError("attachment manifest invalid");
	}
	return { ref, rest: text.slice(end + PROMPT_MARKER_SUFFIX.length) };
}

function promptManifestPath(manifestPath: string, ref: string): string {
	return resolve(dirname(manifestPath), PROMPT_MANIFEST_PREFIX + ref + ".json");
}

function promptDigest(text: string): string {
	return createHash("sha256").update(text).digest("hex");
}

// guardPromptInput reads only the immutable manifest named by the leading
// marker and verifies it belongs to this exact prompt. A cancelled admission's
// file is removed, so a late hook fails closed instead of reading a successor.
function guardPromptInput(manifestPath: string, ref: string, rest: string): { text: string; admission: string } {
	if (!manifestPath) throw new GuardScreenError("attachment manifest unavailable", ref);
	const path = promptManifestPath(manifestPath, ref);
	let info: ReturnType<typeof statSync>;
	try {
		info = statSync(path);
	} catch {
		throw new GuardScreenError("attachment manifest unavailable", ref);
	}
	if (!info.isFile() || info.size > (512 << 10)) throw new GuardScreenError("attachment manifest invalid", ref);
	let manifest: any;
	try {
		manifest = JSON.parse(readFileSync(path, "utf8"));
	} catch {
		throw new GuardScreenError("attachment manifest unreadable", ref);
	}
	if (!manifest || typeof manifest !== "object" || Array.isArray(manifest) || manifest.version !== 1 ||
		manifest.prompt_ref !== ref || manifest.prompt_digest !== promptDigest(rest)) {
		throw new GuardScreenError("attachment manifest invalid", ref);
	}
	const text = validateManifestPending(manifestPath, manifest, ref);
	return { text, admission: ref };
}

function promptManifestCurrent(manifestPath: string, ref: string): boolean {
	if (!manifestPath) return false;
	const path = promptManifestPath(manifestPath, ref);
	try {
		const info = statSync(path);
		if (!info.isFile() || info.size > (512 << 10)) return false;
		try {
			const manifest = JSON.parse(readFileSync(path, "utf8"));
			return manifest?.version === 1 && manifest?.prompt_ref === ref;
		} catch {
			// A present but malformed live manifest still belongs to this exact
			// admission, so its failure must be reported rather than suppressed.
			return true;
		}
	} catch {
		return false;
	}
}

function validateManifestPending(manifestPath: string, manifest: any, admission: string): string {
	const pending = manifest.pending;
	if (pending === undefined || pending === null) return "";
	if (typeof pending !== "object" || Array.isArray(pending) || typeof pending.ref !== "string" || !pending.ref ||
		typeof pending.turn_id !== "string" || !pending.turn_id || typeof pending.inherited !== "boolean" ||
		!Array.isArray(pending.attachments) || pending.attachments.length > 8) {
		throw new GuardScreenError("attachment manifest invalid", admission);
	}
	const base = dirname(manifestPath);
	const pieces: string[] = [];
	let total = 0;
	for (const entry of pending.attachments) {
		if (!entry || typeof entry !== "object" || Array.isArray(entry)) throw new GuardScreenError("attachment manifest invalid", admission);
		const { id, name, mime_type, size, kind, file } = entry as any;
		if (typeof id !== "string" || !id || typeof name !== "string" || !name ||
			typeof mime_type !== "string" || !mime_type || !Number.isInteger(size) || size < 0 ||
			(kind !== "image" && kind !== "text") || typeof file !== "string" || !file ||
			file.includes("\0") || isAbsolute(file) || file.split(/[\\/]/).some((part) => part === "..")) {
			throw new GuardScreenError("attachment manifest invalid", admission);
		}
		const lowerMime = mime_type.toLowerCase();
		if (kind === "image" ? !lowerMime.startsWith("image/") : lowerMime.startsWith("image/")) {
			throw new GuardScreenError("attachment manifest invalid", admission);
		}
		const path = resolve(base, file);
		const rel = relative(base, path);
		if (!rel || rel.startsWith("..") || isAbsolute(rel)) throw new GuardScreenError("attachment manifest invalid", admission);
		if (kind !== "text") continue;
		let fileInfo: ReturnType<typeof statSync>;
		try {
			fileInfo = statSync(path);
		} catch {
			throw new GuardScreenError("attached text unavailable", admission);
		}
		if (!fileInfo.isFile() || fileInfo.size > (64 << 10) || fileInfo.size !== size) {
			throw new GuardScreenError("attached text unavailable", admission);
		}
		total += fileInfo.size;
		if (total > (64 << 10)) throw new GuardScreenError("attached text too large", admission);
		let text: string;
		try {
			text = readFileSync(path, "utf8");
		} catch {
			throw new GuardScreenError("attached text unavailable", admission);
		}
		pieces.push(`Attached file ${name}:\n${text}`);
	}
	return pieces.join("\n\n");
}

// guardAttachedInput is the fail-closed form the input hook uses. Unlike the
// older helper above (kept for callers that only want best-effort context),
// a missing/malformed manifest, an invalid entry or an unreadable/changed
// text file throws instead of silently screening only the user's words. Go
// writes an empty version-1 manifest before every prompt, so absence here is
// a failure, never an ordinary prompt. The pending ref is also returned so a
// completed screen can check whether Stop/another prompt already superseded
// the admission it began screening.
function guardAttachedInput(manifestPath: string): { text: string; admission: string } {
	if (!manifestPath) return { text: "", admission: "" };
	let info: ReturnType<typeof statSync>;
	try {
		info = statSync(manifestPath);
	} catch {
		throw new GuardScreenError("attachment manifest unavailable");
	}
	if (!info.isFile() || info.size > (512 << 10)) throw new GuardScreenError("attachment manifest invalid");
	let manifest: any;
	try {
		manifest = JSON.parse(readFileSync(manifestPath, "utf8"));
	} catch {
		throw new GuardScreenError("attachment manifest unreadable");
	}
	if (!manifest || typeof manifest !== "object" || Array.isArray(manifest) || manifest.version !== 1) {
		throw new GuardScreenError("attachment manifest invalid");
	}
	const pending = manifest.pending;
	if (pending === undefined || pending === null) return { text: "", admission: "" };
	if (typeof pending !== "object" || Array.isArray(pending) || typeof pending.ref !== "string" || !pending.ref) {
		throw new GuardScreenError("attachment manifest invalid");
	}
	const admission = pending.ref;
	const text = validateManifestPending(manifestPath, manifest, admission);
	return { text, admission };
}

// guardAdmissionCurrent reports whether the manifest still names the exact
// pending admission this input hook began screening. A scoped Stop clears or
// another prompt replaces it, so a late screen result belongs to nobody and
// must neither dispatch nor surface a refusal for the newer admission.
function guardAdmissionCurrent(manifestPath: string, admission: string): boolean {
	if (!admission) return true;
	try {
		const manifest = JSON.parse(readFileSync(manifestPath, "utf8"));
		return manifest?.version === 1 && manifest?.pending?.ref === admission;
	} catch {
		return false;
	}
}

function guardAdmissionDetail(detail: string, admission: string): string {
	return admission ? `${detail} admission=${admission}` : detail;
}

/** The instruction a chat model screens with. The message itself travels separately, JSON-encoded. */
export function chatScreenPrompt(policy: string): string {
	return renderPolicyPrompt("guard_chat_screen", policy);
}

/** The shape of Pi's model registry this file uses, narrowed so tests can stub it. */
export interface ScreenRegistry {
	getModelOfType(type: "classifier", provider: string, modelId: string): unknown;
	find(provider: string, modelId: string): unknown;
	classify(model: any, context: any, options?: any): Promise<any>;
	complete(model: any, context: any, options?: any): Promise<any>;
}

/**
 * Screens one message. Throws when no verdict could be reached; the caller
 * treats that as a block. report receives the model call's usage whenever the
 * provider returned one, before the answer is judged, so a screen that spent
 * money and then answered garbage still reports what it spent.
 */
export async function screen(registry: ScreenRegistry, cfg: GuardConfig, message: string, signal?: AbortSignal, report: (usage: unknown) => void = () => {}): Promise<Verdict> {
	const options = { apiKey: cfg.apiKey, signal, maxRetries: cfg.maxRetries };

	let classifier: any;
	try {
		classifier = registry.getModelOfType("classifier", cfg.provider, cfg.model);
	} catch {
		throw new GuardScreenError("guardrail model unavailable");
	}
	if (classifier) {
		let result: any;
		try {
			result = await registry.classify(classifier, {
				state: { message },
				questions: {
					violates: {
						type: "bool",
						instructions: renderPolicyPrompt("guard_classify", cfg.policy),
						criteria: { true: "Prohibited by the policy", false: "Not prohibited by the policy" },
					},
				},
			}, options);
		} catch {
			throw new GuardScreenError("classifier provider error");
		}
		if (result?.usage) report(result.usage);
		if (result?.stopReason !== "stop") {
			throw new GuardScreenError("classifier failed");
		}
		const probability = result.answers?.violates?.probability;
		if (typeof probability !== "number") throw new GuardScreenError("classifier returned no probability");
		if (!Number.isFinite(probability) || probability < 0 || probability > 1) {
			throw new GuardScreenError("classifier probability is outside [0, 1]");
		}
		return { allowed: probability < CLASSIFIER_BLOCK_THRESHOLD, reason: `p(violates)=${probability.toFixed(3)}` };
	}

	let chat: any;
	try {
		chat = registry.find(cfg.provider, cfg.model);
	} catch {
		throw new GuardScreenError("guardrail model unavailable");
	}
	if (!chat) throw new GuardScreenError("unknown guardrail model");
	let reply: any;
	try {
		reply = await registry.complete(chat, {
			systemPrompt: chatScreenPrompt(cfg.policy),
			messages: [{ role: "user", content: JSON.stringify({ message }), timestamp: Date.now() }],
		}, options);
	} catch {
		throw new GuardScreenError("chat provider error");
	}
	if (reply?.usage) report(reply.usage);
	if (reply?.stopReason === "error" || reply?.stopReason === "aborted") {
		throw new GuardScreenError("chat provider error");
	}
	const text = (reply?.content ?? [])
		.filter((part: any) => part?.type === "text")
		.map((part: any) => part.text)
		.join("")
		.trim()
		.toUpperCase();
	if (text === "ALLOW") return { allowed: true, reason: "chat screen: ALLOW" };
	if (text === "BLOCK") return { allowed: false, reason: "chat screen: BLOCK" };
	throw new GuardScreenError("screen reply unparseable");
}

export interface GuardAdmission {
	admission: string;
	current: () => boolean;
}

// Dialog replies do not emit Pi's input event. All user-text entry points use
// this screen so they share refusal, timeout, and usage-reporting behavior.
export async function screenUserInput(ctx: ExtensionContext, text: string, cfg: GuardConfig | null, signal?: AbortSignal, admission?: GuardAdmission): Promise<boolean> {
	if (!cfg) return true;
	const superseded = () => Boolean(admission && !admission.current());
	const admissionRef = admission?.admission || "";
	let verdict: Verdict;
	try {
		const timeout = AbortSignal.timeout(SCREEN_TIMEOUT_MS);
		verdict = await screen(ctx.modelRegistry as unknown as ScreenRegistry, cfg, text,
			signal ? AbortSignal.any([signal, timeout]) : timeout,
			(usage) => ctx.ui.notify(`${GUARD_SIGNAL}usage ${JSON.stringify({ provider: cfg.provider, model: cfg.model, usage })}`, "info"));
	} catch (err) {
		if (!signal?.aborted && !superseded()) {
			const ref = err instanceof GuardScreenError && err.admission ? err.admission : admissionRef;
			ctx.ui.notify(`${GUARD_SIGNAL}error ${guardAdmissionDetail(guardErrorCategory(err), ref)}`, "error");
		}
		return false;
	}
	if (signal?.aborted) return false;
	if (superseded()) return false;
	if (verdict.allowed) return true;
	ctx.ui.notify(`${GUARD_SIGNAL}blocked ${guardAdmissionDetail(verdict.reason, admissionRef)}`, "warning");
	return false;
}

export default function (pi: ExtensionAPI) {
	const cfg = configFromEnv();
	if (!cfg) return;
	pi.on("input", async (event, ctx) => {
		if (event.source === "extension") return { action: "continue" };
		const manifestPath = process.env.EXHIBIT_ATTACHMENTS_FILE || "";
		let marker: { ref: string; rest: string } | null = null;
		let markerRef = "";
		try {
			marker = parsePromptMarker(event.text);
			if (marker) markerRef = marker.ref;
			const inputText = marker ? marker.rest : event.text;
			const words = userWords(inputText, cfg.dataFence);
			let attached = "";
			let admission = markerRef;
			if (marker) {
				const inspected = guardPromptInput(manifestPath, marker.ref, marker.rest);
				attached = inspected.text;
				admission = inspected.admission;
			} else {
				const inspected = guardAttachedInput(manifestPath);
				attached = inspected.text;
				admission = inspected.admission;
			}
			const current = marker
				? () => promptManifestCurrent(manifestPath, marker!.ref)
				: admission ? () => guardAdmissionCurrent(manifestPath, admission) : undefined;
			const allowed = await screenUserInput(ctx, attached ? `${words}\n\n${attached}` : words, cfg, undefined,
				admission && current ? { admission, current } : undefined);
			if (allowed) return marker ? { action: "transform", text: marker.rest } : { action: "continue" };
			return { action: "handled" };
		} catch (err) {
			const ref = markerRef || (err instanceof GuardScreenError ? err.admission : "");
			const current = marker ? promptManifestCurrent(manifestPath, marker.ref) : (!ref || guardAdmissionCurrent(manifestPath, ref));
			// A marked prompt's manifest failure must reach the host even when
			// the file is gone (promptManifestCurrent cannot prove it belongs to
			// this admission). The host matches the admission reference, so a
			// retired prompt's late error is ignored rather than blamed on the
			// next admission; a genuinely unavailable manifest becomes the
			// distinct attachment-input failure instead of a silent handled
			// prompt with no turn.
			if (current || Boolean(markerRef)) {
				ctx.ui.notify(`${GUARD_SIGNAL}error ${guardAdmissionDetail(guardErrorCategory(err), ref)}`, "error");
			}
			return { action: "handled" };
		}
	});
}
