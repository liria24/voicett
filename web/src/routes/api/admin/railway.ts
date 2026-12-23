import { defineHandler } from "void";
import type { EnvRecord } from "../../../server/env";
import { OwnerForbiddenError, requireOwner } from "../../../server/owner";
import {
    fetchRailwayCostSnapshot,
    normalizeRailwayRange,
} from "../../../server/railway-client";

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
    const range = normalizeRailwayRange(c.req.query("range"));
    const refresh = c.req.query("refresh") === "1" || c.req.query("refresh") === "true";
    const snapshot = await fetchRailwayCostSnapshot(env, { range, refresh });

    c.header("Cache-Control", "private, no-store");
    return c.json(snapshot);
});
