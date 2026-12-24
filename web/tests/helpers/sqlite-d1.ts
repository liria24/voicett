import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { DatabaseSync } from "node:sqlite";
import type { SQLInputValue } from "node:sqlite";

import type {
    D1AllResult,
    D1BatchResult,
    D1DatabaseLike,
    D1PreparedStatementLike,
    D1RunResult,
} from "../../server/utils/d1";

const MIGRATIONS_DIR = resolve(import.meta.dirname, "../../server/databases/default/migrations");

function toSqlParams(values: unknown[]): SQLInputValue[] {
    return values.map((v) => {
        if (
            v === null ||
            typeof v === "string" ||
            typeof v === "number" ||
            typeof v === "bigint" ||
            v instanceof Uint8Array
        ) {
            return v;
        }
        if (typeof v === "boolean") {
            return v ? 1 : 0;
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
 * Loads all real D1 migration SQL statements from `server/databases/default/migrations` in the
 * exact numeric order ViteHub/Wrangler applies them (`d1-migrations.json` Drizzle folders merged
 * with top-level numbered `.sql` files).
 */
export function loadBaselineMigrationStatements(migrationsDir = MIGRATIONS_DIR): string[] {
    const manifestPath = join(migrationsDir, "d1-migrations.json");
    const folderToOrderedName: Record<string, string> = existsSync(manifestPath)
        ? (JSON.parse(readFileSync(manifestPath, "utf8")) as Record<string, string>)
        : {};

    const orderedFiles: Array<{ orderKey: string; filePath: string }> = [];

    for (const entry of readdirSync(migrationsDir, { withFileTypes: true })) {
        if (entry.isDirectory()) {
            const sqlPath = join(migrationsDir, entry.name, "migration.sql");
            if (existsSync(sqlPath)) {
                const orderKey = folderToOrderedName[entry.name] ?? entry.name;
                orderedFiles.push({ orderKey, filePath: sqlPath });
            }
        } else if (entry.isFile() && entry.name.endsWith(".sql")) {
            orderedFiles.push({ orderKey: entry.name, filePath: join(migrationsDir, entry.name) });
        }
    }

    orderedFiles.sort((a, b) => a.orderKey.localeCompare(b.orderKey));

    const statements: string[] = [];
    for (const { filePath } of orderedFiles) {
        const raw = readFileSync(filePath, "utf8");
        for (const chunk of raw.split("--> statement-breakpoint")) {
            const trimmed = chunk.trim();
            if (trimmed.length > 0) {
                statements.push(trimmed);
            }
        }
    }
    return statements;
}

/**
 * Executes a Drizzle SQL migration file (splitting on `--> statement-breakpoint`) against `sqlite`.
 */
export function execDrizzleMigrationSql(
    sqlite: DatabaseSync,
    ...sqlTexts: readonly string[]
): void {
    for (const sqlText of sqlTexts) {
        for (const stmt of sqlText.split("--> statement-breakpoint")) {
            const trimmed = stmt.trim();
            if (trimmed.length > 0) {
                sqlite.exec(trimmed);
            }
        }
    }
}

/**
 * Wraps a `node:sqlite` `DatabaseSync` with a Cloudflare D1-compatible binding implementing
 * `prepare`, `bind`, `first`, `all`, `raw`, `run`, and `batch` for `drizzle-orm/d1` tests.
 */
export function createSqliteD1(sqlite: DatabaseSync): SqliteTestD1 {
    const stmtMeta = new WeakMap<
        D1PreparedStatementLike,
        { query: string; bound: SQLInputValue[] }
    >();

    const makeStmt = (query: string, bound: SQLInputValue[]): D1PreparedStatementLike => {
        const stmt: D1PreparedStatementLike = {
            bind(...values: unknown[]) {
                return makeStmt(query, toSqlParams(values));
            },
            async first<T = Record<string, unknown>>(column?: string): Promise<T | null> {
                const row = sqlite.prepare(query).get(...bound) as
                    | Record<string, unknown>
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
                const results = sqlite.prepare(query).all(...bound) as T[];
                return { results };
            },
            async raw<T = unknown[]>(): Promise<T[]> {
                const prepared = sqlite.prepare(query);
                prepared.setReturnArrays(true);
                return prepared.all(...bound) as unknown as T[];
            },
            async run(): Promise<D1RunResult> {
                const res = sqlite.prepare(query).run(...bound);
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
                    const results = sqlite.prepare(meta.query).all(...meta.bound) as T[];
                    out.push({ results, success: true, meta: { changes: 0 } });
                } else {
                    const res = sqlite.prepare(meta.query).run(...meta.bound);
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
 * Opens an in-memory SQLite database initialized with every real D1 migration and wrapped
 * with the D1-compatible test adapter.
 */
export function openMigratedTestD1(): { sqlite: DatabaseSync; db: SqliteTestD1 } {
    const sqlite = new DatabaseSync(":memory:");
    for (const statement of loadBaselineMigrationStatements()) {
        sqlite.exec(statement);
    }
    return { sqlite, db: createSqliteD1(sqlite) };
}
