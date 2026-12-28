import type { OverviewEnvelope } from "../../../shared/types/dashboard";
import type { GoAdminSecurityResponse } from "../../../shared/types/security";
import type {
    AdminChangelogDeleteResponse,
    AdminChangelogDraftFailureResponse,
    AdminChangelogListResponse,
    AdminChangelogMutationResponse,
    AdminDailyActivityResponse,
    AdminFeatureFlagsResponse,
    AdminFeedbackListResponse,
    AdminFeedbackUpdateResponse,
    AdminGuildsResponse,
    AdminOfficialServerResponse,
    AdminOfficialServerTestResponse,
    AdminOfficialServerUpdatePayload,
    AdminOwnersResponse,
    AdminOverviewResponse,
    AdminPresenceResponse,
    AdminTimeSeriesResponse,
    BotActivityType,
    BotOnlineStatus,
    BotPresenceUpdatePayload,
    ChangelogCategory,
    ChangelogDraftFailurePayload,
    ChangelogFilter,
    ChangelogPatchPayload,
    ChangelogStatus,
    ChangelogUpsertPayload,
    FeatureFlagUpdatePayload,
    FeedbackFilter,
    FeedbackStatus,
    HealthResponse,
    TimeRange,
    UptimeWindow,
} from "../../../shared/types/voicett";
import type { EnvRecord } from "../env";
import { VoicettApiError } from "./auth";
import {
    cachedVoicettRead,
    invalidateVoicettReadPrefix,
    requestVoicettJson,
    VOICETT_NEGATIVE_CACHE_TTL_MS,
    VOICETT_READ_CACHE_TTL_MS,
} from "./transport";
import type { FetchLike, VoicettRequestOptions } from "./transport";

const FALLBACK_HEALTH_TIMEOUT_MS = 1500;

export async function fetchVoicettHealth(
    env: EnvRecord,
    fetchImpl?: FetchLike,
    timeoutMs = 4000,
): Promise<{ health: HealthResponse; latencyMs: number }> {
    const { data, latencyMs } = await requestVoicettJson<HealthResponse>(env, "/health", {
        authenticated: false,
        timeoutMs,
        fetchImpl,
    });
    return { health: data, latencyMs };
}

export async function fetchVoicettOwners(
    env: EnvRecord,
    fetchImpl?: FetchLike,
    token?: string,
): Promise<AdminOwnersResponse> {
    const { data } = await requestVoicettJson<AdminOwnersResponse>(env, "/v1/admin/owners", {
        authenticated: true,
        timeoutMs: 4000,
        fetchImpl,
        token,
    });
    return data;
}

export async function fetchVoicettOverviewEnvelope(
    env: EnvRecord,
    fetchImplOrOpts?: FetchLike | VoicettRequestOptions,
): Promise<OverviewEnvelope> {
    const opts: VoicettRequestOptions =
        typeof fetchImplOrOpts === "function"
            ? { fetchImpl: fetchImplOrOpts }
            : (fetchImplOrOpts ?? {});

    return cachedVoicettRead(
        env,
        "overview",
        opts,
        async (previous) => {
            const checkedAt = new Date().toISOString();
            const started = Date.now();
            try {
                const overviewRes = await requestVoicettJson<AdminOverviewResponse>(
                    env,
                    "/v1/admin/overview",
                    {
                        authenticated: true,
                        fetchImpl: opts.fetchImpl,
                        token: opts.token,
                        ifNoneMatch: previous?.value.overview ? previous.etag : undefined,
                        cachedValue: previous?.value.overview ?? undefined,
                    },
                );
                return {
                    value: {
                        online: true,
                        latency_ms: overviewRes.latencyMs,
                        checked_at: checkedAt,
                        health: {
                            status: "ok",
                            modules: {
                                http: true,
                                voicett: overviewRes.data.discord_connected,
                            },
                        },
                        overview: overviewRes.data,
                    },
                    etag: overviewRes.etag,
                };
            } catch (err) {
                console.warn("[voicett-client] overview request failed", err);
                const isUnreachable =
                    err instanceof VoicettApiError && err.code === "upstream_unreachable";
                const healthProbe = isUnreachable
                    ? null
                    : await fetchVoicettHealth(
                          env,
                          opts.fetchImpl,
                          FALLBACK_HEALTH_TIMEOUT_MS,
                      ).catch(() => null);
                let message = "Unable to fetch bot overview.";
                if (err instanceof VoicettApiError) {
                    if (err.code === "upstream_unreachable") {
                        message = "Bot API is currently unreachable.";
                    } else if (err.code === "upstream_http_error") {
                        message = `Bot API returned HTTP ${err.status}.`;
                    } else if (err.code === "upstream_invalid_response") {
                        message = "Bot API returned an invalid response.";
                    } else {
                        message = `Bot API unavailable (HTTP ${err.status}).`;
                    }
                }
                return {
                    value: {
                        online: healthProbe !== null,
                        latency_ms: healthProbe?.latencyMs ?? Math.max(0, Date.now() - started),
                        checked_at: checkedAt,
                        error: message,
                        health: healthProbe?.health ?? null,
                        overview: null,
                    },
                };
            }
        },
        (res) =>
            res.online && res.overview !== null
                ? VOICETT_READ_CACHE_TTL_MS
                : VOICETT_NEGATIVE_CACHE_TTL_MS,
    );
}

