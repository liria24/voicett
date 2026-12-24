import { existsSync } from "node:fs";
import { readFile } from "node:fs/promises";
import { dirname, resolve } from "node:path";

import { expect, test } from "vitest";
import { z } from "zod";

const wranglerSchema = z.object({
    name: z.string(),
    compatibility_date: z.string(),
    placement: z.object({ mode: z.string() }),
    triggers: z.object({ crons: z.array(z.string()) }),
    oidc_tokens: z.array(
        z.object({
            binding: z.string(),
            audience: z.string(),
            alg: z.string(),
        }),
    ),
    d1_databases: z.array(
        z.object({
            binding: z.string(),
            database_id: z.string(),
            database_name: z.string(),
            migrations_dir: z.string(),
        }),
    ),
    routes: z.array(
        z.object({
            pattern: z.string(),
            custom_domain: z.boolean().optional(),
        }),
    ),
    workers_dev: z.boolean().optional(),
});

test.runIf(process.env.VOICETT_TEST_BUILT_WORKER === "true")(
    "the emitted Worker config preserves DB, OIDC, Cron, smart placement, and bundled migrations",
    async () => {
        const configPath = resolve(".output/server/wrangler.json");
        const parsed = wranglerSchema.parse(JSON.parse(await readFile(configPath, "utf8")));

        expect(parsed.name).toBe("voicett-web");
        // 2026-12-22+ enables Cloudflare Workers `fetch_redirect_error` for Discord webhook alerts.
        expect(parsed.compatibility_date >= "2026-12-22").toBe(true);
        expect(parsed.placement.mode).toBe("smart");
        expect(parsed.triggers.crons).toEqual(["* * * * *"]);
        expect(parsed.oidc_tokens).toEqual([
            {
                binding: "VOICETT_OIDC",
                audience: "https://voicett-api.internal",
                alg: "ES256",
            },
        ]);
        expect(parsed.d1_databases).toHaveLength(1);
        expect(parsed.d1_databases[0]?.binding).toBe("DB");
        expect(parsed.d1_databases[0]?.database_id).toBe("047f929a-6fcd-4897-b4f6-f5f46e00fbaf");
        expect(parsed.d1_databases[0]?.database_name).toBe("voicett-web");

        const migrationsDir = resolve(dirname(configPath), parsed.d1_databases[0]!.migrations_dir);
        expect(existsSync(migrationsDir)).toBe(true);
        expect(parsed.routes).toEqual([{ pattern: "voicett.liria.me", custom_domain: true }]);
        expect(parsed.workers_dev).toBe(false);
    },
);
