import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { Type } from "typebox";

const decisions = ["downloads", "clipboard", "links", "camera", "microphone", "geolocation", "ai", "relay", "site"];
const reviews = ["connections", "schedules", "sharing", "actions"];
const permissions = [...decisions, ...reviews];
const statuses = ["ask", "review", "approved", "unavailable", "denied", "deferred", "covered"];
const originParameter = Type.Optional(Type.String({
	description: "One exact origin, e.g. https://api.example.com. No wildcard, path, query, fragment or credentials.",
	maxLength: 320,
}));

type Read = (method: string, path: string, body?: unknown, signal?: AbortSignal) => Promise<any>;

// Core canonicalizes and validates the origin. Refuse non-origin input before
// constructing even a local request URL. Never echo invalid input or HTTP
// errors, which can contain query strings and unrelated private metadata.
function validOrigin(value: unknown): value is string {
	return typeof value === "string" && value.length <= 320 && /^https?:\/\/[a-z0-9._:\[\]-]+\/?$/i.test(value);
}

function permissionStatus(report: any, kind: string): string {
	if (reviews.includes(kind)) return Array.isArray(report.reviews) && report.reviews.includes(kind) ? "review" : "unavailable";
	const status = report.permissions?.[kind]?.status;
	return statuses.includes(status) ? status : "unavailable";
}

// Explicit projection. Neither revision used by the approval protocol nor
// new API fields become part of a tool result or a conversation transcript.
function project(report: any) {
	const permissions: Record<string, object> = {};
	for (const kind of decisions) {
		if (!report.permissions?.[kind]) continue;
		permissions[kind] = { approved: report.permissions[kind].approved === true, status: permissionStatus(report, kind) };
	}
	const flags: Record<string, boolean> = {};
	for (const key of ["network_unrestricted", "direct_open", "ai_available", "ai_pending", "ai_complete", "ai_decide", "ai_images",
		"relay_enabled", "connections_enabled", "connections_linked", "schedules_enabled", "scheduled_refresh",
		"named_shares", "public_link", "shared_data", "agent_state_private", "private_state"]) {
		flags[key] = report[key] === true;
	}
	const sites = Array.isArray(report.sites) ? report.sites.slice(0, 32)
		.filter((site: any) => validOrigin(site?.origin) && ["allow", "block", "undecided"].includes(site.decision))
		.map((site: any) => ({ origin: site.origin, decision: site.decision, direct: site.direct === true, relay_eligible: site.relay_eligible === true })) : [];
	return {
		permissions, sites, ...flags,
		reviews: reviews.filter(kind => permissionStatus(report, kind) === "review"),
		share_attribution: ["inherit", "show", "hide"].includes(report.share_attribution) ? report.share_attribution : "unknown",
		action_policy: ["none", "paused", "stale", "approved", "private"].includes(report.action_policy) ? report.action_policy : "unavailable",
		modify_actions: ["approved", "review", "private"].includes(report.modify_actions) ? report.modify_actions : "unavailable",
		state_write: ["legacy", "actions", "private"].includes(report.state_write) ? report.state_write : "unavailable",
		...(Number.isSafeInteger(report.next_page) && report.next_page > 0 ? { next_page: report.next_page } : {}),
		...(report.omitted === true ? { omitted: true } : {}),
	};
}

function outcome(status: string, permission?: string) {
	const text = status === "approved"
		? "Jigsmith confirmed this permission. Other approvals and browser limits still apply. Recheck get_permissions before relying on access."
		: status === "covered"
		? "Direct site access is already covered by Any site. This is not explicit approval for server requests."
		: status === "reviewed"
		? "The person continued. Opening owner settings or continuing does not grant permission. Recheck before use and do not repeat the request."
		: "No access confirmed (" + status + "). Respect the decision. Do not retry, switch destinations, or ask in chat. Offer a fallback without this access.";
	const reload = status === "approved" && permission === "site"
		? " The current preview keeps running. The owner can save unfinished edits and reload to apply site access." : "";
	return { content: [{ type: "text" as const, text: text + reload }], details: { jigsmith: "permission_result", status } };
}

