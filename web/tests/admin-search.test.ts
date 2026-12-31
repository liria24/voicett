import { DatabaseSync } from "node:sqlite";

import { installSearch } from "vite-hub/search/runtime";
import { afterEach, describe, expect, test, vi } from "vitest";

import {
    changelogCache,
    feedbackIssues,
    securityIncidents,
    securityKnownOrigins,
    sourceControlCache,
} from "../server/databases/default";
import eventsIndex from "../server/search/events";
import incidentsIndex from "../server/search/incidents";
import {
    resetLazyRebuildCooldownForTest,
    searchAdminConsoleD1,
    syncSecurityIncidentSearchRow,
} from "../server/utils/admin-search";
import { resolveAppDatabase } from "../server/utils/d1";
import { recordSecurityEvent } from "../server/utils/security/incidents";
import type { SourceControlSnapshot } from "../shared/types/source-control";
import { createSqliteD1, loadBaselineMigrationStatements } from "./helpers/sqlite-d1";

function setupTestD1(options?: { withFtsTables?: boolean }) {
    const sqlite = new DatabaseSync(":memory:");
    for (const stmt of loadBaselineMigrationStatements()) {
        sqlite.exec(stmt);
    }
    if (options?.withFtsTables === false) {
        sqlite.exec(
            "DROP TABLE IF EXISTS vitehub_search; DROP TABLE IF EXISTS vitehub_search_rows;",
        );
    }
    const d1 = createSqliteD1(sqlite);
    const db = resolveAppDatabase({ DB: d1 });
    if (!db) {
        throw new Error("failed to initialize test Drizzle DB");
    }
    return { sqlite, d1, db };
}

