import defaultDatabase from "../databases/default";
import { type EnvRecord, isRecord } from "./env";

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
    first<T = Record<string, unknown>>(): Promise<T | null>;
    all<T = Record<string, unknown>>(): Promise<D1AllResult<T>>;
    run(): Promise<D1RunResult>;
}

export interface D1DatabaseLike {
    prepare(query: string): D1PreparedStatementLike;
    batch?<T = Record<string, unknown>>(
        statements: readonly D1PreparedStatementLike[],
    ): Promise<D1BatchResult<T>[]>;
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

export function isUniqueConstraintError(err: unknown): boolean {
    const message =
        err instanceof Error
            ? `${err.name}: ${err.message}`
            : typeof err === "string"
              ? err
              : String(err ?? "");
    return /unique constraint|sqlite_constraint_unique/i.test(message);
}

/**
 * Executes a list of write statements via `db.batch()` when supported by the D1 binding,
 * falling back to sequential `.run()` calls for minimal mock/test adapters.
 */
export async function executeD1WriteBatch(
    db: D1DatabaseLike,
    statements: readonly D1PreparedStatementLike[],
): Promise<void> {
    if (statements.length === 0) {
        return;
    }
    if (typeof db.batch === "function") {
        await db.batch(statements);
        return;
    }
    for (const stmt of statements) {
        await stmt.run();
    }
}

/**
 * Executes a list of query statements via `db.batch()` when supported, or `Promise.all(stmt.all())`
 * otherwise, returning normalized row arrays in statement order.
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