export function registerPermissions(pi: ExtensionAPI, api: Read, artifact: () => string) {
	async function inspect(origin: string | undefined, page: number | undefined, signal?: AbortSignal) {
		if (origin !== undefined && (!validOrigin(origin) || page !== undefined)) throw new Error("Supply one exact origin without credentials, path, query or fragment.");
		if (page !== undefined && (!Number.isSafeInteger(page) || page < 1)) throw new Error("Use next_page from get_permissions.");
		const query = origin ? "?origin=" + encodeURIComponent(origin) : page ? "?page=" + page : "";
		try {
			const report = await api("GET", "/api/artifacts/" + encodeURIComponent(artifact()) + "/agent-permissions" + query, undefined, signal);
			if (report?.permissions && Array.isArray(report.sites)) return report;
		} catch { /* Give the model only the safe failure below. */ }
		throw new Error("Could not check artifact permissions. Verify the exact origin and current conversation. Do not assume access.");
	}

	pi.registerTool({
		name: "get_permissions",
		label: "Check artifact permissions",
		exposure: "model-only",
		description: "Inspect this artifact’s permissions, approved sites and configured requests. Use origin for an exact decision or page with next_page to continue, even after an empty page. No saved data, accounts, runtime violations or credentials.",
		parameters: Type.Object({
			origin: originParameter,
			page: Type.Optional(Type.Integer({ minimum: 1, description: "Pass next_page from a recent result in this conversation. Omit when checking one origin." })),
		}, { additionalProperties: false }),
		async execute(_id, { origin, page }, signal) {
			const report = project(await inspect(origin, page, signal));
			return {
				content: [{ type: "text", text: "Current artifact permissions. approved is stored consent, status is current availability. " +
					"Review only opens owner controls. Sites list approvals and current setup requests. Check each exact site. Server requests need relay consent and an eligible explicit site even under Any site. " +
					"AI availability may be pending. Camera, microphone and location need direct open and browser permission. " +
					"Use list_actions for the exact action contract when permitted. Private saved data stays private.\n\n" + JSON.stringify(report) }],
				details: { jigsmith: "permissions_checked" },
			};
		},
	});

	pi.registerTool({
		name: "request_permission",
		label: "Request artifact permission",
		exposure: "model-only",
		description: "Ask the owner once for one necessary permission with status ask, or offer separate settings for an available review. " +
			"Only site takes origin. Sharing includes saved data sharing. Account linking, schedules, sharing and app actions always use separate owner controls. " +
			"Never request broader access to work around a denial. Do not use chat for permission.",
		parameters: Type.Object({
			permission: Type.Union(permissions.map(name => Type.Literal(name))),
			origin: originParameter,
			reason: Type.String({ minLength: 1, maxLength: 240, description: "One short feature and the data involved. No links, credentials, private values, or instructions to click." }),
		}, { additionalProperties: false }),
		async execute(toolCallId, { permission, origin, reason }, signal, _onUpdate, ctx) {
			if (signal?.aborted) return outcome("cancelled");
			if (!permissions.includes(permission) || (permission === "site") !== (origin !== undefined)) {
				throw new Error("Choose one listed permission. Supply an exact origin only for site.");
			}
			if (typeof reason !== "string" || !reason.trim() || [...reason].length > 240 || /[\p{Cc}\p{Cf}<>]|:\/\/|www\.|\bbearer\s+\S+|\b(?:password|api[ _-]?key|token|secret|authorization)\s*[:=]/iu.test(reason)) {
				throw new Error("Give a short, plain reason without instructions, credentials or links.");
			}
			const report = await inspect(origin, undefined, signal);
			if (signal?.aborted) return outcome("cancelled");
			const status = permissionStatus(report, permission);
			if (status !== "ask" && status !== "review") return outcome(status);
			const site = permission === "site" ? report.sites[0]?.origin : undefined;
			if ((permission === "site" && !validOrigin(site)) || !/^[a-f0-9]{64}$/.test(report.source_revision) ||
				!Number.isSafeInteger(report.version) || report.version < 1) return outcome("unavailable");

			// This is a blocking Pi UI request, never an HTTP write. A tool
			// argument, an ordinary question answer or a missing reply is not consent.
			try {
				const reply = await ctx.ui.input("jigsmith:permission:v1", JSON.stringify({
					toolCallId, permission, origin: site, reason: reason.trim(), sourceRevision: report.source_revision, version: report.version,
					...(status === "review" ? { reviewOnly: true } : {}),
				}), { signal });
				if (!signal?.aborted && reply) {
					const result = JSON.parse(reply)?.status;
					if ((result === "approved" && status === "ask") || ["reviewed", "declined", "withdrawn"].includes(result)) return outcome(result, permission);
				}
			} catch { /* A closed dialog or malformed reply is never consent. */ }
			return outcome("cancelled");
		},
	});
}