export async function fetchVoicettTimeSeries(
    env: EnvRecord,
    range: TimeRange,
    fetchImplOrOpts?: FetchLike | VoicettRequestOptions,
): Promise<AdminTimeSeriesResponse> {
    const opts: VoicettRequestOptions =
        typeof fetchImplOrOpts === "function"
            ? { fetchImpl: fetchImplOrOpts }
            : (fetchImplOrOpts ?? {});
    return cachedVoicettRead(env, `timeseries:${range}`, opts, async (previous) => {
        const { data, etag } = await requestVoicettJson<AdminTimeSeriesResponse>(
            env,
            `/v1/admin/timeseries?range=${encodeURIComponent(range)}`,
            {
                authenticated: true,
                fetchImpl: opts.fetchImpl,
                token: opts.token,
                ifNoneMatch: previous?.etag,
                cachedValue: previous?.value,
            },
        );
        return { value: data, etag };
    });
}

export async function fetchVoicettGuilds(
    env: EnvRecord,
    range: TimeRange,
    limit = 50,
    fetchImplOrOpts?: FetchLike | VoicettRequestOptions,
): Promise<AdminGuildsResponse> {
    const opts: VoicettRequestOptions =
        typeof fetchImplOrOpts === "function"
            ? { fetchImpl: fetchImplOrOpts }
            : (fetchImplOrOpts ?? {});
    const clamped = Math.max(1, Math.min(200, Math.trunc(limit)));
    return cachedVoicettRead(env, `guilds:${range}:${clamped}`, opts, async (previous) => {
        const { data, etag } = await requestVoicettJson<AdminGuildsResponse>(
            env,
            `/v1/admin/guilds?range=${encodeURIComponent(range)}&limit=${clamped}`,
            {
                authenticated: true,
                fetchImpl: opts.fetchImpl,
                token: opts.token,
                ifNoneMatch: previous?.etag,
                cachedValue: previous?.value,
            },
        );
        return { value: data, etag };
    });
}

export async function fetchVoicettDailyActivity(
    env: EnvRecord,
    days = 365,
    opts?: VoicettRequestOptions,
): Promise<AdminDailyActivityResponse> {
    const resolved = opts ?? {};
    const clamped = Math.max(30, Math.min(365, Math.trunc(days)));
    return cachedVoicettRead(env, `activity:${clamped}`, resolved, async (previous) => {
        const { data, etag } = await requestVoicettJson<AdminDailyActivityResponse>(
            env,
            `/v1/admin/activity?days=${clamped}`,
            {
                authenticated: true,
                fetchImpl: resolved.fetchImpl,
                token: resolved.token,
                ifNoneMatch: previous?.etag,
                cachedValue: previous?.value,
            },
        );
        return { value: data, etag };
    });
}

