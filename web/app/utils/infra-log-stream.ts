import type {
    InfraLogSseErrorPayload,
    InfraLogSseLogsPayload,
    InfraLogSseReconnectPayload,
} from "~~/shared/types/infra";

export type InfraLogSseEvent =
    | { type: "ready" }
    | { type: "logs"; payload: InfraLogSseLogsPayload }
    | { type: "error"; payload: InfraLogSseErrorPayload }
    | { type: "reconnect"; payload: InfraLogSseReconnectPayload };

export function parseInfraLogSseEvent(eventName: string, rawData: string): InfraLogSseEvent | null {
    let parsed: unknown;
    try {
        parsed = JSON.parse(rawData);
    } catch {
        return null;
    }

    if (eventName === "ready") {
        return { type: "ready" };
    }
    if (!parsed || typeof parsed !== "object") {
        return null;
    }
    if (eventName === "logs") {
        return { type: "logs", payload: parsed as InfraLogSseLogsPayload };
    }
    if (eventName === "error") {
        return { type: "error", payload: parsed as InfraLogSseErrorPayload };
    }
    if (eventName === "reconnect") {
        return { type: "reconnect", payload: parsed as InfraLogSseReconnectPayload };
    }
    return null;
}

/**
 * Pure SSE frame reader over a Fetch `ReadableStream` for `/api/admin/infra/logs/stream`.
 * Cancels the underlying reader cleanly on completion, error, or cancellation.
 */
export async function consumeInfraLogSseStream(
    body: ReadableStream<Uint8Array>,
    options: {
        shouldContinue: () => boolean;
        onEvent: (event: InfraLogSseEvent) => void;
    },
): Promise<void> {
    const reader = body.getReader();
    const decoder = new TextDecoder();
    let buffer = "";
    let currentEvent = "message";
    let currentDataLines: string[] = [];

    const flushEvent = (): void => {
        if (currentDataLines.length === 0) {
            currentEvent = "message";
            return;
        }
        const rawData = currentDataLines.join("\n");
        const eventName = currentEvent;
        currentEvent = "message";
        currentDataLines = [];
        const parsed = parseInfraLogSseEvent(eventName, rawData);
        if (parsed) {
            options.onEvent(parsed);
        }
    };

    const processLine = (rawLine: string): void => {
        const line = rawLine.endsWith("\r") ? rawLine.slice(0, -1) : rawLine;
        if (line.length === 0) {
            flushEvent();
        } else if (line.startsWith(":")) {
            // Heartbeat comment; keep connection alive.
        } else if (line.startsWith("event:")) {
            currentEvent = line.slice(6).trim() || "message";
        } else if (line.startsWith("data:")) {
            currentDataLines.push(line.slice(5).trimStart());
        }
    };

    const drainBufferLines = (): void => {
        let newlineIdx = buffer.indexOf("\n");
        while (newlineIdx >= 0) {
            const rawLine = buffer.slice(0, newlineIdx);
            buffer = buffer.slice(newlineIdx + 1);
            processLine(rawLine);
            newlineIdx = buffer.indexOf("\n");
        }
    };

    try {
        while (options.shouldContinue()) {
            const { done, value } = await reader.read();
            if (done) {
                buffer += decoder.decode();
                drainBufferLines();
                if (buffer.length > 0) {
                    processLine(buffer);
                    buffer = "";
                }
                flushEvent();
                break;
            }
            buffer += decoder.decode(value, { stream: true });
            drainBufferLines();
        }
    } finally {
        await reader.cancel().catch(() => undefined);
    }
}
