import type { Database } from "bun:sqlite";

import type {
    D1AllResult,
    D1BatchResult,
    D1DatabaseLike,
    D1PreparedStatementLike,
    D1RunResult,
} from "../../server/utils/d1";

type SqlParam = string | number | bigint | boolean | Uint8Array | null;

function toSqlParams(values: unknown[]): SqlParam[] {
    return values.map((v) => {
        if (
            v === null ||
            typeof v === "string" ||
            typeof v === "number" ||
            typeof v === "bigint" ||
            typeof v === "boolean" ||
            v instanceof Uint8Array
        ) {
            return v;
        }
        return null;
    });
}

function returnsRows(query: string): boolean {
    const trimmed = query.trimStart().toUpperCase();
    return (
        trimmed.startsWith("SELECT") || trimmed.startsWith("WITH") || /\bRETURNING\b/i.test(query)
    );
}

export interface SqliteTestD1 extends D1DatabaseLike {
    batchCalls: number;
    prepareCalls: number;
    batch<T = Record<string, unknown>>(
        statements: readonly D1PreparedStatementLike[],
    ): Promise<D1BatchResult<T>[]>;
}

/**
 * Wraps a `bun:sqlite` `Database` with a Cloudflare D1-compatible binding implementing
 * `prepare`, `bind`, `first`, `all`, `raw`, `run`, and `batch` for `drizzle-orm/d1` tests.
 */
export function createSqliteD1(sqlite: Database): SqliteTestD1 {
    const stmtMeta = new WeakMap<D1PreparedStatementLike, { query: string; bound: SqlParam[] }>();

    const makeStmt = (query: string, bound: SqlParam[]): D1PreparedStatementLike => {
        const stmt: D1PreparedStatementLike = {
            bind(...values: unknown[]) {
                return makeStmt(query, toSqlParams(values));
            },
            async first<T = Record<string, unknown>>(column?: string): Promise<T | null> {
                const row = sqlite.query(query).get(...bound) as
                    | Record<string, unknown>
                    | null
                    | undefined;
                if (!row) {
                    return null;
                }
                if (column !== undefined) {
                    return (column in row ? row[column] : null) as T | null;
                }
                return row as T;
            },
            async all<T = Record<string, unknown>>(): Promise<D1AllResult<T>> {
                const results = sqlite.query(query).all(...bound) as T[];
                return { results };
            },
            async raw<T = unknown[]>(): Promise<T[]> {
                return sqlite.query(query).values(...bound) as T[];
            },
            async run(): Promise<D1RunResult> {
                const res = sqlite.query(query).run(...bound);
                return {
                    success: true,
                    meta: { changes: Number(res.changes ?? 0) },
                };
            },
        };
        stmtMeta.set(stmt, { query, bound });
        return stmt;
    };

    const adapter: SqliteTestD1 = {
        batchCalls: 0,
        prepareCalls: 0,
        prepare(query: string) {
            adapter.prepareCalls += 1;
            return makeStmt(query, []);
        },
        async batch<T = Record<string, unknown>>(statements: readonly D1PreparedStatementLike[]) {
            adapter.batchCalls += 1;
            const out: D1BatchResult<T>[] = [];
            for (const stmt of statements) {
                const meta = stmtMeta.get(stmt);
                if (!meta) {
                    throw new Error("unknown statement passed to batch");
                }
                if (returnsRows(meta.query)) {
                    const results = sqlite.query(meta.query).all(...meta.bound) as T[];
                    out.push({ results, success: true, meta: { changes: 0 } });
                } else {
                    const res = sqlite.query(meta.query).run(...meta.bound);
                    out.push({
                        results: [],
                        success: true,
                        meta: { changes: Number(res.changes ?? 0) },
                    });
                }
            }
            return out;
        },
    };

    return adapter;
}

/**
 * Executes a Drizzle SQL migration file (splitting on `--> statement-breakpoint`) against `sqlite`.
 */
export function execDrizzleMigrationSql(sqlite: Database, ...sqlTexts: readonly string[]): void {
    for (const sqlText of sqlTexts) {
        for (const stmt of sqlText.split("--> statement-breakpoint")) {
            const trimmed = stmt.trim();
            if (trimmed.length > 0) {
                sqlite.exec(trimmed);
            }
        }
    }
}
