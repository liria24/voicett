import { describe, expect, test } from "bun:test";
import { mkdtempSync, mkdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";

import {
    DEFAULT_DB_BINDING,
    DEFAULT_WRANGLER_CONFIG,
    hasConfiguredD1Migrations,
    resolveD1MigrationPlan,
    resolveWranglerCommand,
} from "../scripts/d1-migrate";

describe("d1-migrate script", () => {
    test("applies remote production migrations on main branch", () => {
        const plan = resolveD1MigrationPlan({ WORKERS_CI_BRANCH: "main" });
        expect(plan).toEqual({
            target: "production",
            reason: 'branch "main"',
            args: [
                "d1",
                "migrations",
                "apply",
                DEFAULT_DB_BINDING,
                "--remote",
                "--config",
                DEFAULT_WRANGLER_CONFIG,
            ],
        });
    });

    test("skips non-main branches unless explicitly requested", () => {
        expect(resolveD1MigrationPlan({})).toBeNull();
        expect(resolveD1MigrationPlan({ WORKERS_CI_BRANCH: "feat/test" })).toBeNull();
        expect(resolveD1MigrationPlan({ WORKERS_CI_BRANCH: "dev" })).toBeNull();

        const explicitCli = resolveD1MigrationPlan({}, ["--remote"]);
        expect(explicitCli?.target).toBe("production");
        expect(explicitCli?.reason).toBe("explicit --remote");

        const explicitEnv = resolveD1MigrationPlan({ D1_MIGRATE_REMOTE: "1" });
        expect(explicitEnv?.target).toBe("production");
    });

    test("checks generated wrangler.json for DB binding and existing migrations_dir", () => {
        const dir = mkdtempSync(path.join(tmpdir(), "voicett-d1-migrate-"));
        try {
            const configRel = ".output/server/wrangler.json";
            const serverDir = path.join(dir, ".output/server");
            const migrationsDir = path.join(serverDir, "migrations");
            mkdirSync(migrationsDir, { recursive: true });
            writeFileSync(
                path.join(serverDir, "wrangler.json"),
                JSON.stringify({
                    d1_databases: [{ binding: "DB", migrations_dir: "./migrations" }],
                }),
            );
            expect(hasConfiguredD1Migrations(configRel, dir)).toBe(true);

            writeFileSync(
                path.join(serverDir, "wrangler.json"),
                JSON.stringify({
                    d1_databases: [{ binding: "DB", migrations_dir: "./missing" }],
                }),
            );
            expect(hasConfiguredD1Migrations(configRel, dir)).toBe(false);
        } finally {
            rmSync(dir, { recursive: true, force: true });
        }
    });

    test("resolves local Wrangler JS entrypoint via process.execPath for cross-platform safety", () => {
        const dir = mkdtempSync(path.join(tmpdir(), "voicett-d1-wrangler-"));
        try {
            const wranglerBinDir = path.join(dir, "node_modules/wrangler/bin");
            mkdirSync(wranglerBinDir, { recursive: true });
            const wranglerJs = path.join(wranglerBinDir, "wrangler.js");
            writeFileSync(wranglerJs, "");

            const resolved = resolveWranglerCommand(["d1", "migrations", "apply", "DB"], dir);
            expect(resolved).toEqual({
                command: process.execPath,
                args: [wranglerJs, "d1", "migrations", "apply", "DB"],
            });
        } finally {
            rmSync(dir, { recursive: true, force: true });
        }
    });
});
