import { randomUUID } from "node:crypto";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { Type } from "typebox";

export function registerTheme(pi: ExtensionAPI) {
	pi.registerTool({
		name: "choose_theme",
		label: "Choose a theme",
		// Model-only keeps the choice a top-level card the person sees and the
		// transcript can project, rather than a nested call inside a script.
		exposure: "model-only",
		description: "Show the Jigsmith themes from Settings inline in the chat and let the person choose their library theme. " +
			"Use when they ask to change the theme or see the available themes. The card applies the person's choice to their library theme; " +
			"never choose a theme for them or claim one was chosen before the card confirms it. " +
			"A cancelled card leaves their theme unchanged and is not permission to pick one.",
		parameters: Type.Object({}),
		async execute(toolCallId, _params, signal, _onUpdate, ctx) {
			// Bind this dialog to the exact tool-call occurrence in Pi's session
			// file, even when a provider reuses tool-call ids across turns.
			const token = randomUUID();
			// Stored under the name from before the rename, so that a server
			// rolled back to then reads the conversation.
			pi.appendEntry("exhibit_theme_request", { toolCallId, token });
			// input() supports AbortSignal in RPC mode; Jigsmith recognizes this
			// private title and renders the settings swatches in chat.
			const reply = await ctx.ui.input("jigsmith:theme:v1", JSON.stringify({ toolCallId, token }), { signal });
			const cancelled = reply === undefined || signal?.aborted === true;
			const expired = cancelled && signal?.aborted === true;
			let look = "";
			let status = "cancelled";
			if (!cancelled) {
				try {
					const response = JSON.parse(reply);
					if (response?.status === "selected" && typeof response.theme === "string" && /^[a-z][a-z0-9-]*$/.test(response.theme)) {
						look = response.theme;
						status = "selected";
					}
				} catch {
					// A malformed reply is not a choice: leave the theme unchanged.
				}
			}
			let text = "The person did not choose a theme. Their theme is unchanged; do not treat this as a choice.";
			if (status === "selected") {
				text = `The person chose the ${look} theme. It was applied to their library theme when chosen. Do not change it again unless they ask.`;
			} else if (expired) {
				text = "The theme choice was interrupted before its result was confirmed. It may already be saved; check the saved theme or ask the person instead of saying it is unchanged.";
			}
			return {
				content: [{ type: "text", text }],
				details: {
					jigsmith: "theme_chosen",
					exhibit: "theme_chosen", // read by a server rolled back to before the rename
					status,
					theme: look,
					cancelled: status !== "selected",
					expired,
				},
			};
		},
	});
}
