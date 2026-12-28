import type {
    InfraHttpLogEntry,
    InfraLogEntry,
    InfraLogSseErrorPayload,
    InfraLogSseLogsPayload,
    InfraLogSseReadyPayload,
    InfraLogSseReconnectPayload,
    InfraLogType,
} from "../../../shared/types/infra";
import {
    isNewerTimestamp,
    normalizeHttpLog,
    parseBuildLogLine,
    parseRuntimeLogLine,
} from "../../../shared/utils/infra-logs";
import { isRecord, readEnvString } from "../env";
import type { EnvRecord } from "../env";
import { cancelResponseBody } from "../http-client";
import { RAILWAY_GRAPHQL_ENDPOINT, RAILWAY_WS_ENDPOINT } from "./graphql";
import { normalizeLogFilter, normalizeOptionalIsoDate } from "./logs-snapshot";

const STREAM_WS_ACK_TIMEOUT_MS = 8_000;
const STREAM_SSE_HEARTBEAT_MS = 20_000;
const STREAM_WS_PING_INTERVAL_MS = 30_000;
const STREAM_WS_PONG_TIMEOUT_MS = 10_000;
const STREAM_MAX_LIFETIME_MS = 5 * 60_000;
const STREAM_MAX_EVENTS = 2_000;
const STREAM_SEEN_IDS_LIMIT = 4_000;
const STREAM_SUBSCRIPTION_OVERLAP_LIMIT = 50;

const SSE_TEXT_ENCODER = new TextEncoder();
const WS_TEXT_DECODER = new TextDecoder();
const SSE_PING_COMMENT_BYTES = SSE_TEXT_ENCODER.encode(": ping\n\n");

const RAILWAY_SUB_DEPLOYMENT_LOGS = `
subscription SubDeploymentLogs($deploymentId: String!, $filter: String, $limit: Int) {
  deploymentLogs(deploymentId: $deploymentId, filter: $filter, limit: $limit) {
    timestamp
    message
    severity
    attributes {
      key
      value
    }
  }
}`;

const RAILWAY_SUB_BUILD_LOGS = `
subscription SubBuildLogs($deploymentId: String!, $filter: String, $limit: Int) {
  buildLogs(deploymentId: $deploymentId, filter: $filter, limit: $limit) {
    timestamp
    message
    severity
    attributes {
      key
      value
    }
  }
}`;

