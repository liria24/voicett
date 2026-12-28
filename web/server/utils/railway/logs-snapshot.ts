import { INFRA_LOG_TYPES } from "../../../shared/constants/domain";
import type {
    InfraHttpLogEntry,
    InfraLogEntry,
    InfraLogsResponse,
    InfraLogType,
} from "../../../shared/types/infra";
import {
    dedupAndSortLogs,
    normalizeHttpLog,
    parseBuildLogLine,
    parseRuntimeLogLine,
    stripAnsiAndControl,
} from "../../../shared/utils/infra-logs";
import { normalizeEnum } from "../../../shared/utils/text";
import { isRecord, readEnvString } from "../env";
import type { EnvRecord } from "../env";
import type { FetchLike } from "../http-client";
import { executeRailwayGraphQL, formatRailwayGraphQLFailure, hasAuthGraphQLError } from "./graphql";
import type { RailwayGraphQLResult } from "./graphql";

const DEPLOYMENT_ID_RE = /^[a-zA-Z0-9_-]{8,64}$/;
const MAX_LOG_LIMIT = 500;
const DEFAULT_LOG_LIMIT = 200;
const MAX_FILTER_CHARS = 200;

const RAILWAY_DEPLOYMENT_LOGS_QUERY = `
query RailwayDeploymentLogs($deploymentId: String!, $limit: Int, $filter: String, $startDate: DateTime, $endDate: DateTime) {
  deploymentLogs(deploymentId: $deploymentId, limit: $limit, filter: $filter, startDate: $startDate, endDate: $endDate) {
    timestamp
    message
    severity
    attributes {
      key
      value
    }
  }
}`;

const RAILWAY_BUILD_LOGS_QUERY = `
query RailwayBuildLogs($deploymentId: String!, $limit: Int, $filter: String, $startDate: DateTime, $endDate: DateTime) {
  buildLogs(deploymentId: $deploymentId, limit: $limit, filter: $filter, startDate: $startDate, endDate: $endDate) {
    timestamp
    message
    severity
    attributes {
      key
      value
    }
  }
}`;

const RAILWAY_HTTP_LOGS_QUERY = `
query RailwayHttpLogs($deploymentId: String!, $limit: Int, $filter: String, $beforeDate: String, $afterDate: String) {
  httpLogs(deploymentId: $deploymentId, limit: $limit, filter: $filter, beforeDate: $beforeDate, afterDate: $afterDate) {
    timestamp
    requestId
    method
    path
    host
    httpStatus
    totalDuration
    upstreamRqDuration
    txBytes
    rxBytes
    edgeRegion
    srcIp
    clientUa
    upstreamErrors
    responseDetails
  }
}`;

export function normalizeInfraLogType(raw: string | null | undefined): InfraLogType {
    return normalizeEnum(raw, INFRA_LOG_TYPES, "runtime");
}

export function validateDeploymentId(raw: string | null | undefined): string | null {
    const trimmed = raw?.trim() ?? "";
    return DEPLOYMENT_ID_RE.test(trimmed) ? trimmed : null;
}

export function normalizeLogLimit(raw: string | null | undefined): number {
    if (!raw) {
        return DEFAULT_LOG_LIMIT;
    }
    const parsed = Number.parseInt(raw.trim(), 10);
    if (!Number.isFinite(parsed) || parsed <= 0) {
        return DEFAULT_LOG_LIMIT;
    }
    return Math.min(MAX_LOG_LIMIT, Math.max(1, parsed));
}

export function normalizeLogFilter(raw: string | null | undefined): string {
    if (!raw) {
        return "";
    }
    const cleaned = stripAnsiAndControl(raw).trim();
    return cleaned.length > MAX_FILTER_CHARS ? cleaned.slice(0, MAX_FILTER_CHARS) : cleaned;
}

export function normalizeOptionalIsoDate(raw: string | null | undefined): string | undefined {
    const trimmed = raw?.trim() ?? "";
    if (!trimmed) {
        return undefined;
    }
    const ts = Date.parse(trimmed);
    if (!Number.isFinite(ts)) {
        return undefined;
    }
    return new Date(ts).toISOString();
}

