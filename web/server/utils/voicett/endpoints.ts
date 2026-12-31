import {
    BOT_ACTIVITY_TYPES,
    BOT_ONLINE_STATUSES,
    CHANGELOG_CATEGORIES,
    CHANGELOG_FILTERS,
    CHANGELOG_STATUSES,
    FEEDBACK_FILTERS,
    TIME_RANGES,
    UPTIME_WINDOWS,
} from "../../../shared/constants/domain";
import type { OverviewEnvelope } from "../../../shared/types/dashboard";
import type { GoAdminSecurityResponse } from "../../../shared/types/security";
import type {
    AdminBanCreatePayload,
    AdminBanCreateResponse,
    AdminBanDeleteResponse,
    AdminBanListResponse,
    AdminChangelogDeleteResponse,
    AdminChangelogDraftFailureResponse,
    AdminChangelogListResponse,
    AdminChangelogMutationResponse,
    AdminDailyActivityResponse,
    AdminFeatureFlagsResponse,
    AdminFeedbackDeleteResponse,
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
    ModerationBanTargetFilter,
    TimeRange,
    UptimeWindow,
} from "../../../shared/types/voicett";
import { normalizeEnum, normalizeEnumOrNull } from "../../../shared/utils/text";
import type { EnvRecord } from "../env";
import type { FetchLike } from "../http-client";
import { VoicettApiError } from "./auth";
import {
    cachedVoicettRead,
    invalidateVoicettReadPrefix,
    requestVoicettJson,
    VOICETT_NEGATIVE_CACHE_TTL_MS,
    VOICETT_READ_CACHE_TTL_MS,
} from "./transport";
import type { VoicettRequestOptions } from "./transport";

const FALLBACK_HEALTH_TIMEOUT_MS = 1500;

function resolveRequestOptions(
    fetchImplOrOpts?: FetchLike | VoicettRequestOptions,
): VoicettRequestOptions {
    return typeof fetchImplOrOpts === "function"
        ? { fetchImpl: fetchImplOrOpts }
        : (fetchImplOrOpts ?? {});
}

function requirePositiveVoicettId(id: number, label: string): number {
    const safeId = Math.trunc(id);
    if (!Number.isSafeInteger(safeId) || safeId <= 0) {
        throw new VoicettApiError(400, "invalid_id", `${label} id must be a positive integer`);
    }
    return safeId;
}

function cachedVoicettGet<T>(
    env: EnvRecord,
    cacheKey: string,
    path: string,
    fetchImplOrOpts?: FetchLike | VoicettRequestOptions,
): Promise<T> {
    const opts = resolveRequestOptions(fetchImplOrOpts);
    return cachedVoicettRead(env, cacheKey, opts, async (previous) => {
        const { data, etag } = await requestVoicettJson<T>(env, path, {
            authenticated: true,
            fetchImpl: opts.fetchImpl,
            token: opts.token,
            ifNoneMatch: previous?.etag,
            cachedValue: previous?.value,
        });
        return { value: data, etag };
    });
}

async function mutateVoicettJson<T>(
    env: EnvRecord,
    method: "POST" | "PUT" | "PATCH" | "DELETE",
    path: string,
    opts?: VoicettRequestOptions,
    extra?: {
        body?: unknown;
        timeoutMs?: number;
        invalidatePrefixes?: readonly string[];
    },
): Promise<T> {
    const { data } = await requestVoicettJson<T>(env, path, {
        method,
        body: extra?.body,
        authenticated: true,
        timeoutMs: extra?.timeoutMs,
        fetchImpl: opts?.fetchImpl,
        token: opts?.token,
    });
    if (extra?.invalidatePrefixes) {
        for (const prefix of extra.invalidatePrefixes) {
            invalidateVoicettReadPrefix(env, prefix);
        }
    }
    return data;
}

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
    const opts = resolveRequestOptions(fetchImplOrOpts);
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

