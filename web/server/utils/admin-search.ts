import { desc, eq, or, sql } from "drizzle-orm";
import type { AnyColumn } from "drizzle-orm";
import { integer, sqliteTable, text } from "drizzle-orm/sqlite-core";
import { snippetParts, useSearch } from "vite-hub/search";
import { rebuildSearch } from "vite-hub/search/runtime";

import type {
    AdminSearchResponse,
    AdminSearchResultItem,
    AdminSearchScope,
} from "../../shared/types/search";
import {
    changelogCache,
    feedbackIssues,
    securityEvents,
    securityIncidents,
    securityKnownOrigins,
    sourceControlCache,
} from "../databases/default";
import { resolveAppDatabase } from "./d1";
import type { VoicettDatabase } from "./d1";
import { isRecord } from "./env";
import type { EnvRecord } from "./env";

const VALID_SCOPES = new Set<AdminSearchScope>([
    "all",
    "pages",
    "security",
    "feedback",
    "changelog",
    "source",
    "infra",
    "settings",
]);

const MAX_QUERY_LEN = 120;
const DEFAULT_LIMIT = 24;
const MAX_LIMIT = 40;
const LAZY_REBUILD_COOLDOWN_MS = 15 * 60_000;

const vitehubSearchRows = sqliteTable("vitehub_search_rows", {
    row: integer("row").primaryKey(),
    idx: text("idx").notNull(),
});

const lazyRebuildCooldownUntil = new Map<"incidents" | "events", number>();

export function resetLazyRebuildCooldownForTest(): void {
    lazyRebuildCooldownUntil.clear();
}

export function normalizeAdminSearchScope(raw: string | null | undefined): AdminSearchScope {
    const trimmed = (raw ?? "").trim().toLowerCase() as AdminSearchScope;
    return VALID_SCOPES.has(trimmed) ? trimmed : "all";
}

function escapeLikePattern(term: string): string {
    return `%${term.replaceAll(/[\\%_]/g, String.raw`\$&`)}%`;
}

function likeEscaped(column: AnyColumn, pattern: string) {
    return sql`${column} LIKE ${pattern} ESCAPE '\\'`;
}

function severityTone(severity: string): "neutral" | "warn" | "error" {
    if (severity === "critical" || severity === "high") {
        return "error";
    }
    if (severity === "medium") {
        return "warn";
    }
    return "neutral";
}

function extractString(obj: Record<string, unknown>, key: string): string {
    const value = obj[key];
    return typeof value === "string" ? value.trim() : "";
}

function extractAuthorLogin(obj: Record<string, unknown>): string {
    if (isRecord(obj.author)) {
        return extractString(obj.author, "login") || extractString(obj.author, "name");
    }
    return extractString(obj, "author");
}

function extractNumber(obj: Record<string, unknown>, key: string): number | null {
    const value = obj[key];
    return typeof value === "number" && Number.isFinite(value) ? value : null;
}

function matchesSubstring(haystack: string, needleLower: string): boolean {
    return haystack.toLowerCase().includes(needleLower);
}

export interface SecurityEventSearchRow {
    id: number;
    summary: string;
    source: string;
    eventType: string;
    path?: string | null;
}

/**
 * Keeps the `@vite-hub/search` FTS5 index synchronized when a `security_incidents` row is created
 * or updated. Safely no-ops when the search runtime is not installed (e.g. isolated unit tests).
 */
export async function syncSecurityIncidentSearchRow(
    db: VoicettDatabase,
    row: {
        id: number;
        title: string;
        description: string;
        category: string;
        fingerprint: string;
    },
): Promise<void> {
    try {
        const index = useSearch("incidents");
        const statements = index.put({
            id: String(row.id),
            title: row.title,
            description: row.description,
            category: row.category,
            fingerprint: row.fingerprint,
        });
        if (statements.length > 0) {
            await db.batch(statements as unknown as Parameters<VoicettDatabase["batch"]>[0]);
        }
    } catch {
        // Ignore when FTS5 tables are unmigrated or search runtime is not installed in tests.
    }
}

/**
 * Keeps the `@vite-hub/search` FTS5 index synchronized when one or more `security_events` rows are written.
 */
export async function syncSecurityEventSearchRows(
    db: VoicettDatabase,
    rows: readonly SecurityEventSearchRow[],
): Promise<void> {
    if (rows.length === 0) {
        return;
    }
    try {
        const index = useSearch("events");
        const statements = rows.flatMap((row) =>
            index.put({
                id: String(row.id),
                summary: row.summary,
                source: row.source,
                eventType: row.eventType,
                path: row.path ?? "",
            }),
        );
        if (statements.length > 0) {
            await db.batch(statements as unknown as Parameters<VoicettDatabase["batch"]>[0]);
        }
    } catch {
        // Ignore when FTS5 tables are unmigrated or search runtime is not installed in tests.
    }
}

