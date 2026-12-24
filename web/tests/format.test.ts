import { describe, expect, test } from "vitest";

import {
    formatClockTime,
    formatCycleRange,
    formatDateTime,
    formatHourRange,
    formatRelativeTime,
    formatShortTime,
    formatSlotRange,
    getTimeZoneShortLabel,
} from "../shared/utils/format";

describe("UTC and timezone-aware date/time formatters (WB-H09 SSR hydration determinism)", () => {
    // 2026-12-24T23:30:00Z is Dec 24 in UTC but Dec 25 in UTC+9 (JST) and Dec 24 15:30 in UTC-8 (PST).
    const crossDayIso = "2026-12-24T23:30:00Z";
    const crossDayUnix = Math.floor(Date.parse(crossDayIso) / 1000);

    test("formatDateTime defaults to UTC and supports explicit IANA timezones", () => {
        expect(formatDateTime(crossDayIso)).toBe("Dec 24, 23:30 UTC");
        expect(formatDateTime(crossDayIso, "Asia/Tokyo")).toBe("Dec 25, 08:30 JST");
        expect(formatDateTime("2026-01-05T00:05:00Z")).toBe("Jan 5, 00:05 UTC");
        expect(formatDateTime(undefined)).toBe("-");
        expect(formatDateTime("not-a-date")).toBe("not-a-date");
    });

    test("formatClockTime defaults to UTC and supports local timezones", () => {
        expect(formatClockTime(crossDayIso)).toBe("23:30");
        expect(formatClockTime(crossDayIso, "Asia/Tokyo")).toBe("08:30");
        expect(formatClockTime("2026-01-05T00:05:00Z")).toBe("00:05");
        expect(formatClockTime(undefined)).toBe("");
        expect(formatClockTime("invalid")).toBe("");
    });

    test("formatShortTime formats across ranges in UTC and explicit timezones", () => {
        expect(formatShortTime(crossDayUnix, "1h")).toBe("23:30");
        expect(formatShortTime(crossDayUnix, "6h")).toBe("23:30");
        expect(formatShortTime(crossDayUnix, "24h")).toBe("23:30");
        expect(formatShortTime(crossDayUnix, "24h", "Asia/Tokyo")).toBe("08:30");
        expect(formatShortTime(crossDayUnix, "3d")).toBe("Dec 24, 23");
        expect(formatShortTime(crossDayUnix, "7d")).toBe("Dec 24, 23");
        expect(formatShortTime(crossDayUnix, "7d", "Asia/Tokyo")).toBe("Dec 25, 08");
        expect(formatShortTime(crossDayUnix, "30d")).toBe("Dec 24");
        expect(formatShortTime(crossDayUnix, "30d", "Asia/Tokyo")).toBe("Dec 25");
    });

    test("formatHourRange, formatSlotRange, formatCycleRange, and getTimeZoneShortLabel support local timezones", () => {
        const startUnix = Math.floor(Date.parse("2026-12-24T23:00:00Z") / 1000);
        const endUnix = Math.floor(Date.parse("2026-12-25T00:00:00Z") / 1000);
        expect(formatHourRange(startUnix, endUnix)).toBe("Dec 24, 23:00-00:00 UTC");
        expect(formatHourRange(startUnix, endUnix, "Asia/Tokyo")).toBe("Dec 25, 08:00-09:00 JST");
        expect(formatSlotRange(startUnix, 10800, "7d", "Asia/Tokyo")).toBe(
            "Dec 25, 08:00–11:00 JST",
        );
        expect(formatCycleRange("2026-11-30T16:00:00Z", "2026-12-30T16:00:00Z", "Asia/Tokyo")).toBe(
            "Dec 1 – Dec 31",
        );
        expect(getTimeZoneShortLabel("UTC")).toBe("UTC");
        expect(getTimeZoneShortLabel("Asia/Tokyo")).toBe("JST");
    });

    test("formatRelativeTime uses deterministic nowMs and UTC shortDateFormatter fallback for >= 30d", () => {
        const nowMs = Date.parse("2026-12-24T23:30:00Z");

        expect(formatRelativeTime("2026-12-24T23:29:30Z", nowMs)).toBe("just now");
        expect(formatRelativeTime("2026-12-24T23:15:00Z", nowMs)).toBe("15m ago");
        expect(formatRelativeTime("2026-12-24T18:30:00Z", nowMs)).toBe("5h ago");
        expect(formatRelativeTime("2026-12-10T23:30:00Z", nowMs)).toBe("14d ago");

        // >= 30 days falls back to shortDateFormatter which MUST be UTC (Nov 1, not Nov 2 in JST).
        expect(formatRelativeTime("2026-11-01T23:30:00Z", nowMs)).toBe("Nov 1");
        expect(formatRelativeTime(undefined, nowMs)).toBe("-");
        expect(formatRelativeTime("invalid-iso", nowMs)).toBe("invalid-iso");
    });
});
