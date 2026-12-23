import { describe, it } from "node:test";
import assert from "node:assert/strict";
import { mkdtempSync, writeFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { describeNow, registerClock } from "./clock.ts";

const instant = new Date("2026-12-10T22:03:00Z");

describe("describeNow", () => {
	it("states the date, time and offset in the user's zone", () => {
		const r = describeNow(instant, "America/Los_Angeles");
		assert.equal(r.text, "The user's local time is Thursday 2026-12-10 14:03 (UTC-08:00), time zone America/Los_Angeles.");
		assert.equal(r.date, "2026-12-10");
	});
	it("rolls the date over where the zone is past midnight", () => {
		const r = describeNow(instant, "Asia/Tokyo");
		assert.equal(r.date, "2026-12-11");
		assert.match(r.text, /Friday 2026-12-11 07:03 \(UTC\+09:00\)/);
	});
	it("says when the zone is unknown and answers in UTC", () => {
		for (const zone of ["", "Not/AZone"]) {
			const r = describeNow(instant, zone);
			assert.equal(r.text, "The user's time zone is unknown. The time in UTC is Thursday 2026-12-10 22:03 (UTC+00:00).");
			assert.equal(r.zone, "");
		}
	});
});

describe("get_current_time", () => {
	it("reads the zone the service wrote", async () => {
		const dir = mkdtempSync(join(tmpdir(), "jigsmith-clock-"));
		try {
			const file = join(dir, "timezone");
			let tool: any;
			registerClock({ registerTool: (t: any) => { tool = t; } } as any, file);
			assert.equal(tool.name, "get_current_time");
			let result = await tool.execute();
			assert.equal(result.details.zone, "", "no file yet is an unknown zone");
			writeFileSync(file, "Europe/Oslo\n");
			result = await tool.execute();
			assert.equal(result.details.zone, "Europe/Oslo");
			assert.match(result.content[0].text, /time zone Europe\/Oslo\.$/);
		} finally {
			rmSync(dir, { recursive: true, force: true });
		}
	});
});
