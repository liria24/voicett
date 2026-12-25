import { execFileSync } from "node:child_process";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import process from "node:process";
import { pathToFileURL } from "node:url";

export const DEFAULT_WRANGLER_CONFIG = ".output/server/wrangler.json";
export const DEFAULT_DB_BINDING = "DB";

export interface D1MigrationPlan {
    target: "production" | "preview";
    reason: string;
    args: Array<string>;
}

interface WranglerD1Database {
    binding?: string;
    database_id?: string;
    database_name?: string;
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
    const database_id =
        "database_id" in entry && typeof entry.database_id === "string"
            ? entry.database_id
            : undefined;
    const database_name =
        "database_name" in entry && typeof entry.database_name === "string"
            ? entry.database_name
            : undefined;
    const migrations_dir =
        "migrations_dir" in entry && typeof entry.migrations_dir === "string"
            ? entry.migrations_dir
            : undefined;
    return { binding, database_id, database_name, migrations_dir };
}

/**
 * Resolves whether remote D1 migrations should be applied for voicett's `main` or `--preview`
 * workflow:
 * - `--preview`: targets ONLY the isolated `previews.d1_databases` binding (refuses `main` branch)
 * - Production: runs only on `WORKERS_CI_BRANCH === "main"` or explicit `--remote` /
 *   `D1_MIGRATE_REMOTE=1`, skipping preview/feature branches safely.
 */
export function resolveD1MigrationPlan(
    env: Record<string, string | undefined>,
    argv: ReadonlyArray<string> = [],
    configPath: string = DEFAULT_WRANGLER_CONFIG,
): D1MigrationPlan | null {
    const branch = (env.WORKERS_CI_BRANCH ?? "").trim();

    if (argv.includes("--preview")) {
        if (branch === "main") {
            return null;
        }
        return {
            target: "preview",
            reason: branch ? `preview branch "${branch}"` : "explicit --preview",
            args: [
                "d1",
                "migrations",
                "apply",
                DEFAULT_DB_BINDING,
                "--remote",
                "--config",
                configPath,
            ],
        };
    }

    const explicitRemote =
        argv.includes("--remote") ||
        env.D1_MIGRATE_REMOTE === "1" ||
        env.D1_MIGRATE_REMOTE === "true";

    if (!explicitRemote && branch !== "main") {
        return null;
    }

    return {
        target: "production",
        reason: explicitRemote ? "explicit --remote" : `branch "${branch}"`,
        args: ["d1", "migrations", "apply", DEFAULT_DB_BINDING, "--remote", "--config", configPath],
    };
}

function readGeneratedWranglerConfig(
    configPath: string,
    cwd: string,
): { resolvedConfigPath: string; parsed: Record<string, unknown> } | null {
    const resolvedConfigPath = path.resolve(cwd, configPath);
    if (!existsSync(resolvedConfigPath)) {
        return null;
    }
    const raw: unknown = JSON.parse(readFileSync(resolvedConfigPath, "utf8"));
    if (!isObject(raw)) {
        return null;
    }
    return { resolvedConfigPath, parsed: raw as Record<string, unknown> };
}

export function resolvePreviewD1Config(
    configPath: string = DEFAULT_WRANGLER_CONFIG,
    cwd: string = process.cwd(),
): {
    name: string;
    compatibilityDate: string;
    database: Required<WranglerD1Database>;
    migrationsDir: string;
} | null {
    const loaded = readGeneratedWranglerConfig(configPath, cwd);
    if (!loaded) {
        return null;
    }
    const { resolvedConfigPath, parsed } = loaded;
    const prodDbs = Array.isArray(parsed.d1_databases)
        ? parsed.d1_databases.map(parseD1Database)
        : [];
    const prodDb = prodDbs.find((entry) => entry?.binding === DEFAULT_DB_BINDING);

    const previewsBlock = isObject(parsed.previews)
        ? (parsed.previews as Record<string, unknown>)
        : null;
    const previewDbs =
        previewsBlock && Array.isArray(previewsBlock.d1_databases)
            ? previewsBlock.d1_databases.map(parseD1Database)
            : [];
    const previewDb = previewDbs.find((entry) => entry?.binding === DEFAULT_DB_BINDING);
    if (
        !previewDb?.binding ||
        !previewDb.database_id ||
        !previewDb.database_name ||
        !previewDb.migrations_dir
    ) {
        return null;
    }

    // Refuse to run preview migrations if preview DB ever accidentally matches production DB.
    if (prodDb?.database_id && previewDb.database_id === prodDb.database_id) {
        throw new Error(
            "[d1-migrate] Refusing preview migration: previews.d1_databases shares production database_id.",
        );
    }

    const migrationsDir = path.resolve(path.dirname(resolvedConfigPath), previewDb.migrations_dir);
    if (!existsSync(migrationsDir)) {
        return null;
    }

    const name = typeof parsed.name === "string" ? parsed.name : "voicett-web";
    const compatibilityDate =
        typeof parsed.compatibility_date === "string" ? parsed.compatibility_date : "2026-12-24";

    return {
        name,
        compatibilityDate,
        database: {
            binding: previewDb.binding,
            database_id: previewDb.database_id,
            database_name: previewDb.database_name,
            migrations_dir: migrationsDir,
        },
        migrationsDir,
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

    if (plan.target === "preview") {
        const previewCfg = resolvePreviewD1Config(DEFAULT_WRANGLER_CONFIG, cwd);
        if (!previewCfg) {
            process.stdout.write(
                "[d1-migrate] No isolated preview D1 migrations directory found; skipping.\n",
            );
            return null;
        }
        const tempDir = mkdtempSync(path.join(tmpdir(), "voicett-preview-d1-"));
        const tempConfigPath = path.join(tempDir, "wrangler.preview.json");
        try {
            writeFileSync(
                tempConfigPath,
                JSON.stringify(
                    {
                        name: previewCfg.name,
                        compatibility_date: previewCfg.compatibilityDate,
                        d1_databases: [previewCfg.database],
                    },
                    null,
                    2,
                ),
            );
            process.stdout.write(
                `[d1-migrate] Applying pending D1 migrations to preview DB "${previewCfg.database.database_name}" (${plan.reason})...\n`,
            );
            const { command, args } = resolveWranglerCommand(
                [
                    "d1",
                    "migrations",
                    "apply",
                    DEFAULT_DB_BINDING,
                    "--remote",
                    "--config",
                    tempConfigPath,
                ],
                cwd,
            );
            execFileSync(command, args, {
                cwd,
                env,
                stdio: "inherit",
            });
            return plan;
        } finally {
            rmSync(tempDir, { recursive: true, force: true });
        }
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