function parseLogEntries<T extends { id: string; timestamp: string }>(
    rawList: unknown,
    parser: (item: Record<string, unknown>) => T | null,
): T[] {
    if (!Array.isArray(rawList)) {
        return [];
    }
    const parsed: T[] = [];
    for (const item of rawList) {
        if (!isRecord(item)) {
            continue;
        }
        const entry = parser(item);
        if (entry) {
            parsed.push(entry);
        }
    }
    return dedupAndSortLogs([], parsed, MAX_LOG_LIMIT);
}

export async function fetchRailwayLogsSnapshot(
    env: EnvRecord,
    params: {
        deploymentId: string;
        type: InfraLogType;
        limit?: number;
        filter?: string;
        startDate?: string;
        endDate?: string;
        beforeDate?: string;
        afterDate?: string;
        nowMs?: number;
        fetchImpl?: FetchLike;
    },
): Promise<InfraLogsResponse> {
    const nowMs = params.nowMs ?? Date.now();
    const fetchedAt = new Date(nowMs).toISOString();
    const token = readEnvString(env, "RAILWAY_API_TOKEN");
    const filter = normalizeLogFilter(params.filter);
    const limit = Math.min(MAX_LOG_LIMIT, Math.max(1, params.limit ?? DEFAULT_LOG_LIMIT));

    const baseResponse = {
        deployment_id: params.deploymentId,
        type: params.type,
        fetched_at: fetchedAt,
        filter,
    };

    if (!token) {
        return {
            ...baseResponse,
            entries: [],
            http_entries: [],
            cursor: null,
            error: "RAILWAY_API_TOKEN is not configured.",
        };
    }

    const fetchImpl = params.fetchImpl ?? fetch;
    const query =
        params.type === "build"
            ? RAILWAY_BUILD_LOGS_QUERY
            : params.type === "http"
              ? RAILWAY_HTTP_LOGS_QUERY
              : RAILWAY_DEPLOYMENT_LOGS_QUERY;

    const variables: Record<string, unknown> = {
        deploymentId: params.deploymentId,
        limit,
    };
    if (filter) {
        variables.filter = filter;
    }
    if (params.type === "http") {
        if (params.beforeDate) {
            variables.beforeDate = params.beforeDate;
        }
        if (params.afterDate) {
            variables.afterDate = params.afterDate;
        }
    } else {
        if (params.startDate) {
            variables.startDate = params.startDate;
        }
        if (params.endDate) {
            variables.endDate = params.endDate;
        }
    }

    let gqlRes: RailwayGraphQLResult;
    try {
        gqlRes = await executeRailwayGraphQL(token, query, variables, fetchImpl);
    } catch (err) {
        console.warn("[railway-infra] logs query failed", err);
        return {
            ...baseResponse,
            entries: [],
            http_entries: [],
            cursor: null,
            error: formatRailwayGraphQLFailure(err, "Failed to load Railway logs."),
        };
    }

    const errorMessage =
        gqlRes.errors && gqlRes.errors.length > 0
            ? hasAuthGraphQLError(gqlRes.errors)
                ? "Not Authorized to read these logs."
                : "Railway logs API returned an error."
            : undefined;

    if (params.type === "http") {
        const httpEntries = parseLogEntries<InfraHttpLogEntry>(
            gqlRes.data?.httpLogs,
            normalizeHttpLog,
        );
        return {
            ...baseResponse,
            entries: [],
            http_entries: httpEntries,
            cursor: httpEntries.at(-1)?.timestamp ?? null,
            ...(errorMessage ? { error: errorMessage } : {}),
        };
    }

    const fieldName = params.type === "build" ? "buildLogs" : "deploymentLogs";
    const entries = parseLogEntries<InfraLogEntry>(
        gqlRes.data?.[fieldName],
        params.type === "build" ? parseBuildLogLine : parseRuntimeLogLine,
    );

    return {
        ...baseResponse,
        entries,
        http_entries: [],
        cursor: entries.at(-1)?.timestamp ?? null,
        ...(errorMessage ? { error: errorMessage } : {}),
    };
}
