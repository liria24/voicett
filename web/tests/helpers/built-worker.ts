import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { basename, dirname, resolve } from "node:path";

import type { D1Database } from "@cloudflare/workers-types";
import { createTestHarness } from "wrangler";
import type { Unstable_RawConfig } from "wrangler";

import { loadBaselineMigrationStatements } from "./sqlite-d1";

export interface BuiltWorkerOptions {
    env?: Record<string, string>;
    secrets?: Record<string, string>;
}

function parseGeneratedWrangler(raw: string): Unstable_RawConfig {
    const parsed: unknown = JSON.parse(raw);
    if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
        throw new Error("Generated wrangler config must be a JSON object");
    }
    return parsed;
}

/**
 * Boots the built Cloudflare Worker (`.output/server/wrangler.json`) inside Wrangler's
 * isolated test harness with synthetic credentials and real D1 migrations applied.
 */
export async function builtWorker(options: BuiltWorkerOptions = {}) {
    const temporaryRoot = resolve(tmpdir());
    const directory = await mkdtemp(resolve(temporaryRoot, "voicett-worker-test-"));
    const generatedPath = resolve(".output/server/wrangler.json");
    const generated = parseGeneratedWrangler(await readFile(generatedPath, "utf8"));
    if (!generated.main) {
        throw new Error("Generated wrangler config is missing main entry");
    }

    const config: Unstable_RawConfig = {
        ...generated,
        name: "voicett-web-test",
        main: resolve(dirname(generatedPath), generated.main),
        assets: { binding: "ASSETS", directory: resolve(".output/public") },
        vars: {
            ...generated.vars,
            NODE_ENV: "test",
            PUBLIC_BASE_URL: "https://voicett.liria.me",
            ...options.env,
        },
        routes: [],
        triggers: { crons: [] },
        d1_databases: [
            {
                binding: "DB",
                database_name: "voicett-synthetic-test",
                database_id: "00000000-0000-4000-8000-000000000099",
            },
        ],
    };
    delete config.oidc_tokens;
    delete config.placement;

    const secrets: Record<string, string> = {
        BETTER_AUTH_SECRET: "synthetic-better-auth-secret-0123456789abcdef0123",
        VITEHUB_SECRET: "synthetic-vitehub-secret-0123456789abcdef01234567",
        AUTH_DISCORD_CLIENT_ID: "123456789012345678",
        AUTH_DISCORD_CLIENT_SECRET: "synthetic-discord-secret",
        VOICETT_API_BASE_URL: "http://127.0.0.1:19999",
        OWNER_USER_IDS: "100000000000000001",
    };
    if (options.secrets) {
        for (const [k, v] of Object.entries(options.secrets)) {
            if (v === "") {
                delete secrets[k];
            } else {
                secrets[k] = v;
            }
        }
    }

    const configPath = resolve(directory, "wrangler.json");
    await writeFile(configPath, JSON.stringify(config));

    const server = createTestHarness({ workers: [{ configPath, secrets }] });
    try {
        const { url } = await server.listen();
        const worker = server.getWorker<{ DB: D1Database }>();
        const env = await worker.getEnv();
        const statements = loadBaselineMigrationStatements();
        await env.DB.batch(statements.map((sql) => env.DB.prepare(sql)));

        return {
            server,
            worker,
            env,
            url,
            secrets,
            close: async () => {
                await server.close();
                if (
                    dirname(directory) !== temporaryRoot ||
                    !basename(directory).startsWith("voicett-worker-test-")
                ) {
                    throw new Error("Unexpected test directory");
                }
                await rm(directory, { recursive: true, force: true });
            },
        };
    } catch (error) {
        await server.close();
        throw error;
    }
}
