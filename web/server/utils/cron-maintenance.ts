import type { D1DatabaseLike, D1PreparedStatementLike } from "./d1";
import type { RunUptimeCronResult } from "./uptime/cron";

const RATE_LIMIT_RETENTION_MS = 24 * 60 * 60 * 1000;
export const CRON_WARMUP_BUDGET_MS = 18_000;
export const CRON_SOURCE_CONTROL_WARMUP_MINUTE_MOD = 3; // :03, :13, :23, :33, :43, :53
export const CRON_PACKAGE_AUDIT_WARMUP_MINUTE = 7; // 00:07, 06:07, 12:07, 18:07 UTC

export interface CronWarmupPlan {
    runSourceControlWarmup: boolean;
    runPackageAuditWarmup: boolean;
    skippedReason?: "bot_down" | "budget_exceeded";
}

/**
 * Schedules heavy Source Control (10m) and Package Audit (6h) warmups staggered off `:00` / `:05`
 * so `00:00 UTC` daily pruning and 5m Go polls never collide, and skips non-essential warmups
 * when the bot probe failed or consumed a large share of the 60s Cron tick budget.
 */
export function planScheduledCronWarmups(params: {
    scheduledTimeMs: number;
    elapsedMs: number;
    uptimeResult?: RunUptimeCronResult;
    warmupBudgetMs?: number;
}): CronWarmupPlan {
    if (params.uptimeResult?.status === "down") {
        return {
            runSourceControlWarmup: false,
            runPackageAuditWarmup: false,
            skippedReason: "bot_down",
        };
    }
    const budgetMs = params.warmupBudgetMs ?? CRON_WARMUP_BUDGET_MS;
    if (params.elapsedMs >= budgetMs) {
        return {
            runSourceControlWarmup: false,
            runPackageAuditWarmup: false,
            skippedReason: "budget_exceeded",
        };
    }

    const scheduledDate = new Date(params.scheduledTimeMs);
    const minute = scheduledDate.getUTCMinutes();
    const hour = scheduledDate.getUTCHours();

    return {
        runSourceControlWarmup: minute % 10 === CRON_SOURCE_CONTROL_WARMUP_MINUTE_MOD,
        runPackageAuditWarmup: hour % 6 === 0 && minute === CRON_PACKAGE_AUDIT_WARMUP_MINUTE,
    };
}

/**
 * Prunes expired Better Auth / OAuth / rate_limit rows (epoch milliseconds) using the
 * expiry indexes so D1 storage stays bounded without full-table scans.
 * Targets tables owned by `@vite-hub/auth` directly via the raw D1 binding.
 */
export async function pruneExpiredAuthRows(db: D1DatabaseLike, nowMs = Date.now()): Promise<void> {
    const rateLimitCutoff = nowMs - RATE_LIMIT_RETENTION_MS;
    const statements: D1PreparedStatementLike[] = [
        db.prepare(`DELETE FROM session WHERE expires_at < ?`).bind(nowMs),
        db.prepare(`DELETE FROM verification WHERE expires_at < ?`).bind(nowMs),
        db
            .prepare(
                `DELETE FROM oauth_access_token WHERE expires_at IS NOT NULL AND expires_at < ?`,
            )
            .bind(nowMs),
        db
            .prepare(
                `DELETE FROM oauth_refresh_token WHERE expires_at IS NOT NULL AND expires_at < ?`,
            )
            .bind(nowMs),
        db.prepare(`DELETE FROM oauth_client_assertion WHERE expires_at < ?`).bind(nowMs),
        db.prepare(`DELETE FROM rate_limit WHERE last_request < ?`).bind(rateLimitCutoff),
    ];

    if (typeof db.batch === "function") {
        try {
            await db.batch(statements);
            return;
        } catch {
            // Fall back to best-effort per-table deletes if any table is absent in local/test DBs.
        }
    }

    for (const stmt of statements) {
        try {
            await stmt.run();
        } catch {
            // Ignore missing-table errors gracefully.
        }
    }
}