export function fetchVoicettTimeSeries(
    env: EnvRecord,
    range: TimeRange,
    fetchImplOrOpts?: FetchLike | VoicettRequestOptions,
): Promise<AdminTimeSeriesResponse> {
    return cachedVoicettGet(
        env,
        `timeseries:${range}`,
        `/v1/admin/timeseries?range=${encodeURIComponent(range)}`,
        fetchImplOrOpts,
    );
}

export function fetchVoicettGuilds(
    env: EnvRecord,
    range: TimeRange,
    limit = 50,
    fetchImplOrOpts?: FetchLike | VoicettRequestOptions,
): Promise<AdminGuildsResponse> {
    const clamped = Math.max(1, Math.min(200, Math.trunc(limit)));
    return cachedVoicettGet(
        env,
        `guilds:${range}:${clamped}`,
        `/v1/admin/guilds?range=${encodeURIComponent(range)}&limit=${clamped}`,
        fetchImplOrOpts,
    );
}

export function fetchVoicettDailyActivity(
    env: EnvRecord,
    days = 365,
    opts?: VoicettRequestOptions,
): Promise<AdminDailyActivityResponse> {
    const clamped = Math.max(30, Math.min(365, Math.trunc(days)));
    return cachedVoicettGet(env, `activity:${clamped}`, `/v1/admin/activity?days=${clamped}`, opts);
}

export function fetchVoicettFeedback(
    env: EnvRecord,
    status: FeedbackFilter = "open",
    limit = 100,
    opts?: VoicettRequestOptions,
): Promise<AdminFeedbackListResponse> {
    const clamped = Math.max(1, Math.min(200, Math.trunc(limit)));
    return cachedVoicettGet(
        env,
        `feedback:${status}:${clamped}`,
        `/v1/admin/feedback?status=${encodeURIComponent(status)}&limit=${clamped}`,
        opts,
    );
}

export function updateVoicettFeedbackStatus(
    env: EnvRecord,
    id: number,
    status: FeedbackStatus,
    opts?: VoicettRequestOptions,
): Promise<AdminFeedbackUpdateResponse> {
    const safeId = requirePositiveVoicettId(id, "Feedback");
    return mutateVoicettJson(env, "PATCH", `/v1/admin/feedback/${safeId}`, opts, {
        body: { status },
        invalidatePrefixes: ["feedback:"],
    });
}

export function deleteVoicettFeedback(
    env: EnvRecord,
    id: number,
    opts?: VoicettRequestOptions,
): Promise<AdminFeedbackDeleteResponse> {
    const safeId = requirePositiveVoicettId(id, "Feedback");
    return mutateVoicettJson(env, "DELETE", `/v1/admin/feedback/${safeId}`, opts, {
        invalidatePrefixes: ["feedback:"],
    });
}

export function fetchVoicettBans(
    env: EnvRecord,
    targetType: ModerationBanTargetFilter = "all",
    includeExpired = false,
    opts?: VoicettRequestOptions,
): Promise<AdminBanListResponse> {
    const exp = includeExpired ? "1" : "0";
    return cachedVoicettGet(
        env,
        `bans:${targetType}:${exp}`,
        `/v1/admin/bans?target_type=${encodeURIComponent(targetType)}&include_expired=${exp}`,
        opts,
    );
}

export function createVoicettBan(
    env: EnvRecord,
    payload: AdminBanCreatePayload,
    opts?: VoicettRequestOptions,
): Promise<AdminBanCreateResponse> {
    return mutateVoicettJson(env, "POST", "/v1/admin/bans", opts, {
        body: payload,
        invalidatePrefixes: ["bans:", "overview", "guilds:", "feedback:"],
    });
}

export function deleteVoicettBan(
    env: EnvRecord,
    id: number,
    opts?: VoicettRequestOptions,
): Promise<AdminBanDeleteResponse> {
    const safeId = requirePositiveVoicettId(id, "Ban");
    return mutateVoicettJson(env, "DELETE", `/v1/admin/bans/${safeId}`, opts, {
        invalidatePrefixes: ["bans:", "overview", "guilds:", "feedback:"],
    });
}