export async function fetchVoicettFeedback(
    env: EnvRecord,
    status: FeedbackFilter = "open",
    limit = 100,
    opts?: VoicettRequestOptions,
): Promise<AdminFeedbackListResponse> {
    const resolved = opts ?? {};
    const clamped = Math.max(1, Math.min(200, Math.trunc(limit)));
    return cachedVoicettRead(env, `feedback:${status}:${clamped}`, resolved, async (previous) => {
        const { data, etag } = await requestVoicettJson<AdminFeedbackListResponse>(
            env,
            `/v1/admin/feedback?status=${encodeURIComponent(status)}&limit=${clamped}`,
            {
                authenticated: true,
                fetchImpl: resolved.fetchImpl,
                token: resolved.token,
                ifNoneMatch: previous?.etag,
                cachedValue: previous?.value,
            },
        );
        return { value: data, etag };
    });
}

export async function updateVoicettFeedbackStatus(
    env: EnvRecord,
    id: number,
    status: FeedbackStatus,
    opts?: VoicettRequestOptions,
): Promise<AdminFeedbackUpdateResponse> {
    const safeId = Math.trunc(id);
    if (!Number.isSafeInteger(safeId) || safeId <= 0) {
        throw new VoicettApiError(400, "invalid_id", "Feedback id must be a positive integer");
    }
    const { data } = await requestVoicettJson<AdminFeedbackUpdateResponse>(
        env,
        `/v1/admin/feedback/${safeId}`,
        {
            method: "PATCH",
            body: { status },
            authenticated: true,
            fetchImpl: opts?.fetchImpl,
            token: opts?.token,
        },
    );
    invalidateVoicettReadPrefix(env, "feedback:");
    return data;
}

export async function fetchVoicettSecurity(
    env: EnvRecord,
    opts?: VoicettRequestOptions,
): Promise<GoAdminSecurityResponse> {
    const resolved = opts ?? {};
    return cachedVoicettRead(env, "security", resolved, async (previous) => {
        const { data, etag } = await requestVoicettJson<GoAdminSecurityResponse>(
            env,
            "/v1/admin/security",
            {
                authenticated: true,
                fetchImpl: resolved.fetchImpl,
                token: resolved.token,
                ifNoneMatch: previous?.etag,
                cachedValue: previous?.value,
            },
        );
        return { value: data, etag };
    });
}

export async function fetchVoicettChangelog(
    env: EnvRecord,
    status: ChangelogFilter = "all",
    limit = 100,
    opts?: VoicettRequestOptions,
): Promise<AdminChangelogListResponse> {
    const resolved = opts ?? {};
    const clamped = Math.max(1, Math.min(200, Math.trunc(limit)));
    return cachedVoicettRead(env, `changelog:${status}:${clamped}`, resolved, async (previous) => {
        const { data, etag } = await requestVoicettJson<AdminChangelogListResponse>(
            env,
            `/v1/admin/changelog?status=${encodeURIComponent(status)}&limit=${clamped}`,
            {
                authenticated: true,
                fetchImpl: resolved.fetchImpl,
                token: resolved.token,
                ifNoneMatch: previous?.etag,
                cachedValue: previous?.value,
            },
        );
        return { value: data, etag };
    });
}

export async function createVoicettChangelog(
    env: EnvRecord,
    payload: ChangelogUpsertPayload,
    opts?: VoicettRequestOptions,
): Promise<AdminChangelogMutationResponse> {
    const { data } = await requestVoicettJson<AdminChangelogMutationResponse>(
        env,
        "/v1/admin/changelog",
        {
            method: "POST",
            body: payload,
            authenticated: true,
            fetchImpl: opts?.fetchImpl,
            token: opts?.token,
        },
    );
    invalidateVoicettReadPrefix(env, "changelog:");
    return data;
}