/**
 * Keeps the `@vite-hub/search` FTS5 index synchronized when a single `security_events` row is written.
 */
export async function syncSecurityEventSearchRow(
    db: VoicettDatabase,
    row: SecurityEventSearchRow,
): Promise<void> {
    await syncSecurityEventSearchRows(db, [row]);
}

function scheduleLazyIndexRebuild(
    db: VoicettDatabase,
    indexName: "incidents" | "events",
    waitUntil?: (promise: Promise<unknown>) => void,
): void {
    if (!waitUntil) {
        return;
    }
    const now = Date.now();
    if (now < (lazyRebuildCooldownUntil.get(indexName) ?? 0)) {
        return;
    }
    lazyRebuildCooldownUntil.set(indexName, now + LAZY_REBUILD_COOLDOWN_MS);

    const run = async (): Promise<void> => {
        try {
            // Only rebuild when the index is actually empty (initial backfill after migration).
            // Infix LIKE fallback hits on an already-populated index must not amplify D1 writes.
            const existing = await db
                .select({ row: vitehubSearchRows.row })
                .from(vitehubSearchRows)
                .where(eq(vitehubSearchRows.idx, indexName))
                .limit(1);
            if (existing.length > 0) {
                return;
            }
            const [err] = await rebuildSearch(indexName);
            if (err) {
                return;
            }
        } catch {
            // Non-fatal: fallback LIKE search already answered this request.
        }
    };
    waitUntil(run());
}

async function searchSecurityIncidents(
    db: VoicettDatabase,
    query: string,
    limit: number,
    waitUntil?: (promise: Promise<unknown>) => void,
): Promise<{ items: AdminSearchResultItem[]; usedFts: boolean }> {
    try {
        const match = useSearch("incidents").match(query);
        const rows = await db
            .select({
                id: securityIncidents.id,
                title: securityIncidents.title,
                category: securityIncidents.category,
                severity: securityIncidents.severity,
                status: securityIncidents.status,
                score: match.score,
                snippet: match.snippet,
            })
            .from(securityIncidents)
            .innerJoin(match, eq(sql`CAST(${securityIncidents.id} AS TEXT)`, match.id))
            .orderBy(desc(match.score))
            .limit(limit);

        if (rows.length > 0) {
            return {
                usedFts: true,
                items: rows.map((row) => ({
                    id: `incident:${row.id}`,
                    scope: "security",
                    kind: `INC-${row.id}`,
                    title: row.title,
                    subtitle: `${row.category} · ${row.status}`,
                    snippetParts: row.snippet ? snippetParts(row.snippet) : undefined,
                    badge: row.severity,
                    badgeTone: severityTone(row.severity),
                    to: `/admin/security?tab=incidents&incident=${row.id}&status=${encodeURIComponent(row.status)}`,
                    score: row.score,
                })),
            };
        }
    } catch {
        // Fall through to LIKE query below when FTS5 index is unavailable or not yet built.
    }

    const pattern = escapeLikePattern(query);
    const fallbackRows = await db
        .select({
            id: securityIncidents.id,
            title: securityIncidents.title,
            category: securityIncidents.category,
            severity: securityIncidents.severity,
            status: securityIncidents.status,
        })
        .from(securityIncidents)
        .where(
            or(
                likeEscaped(securityIncidents.title, pattern),
                likeEscaped(securityIncidents.description, pattern),
                likeEscaped(securityIncidents.category, pattern),
                likeEscaped(securityIncidents.fingerprint, pattern),
            ),
        )
        .orderBy(desc(securityIncidents.lastSeenAt))
        .limit(limit);

    if (fallbackRows.length > 0) {
        scheduleLazyIndexRebuild(db, "incidents", waitUntil);
    }

    return {
        usedFts: false,
        items: fallbackRows.map((row) => ({
            id: `incident:${row.id}`,
            scope: "security",
            kind: `INC-${row.id}`,
            title: row.title,
            subtitle: `${row.category} · ${row.status}`,
            badge: row.severity,
            badgeTone: severityTone(row.severity),
            to: `/admin/security?tab=incidents&incident=${row.id}&status=${encodeURIComponent(row.status)}`,
        })),
    };
}