describe("searchAdminConsoleD1 (@vite-hub/search FTS5 + Sleep-Safe D1 caches)", () => {
    afterEach(() => {
        vi.restoreAllMocks();
        resetLazyRebuildCooldownForTest();
    });

    test("searches security incidents, auto-synced events, real SourceControlSnapshot, and canonical IDs with zero outbound fetches", async () => {
        const { sqlite, d1, db } = setupTestD1({ withFtsTables: true });
        try {
            installSearch({
                indexes: {
                    incidents: incidentsIndex,
                    events: eventsIndex,
                },
                useDatabase: () => db,
            });

            const now = 1_767_100_000;
            const [inc] = await db
                .insert(securityIncidents)
                .values({
                    fingerprint: "auth:burst:198.51.100.42",
                    category: "unauthorized_access",
                    severity: "critical",
                    status: "open",
                    title: "Burst unauthenticated requests on /api/admin/overview",
                    description: "48 failed bearer checks from 198.51.100.42",
                    occurrenceCount: 48,
                    firstSeenAt: now,
                    lastSeenAt: now,
                })
                .returning();
            await syncSecurityIncidentSearchRow(db, inc!);

            // Write security_events via recordSecurityEvent (must auto-sync FTS5 without manual rebuild).
            const recorded = await recordSecurityEvent(
                { DB: d1 },
                {
                    occurredAtSec: now,
                    source: "admin_api",
                    eventType: "prompt_injection_flagged",
                    severity: "high",
                    path: "/api/admin/feedback",
                    summary: "Prompt injection heuristic flagged on submission #107",
                },
            );
            expect(recorded).toBe(true);

            await db.insert(securityKnownOrigins).values({
                kind: "ip",
                value: "198.51.100.42",
                label: "Edge probe origin",
                firstSeenAt: now,
                lastSeenAt: now,
                seenCount: 48,
                trusted: 0,
            });
            await db.insert(feedbackIssues).values({
                feedbackId: 106,
                repo: "liria24/voicett",
                issueNumber: 96,
                issueTitle: "Add short style preview descriptions for /voice speakers",
                issueUrl: "https://github.com/liria24/voicett/issues/96",
                createdAt: now,
            });
            await db.insert(changelogCache).values({
                cacheKey: "public:v1",
                payloadJson: JSON.stringify({
                    checked_at: "2026-12-30T10:00:00Z",
                    stale: false,
                    items: [
                        {
                            id: 23,
                            slug: "v0-19-2",
                            version: "v0.19.2",
                            categories: ["feature"],
                            title_ja: "Voice Handoff と Live 連携の改善",
                            body_ja: "配信コメント読み上げ向け API を強化しました。",
                            title_en: "Voice Handoff and Live TTS improvements",
                            body_en: "Improved zero-drop handoff and Live TTS stream.",
                            published_at: "2026-12-28T21:10:00Z",
                        },
                    ],
                }),
                fetchedAt: now,
                expiresAt: now + 3600,
            });
            const scSnapshot: Partial<SourceControlSnapshot> = {
                pull_requests: [
                    {
                        repo: "liria24/voicett",
                        kind: "pull_request",
                        number: 100,
                        title: "Privacy pseudonymization and blind ban moderation",
                        state: "open",
                        is_draft: false,
                        author: { login: "liry24", name: "Liria" },
                        labels: [],
                        reviewers: [],
                        is_dependency_pr: false,
                    },
                ],
                issues: [],
                security_alerts: [
                    {
                        repo: "liria24/voicett",
                        id: "dep-42",
                        advisory_ids: ["GHSA-9999-aaaa-bbbb", "CVE-2026-4242"],
                        source: "github_dependabot",
                        kind: "dependency",
                        severity: "medium",
                        state: "open",
                        title: "Regular expression backtracking advisory",
                        package_name: "mdast-util-from-markdown",
                    },
                ],
            };
            await db.insert(sourceControlCache).values({
                cacheKey: "sc:open",
                payloadJson: JSON.stringify(scSnapshot),
                fetchedAt: now,
                expiresAt: now + 3600,
            });

            const fetchSpy = vi.spyOn(globalThis, "fetch");

            const ftsRes = await searchAdminConsoleD1(
                { DB: d1 },
                { query: "unauthenticated", scope: "security" },
            );
            expect(ftsRes.engine).toBe("fts5");
            expect(ftsRes.items.some((item) => item.id === `incident:${inc!.id}`)).toBe(true);
            const matchedInc = ftsRes.items.find((item) => item.id === `incident:${inc!.id}`);
            expect(matchedInc?.snippetParts?.some((part) => part.match)).toBe(true);

            // recordSecurityEvent automatically populates FTS5 for events.
            const evRes = await searchAdminConsoleD1(
                { DB: d1 },
                { query: "injection", scope: "security" },
            );
            expect(evRes.engine).toBe("fts5");
            expect(evRes.items.some((item) => item.kind === "Event")).toBe(true);

            const clRes = await searchAdminConsoleD1(
                { DB: d1 },
                { query: "Live TTS", scope: "changelog" },
            );
            expect(clRes.items).toHaveLength(1);
            expect(clRes.items[0]?.to).toBe("/admin/changelog/23");

            // Search Source Control by author login (`author.login`) and canonical PR key.
            const scAuthorRes = await searchAdminConsoleD1(
                { DB: d1 },
                { query: "liry24", scope: "source" },
            );
            expect(scAuthorRes.items).toEqual([
                expect.objectContaining({
                    id: "pr:liria24/voicett:100",
                    kind: "PR #100",
                    subtitle: "liria24/voicett · liry24",
                }),
            ]);

            // Search Source Control security alert by advisory_ids and canonical alert:<repo>:<id> key.
            const scAdvisoryRes = await searchAdminConsoleD1(
                { DB: d1 },
                { query: "GHSA-9999-aaaa-bbbb", scope: "source" },
            );
            expect(scAdvisoryRes.items).toEqual([
                expect.objectContaining({
                    id: "alert:liria24/voicett:dep-42",
                    kind: "Advisory",
                    title: "Regular expression backtracking advisory",
                }),
            ]);

            // Canonical feedback:<id> key matches AdminCommandPalette client cache dedup.
            const fbRes = await searchAdminConsoleD1(
                { DB: d1 },
                { query: "106", scope: "feedback" },
            );
            expect(fbRes.items).toEqual([
                expect.objectContaining({
                    id: "feedback:106",
                    to: "/admin/feedback?selected=106",
                }),
            ]);

            // Infix LIKE fallback on an already-populated FTS5 index must not rewrite/amplify FTS rows.
            const pendingTasks: Promise<unknown>[] = [];
            const infixRes = await searchAdminConsoleD1(
                { DB: d1 },
                {
                    query: "authenticat",
                    scope: "security",
                    waitUntil: (p) => pendingTasks.push(p),
                },
            );
            expect(infixRes.engine).toBe("fallback");
            expect(infixRes.items.some((item) => item.id === `incident:${inc!.id}`)).toBe(true);
            await Promise.all(pendingTasks);
            const rowStats = sqlite
                .prepare(
                    "SELECT COUNT(*) AS cnt, MAX(seen) AS max_seen FROM vitehub_search_rows WHERE idx = 'incidents'",
                )
                .get() as { cnt: number; max_seen: number };
            expect(rowStats.cnt).toBe(1);
            expect(rowStats.max_seen).toBe(0);

            // Strictly Sleep-Safe: search never issues any outbound fetch to Go / Railway / GitHub.
            expect(fetchSpy).not.toHaveBeenCalled();
        } finally {
            sqlite.close();
        }
    });

    test(
        String.raw`escapes SQLite LIKE wildcards (_, %, \) literally in fallback queries`,
        async () => {
            const { sqlite, d1, db } = setupTestD1({ withFtsTables: false });
            try {
                const now = 1_767_100_000;
                await db.insert(securityIncidents).values([
                    {
                        fingerprint: "cat:underscore",
                        category: "unauthorized_access",
                        severity: "high",
                        status: "open",
                        title: "Literal foo_bar and 100% spike",
                        description: "Exact underscore and percent test",
                        occurrenceCount: 1,
                        firstSeenAt: now,
                        lastSeenAt: now,
                    },
                    {
                        fingerprint: "cat:wildcard-trap",
                        category: "other",
                        severity: "low",
                        status: "open",
                        title: "Decoy fooXbar and 1000 spike",
                        description: "Should not match escaped wildcards",
                        occurrenceCount: 1,
                        firstSeenAt: now,
                        lastSeenAt: now,
                    },
                ]);

                const snakeRes = await searchAdminConsoleD1(
                    { DB: d1 },
                    { query: "unauthorized_access", scope: "security" },
                );
                expect(snakeRes.engine).toBe("fallback");
                expect(snakeRes.items).toHaveLength(1);
                expect(snakeRes.items[0]?.title).toContain("foo_bar");

                const underscoreRes = await searchAdminConsoleD1(
                    { DB: d1 },
                    { query: "foo_bar", scope: "security" },
                );
                expect(underscoreRes.items).toHaveLength(1);
                expect(underscoreRes.items[0]?.title).toContain("foo_bar");

                const percentRes = await searchAdminConsoleD1(
                    { DB: d1 },
                    { query: "100%", scope: "security" },
                );
                expect(percentRes.items).toHaveLength(1);
                expect(percentRes.items[0]?.title).toContain("100%");
            } finally {
                sqlite.close();
            }
        },
    );
});