export function fetchVoicettSecurity(
    env: EnvRecord,
    opts?: VoicettRequestOptions,
): Promise<GoAdminSecurityResponse> {
    return cachedVoicettGet(env, "security", "/v1/admin/security", opts);
}

export function fetchVoicettChangelog(
    env: EnvRecord,
    status: ChangelogFilter = "all",
    limit = 100,
    opts?: VoicettRequestOptions,
): Promise<AdminChangelogListResponse> {
    const clamped = Math.max(1, Math.min(200, Math.trunc(limit)));
    return cachedVoicettGet(
        env,
        `changelog:${status}:${clamped}`,
        `/v1/admin/changelog?status=${encodeURIComponent(status)}&limit=${clamped}`,
        opts,
    );
}

export function createVoicettChangelog(
    env: EnvRecord,
    payload: ChangelogUpsertPayload,
    opts?: VoicettRequestOptions,
): Promise<AdminChangelogMutationResponse> {
    return mutateVoicettJson(env, "POST", "/v1/admin/changelog", opts, {
        body: payload,
        invalidatePrefixes: ["changelog:"],
    });
}

export function upsertVoicettChangelogBySlug(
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
    return mutateVoicettJson(
        env,
        "PUT",
        `/v1/admin/changelog/slug/${encodeURIComponent(trimmed)}`,
        opts,
        {
            body: { ...payload, slug: trimmed, version: trimmed },
            invalidatePrefixes: ["changelog:"],
        },
    );
}

export function updateVoicettChangelog(
    env: EnvRecord,
    id: number,
    patch: ChangelogPatchPayload,
    opts?: VoicettRequestOptions,
): Promise<AdminChangelogMutationResponse> {
    const safeId = requirePositiveVoicettId(id, "Changelog");
    return mutateVoicettJson(env, "PATCH", `/v1/admin/changelog/${safeId}`, opts, {
        body: patch,
        invalidatePrefixes: ["changelog:"],
    });
}

export function syncVoicettChangelogDiscord(
    env: EnvRecord,
    id: number,
    opts?: VoicettRequestOptions,
): Promise<AdminChangelogMutationResponse> {
    const safeId = requirePositiveVoicettId(id, "Changelog");
    return mutateVoicettJson(env, "POST", `/v1/admin/changelog/${safeId}/sync-discord`, opts, {
        invalidatePrefixes: ["changelog:"],
    });
}

export function notifyVoicettChangelogDraftFailure(
    env: EnvRecord,
    payload: ChangelogDraftFailurePayload,
    opts?: VoicettRequestOptions,
): Promise<AdminChangelogDraftFailureResponse> {
    return mutateVoicettJson(env, "POST", "/v1/admin/changelog/notify-draft-failure", opts, {
        body: payload,
    });
}