const RAILWAY_SUB_HTTP_LOGS = `
subscription SubHttpLogs($deploymentId: String!, $filter: String, $afterDate: String, $beforeLimit: Int) {
  httpLogs(deploymentId: $deploymentId, filter: $filter, afterDate: $afterDate, beforeLimit: $beforeLimit) {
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

export interface RailwayWebSocketLike {
    send(data: string): void;
    close(code?: number, reason?: string): void;
    addEventListener(type: "message", listener: (ev: { data: unknown }) => void): void;
    addEventListener(
        type: "close",
        listener: (ev: { code?: number; reason?: string }) => void,
    ): void;
    addEventListener(type: "error", listener: () => void): void;
    addEventListener(type: "open", listener: () => void): void;
    removeEventListener(type: "message", listener: (ev: { data: unknown }) => void): void;
    removeEventListener(
        type: "close",
        listener: (ev: { code?: number; reason?: string }) => void,
    ): void;
    removeEventListener(type: "error", listener: () => void): void;
    removeEventListener(type: "open", listener: () => void): void;
}

export type RailwayWsConnector = (
    token: string,
    timeoutMs: number,
    signal?: AbortSignal,
) => Promise<RailwayWebSocketLike>;

function decodeWsMessageData(data: unknown): string | null {
    if (typeof data === "string") {
        return data;
    }
    if (data instanceof ArrayBuffer || ArrayBuffer.isView(data)) {
        return WS_TEXT_DECODER.decode(data);
    }
    return null;
}

function parseWsJsonFrame(data: unknown): (Record<string, unknown> & { type: string }) | null {
    const text = decodeWsMessageData(data);
    if (!text) {
        return null;
    }
    let frame: unknown;
    try {
        frame = JSON.parse(text);
    } catch {
        return null;
    }
    if (!isRecord(frame) || typeof frame.type !== "string") {
        return null;
    }
    return frame as Record<string, unknown> & { type: string };
}

function formatSseFrame(eventName: string, payload: unknown): Uint8Array {
    return SSE_TEXT_ENCODER.encode(`event: ${eventName}\ndata: ${JSON.stringify(payload)}\n\n`);
}

function createStreamErrorResponse(message: string): Response {
    const body: InfraLogSseErrorPayload = {
        message,
        fallback: "poll",
    };
    return new Response(JSON.stringify({ error: "stream_unavailable", ...body }), {
        status: 502,
        headers: {
            "Content-Type": "application/json; charset=utf-8",
            "Cache-Control": "private, no-store",
        },
    });
}

async function openRailwayWebSocket(
    token: string,
    timeoutMs: number,
    requestSignal?: AbortSignal,
): Promise<RailwayWebSocketLike> {
    if (requestSignal?.aborted) {
        throw new Error("Client aborted before WebSocket connect.");
    }
    const isWorkerd = (globalThis as { WebSocketPair?: unknown }).WebSocketPair !== undefined;
    if (isWorkerd) {
        const controller = new AbortController();
        const timer = setTimeout(() => controller.abort(), timeoutMs);
        const onCallerAbort = (): void => controller.abort();
        requestSignal?.addEventListener("abort", onCallerAbort, { once: true });
        try {
            const res = await fetch(RAILWAY_GRAPHQL_ENDPOINT, {
                headers: {
                    Upgrade: "websocket",
                    "Sec-WebSocket-Protocol": "graphql-transport-ws",
                    Authorization: `Bearer ${token}`,
                },
                signal: controller.signal,
            });
            const ws = (
                res as unknown as {
                    webSocket?: (RailwayWebSocketLike & { accept: () => void }) | null;
                }
            ).webSocket;
            if (!ws) {
                await cancelResponseBody(res);
                throw new Error(`Railway WebSocket upgrade failed (HTTP ${res.status})`);
            }
            ws.accept();
            return ws;
        } finally {
            clearTimeout(timer);
            requestSignal?.removeEventListener("abort", onCallerAbort);
        }
    }

    if (typeof WebSocket === "undefined") {
        throw new Error("WebSocket client is unavailable in this runtime.");
    }

    const ws = new WebSocket(RAILWAY_WS_ENDPOINT, [
        "graphql-transport-ws",
    ]) as unknown as RailwayWebSocketLike;
    await new Promise<void>((resolve, reject) => {
        const timer = setTimeout(() => {
            cleanup();
            try {
                ws.close(1000, "connect timeout");
            } catch {
                // Ignore close errors.
            }
            reject(new Error("Railway WebSocket open timed out."));
        }, timeoutMs);

        const onOpen = (): void => {
            cleanup();
            resolve();
        };
        const onError = (): void => {
            cleanup();
            reject(new Error("Railway WebSocket failed to connect."));
        };
        const onClose = (): void => {
            cleanup();
            reject(new Error("Railway WebSocket closed before open."));
        };
        const onAbort = (): void => {
            cleanup();
            try {
                ws.close(1000, "client aborted");
            } catch {
                // Ignore close errors.
            }
            reject(new Error("Client aborted during WebSocket open."));
        };
        const cleanup = (): void => {
            clearTimeout(timer);
            ws.removeEventListener("open", onOpen);
            ws.removeEventListener("error", onError);
            ws.removeEventListener("close", onClose);
            requestSignal?.removeEventListener("abort", onAbort);
        };

        ws.addEventListener("open", onOpen);
        ws.addEventListener("error", onError);
        ws.addEventListener("close", onClose);
        if (requestSignal?.aborted) {
            onAbort();
            return;
        }
        requestSignal?.addEventListener("abort", onAbort, { once: true });
    });

    return ws;
}

/**
 * Completes the `graphql-transport-ws` `connection_init` -> `connection_ack` handshake
 * before committing to a 200 `text/event-stream` response.
 */
function handshakeGraphqlWs(
    ws: RailwayWebSocketLike,
    token: string,
    ackTimeoutMs: number,
    requestSignal?: AbortSignal,
): Promise<boolean> {
    return new Promise<boolean>((resolve) => {
        let settled = false;
        const finish = (ok: boolean): void => {
            if (settled) {
                return;
            }
            settled = true;
            clearTimeout(timer);
            ws.removeEventListener("message", onMessage);
            ws.removeEventListener("error", onFail);
            ws.removeEventListener("close", onFail);
            requestSignal?.removeEventListener("abort", onFail);
            resolve(ok);
        };
        const timer = setTimeout(() => finish(false), ackTimeoutMs);
        const onFail = (): void => finish(false);
        const onMessage = (ev: { data: unknown }): void => {
            const frame = parseWsJsonFrame(ev.data);
            if (!frame) {
                return;
            }
            if (frame.type === "connection_ack") {
                finish(true);
            } else if (frame.type === "ping") {
                try {
                    ws.send(JSON.stringify({ type: "pong" }));
                } catch {
                    finish(false);
                }
            } else if (frame.type === "error" || frame.type === "connection_error") {
                finish(false);
            }
        };

        ws.addEventListener("message", onMessage);
        ws.addEventListener("error", onFail);
        ws.addEventListener("close", onFail);
        if (requestSignal?.aborted) {
            finish(false);
            return;
        }
        requestSignal?.addEventListener("abort", onFail, { once: true });

        try {
            ws.send(
                JSON.stringify({
                    type: "connection_init",
                    payload: {
                        headers: { Authorization: `Bearer ${token}` },
                        Authorization: `Bearer ${token}`,
                    },
                }),
            );
        } catch {
            finish(false);
        }
    });
}

function buildSubscriptionPayload(
    deploymentId: string,
    type: InfraLogType,
    filter: string,
    since?: string,
): { query: string; variables: Record<string, unknown>; fieldName: string } {
    const query =
        type === "build"
            ? RAILWAY_SUB_BUILD_LOGS
            : type === "http"
              ? RAILWAY_SUB_HTTP_LOGS
              : RAILWAY_SUB_DEPLOYMENT_LOGS;
    const fieldName =
        type === "build" ? "buildLogs" : type === "http" ? "httpLogs" : "deploymentLogs";
    const variables: Record<string, unknown> = { deploymentId };
    if (filter) {
        variables.filter = filter;
    }
    if (type === "http") {
        if (since) {
            variables.afterDate = since;
        } else {
            variables.beforeLimit = STREAM_SUBSCRIPTION_OVERLAP_LIMIT;
        }
    } else {
        variables.limit = STREAM_SUBSCRIPTION_OVERLAP_LIMIT;
    }
    return { query, variables, fieldName };
}

interface LogSseStreamOptions {
    deploymentId: string;
    type: InfraLogType;
    filter: string;
    since?: string;
    requestSignal?: AbortSignal;
    heartbeatMs: number;
    wsPingIntervalMs: number;
    wsPongTimeoutMs: number;
    maxLifetimeMs: number;
    maxEvents: number;
}

function createLogSseStream(
    ws: RailwayWebSocketLike,
    opts: LogSseStreamOptions,
): ReadableStream<Uint8Array> {
    const sinceMs = opts.since ? Date.parse(opts.since) : Number.NaN;
    const seenIds = new Set<string>();
    let lastCursor: string | null = opts.since ?? null;
    let sentCount = 0;
    let closed = false;

    const {
        query: subscriptionQuery,
        variables: subscriptionVariables,
        fieldName,
    } = buildSubscriptionPayload(opts.deploymentId, opts.type, opts.filter, opts.since);

    let heartbeatTimer: ReturnType<typeof setInterval> | null = null;
    let wsPingTimer: ReturnType<typeof setInterval> | null = null;
    let wsPongWatchdog: ReturnType<typeof setTimeout> | null = null;
    let lifetimeTimer: ReturnType<typeof setTimeout> | null = null;
    let streamController: ReadableStreamDefaultController<Uint8Array> | null = null;

    const recordSeen = (id: string): boolean => {
        if (seenIds.has(id)) {
            return false;
        }
        if (seenIds.size >= STREAM_SEEN_IDS_LIMIT) {
            const oldest = seenIds.values().next().value;
            if (oldest !== undefined) {
                seenIds.delete(oldest);
            }
        }
        seenIds.add(id);
        return true;
    };

    const collectBatch = <T extends { id: string; timestamp: string }>(
        batch: readonly unknown[],
        parser: (item: Record<string, unknown>) => T | null,
    ): T[] => {
        const out: T[] = [];
        for (const item of batch) {
            if (!isRecord(item)) {
                continue;
            }
            const parsed = parser(item);
            if (!parsed) {
                continue;
            }
            const itemMs = Date.parse(parsed.timestamp);
            if (Number.isFinite(sinceMs) && Number.isFinite(itemMs) && itemMs < sinceMs) {
                continue;
            }
            if (!recordSeen(parsed.id)) {
                continue;
            }
            out.push(parsed);
            if (isNewerTimestamp(parsed.timestamp, lastCursor)) {
                lastCursor = parsed.timestamp;
            }
        }
        return out;
    };

    const enqueueSafe = (bytes: Uint8Array): void => {
        if (closed || !streamController) {
            return;
        }
        try {
            streamController.enqueue(bytes);
        } catch {
            cleanup(false);
        }
    };

    const onMessage = (ev: { data: unknown }): void => {
        if (closed) {
            return;
        }
        const frame = parseWsJsonFrame(ev.data);
        if (!frame) {
            return;
        }

        if (frame.type === "ping") {
            try {
                ws.send(JSON.stringify({ type: "pong" }));
            } catch {
                emitReconnectAndClose("upstream_write_failed");
            }
            return;
        }

        if (frame.type === "pong") {
            if (wsPongWatchdog !== null) {
                clearTimeout(wsPongWatchdog);
                wsPongWatchdog = null;
            }
            return;
        }

        if (frame.type === "complete") {
            emitReconnectAndClose("upstream_complete");
            return;
        }

        if (frame.type === "error") {
            emitErrorAndClose("Railway rejected the log subscription.");
            return;
        }

        if (frame.type !== "next" || !isRecord(frame.payload)) {
            return;
        }

        if (
            !isRecord(frame.payload.data) &&
            Array.isArray(frame.payload.errors) &&
            frame.payload.errors.length > 0
        ) {
            emitErrorAndClose("Railway log stream returned an error.");
            return;
        }
        if (!isRecord(frame.payload.data)) {
            return;
        }

        const rawItems = frame.payload.data[fieldName];
        const batch = Array.isArray(rawItems) ? rawItems : isRecord(rawItems) ? [rawItems] : [];
        if (batch.length === 0) {
            return;
        }

        if (opts.type === "http") {
            const out = collectBatch<InfraHttpLogEntry>(batch, normalizeHttpLog);
            if (out.length > 0) {
                sentCount += out.length;
                const payload: InfraLogSseLogsPayload = { http_entries: out, cursor: lastCursor };
                enqueueSafe(formatSseFrame("logs", payload));
            }
        } else {
            const out = collectBatch<InfraLogEntry>(
                batch,
                opts.type === "build" ? parseBuildLogLine : parseRuntimeLogLine,
            );
            if (out.length > 0) {
                sentCount += out.length;
                const payload: InfraLogSseLogsPayload = { entries: out, cursor: lastCursor };
                enqueueSafe(formatSseFrame("logs", payload));
            }
        }

        if (sentCount >= opts.maxEvents) {
            emitReconnectAndClose("event_limit");
        }
    };

    const onWsClose = (): void => {
        emitReconnectAndClose("upstream_closed");
    };

    const onWsError = (): void => {
        emitErrorAndClose("Upstream WebSocket error.");
    };

    const onRequestAbort = (): void => {
        cleanup(true);
    };

    function emitErrorAndClose(message: string): void {
        if (closed) {
            return;
        }
        const payload: InfraLogSseErrorPayload = { message, fallback: "poll" };
        enqueueSafe(formatSseFrame("error", payload));
        cleanup(true);
    }

    function emitReconnectAndClose(reason: string): void {
        if (closed) {
            return;
        }
        const payload: InfraLogSseReconnectPayload = { reason, cursor: lastCursor };
        enqueueSafe(formatSseFrame("reconnect", payload));
        cleanup(true);
    }

    function cleanup(closeStream: boolean): void {
        if (closed) {
            return;
        }
        closed = true;
        if (heartbeatTimer !== null) {
            clearInterval(heartbeatTimer);
            heartbeatTimer = null;
        }
        if (wsPingTimer !== null) {
            clearInterval(wsPingTimer);
            wsPingTimer = null;
        }
        if (wsPongWatchdog !== null) {
            clearTimeout(wsPongWatchdog);
            wsPongWatchdog = null;
        }
        if (lifetimeTimer !== null) {
            clearTimeout(lifetimeTimer);
            lifetimeTimer = null;
        }
        ws.removeEventListener("message", onMessage);
        ws.removeEventListener("close", onWsClose);
        ws.removeEventListener("error", onWsError);
        opts.requestSignal?.removeEventListener("abort", onRequestAbort);
        try {
            ws.send(JSON.stringify({ id: "1", type: "complete" }));
        } catch {
            // Ignore write errors during teardown.
        }
        try {
            ws.close(1000, "stream closed");
        } catch {
            // Ignore close errors during teardown.
        }
        if (closeStream && streamController) {
            try {
                streamController.close();
            } catch {
                // Ignore if already closed.
            }
        }
        streamController = null;
    }

    return new ReadableStream<Uint8Array>({
        start(controller) {
            streamController = controller;
            ws.addEventListener("message", onMessage);
            ws.addEventListener("close", onWsClose);
            ws.addEventListener("error", onWsError);
            if (opts.requestSignal) {
                if (opts.requestSignal.aborted) {
                    cleanup(true);
                    return;
                }
                opts.requestSignal.addEventListener("abort", onRequestAbort, { once: true });
            }

            // Send `subscribe` before emitting `ready` so a write error fails immediately.
            try {
                ws.send(
                    JSON.stringify({
                        id: "1",
                        type: "subscribe",
                        payload: {
                            query: subscriptionQuery,
                            variables: subscriptionVariables,
                        },
                    }),
                );
            } catch {
                emitErrorAndClose("Failed to subscribe to Railway log stream.");
                return;
            }

            const readyPayload: InfraLogSseReadyPayload = {
                mode: "ws",
                deployment_id: opts.deploymentId,
                type: opts.type,
            };
            enqueueSafe(formatSseFrame("ready", readyPayload));

            heartbeatTimer = setInterval(() => {
                enqueueSafe(SSE_PING_COMMENT_BYTES);
            }, opts.heartbeatMs);

            wsPingTimer = setInterval(() => {
                if (closed) {
                    return;
                }
                try {
                    ws.send(JSON.stringify({ type: "ping" }));
                } catch {
                    emitReconnectAndClose("ws_ping_failed");
                    return;
                }
                if (wsPongWatchdog !== null) {
                    clearTimeout(wsPongWatchdog);
                }
                wsPongWatchdog = setTimeout(() => {
                    emitReconnectAndClose("pong_timeout");
                }, opts.wsPongTimeoutMs);
            }, opts.wsPingIntervalMs);

            lifetimeTimer = setTimeout(() => {
                emitReconnectAndClose("max_duration");
            }, opts.maxLifetimeMs);
        },
        cancel() {
            cleanup(false);
        },
    });
}

/**
 * Opens an authenticated `graphql-transport-ws` subscription to Railway BEFORE returning an
 * SSE `Response`. If the handshake or `connection_ack` fails, returns HTTP 502 JSON with
 * `fallback: "poll"` so the client immediately falls back to HTTP short-polling.
 */
export async function createRailwayLogSseResponse(
    env: EnvRecord,
    params: {
        deploymentId: string;
        type: InfraLogType;
        filter?: string;
        since?: string;
        requestSignal?: AbortSignal;
        connectWebSocket?: RailwayWsConnector;
        ackTimeoutMs?: number;
        heartbeatMs?: number;
        wsPingIntervalMs?: number;
        wsPongTimeoutMs?: number;
        maxLifetimeMs?: number;
        maxEvents?: number;
    },
): Promise<Response> {
    const token = readEnvString(env, "RAILWAY_API_TOKEN");
    if (!token) {
        return createStreamErrorResponse("RAILWAY_API_TOKEN is not configured.");
    }
    if (params.requestSignal?.aborted) {
        return new Response(null, { status: 499 });
    }

    const ackTimeoutMs = params.ackTimeoutMs ?? STREAM_WS_ACK_TIMEOUT_MS;
    const connector = params.connectWebSocket ?? openRailwayWebSocket;

    let ws: RailwayWebSocketLike;
    try {
        ws = await connector(token, ackTimeoutMs, params.requestSignal);
    } catch (err) {
        console.warn("[railway-infra] WebSocket connect failed", err);
        return createStreamErrorResponse("Live stream connection failed. Switched to polling.");
    }

    const ackOk = await handshakeGraphqlWs(ws, token, ackTimeoutMs, params.requestSignal);
    if (!ackOk) {
        try {
            ws.close(1000, "handshake failed");
        } catch {
            // Ignore close errors.
        }
        return createStreamErrorResponse("Live stream handshake failed. Switched to polling.");
    }

    const stream = createLogSseStream(ws, {
        deploymentId: params.deploymentId,
        type: params.type,
        filter: normalizeLogFilter(params.filter),
        since: normalizeOptionalIsoDate(params.since),
        requestSignal: params.requestSignal,
        heartbeatMs: params.heartbeatMs ?? STREAM_SSE_HEARTBEAT_MS,
        wsPingIntervalMs: params.wsPingIntervalMs ?? STREAM_WS_PING_INTERVAL_MS,
        wsPongTimeoutMs: params.wsPongTimeoutMs ?? STREAM_WS_PONG_TIMEOUT_MS,
        maxLifetimeMs: params.maxLifetimeMs ?? STREAM_MAX_LIFETIME_MS,
        maxEvents: params.maxEvents ?? STREAM_MAX_EVENTS,
    });

    return new Response(stream, {
        status: 200,
        headers: {
            "Content-Type": "text/event-stream; charset=utf-8",
            "Cache-Control": "private, no-cache, no-store, no-transform",
            "Content-Encoding": "identity",
            "X-Accel-Buffering": "no",
        },
    });
}
