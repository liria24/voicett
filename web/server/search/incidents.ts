import { asc, gt } from "drizzle-orm";
import { useDatabase } from "vite-hub/database";
import { defineSearch } from "vite-hub/search";

import { securityIncidents } from "../databases/default";

export default defineSearch({
    fields: ["title", "description", "category", "fingerprint"],
    rows: async ({ after, limit }) => {
        const { db } = useDatabase("default");
        const afterId = after !== undefined ? Number.parseInt(after, 10) : Number.NaN;
        const rows = await db
            .select({
                id: securityIncidents.id,
                title: securityIncidents.title,
                description: securityIncidents.description,
                category: securityIncidents.category,
                fingerprint: securityIncidents.fingerprint,
            })
            .from(securityIncidents)
            .where(Number.isFinite(afterId) ? gt(securityIncidents.id, afterId) : undefined)
            .orderBy(asc(securityIncidents.id))
            .limit(limit);
        return rows.map((row) => ({
            id: String(row.id),
            title: row.title,
            description: row.description,
            category: row.category,
            fingerprint: row.fingerprint,
        }));
    },
});
