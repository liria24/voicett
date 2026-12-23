import { defineMcpHooks } from "vite-hub/mcp";
import { HTTPError } from "vite-hub/server";
import { isBotOwner } from "./utils/owner";
import { getRuntimeEnv } from "./utils/runtime-env";

export interface VoicettMcpCaller {
    userId: string;
    discordId: string;
    name: string;
    clientName: string | undefined;
}

function readDiscordId(user: Record<string, unknown>): string {
    const direct = user.discordId;
    if (typeof direct === "string" && direct.trim().length > 0) {
        return direct.trim();
    }
    const email = typeof user.email === "string" ? user.email : "";
    const match = /^(\d{17,22})@users\.discord\.invalid$/i.exec(email);
    return match?.[1] ?? "";
}

export default defineMcpHooks({
    async resolveCaller({ event, caller }): Promise<VoicettMcpCaller> {
        if (!caller) {
            throw new HTTPError({
                status: 401,
                message: "Authentication is required.",
            });
        }
        const env = getRuntimeEnv(event);
        const discordId = readDiscordId(caller.user as Record<string, unknown>);
        if (!discordId || !(await isBotOwner(env, discordId))) {
            throw new HTTPError({
                status: 403,
                message: "Only voicett bot owners may access this MCP server.",
            });
        }
        return {
            userId: caller.user.id,
            discordId,
            name: caller.user.name ?? "Owner",
            clientName: caller.clientName,
        };
    },

    onToolCall({ name, caller, durationMs, result }) {
        console.info("mcp.tool_call", {
            tool: name,
            client: caller?.clientName ?? "unknown",
            durationMs,
            failed: result.isError === true,
        });
    },
});
