import { describe, expect, test } from "vitest";

import { formatLogTimeMs } from "../shared/utils/format";
import {
    buildSafeCommitUrl,
    dedupAndSortLogs,
    isNewerTimestamp,
    normalizeHttpLog,
    parseBuildLogLine,
    parseRuntimeLogLine,
    redactLogText,
    stripAnsiAndControl,
} from "../shared/utils/infra-logs";

describe("infra-logs helpers", () => {
    test("stripAnsiAndControl removes ANSI escapes, control chars, and BiDi overrides", () => {
        const input = `\u001b[31mERROR\u001b[0m\tmsg\u0007\u202Espoof\u2066end\r\nline2`;
        expect(stripAnsiAndControl(input)).toBe("ERROR msgspoofend\nline2");
    });

    test("redactLogText masks tokens, webhooks, JWTs, and private keys", () => {
        const fakeJwt =
            "eyJhbGciOiJFUzI1NiJ9.eyJzdWIiOiJ2b2ljZXR0LWFkbWluIn0.signaturePayload1234567890";
        const fakeWebhook =
            "https://discord.com/api/webhooks/123456789012345678/abcdefghijklmnopqrstuvwxyz123456";
        const fakeGhp = "ghp_1234567890abcdefghij1234567890abcd";
        const text = `Authorization: Bearer supersecretvalue1234567890 jwt=${fakeJwt} hook=${fakeWebhook} gh=${fakeGhp}`;
        const redacted = redactLogText(text);

        expect(redacted).not.toContain("supersecretvalue1234567890");
        expect(redacted).not.toContain(fakeJwt);
        expect(redacted).not.toContain(fakeWebhook);
        expect(redacted).not.toContain(fakeGhp);
        expect(redacted).toContain("Bearer [REDACTED]");
        expect(redacted).toContain("[REDACTED_JWT]");
        expect(redacted).toContain("[REDACTED_DISCORD_WEBHOOK]");
        expect(redacted).toContain("[REDACTED_GITHUB_TOKEN]");

        // Base64 padding `==` at end of Bearer token must be redacted completely.
        const paddedBearer = redactLogText("Authorization: Bearer YWJjZGVmZ2hpamtsbW5vcA==");
        expect(paddedBearer).toBe("Authorization: Bearer [REDACTED]");
    });

    test("parseRuntimeLogLine merges Railway attributes and falls back to embedded slog JSON", () => {
        const railwayNormalized = parseRuntimeLogLine({
            timestamp: "2026-12-25T01:02:11.402Z",
            message: "gateway session handoff completed",
            severity: "inf",
            attributes: [
                { key: "boot_mode", value: '"resume"' },
                { key: "duration_ms", value: "142" },
                { key: "time", value: '"2026-12-25T01:02:11.402Z"' },
            ],
        });
        expect(railwayNormalized).not.toBeNull();
        expect(railwayNormalized?.level).toBe("info");
        expect(railwayNormalized?.message).toBe("gateway session handoff completed");
        expect(railwayNormalized?.attributes).toEqual([
            { key: "boot_mode", value: "resume" },
            { key: "duration_ms", value: "142" },
        ]);

        const embeddedSlog = parseRuntimeLogLine({
            timestamp: "2026-12-25T01:04:09.110Z",
            message: JSON.stringify({
                time: "2026-12-25T01:04:09.110Z",
                level: "WARN",
                msg: "voicevox worker idle timeout",
                rss_mb: 198.4,
                token: "Bearer superSecretTokenValue999999",
            }),
            severity: "info",
        });
        expect(embeddedSlog).not.toBeNull();
        expect(embeddedSlog?.level).toBe("warn");
        expect(embeddedSlog?.message).toBe("voicevox worker idle timeout");
        expect(embeddedSlog?.attributes).toEqual([
            { key: "rss_mb", value: "198.4" },
            { key: "token", value: "Bearer [REDACTED]" },
        ]);

        // Railway `inf` severity must still defer to embedded slog `WARN` level.
        const infWithWarn = parseRuntimeLogLine({
            timestamp: "2026-12-25T01:04:10.000Z",
            message: JSON.stringify({ level: "WARN", msg: "memory pressure" }),
            severity: "inf",
        });
        expect(infWithWarn?.level).toBe("warn");
    });

    test("parseBuildLogLine strips ANSI without parsing JSON", () => {
        const entry = parseBuildLogLine({
            timestamp: "2026-12-25T00:58:04.000Z",
            message: "\u001b[32m#14 RUN go build ./cmd/voicett\u001b[0m",
            severity: "info",
        });
        expect(entry?.message).toBe("#14 RUN go build ./cmd/voicett");
        expect(entry?.attributes).toEqual([]);
    });

    test("normalizeHttpLog normalizes status classes and sanitizes fields", () => {
        const okLog = normalizeHttpLog({
            timestamp: "2026-12-25T01:05:00.123Z",
            requestId: "req-1",
            method: "get",
            path: "/v1/admin/overview",
            host: "voicett.internal",
            httpStatus: 200,
            totalDuration: 4.2,
            upstreamRqDuration: 3.1,
            txBytes: 1024,
            rxBytes: 256,
            edgeRegion: "asia-southeast1",
            clientUa: "voicett-web/1.0",
        });
        expect(okLog).toMatchObject({
            id: "2026-12-25T01:05:00.123Z#req-1",
            method: "GET",
            http_status: 200,
            status_class: "2xx",
            total_duration_ms: 4.2,
            edge_region: "asia-southeast1",
        });

        const errLog = normalizeHttpLog({
            timestamp: "2026-12-25T01:05:01.000Z",
            requestId: "req-2",
            method: "POST",
            path: "/health",
            httpStatus: 503,
        });
        expect(errLog?.status_class).toBe("5xx");
    });

    test("dedupAndSortLogs preserves chronological order, deduplicates IDs, and caps ring buffer", () => {
        const a = { id: "a", timestamp: "2026-12-25T01:00:02.000Z" };
        const b = { id: "b", timestamp: "2026-12-25T01:00:01.000Z" };
        const c = { id: "c", timestamp: "2026-12-25T01:00:03.000Z" };
        const merged = dedupAndSortLogs([a], [b, a, c], 2);
        expect(merged.map((x) => x.id)).toEqual(["a", "c"]);
    });

    test("buildSafeCommitUrl validates repo slug and hex commit SHA strictly", () => {
        expect(buildSafeCommitUrl("liria24/voicett", "a3f9c21")).toBe(
            "https://github.com/liria24/voicett/commit/a3f9c21",
        );
        expect(buildSafeCommitUrl("https://evil.com/x", "a3f9c21")).toBeNull();
        expect(buildSafeCommitUrl("liria24/voicett", "not-a-hex-sha")).toBeNull();
        expect(buildSafeCommitUrl("liria24/voicett", "123")).toBeNull();
        expect(buildSafeCommitUrl("../voicett", "a3f9c21")).toBeNull();
        expect(buildSafeCommitUrl("liria24/..", "a3f9c21")).toBeNull();
    });

    test("isNewerTimestamp compares parsed epochs across mixed fractional precision", () => {
        // Exact second omits `.000` (`Z` > `.` lexicographically, yet earlier chronologically).
        expect(isNewerTimestamp("2026-12-25T01:00:05Z", "2026-12-25T01:00:05.500Z")).toBe(false);
        expect(isNewerTimestamp("2026-12-25T01:00:05.900Z", "2026-12-25T01:00:05Z")).toBe(true);
        expect(isNewerTimestamp("2026-12-25T01:00:05.500Z", "2026-12-25T01:00:05.500Z")).toBe(
            false,
        );
    });

    test("formatLogTimeMs formats millisecond precision in requested time zone", () => {
        expect(formatLogTimeMs("2026-12-25T01:02:03.456Z", "UTC")).toBe("01:02:03.456");
        expect(formatLogTimeMs("2026-12-25T01:02:03.456Z", "Asia/Tokyo")).toBe("10:02:03.456");
    });
});
