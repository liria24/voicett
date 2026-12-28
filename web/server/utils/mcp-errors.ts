import { McpToolError } from "vite-hub/mcp";

import { VoicettApiError } from "./voicett-client";

/**
 * Runs a voicett upstream operation inside an MCP tool handler and converts `VoicettApiError`
 * into a user-facing `McpToolError` (re-throwing `McpToolError` and unexpected errors verbatim).
 */
export async function withMcpVoicettError<T>(
    fn: () => Promise<T>,
    fallbackMessage: string,
    statusMessages?: Partial<Record<number, string>>,
): Promise<T> {
    try {
        return await fn();
    } catch (cause) {
        if (cause instanceof McpToolError) {
            throw cause;
        }
        if (cause instanceof VoicettApiError) {
            const mapped = statusMessages?.[cause.status];
            throw new McpToolError(mapped ?? fallbackMessage, { cause });
        }
        throw cause;
    }
}
