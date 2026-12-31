import { asc, gt } from "drizzle-orm";
import { useDatabase } from "vite-hub/database";
import { defineSearch } from "vite-hub/search";

import { securityEvents } from "../databases/default";

export default defineSearch({
    fields: ["summary", "source", "eventType", "path"],
    rows: async ({ after, limit }) => {
        const { db } = useDatabase("default");
        const afterId = after !== undefined ? Number.parseInt(after, 10) : Number.NaN;
        const rows = await db
            .select({
                id: securityEvents.id,
                summary: securityEvents.summary,
                source: securityEvents.source,
                eventType: securityEvents.eventType,
                path: securityEvents.path,
            })
            .from(securityEvents)
            .where(Number.isFinite(afterId) ? gt(securityEvents.id, afterId) : undefined)
            .orderBy(asc(securityEvents.id))
            .limit(limit);
        return rows.map((row) => ({
            id: String(row.id),
            summary: row.summary,
            source: row.source,
            eventType: row.eventType,
            path: row.path ?? "",
        }));
    },
});
