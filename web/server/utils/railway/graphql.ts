import { isRecord } from "../env";
import { fetchJsonWithTimeout } from "../http-client";
import type { FetchLike } from "../http-client";

export const RAILWAY_GRAPHQL_ENDPOINT = "https://backboard.railway.com/graphql/v2";
export const RAILWAY_WS_ENDPOINT = "wss://backboard.railway.com/graphql/v2";
export const RAILWAY_TIMEOUT_MS = 8_000;

export interface RailwayGraphQLResult {
    data?: Record<string, unknown>;
    errors?: Array<{ message: string }>;
}

export async function executeRailwayGraphQL(
    token: string,
    query: string,
    variables: Record<string, unknown>,
    fetchImpl: FetchLike,
): Promise<RailwayGraphQLResult> {
    const res = await fetchJsonWithTimeout(
        fetchImpl,
        RAILWAY_GRAPHQL_ENDPOINT,
        {
            method: "POST",
            headers: {
                "Content-Type": "application/json",
                Accept: "application/json",
                Authorization: `Bearer ${token}`,
            },
            body: JSON.stringify({ query, variables }),
        },
        RAILWAY_TIMEOUT_MS,
    );
    if (!res.ok) {
        throw new Error(`Railway GraphQL HTTP ${res.status}`);
    }
    if (!isRecord(res.data)) {
        throw new Error("Railway GraphQL returned non-object response");
    }
    const result: RailwayGraphQLResult = {};
    if (isRecord(res.data.data)) {
        result.data = res.data.data;
    }
    if (Array.isArray(res.data.errors)) {
        result.errors = res.data.errors
            .filter((item): item is Record<string, unknown> => isRecord(item))
            .map((item) => ({
                message: typeof item.message === "string" ? item.message : "unknown graphql error",
            }));
    }
    return result;
}

export function hasAuthGraphQLError(errors?: Array<{ message: string }>): boolean {
    if (!errors || errors.length === 0) {
        return false;
    }
    return errors.some((e) => /\b(?:not authorized|unauthorized|forbidden)\b/i.test(e.message));
}

export function formatRailwayGraphQLFailure(
    err: unknown,
    fallback: string,
    httpLabel = "Railway API",
): string {
    if (err instanceof Error) {
        const match = /^Railway GraphQL HTTP (\d+)$/.exec(err.message);
        if (match) {
            return `${httpLabel} returned HTTP ${match[1]}.`;
        }
    }
    return fallback;
}