async function searchSecurityEvents(
    db: VoicettDatabase,
    query: string,
    limit: number,
    waitUntil?: (promise: Promise<unknown>) => void,
): Promise<{ items: AdminSearchResultItem[]; usedFts: boolean }> {
    try {
        const match = useSearch("events").match(query);
        const rows = await db
            .select({
                id: securityEvents.id,
                summary: securityEvents.summary,
                source: securityEvents.source,
                eventType: securityEvents.eventType,
                severity: securityEvents.severity,
                score: match.score,
                snippet: match.snippet,
            })
            .from(securityEvents)
            .innerJoin(match, eq(sql`CAST(${securityEvents.id} AS TEXT)`, match.id))
            .orderBy(desc(match.score))
            .limit(limit);

        if (rows.length > 0) {
            return {
                usedFts: true,
                items: rows.map((row) => ({
                    id: `sec-event:${row.id}`,
                    scope: "security",
                    kind: "Event",
                    title: row.summary,
                    subtitle: `${row.source} · ${row.eventType}`,
                    snippetParts: row.snippet ? snippetParts(row.snippet) : undefined,
                    badge: row.severity,
                    badgeTone: severityTone(row.severity),
                    to: "/admin/security?tab=events",
                    score: row.score,
                })),
            };
        }
    } catch {
        // Fall through to LIKE query.
    }

    const pattern = escapeLikePattern(query);
    const fallbackRows = await db
        .select({
            id: securityEvents.id,
            summary: securityEvents.summary,
            source: securityEvents.source,
            eventType: securityEvents.eventType,
            severity: securityEvents.severity,
        })
        .from(securityEvents)
        .where(
            or(
                likeEscaped(securityEvents.summary, pattern),
                likeEscaped(securityEvents.source, pattern),
                likeEscaped(securityEvents.eventType, pattern),
                likeEscaped(securityEvents.path, pattern),
            ),
        )
        .orderBy(desc(securityEvents.occurredAt))
        .limit(limit);

    if (fallbackRows.length > 0) {
        scheduleLazyIndexRebuild(db, "events", waitUntil);
    }

    return {
        usedFts: false,
        items: fallbackRows.map((row) => ({
            id: `sec-event:${row.id}`,
            scope: "security",
            kind: "Event",
            title: row.summary,
            subtitle: `${row.source} · ${row.eventType}`,
            badge: row.severity,
            badgeTone: severityTone(row.severity),
            to: "/admin/security?tab=events",
        })),
    };
}

async function searchKnownOrigins(
    db: VoicettDatabase,
    query: string,
    limit: number,
): Promise<AdminSearchResultItem[]> {
    const pattern = escapeLikePattern(query);
    const rows = await db
        .select({
            kind: securityKnownOrigins.kind,
            value: securityKnownOrigins.value,
            label: securityKnownOrigins.label,
            trusted: securityKnownOrigins.trusted,
        })
        .from(securityKnownOrigins)
        .where(
            or(
                likeEscaped(securityKnownOrigins.value, pattern),
                likeEscaped(securityKnownOrigins.label, pattern),
                likeEscaped(securityKnownOrigins.kind, pattern),
            ),
        )
        .orderBy(desc(securityKnownOrigins.lastSeenAt))
        .limit(limit);

    return rows.map((row) => ({
        id: `origin:${row.kind}:${row.value}`,
        scope: "security",
        kind: "Origin",
        title: row.value,
        subtitle: row.label ? `${row.kind} · ${row.label}` : row.kind,
        badge: row.trusted ? "trusted" : "observed",
        badgeTone: row.trusted ? "ok" : "neutral",
        to: "/admin/security?tab=origins",
    }));
}