export async function upsertVoicettChangelogBySlug(
    env: EnvRecord,
    versionOrSlug: string,
    payload: Omit<ChangelogUpsertPayload, "slug" | "version"> & {
        slug?: string;
        version?: string;
    },
    opts?: VoicettRequestOptions,
): Promise<AdminChangelogMutationResponse> {
    const trimmed = versionOrSlug.trim().toLowerCase();
    if (!trimmed) {
        throw new VoicettApiError(400, "invalid_version", "Changelog version is required");
    }
    const { data } = await requestVoicettJson<AdminChangelogMutationResponse>(
        env,
        `/v1/admin/changelog/slug/${encodeURIComponent(trimmed)}`,
        {
            method: "PUT",
            body: { ...payload, slug: trimmed, version: trimmed },
            authenticated: true,
            fetchImpl: opts?.fetchImpl,
            token: opts?.token,
        },
    );
    invalidateVoicettReadPrefix(env, "changelog:");
    return data;
}

export async function updateVoicettChangelog(
    env: EnvRecord,
    id: number,
    patch: ChangelogPatchPayload,
    opts?: VoicettRequestOptions,
): Promise<AdminChangelogMutationResponse> {
    const safeId = Math.trunc(id);
    if (!Number.isSafeInteger(safeId) || safeId <= 0) {
        throw new VoicettApiError(400, "invalid_id", "Changelog id must be a positive integer");
    }
    const { data } = await requestVoicettJson<AdminChangelogMutationResponse>(
        env,
        `/v1/admin/changelog/${safeId}`,
        {
            method: "PATCH",
            body: patch,
            authenticated: true,
            fetchImpl: opts?.fetchImpl,
            token: opts?.token,
        },
    );
    invalidateVoicettReadPrefix(env, "changelog:");
    return data;
}

export async function syncVoicettChangelogDiscord(
    env: EnvRecord,
    id: number,
    opts?: VoicettRequestOptions,
): Promise<AdminChangelogMutationResponse> {
    const safeId = Math.trunc(id);
    if (!Number.isSafeInteger(safeId) || safeId <= 0) {
        throw new VoicettApiError(400, "invalid_id", "Changelog id must be a positive integer");
    }
    const { data } = await requestVoicettJson<AdminChangelogMutationResponse>(
        env,
        `/v1/admin/changelog/${safeId}/sync-discord`,
        {
            method: "POST",
            authenticated: true,
            fetchImpl: opts?.fetchImpl,
            token: opts?.token,
        },
    );
    invalidateVoicettReadPrefix(env, "changelog:");
    return data;
}

export async function notifyVoicettChangelogDraftFailure(
    env: EnvRecord,
    payload: ChangelogDraftFailurePayload,
    opts?: VoicettRequestOptions,
): Promise<AdminChangelogDraftFailureResponse> {
    const { data } = await requestVoicettJson<AdminChangelogDraftFailureResponse>(
        env,
        "/v1/admin/changelog/notify-draft-failure",
        {
            method: "POST",
            body: payload,
            authenticated: true,
            fetchImpl: opts?.fetchImpl,
            token: opts?.token,
        },
    );
    return data;
}

export async function deleteVoicettChangelog(
    env: EnvRecord,
    id: number,
    opts?: VoicettRequestOptions,
): Promise<AdminChangelogDeleteResponse> {
    const safeId = Math.trunc(id);
    if (!Number.isSafeInteger(safeId) || safeId <= 0) {
        throw new VoicettApiError(400, "invalid_id", "Changelog id must be a positive integer");
    }
    const { data } = await requestVoicettJson<AdminChangelogDeleteResponse>(
        env,
        `/v1/admin/changelog/${safeId}`,
        {
            method: "DELETE",
            authenticated: true,
            fetchImpl: opts?.fetchImpl,
            token: opts?.token,
        },
    );
    invalidateVoicettReadPrefix(env, "changelog:");
    return data;
}

export async function fetchVoicettOfficialServer(
    env: EnvRecord,
    params: { userId?: string; inspectGuildId?: string } = {},
    opts?: VoicettRequestOptions,
): Promise<AdminOfficialServerResponse> {
    const qs = new URLSearchParams();
    if (params.userId?.trim()) {
        qs.set("user_id", params.userId.trim());
    }
    if (params.inspectGuildId?.trim()) {
        qs.set("inspect_guild_id", params.inspectGuildId.trim());
    }
    const suffix = qs.toString() ? `?${qs.toString()}` : "";
    const { data } = await requestVoicettJson<AdminOfficialServerResponse>(
        env,
        `/v1/admin/official-server${suffix}`,
        {
            authenticated: true,
            timeoutMs: 12_000,
            fetchImpl: opts?.fetchImpl,
            token: opts?.token,
        },
    );
    return data;
}

