/**
 * get_current_time (Exh-yv8y): the agent's clock.
 *
 * The model has no idea what day it is, and the system prompt is static on
 * purpose, so a date written there would be stale in any conversation picked
 * back up later. A tool answers at the moment it is called instead, and a
 * result kept in the conversation stays true as a record of when it was read.
 *
 * The instant is this process's clock. The time zone is the person's browser's,
 * which the page sends with each prompt and the service writes to
 * JIGSMITH_TIME_ZONE_FILE (agent.Session.writeTimeZone): the server cannot know
 * it otherwise, and it is the zone the artifact itself reads dates in.
 */
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { readFile } from "node:fs/promises";
import { Type } from "typebox";

/** Describes now in zone, or in UTC when zone is empty or not one Intl knows. */
export function describeNow(now: Date, zone: string): { text: string; zone: string; date: string } {
	let known = "";
	if (zone) {
		try {
			new Intl.DateTimeFormat("en-US", { timeZone: zone });
			known = zone;
		} catch {
			// An unknown name falls back to UTC, and the result says so.
		}
	}
	const parts = Object.fromEntries(
		new Intl.DateTimeFormat("en-US", {
			timeZone: known || "UTC",
			weekday: "long", year: "numeric", month: "2-digit", day: "2-digit",
			hour: "2-digit", minute: "2-digit", hourCycle: "h23", timeZoneName: "longOffset",
		}).formatToParts(now).map(p => [p.type, p.value]),
	);
	const date = `${parts.year}-${parts.month}-${parts.day}`;
	// longOffset reads "GMT-08:00", or bare "GMT" at zero.
	const offset = "UTC" + (parts.timeZoneName.replace(/^GMT/, "") || "+00:00");
	const when = `${parts.weekday} ${date} ${parts.hour}:${parts.minute} (${offset})`;
	const text = known
		? `The user's local time is ${when}, time zone ${known}.`
		: `The user's time zone is unknown. The time in UTC is ${when}.`;
	return { text, zone: known, date };
}

async function readZone(file: string): Promise<string> {
	if (!file) return "";
	try {
		return (await readFile(file, "utf8")).trim();
	} catch (err) {
		if ((err as NodeJS.ErrnoException).code === "ENOENT") return "";
		throw err;
	}
}

export function registerClock(pi: ExtensionAPI, zoneFile = process.env.JIGSMITH_TIME_ZONE_FILE || "") {
	pi.registerTool({
		name: "get_current_time",
		label: "Read the time",
		description:
			"Read the user's current local date, time and time zone. Call it before working out " +
			"any date or time relative to now (today, yesterday, this week, now, recent), and " +
			"again in a later turn rather than trusting an earlier answer.",
		parameters: Type.Object({}),
		async execute() {
			const { text, zone, date } = describeNow(new Date(), await readZone(zoneFile));
			return { content: [{ type: "text", text }], details: { jigsmith: "time_read", zone, date } };
		},
	});
}