async function searchFeedbackIssues(
    db: VoicettDatabase,
    query: string,
    limit: number,
): Promise<AdminSearchResultItem[]> {
    const pattern = escapeLikePattern(query);
    const numericId = Number.parseInt(query.replace(/^#/, ""), 10);
    const rows = await db
        .select({
            feedbackId: feedbackIssues.feedbackId,
            repo: feedbackIssues.repo,
            issueNumber: feedbackIssues.issueNumber,
            issueTitle: feedbackIssues.issueTitle,
        })
        .from(feedbackIssues)
        .where(
            Number.isFinite(numericId)
                ? or(
                      eq(feedbackIssues.feedbackId, numericId),
                      eq(feedbackIssues.issueNumber, numericId),
                      likeEscaped(feedbackIssues.issueTitle, pattern),
                      likeEscaped(feedbackIssues.repo, pattern),
                  )
                : or(
                      likeEscaped(feedbackIssues.issueTitle, pattern),
                      likeEscaped(feedbackIssues.repo, pattern),
                  ),
        )
        .orderBy(desc(feedbackIssues.createdAt))
        .limit(limit);

    return rows.map((row) => ({
        id: `feedback:${row.feedbackId}`,
        scope: "feedback",
        kind: `Feedback #${row.feedbackId}`,
        title: row.issueTitle,
        subtitle: `${row.repo}#${row.issueNumber}`,
        to: `/admin/feedback?selected=${row.feedbackId}`,
    }));
}

async function searchCachedChangelog(
    db: VoicettDatabase,
    query: string,
    limit: number,
): Promise<AdminSearchResultItem[]> {
    const needleLower = query.toLowerCase();
    const rows = await db
        .select({ payloadJson: changelogCache.payloadJson })
        .from(changelogCache)
        .orderBy(desc(changelogCache.fetchedAt))
        .limit(4);

    const seen = new Set<string>();
    const results: AdminSearchResultItem[] = [];
    for (const row of rows) {
        let parsed: unknown;
        try {
            parsed = JSON.parse(row.payloadJson);
        } catch {
            continue;
        }
        if (!isRecord(parsed) || !Array.isArray(parsed.items)) {
            continue;
        }
        for (const entry of parsed.items) {
            if (!isRecord(entry)) {
                continue;
            }
            const id = extractNumber(entry, "id");
            const version = extractString(entry, "version");
            const titleJa = extractString(entry, "title_ja");
            const titleEn = extractString(entry, "title_en");
            const bodyJa = extractString(entry, "body_ja");
            const bodyEn = extractString(entry, "body_en");
            const dedupeKey = id !== null ? String(id) : version;
            if (!dedupeKey || seen.has(dedupeKey)) {
                continue;
            }
            const combined = `${version} ${titleJa} ${titleEn} ${bodyJa} ${bodyEn}`;
            if (!matchesSubstring(combined, needleLower)) {
                continue;
            }
            seen.add(dedupeKey);
            results.push({
                id: `changelog:${dedupeKey}`,
                scope: "changelog",
                kind: version || "Release",
                title: titleJa || titleEn || version,
                subtitle: titleEn && titleJa ? titleEn : undefined,
                badge: "published",
                badgeTone: "ok",
                to: id !== null ? `/admin/changelog/${id}` : "/admin/changelog",
            });
            if (results.length >= limit) {
                return results;
            }
        }
    }
    return results;
}

async function searchCachedSourceControl(
    db: VoicettDatabase,
    query: string,
    limit: number,
): Promise<AdminSearchResultItem[]> {
    const needleLower = query.toLowerCase();
    const rows = await db
        .select({
            cacheKey: sourceControlCache.cacheKey,
            payloadJson: sourceControlCache.payloadJson,
        })
        .from(sourceControlCache)
        .orderBy(desc(sourceControlCache.fetchedAt))
        .limit(6);

    const seen = new Set<string>();
    const results: AdminSearchResultItem[] = [];

    for (const row of rows) {
        let parsed: unknown;
        try {
            parsed = JSON.parse(row.payloadJson);
        } catch {
            continue;
        }
        if (!isRecord(parsed)) {
            continue;
        }

        const pullRequests = Array.isArray(parsed.pull_requests) ? parsed.pull_requests : [];
        for (const pr of pullRequests) {
            if (!isRecord(pr)) {
                continue;
            }
            const num = extractNumber(pr, "number");
            const repo = extractString(pr, "repo") || extractString(pr, "repo_name");
            const title = extractString(pr, "title");
            const author = extractAuthorLogin(pr);
            const key = `pr:${repo}:${num ?? title}`;
            if (seen.has(key)) {
                continue;
            }
            if (!matchesSubstring(`${repo} #${num ?? ""} ${title} ${author}`, needleLower)) {
                continue;
            }
            seen.add(key);
            results.push({
                id: key,
                scope: "source",
                kind: num !== null ? `PR #${num}` : "PR",
                title,
                subtitle: [repo, author].filter(Boolean).join(" · ") || undefined,
                to: "/admin/source-control?tab=pull_requests",
            });
            if (results.length >= limit) {
                return results;
            }
        }

        const issues = Array.isArray(parsed.issues) ? parsed.issues : [];
        for (const issue of issues) {
            if (!isRecord(issue)) {
                continue;
            }
            const num = extractNumber(issue, "number");
            const repo = extractString(issue, "repo") || extractString(issue, "repo_name");
            const title = extractString(issue, "title");
            const author = extractAuthorLogin(issue);
            const key = `issue:${repo}:${num ?? title}`;
            if (seen.has(key)) {
                continue;
            }
            if (!matchesSubstring(`${repo} #${num ?? ""} ${title} ${author}`, needleLower)) {
                continue;
            }
            seen.add(key);
            results.push({
                id: key,
                scope: "source",
                kind: num !== null ? `Issue #${num}` : "Issue",
                title,
                subtitle: [repo, author].filter(Boolean).join(" · ") || undefined,
                to: "/admin/source-control?tab=issues",
            });
            if (results.length >= limit) {
                return results;
            }
        }

        const alerts = Array.isArray(parsed.security_alerts) ? parsed.security_alerts : [];
        for (const alert of alerts) {
            if (!isRecord(alert)) {
                continue;
            }
            const id = extractString(alert, "id");
            const title = extractString(alert, "title") || extractString(alert, "summary");
            const pkg = extractString(alert, "package_name");
            const sev = extractString(alert, "severity") || "medium";
            const repo = extractString(alert, "repo") || extractString(alert, "repo_name");
            const advisoryIds = Array.isArray(alert.advisory_ids)
                ? alert.advisory_ids.filter((v): v is string => typeof v === "string").join(" ")
                : "";
            const key = `alert:${repo}:${id || `${pkg}:${title}`}`;
            if (seen.has(key)) {
                continue;
            }
            if (
                !matchesSubstring(
                    `${repo} ${id} ${pkg} ${title} ${sev} ${advisoryIds}`,
                    needleLower,
                )
            ) {
                continue;
            }
            seen.add(key);
            results.push({
                id: key,
                scope: "source",
                kind: "Advisory",
                title: title || pkg,
                subtitle: [repo, pkg].filter(Boolean).join(" · ") || undefined,
                badge: sev,
                badgeTone: severityTone(sev),
                to: "/admin/source-control?tab=security",
            });
            if (results.length >= limit) {
                return results;
            }
        }
    }

    return results;
}

/**
 * Sleep-Safe D1-only global search for the Admin Console (`⌘K`).
 * Queries ViteHub FTS5 indexes (`security_incidents`, `security_events`) and already-cached D1
 * snapshots (`feedback_issues`, `changelog_cache`, `source_control_cache`, `security_known_origins`)
 * without ever waking Railway Core or performing external API requests.
 */
export async function searchAdminConsoleD1(
    env: EnvRecord,
    options: {
        query: string;
        scope?: AdminSearchScope;
        limit?: number;
        waitUntil?: (promise: Promise<unknown>) => void;
    },
): Promise<AdminSearchResponse> {
    const query = options.query.trim().slice(0, MAX_QUERY_LEN);
    const scope = options.scope ?? "all";
    const limit = Math.min(MAX_LIMIT, Math.max(1, options.limit ?? DEFAULT_LIMIT));

    if (!query) {
        return { query: "", scope, engine: "fts5", items: [] };
    }

    const db = resolveAppDatabase(env);
    if (!db) {
        return { query, scope, engine: "fallback", items: [] };
    }

    const wantSecurity = scope === "all" || scope === "security";
    const wantFeedback = scope === "all" || scope === "feedback";
    const wantChangelog = scope === "all" || scope === "changelog";
    const wantSource = scope === "all" || scope === "source";

    const perBucketLimit = scope === "all" ? Math.max(4, Math.ceil(limit / 3)) : limit;

    const [incidentsRes, eventsRes, originsRes, feedbackRes, changelogRes, sourceRes] =
        await Promise.all([
            wantSecurity
                ? searchSecurityIncidents(db, query, perBucketLimit, options.waitUntil)
                : Promise.resolve({ items: [], usedFts: false }),
            wantSecurity
                ? searchSecurityEvents(db, query, Math.min(6, perBucketLimit), options.waitUntil)
                : Promise.resolve({ items: [], usedFts: false }),
            wantSecurity
                ? searchKnownOrigins(db, query, Math.min(4, perBucketLimit))
                : Promise.resolve([]),
            wantFeedback ? searchFeedbackIssues(db, query, perBucketLimit) : Promise.resolve([]),
            wantChangelog ? searchCachedChangelog(db, query, perBucketLimit) : Promise.resolve([]),
            wantSource ? searchCachedSourceControl(db, query, perBucketLimit) : Promise.resolve([]),
        ]);

    const items: AdminSearchResultItem[] = [
        ...incidentsRes.items,
        ...eventsRes.items,
        ...originsRes,
        ...feedbackRes,
        ...changelogRes,
        ...sourceRes,
    ].slice(0, limit);

    return {
        query,
        scope,
        engine: incidentsRes.usedFts || eventsRes.usedFts ? "fts5" : "fallback",
        items,
    };
}
