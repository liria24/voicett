import { describe, expect, test } from "bun:test";
import type { EnvRecord } from "../src/server/env";
import {
    VoicettApiError,
    acquireVoicettAuthToken,
    fetchVoicettOverviewEnvelope,
    normalizeTimeRange,
} from "../src/server/voicett-client";
import type { FetchLike } from "../src/server/voicett-client";

describe("voicett OIDC client", () => {
    test("acquires token from VOICETT_OIDC binding", async () => {
        const env: EnvRecord = {
            VOICETT_OIDC: {
                getToken: async () => "es256.jwt.token",
            },
        };
        expect(await acquireVoicettAuthToken(env)).toBe("es256.jwt.token");
    });

    test("supports object return shape { token } from OIDC binding", async () => {
        const env: EnvRecord = {
            VOICETT_OIDC: {
                getToken: async () => ({ token: "obj.jwt.token" }),
            },
        };
        expect(await acquireVoicettAuthToken(env)).toBe("obj.jwt.token");
    });

    test("refuses DEV_LOCAL_BEARER_TOKEN fallback in production", async () => {
        const env: EnvRecord = {
            NODE_ENV: "production",
            DEV_LOCAL_BEARER_TOKEN: "dev-only-token",
        };
        await expect(acquireVoicettAuthToken(env)).rejects.toBeInstanceOf(VoicettApiError);
    });

    test("allows DEV_LOCAL_BEARER_TOKEN only in development", async () => {
        const env: EnvRecord = {
            NODE_ENV: "development",
            DEV_LOCAL_BEARER_TOKEN: "dev-only-token",
        };
        expect(await acquireVoicettAuthToken(env)).toBe("dev-only-token");
    });

    test("degrades gracefully when overview fails but health responds", async () => {
        const mockFetch: FetchLike = async (input) => {
            const url = String(input);
            if (url.endsWith("/health")) {
                return new Response(JSON.stringify({ status: "ok", modules: { voicett: true } }), {
                    status: 200,
                });
            }
            return new Response("unauthorized", { status: 401 });
        };

        const env: EnvRecord = {
            VOICETT_API_BASE_URL: "https://api.voicett.liria.me",
            VOICETT_OIDC: {
                getToken: async () => "bad-token",
            },
        };

        const res = await fetchVoicettOverviewEnvelope(env, mockFetch);
        expect(res.online).toBe(true);
        expect(res.overview).toBeNull();
        expect(res.health?.status).toBe("ok");
        expect(res.error).toContain("401");
    });

    test("normalizes time ranges safely", () => {
        expect(normalizeTimeRange("7d")).toBe("7d");
        expect(normalizeTimeRange("30d")).toBe("30d");
        expect(normalizeTimeRange("invalid")).toBe("24h");
        expect(normalizeTimeRange(undefined)).toBe("24h");
    });
});