export async function updateVoicettOfficialServer(
    env: EnvRecord,
    userId: string,
    payload: AdminOfficialServerUpdatePayload,
    opts?: VoicettRequestOptions,
): Promise<AdminOfficialServerResponse> {
    const qs = userId.trim() ? `?user_id=${encodeURIComponent(userId.trim())}` : "";
    const { data } = await requestVoicettJson<AdminOfficialServerResponse>(
        env,
        `/v1/admin/official-server${qs}`,
        {
            method: "PUT",
            body: payload,
            authenticated: true,
            timeoutMs: 12_000,
            fetchImpl: opts?.fetchImpl,
            token: opts?.token,
        },
    );
    return data;
}

export async function resetVoicettOfficialServer(
    env: EnvRecord,
    userId: string,
    opts?: VoicettRequestOptions,
): Promise<AdminOfficialServerResponse> {
    const qs = userId.trim() ? `?user_id=${encodeURIComponent(userId.trim())}` : "";
    const { data } = await requestVoicettJson<AdminOfficialServerResponse>(
        env,
        `/v1/admin/official-server${qs}`,
        {
            method: "DELETE",
            authenticated: true,
            fetchImpl: opts?.fetchImpl,
            token: opts?.token,
        },
    );
    return data;
}

export async function testVoicettOfficialReviewChannel(
    env: EnvRecord,
    opts?: VoicettRequestOptions,
): Promise<AdminOfficialServerTestResponse> {
    const { data } = await requestVoicettJson<AdminOfficialServerTestResponse>(
        env,
        "/v1/admin/official-server/test-review",
        {
            method: "POST",
            authenticated: true,
            timeoutMs: 12_000,
            fetchImpl: opts?.fetchImpl,
            token: opts?.token,
        },
    );
    return data;
}

export async function fetchVoicettPresence(
    env: EnvRecord,
    opts?: VoicettRequestOptions,
): Promise<AdminPresenceResponse> {
    const resolved = opts ?? {};
    return cachedVoicettRead(env, "presence", resolved, async (previous) => {
        const { data, etag } = await requestVoicettJson<AdminPresenceResponse>(
            env,
            "/v1/admin/presence",
            {
                authenticated: true,
                fetchImpl: resolved.fetchImpl,
                token: resolved.token,
                ifNoneMatch: previous?.etag,
                cachedValue: previous?.value,
            },
        );
        return { value: data, etag };
    });
}

export async function updateVoicettPresence(
    env: EnvRecord,
    payload: BotPresenceUpdatePayload,
    opts?: VoicettRequestOptions,
): Promise<AdminPresenceResponse> {
    const { data } = await requestVoicettJson<AdminPresenceResponse>(env, "/v1/admin/presence", {
        method: "PUT",
        body: payload,
        authenticated: true,
        fetchImpl: opts?.fetchImpl,
        token: opts?.token,
    });
    invalidateVoicettReadPrefix(env, "presence");
    invalidateVoicettReadPrefix(env, "overview");
    return data;
}

export async function resetVoicettPresence(
    env: EnvRecord,
    opts?: VoicettRequestOptions,
): Promise<AdminPresenceResponse> {
    const { data } = await requestVoicettJson<AdminPresenceResponse>(env, "/v1/admin/presence", {
        method: "DELETE",
        authenticated: true,
        fetchImpl: opts?.fetchImpl,
        token: opts?.token,
    });
    invalidateVoicettReadPrefix(env, "presence");
    invalidateVoicettReadPrefix(env, "overview");
    return data;
}

