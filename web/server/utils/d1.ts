import type { BatchItem, BatchResponse } from "drizzle-orm/batch";
import { drizzle } from "drizzle-orm/d1";
import type { AnyD1Database } from "drizzle-orm/d1";
import type { SQLiteAsyncDatabase } from "drizzle-orm/sqlite-core";
import { useDatabase } from "vite-hub/database";
import { useDatabaseBinding } from "vite-hub/database/cloudflare";

import defaultDatabase from "../databases/default";
import { isRecord } from "./env";
import type { EnvRecord } from "./env";

function readDefaultDatabaseId(config: unknown): string {
    if (isRecord(config) && typeof config.databaseId === "string" && config.databaseId.length > 0) {
        return config.databaseId;
    }
    return "";
}

/**
 * Single source of truth for the default Cloudflare D1 database UUID derived from
 * `server/databases/default.ts` so ViteHub keeps a static literal while analytics queries reuse it.
 */
export const DEFAULT_D1_DATABASE_ID = readDefaultDatabaseId(defaultDatabase.cloudflare);

export interface D1RunMeta {
    changes?: number;
}

export interface D1RunResult {
    success?: boolean;
    meta?: D1RunMeta;
}

export interface D1AllResult<T> {
    results?: T[];
}

export interface D1BatchResult<T = Record<string, unknown>> {
    results?: T[];
    success?: boolean;
    meta?: D1RunMeta;
}

export interface D1PreparedStatementLike {
    bind(...values: unknown[]): D1PreparedStatementLike;
    first<T = Record<string, unknown>>(column?: string): Promise<T | null>;
    all<T = Record<string, unknown>>(): Promise<D1AllResult<T>>;
    raw?<T = unknown[]>(): Promise<T[]>;
    run(): Promise<D1RunResult>;
}

export interface D1DatabaseLike {
    prepare(query: string): D1PreparedStatementLike;
    batch?<T = Record<string, unknown>>(
        statements: readonly D1PreparedStatementLike[],
    ): Promise<D1BatchResult<T>[]>;
}

/**
 * Common Drizzle SQLite/D1 async database contract satisfied by both ViteHub's native
 * `useDatabase().db` runtime and `drizzle-orm/d1` wrappers around test/injected D1 bindings.
 */
export type VoicettDatabase = Pick<
    SQLiteAsyncDatabase<"async", unknown>,
    "select" | "selectDistinct" | "insert" | "update" | "delete" | "$count" | "$with" | "with"
> & {
    batch<U extends BatchItem<"sqlite">, T extends Readonly<[U, ...U[]]>>(
        queries: T,
    ): Promise<BatchResponse<T>>;
};

export type VoicettDatabaseInput = VoicettDatabase | D1DatabaseLike;

const drizzleByD1 = new WeakMap<D1DatabaseLike, VoicettDatabase>();

function isDrizzleDatabase(value: unknown): value is VoicettDatabase {
    return (
        isRecord(value) &&
        typeof value.select === "function" &&
        typeof value.insert === "function" &&
        typeof value.batch === "function"
    );
}

/**
 * Wraps a raw D1 binding in a memoized Drizzle ORM instance.
 * Callers passing custom mocks must provide full D1 statement methods (`raw` and `batch`)
 * expected by `drizzle-orm/d1`.
 */
export function wrapD1AsDrizzle(d1: D1DatabaseLike): VoicettDatabase {
    const cached = drizzleByD1.get(d1);
    if (cached) {
        return cached;
    }
    const instance = drizzle(d1 as unknown as AnyD1Database) as unknown as VoicettDatabase;
    drizzleByD1.set(d1, instance);
    return instance;
}

export function toAppDatabase(db: VoicettDatabaseInput): VoicettDatabase {
    if (isDrizzleDatabase(db)) {
        return db;
    }
    return wrapD1AsDrizzle(db);
}

export function readD1Database(env: EnvRecord): D1DatabaseLike | null {
    const candidate = env.DB;
    if (!isRecord(candidate)) {
        return null;
    }
    if (typeof candidate.prepare !== "function") {
        return null;
    }
    return candidate as unknown as D1DatabaseLike;
}

