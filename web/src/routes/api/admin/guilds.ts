import { defineHandler } from "void";
import type { EnvRecord } from "../../../server/env";
import { OwnerForbiddenError, requireOwner } from "../../../server/owner";
import {
    VoicettApiError,
    fetchVoicettGuilds,
    normalizeTimeRange,
} from "../../../server/voicett-client";

export const GET = defineHandler(async (c) => {
    try {
        await requireOwner(c);
    } catch (err) {
        if (err instanceof OwnerForbiddenError) {
            return c.json({ error: "forbidden", message: err.message }, 403);
        }
        throw err;
    }

    const env = c.env as unknown as EnvRecord;
    const range = normalizeTimeRange(c.req.query("range"));
    const limitRaw = c.req.query("limit");
    const parsedLimit = limitRaw ? Number.parseInt(limitRaw, 10) : 50;
    const limit = Number.isFinite(parsedLimit) && parsedLimit > 0 ? parsedLimit : 50;

    try {
        const data = await fetchVoicettGuilds(env, range, limit);
        c.header("Cache-Control", "private, no-store");
        return c.json(data);
    } catch (err) {
        const status = err instanceof VoicettApiError ? 502 : 500;
        return c.json(
            {
                error: "guilds_unavailable",
                message: "Unable to load guild usage stats.",
            },
            status,
        );
    }
});