export async function fetchVoicettFlags(
    env: EnvRecord,
    opts?: VoicettRequestOptions,
): Promise<AdminFeatureFlagsResponse> {
    const resolved = opts ?? {};
    return cachedVoicettRead(env, "flags", resolved, async (previous) => {
        const { data, etag } = await requestVoicettJson<AdminFeatureFlagsResponse>(
            env,
            "/v1/admin/flags",
            {
                authenticated: true,
                fetchImpl: resolved.fetchImpl,
                token: resolved.token,
                ifNoneMatch: previous?.etag,
                cachedValue: previous?.value,
            },
        );
        return { value: data, etag };
    });
}

export async function updateVoicettFlag(
    env: EnvRecord,
    key: string,
    payload: FeatureFlagUpdatePayload,
    opts?: VoicettRequestOptions,
): Promise<AdminFeatureFlagsResponse> {
    const { data } = await requestVoicettJson<AdminFeatureFlagsResponse>(
        env,
        `/v1/admin/flags/${encodeURIComponent(key)}`,
        {
            method: "PUT",
            body: payload,
            authenticated: true,
            fetchImpl: opts?.fetchImpl,
            token: opts?.token,
        },
    );
    invalidateVoicettReadPrefix(env, "flags");
    return data;
}

export async function resetVoicettFlag(
    env: EnvRecord,
    key: string,
    opts?: VoicettRequestOptions,
): Promise<AdminFeatureFlagsResponse> {
    const { data } = await requestVoicettJson<AdminFeatureFlagsResponse>(
        env,
        `/v1/admin/flags/${encodeURIComponent(key)}`,
        {
            method: "DELETE",
            authenticated: true,
            fetchImpl: opts?.fetchImpl,
            token: opts?.token,
        },
    );
    invalidateVoicettReadPrefix(env, "flags");
    return data;
}

export function normalizeTimeRange(raw: string | undefined): TimeRange {
    switch ((raw ?? "").trim().toLowerCase()) {
        case "7d":
            return "7d";
        case "30d":
            return "30d";
        default:
            return "24h";
    }
}

export function normalizeUptimeWindow(raw: string | undefined): UptimeWindow {
    switch ((raw ?? "").trim().toLowerCase()) {
        case "30d":
            return "30d";
        case "90d":
            return "90d";
        default:
            return "72h";
    }
}

export function normalizeFeedbackFilter(raw: string | undefined): FeedbackFilter {
    switch ((raw ?? "").trim().toLowerCase()) {
        case "open":
            return "open";
        case "resolved":
            return "resolved";
        default:
            return "all";
    }
}

export function normalizeChangelogFilter(raw: string | undefined): ChangelogFilter {
    switch ((raw ?? "").trim().toLowerCase()) {
        case "draft":
            return "draft";
        case "published":
            return "published";
        case "archived":
            return "archived";
        default:
            return "all";
    }
}

export function normalizeChangelogCategory(raw: string | undefined): ChangelogCategory | null {
    switch ((raw ?? "").trim().toLowerCase()) {
        case "feature":
            return "feature";
        case "improvement":
            return "improvement";
        case "fix":
            return "fix";
        case "announcement":
            return "announcement";
        default:
            return null;
    }
}

export function normalizeChangelogStatus(raw: string | undefined): ChangelogStatus | null {
    switch ((raw ?? "").trim().toLowerCase()) {
        case "draft":
            return "draft";
        case "published":
            return "published";
        case "archived":
            return "archived";
        default:
            return null;
    }
}

export function normalizeBotOnlineStatus(raw: string | undefined): BotOnlineStatus | null {
    switch ((raw ?? "").trim().toLowerCase()) {
        case "online":
            return "online";
        case "idle":
            return "idle";
        case "dnd":
            return "dnd";
        case "invisible":
            return "invisible";
        default:
            return null;
    }
}

export function normalizeBotActivityType(raw: string | undefined): BotActivityType | null {
    switch ((raw ?? "").trim().toLowerCase()) {
        case "none":
            return "none";
        case "custom":
            return "custom";
        case "playing":
            return "playing";
        case "listening":
            return "listening";
        case "watching":
            return "watching";
        case "competing":
            return "competing";
        default:
            return null;
    }
}
