import { execFileSync } from "node:child_process";
import { existsSync, readFileSync } from "node:fs";
import path from "node:path";
import process from "node:process";
import { pathToFileURL } from "node:url";

export const DEFAULT_WRANGLER_CONFIG = ".output/server/wrangler.json";
export const DEFAULT_DB_BINDING = "DB";

export interface D1MigrationPlan {
    target: "production";
    reason: string;
    args: Array<string>;
}

interface WranglerD1Database {
    binding?: string;
    migrations_dir?: string;
}

function isObject(value: unknown): value is object {
    return typeof value === "object" && value !== null && !Array.isArray(value);
}

function parseD1Database(entry: unknown): WranglerD1Database | null {
    if (!isObject(entry)) {
        return null;
    }
    const binding =
        "binding" in entry && typeof entry.binding === "string" ? entry.binding : undefined;
    const migrations_dir =
        "migrations_dir" in entry && typeof entry.migrations_dir === "string"
            ? entry.migrations_dir
            : undefined;
    return { binding, migrations_dir };
}

/**
 * Resolves whether remote D1 migrations should be applied for voicett's `main`-based workflow.
 * Runs only on `WORKERS_CI_BRANCH === "main"` or when explicitly requested via `--remote` /
 * `D1_MIGRATE_REMOTE=1`, skipping preview/feature branches safely.
 */
export function resolveD1MigrationPlan(
    env: Record<string, string | undefined>,
    argv: ReadonlyArray<string> = [],
    configPath: string = DEFAULT_WRANGLER_CONFIG,
): D1MigrationPlan | null {
    const explicitRemote =
        argv.includes("--remote") ||
        env.D1_MIGRATE_REMOTE === "1" ||
        env.D1_MIGRATE_REMOTE === "true";
    const branch = (env.WORKERS_CI_BRANCH ?? "").trim();

    if (!explicitRemote && branch !== "main") {
        return null;
    }

    return {
        target: "production",
        reason: explicitRemote ? "explicit --remote" : `branch "${branch}"`,
        args: ["d1", "migrations", "apply", DEFAULT_DB_BINDING, "--remote", "--config", configPath],
    };
}

export function hasConfiguredD1Migrations(
    configPath: string = DEFAULT_WRANGLER_CONFIG,
    cwd: string = process.cwd(),
): boolean {
    const resolvedConfigPath = path.resolve(cwd, configPath);
    if (!existsSync(resolvedConfigPath)) {
        return false;
    }

    const raw: unknown = JSON.parse(readFileSync(resolvedConfigPath, "utf8"));
    if (!isObject(raw) || !("d1_databases" in raw) || !Array.isArray(raw.d1_databases)) {
        return false;
    }

    const db = raw.d1_databases
        .map(parseD1Database)
        .find((entry) => entry?.binding === DEFAULT_DB_BINDING);
    if (!db?.migrations_dir) {
        return false;
    }

    const migrationsDir = path.resolve(path.dirname(resolvedConfigPath), db.migrations_dir);
    return existsSync(migrationsDir);
}

export interface WranglerCommand {
    command: string;
    args: Array<string>;
}

/**
 * Resolves the local Wrangler CLI entrypoint as a direct Node invocation
 * (`node node_modules/wrangler/bin/wrangler.js ...`) so execution works identically across
 * Linux, macOS, and Windows (avoiding `.cmd` `EINVAL` on Node 24+ and `.exe` vs `.cmd` differences).
 */
export function resolveWranglerCommand(
    wranglerArgs: ReadonlyArray<string>,
    cwd: string = process.cwd(),
): WranglerCommand {
    const wranglerJs = path.resolve(cwd, "node_modules/wrangler/bin/wrangler.js");
    if (existsSync(wranglerJs)) {
        return {
            command: process.execPath,
            args: [wranglerJs, ...wranglerArgs],
        };
    }
    const candidates =
        process.platform === "win32"
            ? ["node_modules/.bin/wrangler.exe", "node_modules/.bin/wrangler"]
            : ["node_modules/.bin/wrangler"];
    for (const rel of candidates) {
        const localBin = path.resolve(cwd, rel);
        if (existsSync(localBin)) {
            return { command: localBin, args: [...wranglerArgs] };
        }
    }
    return { command: "wrangler", args: [...wranglerArgs] };
}

export function runD1Migration(
    env: Record<string, string | undefined> = process.env,
    argv: ReadonlyArray<string> = process.argv.slice(2),
    cwd: string = process.cwd(),
): D1MigrationPlan | null {
    const plan = resolveD1MigrationPlan(env, argv);
    if (!plan) {
        const branchLabel = (env.WORKERS_CI_BRANCH ?? "").trim() || "unset";
        process.stdout.write(
            `[d1-migrate] Skipping remote D1 migrations for branch "${branchLabel}" (only "main" or explicit --remote applies remote migrations).\n`,
        );
        return null;
    }

    if (!hasConfiguredD1Migrations(DEFAULT_WRANGLER_CONFIG, cwd)) {
        process.stdout.write(
            "[d1-migrate] No generated D1 migrations directory found; skipping.\n",
        );
        return null;
    }

    process.stdout.write(
        `[d1-migrate] Applying pending D1 migrations to ${plan.target} (${plan.reason})...\n`,
    );
    const { command, args } = resolveWranglerCommand(plan.args, cwd);
    execFileSync(command, args, {
        cwd,
        env,
        stdio: "inherit",
    });
    return plan;
}

const entryArg = process.argv[1];
if (entryArg && import.meta.url === pathToFileURL(path.resolve(entryArg)).href) {
    runD1Migration();
}