function tryResolveViteHubDatabase(): VoicettDatabase | null {
    try {
        const entry = useDatabase();
        // Touch `$client` so an unconfigured Cloudflare deployment without a DB binding
        // fails fast here and degrades cleanly to `null`.
        Reflect.get(entry.db, "$client");
        return entry.db;
    } catch {
        return null;
    }
}

/**
 * Resolves the application Drizzle database:
 * - Uses a cached `drizzle-orm/d1` wrapper when tests inject an explicit mock/SQLite `env.DB`
 *   (without touching ViteHub's registry or local libSQL).
 * - Uses ViteHub's native `useDatabase().db` in Cloudflare Workers (HTTP + Cron) and local dev.
 * - Returns `null` cleanly when no database binding is configured so callers degrade gracefully.
 */
export function resolveAppDatabase(env?: EnvRecord): VoicettDatabase | null {
    const explicit = env ? readD1Database(env) : null;
    if (explicit) {
        return wrapD1AsDrizzle(explicit);
    }
    return tryResolveViteHubDatabase();
}

/**
 * Resolves the raw Cloudflare D1 binding (`prepare` / `batch`) for queries targeting tables
 * managed outside `server/databases/default.ts` (specifically `@vite-hub/auth` tables such as
 * `session`, `verification`, `oauth_*`, and `rate_limit`).
 */
export function resolveRawD1Binding(env?: EnvRecord): D1DatabaseLike | null {
    const explicit = env ? readD1Database(env) : null;
    if (explicit) {
        return explicit;
    }
    try {
        return useDatabaseBinding("default");
    } catch {
        return null;
    }
}

/**
 * Reads the affected row count from a Drizzle write result across Cloudflare D1 (`meta.changes`)
 * and local libSQL (`rowsAffected`), returning `null` if the driver/mock did not report a count.
 */
export function readAffectedRowsOrNull(result: unknown): number | null {
    if (!isRecord(result)) {
        return null;
    }
    if (typeof result.rowsAffected === "number" && Number.isFinite(result.rowsAffected)) {
        return result.rowsAffected;
    }
    if (
        isRecord(result.meta) &&
        typeof result.meta.changes === "number" &&
        Number.isFinite(result.meta.changes)
    ) {
        return result.meta.changes;
    }
    return null;
}

export function readAffectedRows(result: unknown): number {
    return readAffectedRowsOrNull(result) ?? 0;
}

/**
 * Executes a dynamic-length list of Drizzle SQLite statements in a single `db.batch()` round-trip.
 */
export async function executeDrizzleBatch<T extends BatchItem<"sqlite">>(
    db: VoicettDatabase,
    statements: readonly T[],
): Promise<unknown[]> {
    const [first, ...rest] = statements;
    if (!first) {
        return [];
    }
    return db.batch([first, ...rest]);
}

export function isUniqueConstraintError(err: unknown): boolean {
    let current: unknown = err;
    for (let depth = 0; depth < 5 && current !== null && current !== undefined; depth++) {
        const message =
            current instanceof Error
                ? `${current.name}: ${current.message}`
                : typeof current === "string"
                  ? current
                  : isRecord(current) && typeof current.message === "string"
                    ? current.message
                    : String(current);
        if (/unique constraint|sqlite_constraint_unique/i.test(message)) {
            return true;
        }
        if (current instanceof Error && "cause" in current) {
            current = (current as Error & { cause?: unknown }).cause;
        } else if (isRecord(current) && "cause" in current) {
            current = current.cause;
        } else {
            break;
        }
    }
    return false;
}

/**
 * Executes a list of raw D1 query statements via `db.batch()` when supported, or
 * `Promise.all(stmt.all())` otherwise, returning normalized row arrays in statement order.
 */
export async function executeD1QueryBatch(
    db: D1DatabaseLike,
    statements: readonly D1PreparedStatementLike[],
): Promise<Array<unknown[]>> {
    if (statements.length === 0) {
        return [];
    }
    if (typeof db.batch === "function") {
        const batchRes = await db.batch(statements);
        return batchRes.map((r) => r?.results ?? []);
    }
    const allRes = await Promise.all(statements.map((s) => s.all()));
    return allRes.map((r) => r.results ?? []);
}