export function deleteVoicettChangelog(
    env: EnvRecord,
    id: number,
    opts?: VoicettRequestOptions,
): Promise<AdminChangelogDeleteResponse> {
    const safeId = requirePositiveVoicettId(id, "Changelog");
    return mutateVoicettJson(env, "DELETE", `/v1/admin/changelog/${safeId}`, opts, {
        invalidatePrefixes: ["changelog:"],
    });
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

export function updateVoicettOfficialServer(
    env: EnvRecord,
    userId: string,
    payload: AdminOfficialServerUpdatePayload,
    opts?: VoicettRequestOptions,
): Promise<AdminOfficialServerResponse> {
    const qs = userId.trim() ? `?user_id=${encodeURIComponent(userId.trim())}` : "";
    return mutateVoicettJson(env, "PUT", `/v1/admin/official-server${qs}`, opts, {
        body: payload,
        timeoutMs: 12_000,
    });
}

export function resetVoicettOfficialServer(
    env: EnvRecord,
    userId: string,
    opts?: VoicettRequestOptions,
): Promise<AdminOfficialServerResponse> {
    const qs = userId.trim() ? `?user_id=${encodeURIComponent(userId.trim())}` : "";
    return mutateVoicettJson(env, "DELETE", `/v1/admin/official-server${qs}`, opts);
}

export function testVoicettOfficialReviewChannel(
    env: EnvRecord,
    opts?: VoicettRequestOptions,
): Promise<AdminOfficialServerTestResponse> {
    return mutateVoicettJson(env, "POST", "/v1/admin/official-server/test-review", opts, {
        timeoutMs: 12_000,
    });
}

export function fetchVoicettPresence(
    env: EnvRecord,
    opts?: VoicettRequestOptions,
): Promise<AdminPresenceResponse> {
    return cachedVoicettGet(env, "presence", "/v1/admin/presence", opts);
}

export function updateVoicettPresence(
    env: EnvRecord,
    payload: BotPresenceUpdatePayload,
    opts?: VoicettRequestOptions,
): Promise<AdminPresenceResponse> {
    return mutateVoicettJson(env, "PUT", "/v1/admin/presence", opts, {
        body: payload,
        invalidatePrefixes: ["presence", "overview"],
    });
}

export function resetVoicettPresence(
    env: EnvRecord,
    opts?: VoicettRequestOptions,
): Promise<AdminPresenceResponse> {
    return mutateVoicettJson(env, "DELETE", "/v1/admin/presence", opts, {
        invalidatePrefixes: ["presence", "overview"],
    });
}

export function fetchVoicettFlags(
    env: EnvRecord,
    opts?: VoicettRequestOptions,
): Promise<AdminFeatureFlagsResponse> {
    return cachedVoicettGet(env, "flags", "/v1/admin/flags", opts);
}

export function updateVoicettFlag(
    env: EnvRecord,
    key: string,
    payload: FeatureFlagUpdatePayload,
    opts?: VoicettRequestOptions,
): Promise<AdminFeatureFlagsResponse> {
    return mutateVoicettJson(env, "PUT", `/v1/admin/flags/${encodeURIComponent(key)}`, opts, {
        body: payload,
        invalidatePrefixes: ["flags"],
    });
}

export function resetVoicettFlag(
    env: EnvRecord,
    key: string,
    opts?: VoicettRequestOptions,
): Promise<AdminFeatureFlagsResponse> {
    return mutateVoicettJson(env, "DELETE", `/v1/admin/flags/${encodeURIComponent(key)}`, opts, {
        invalidatePrefixes: ["flags"],
    });
}

export function normalizeTimeRange(raw: string | undefined): TimeRange {
    return normalizeEnum(raw, TIME_RANGES, "24h");
}

export function normalizeUptimeWindow(raw: string | undefined): UptimeWindow {
    return normalizeEnum(raw, UPTIME_WINDOWS, "72h");
}

export function normalizeFeedbackFilter(raw: string | undefined): FeedbackFilter {
    return normalizeEnum(raw, FEEDBACK_FILTERS, "all");
}

export function normalizeChangelogFilter(raw: string | undefined): ChangelogFilter {
    return normalizeEnum(raw, CHANGELOG_FILTERS, "all");
}

export function normalizeChangelogCategory(raw: string | undefined): ChangelogCategory | null {
    return normalizeEnumOrNull(raw, CHANGELOG_CATEGORIES);
}

export function normalizeChangelogStatus(raw: string | undefined): ChangelogStatus | null {
    return normalizeEnumOrNull(raw, CHANGELOG_STATUSES);
}

export function normalizeBotOnlineStatus(raw: string | undefined): BotOnlineStatus | null {
    return normalizeEnumOrNull(raw, BOT_ONLINE_STATUSES);
}

export function normalizeBotActivityType(raw: string | undefined): BotActivityType | null {
    return normalizeEnumOrNull(raw, BOT_ACTIVITY_TYPES);
}
