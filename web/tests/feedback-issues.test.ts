import { describe, expect, test } from "bun:test";
import type { EnvRecord } from "../server/utils/env";
import {
    getFeedbackIssueLink,
    listFeedbackIssueLinks,
    saveFeedbackIssueLink,
} from "../server/utils/feedback-issues";
import type {
    D1AllResult,
    D1DatabaseLike,
    D1PreparedStatementLike,
    D1RunResult,
} from "../server/utils/uptime-monitor";

interface StoredRow {
    feedback_id: number;
    repo: string;
    issue_number: number;
    issue_url: string;
    issue_title: string;
    created_at: number;
}

function createInMemoryFeedbackD1(): D1DatabaseLike {
    const rows = new Map<number, StoredRow>();

    return {
        prepare(query: string): D1PreparedStatementLike {
            let bound: unknown[] = [];
            const stmt: D1PreparedStatementLike = {
                bind(...values: unknown[]) {
                    bound = values;
                    return stmt;
                },
                async first<T = Record<string, unknown>>(): Promise<T | null> {
                    if (query.includes("WHERE feedback_id = ?")) {
                        const id = Number(bound[0]);
                        const found = rows.get(id);
                        return (found as unknown as T) ?? null;
                    }
                    return null;
                },
                async all<T = Record<string, unknown>>(): Promise<D1AllResult<T>> {
                    if (query.includes("WHERE feedback_id IN")) {
                        const out: StoredRow[] = [];
                        for (const val of bound) {
                            const found = rows.get(Number(val));
                            if (found) {
                                out.push(found);
                            }
                        }
                        return { results: out as unknown as T[] };
                    }
                    return { results: [] };
                },
                async run(): Promise<D1RunResult> {
                    if (query.includes("INSERT OR IGNORE INTO feedback_issues")) {
                        const id = Number(bound[0]);
                        if (!rows.has(id)) {
                            rows.set(id, {
                                feedback_id: id,
                                repo: String(bound[1]),
                                issue_number: Number(bound[2]),
                                issue_url: String(bound[3]),
                                issue_title: String(bound[4]),
                                created_at: Number(bound[5]),
                            });
                            return { success: true, meta: { changes: 1 } };
                        }
                        return { success: true, meta: { changes: 0 } };
                    }
                    return { success: true, meta: { changes: 0 } };
                },
            };
            return stmt;
        },
    };
}

describe("Feedback-to-GitHub-Issue D1 links", () => {
    test("saves, looks up, batch-lists, and preserves existing link on duplicate insert", async () => {
        const env: EnvRecord = { DB: createInMemoryFeedbackD1() };

        const saved = await saveFeedbackIssueLink(env, {
            feedback_id: 42,
            repo: "liria24/voicett",
            issue_number: 101,
            issue_url: "https://github.com/liria24/voicett/issues/101",
            issue_title: "[Bug] Crash on join",
            created_at: "2026-12-23T12:00:00.000Z",
        });
        expect(saved).toBe(true);

        // Duplicate insert must not overwrite original issue link
        await saveFeedbackIssueLink(env, {
            feedback_id: 42,
            repo: "liria24/voicett",
            issue_number: 999,
            issue_url: "https://github.com/liria24/voicett/issues/999",
            issue_title: "Duplicate",
            created_at: "2026-12-23T13:00:00.000Z",
        });

        const single = await getFeedbackIssueLink(env, 42);
        expect(single?.issue_number).toBe(101);
        expect(single?.issue_url).toBe("https://github.com/liria24/voicett/issues/101");

        const batch = await listFeedbackIssueLinks(env, [42, 43]);
        expect(batch.size).toBe(1);
        expect(batch.get(42)?.issue_number).toBe(101);
        expect(batch.has(43)).toBe(false);
    });

    test("degrades cleanly when DB binding is absent", async () => {
        expect(await getFeedbackIssueLink({}, 1)).toBeNull();
        expect((await listFeedbackIssueLinks({}, [1, 2])).size).toBe(0);
        expect(
            await saveFeedbackIssueLink(
                {},
                {
                    feedback_id: 1,
                    repo: "liria24/voicett",
                    issue_number: 1,
                    issue_url: "https://github.com/liria24/voicett/issues/1",
                    issue_title: "Test",
                    created_at: "2026-12-23T12:00:00.000Z",
                },
            ),
        ).toBe(false);
    });
});
