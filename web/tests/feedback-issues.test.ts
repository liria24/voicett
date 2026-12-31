import type { DatabaseSync } from "node:sqlite";

import { describe, expect, test } from "vitest";

import type { EnvRecord } from "../server/utils/env";
import {
    PENDING_ISSUE_RESERVATION_TTL_SECONDS,
    commitFeedbackIssueReservation,
    deleteFeedbackIssueLink,
    getFeedbackIssueLink,
    listFeedbackIssueLinks,
    listRecentFeedbackIssueLinks,
    releaseFeedbackIssueReservation,
    reserveFeedbackIssueCreation,
    saveFeedbackIssueLink,
} from "../server/utils/feedback-issues";
import { openMigratedTestD1 } from "./helpers/sqlite-d1";
import type { SqliteTestD1 } from "./helpers/sqlite-d1";

function createSqliteFeedbackD1(): { sqlite: DatabaseSync; db: SqliteTestD1 } {
    return openMigratedTestD1();
}

describe("Feedback-to-GitHub-Issue D1 links", () => {
    test("saves, looks up, batch-lists, and preserves existing link on duplicate insert", async () => {
        const { db } = createSqliteFeedbackD1();
        const env: EnvRecord = { DB: db };

        const saved = await saveFeedbackIssueLink(env, {
            feedback_id: 42,
            repo: "liria24/voicett",
            issue_number: 101,
            issue_url: "https://github.com/liria24/voicett/issues/101",
            issue_title: "[Bug] Crash on join",
            created_at: "2026-12-23T12:00:00.000Z",
        });
        expect(saved).toBe(true);

        // Duplicate insert must not overwrite original issue link and reports false (0 changes).
        const dupSaved = await saveFeedbackIssueLink(env, {
            feedback_id: 42,
            repo: "liria24/voicett",
            issue_number: 999,
            issue_url: "https://github.com/liria24/voicett/issues/999",
            issue_title: "Duplicate",
            created_at: "2026-12-23T13:00:00.000Z",
        });
        expect(dupSaved).toBe(false);

        const single = await getFeedbackIssueLink(env, 42);
        expect(single?.issue_number).toBe(101);
        expect(single?.issue_url).toBe("https://github.com/liria24/voicett/issues/101");

        const batch = await listFeedbackIssueLinks(env, [42, 43]);
        expect(batch.size).toBe(1);
        expect(batch.get(42)?.issue_number).toBe(101);
        expect(batch.has(43)).toBe(false);

        // chunkParameters splits >100 IDs safely within D1's 100-parameter bound.
        const largeIds = Array.from({ length: 150 }, (_, idx) => idx + 1);
        const largeBatch = await listFeedbackIssueLinks(env, largeIds);
        expect(largeBatch.size).toBe(1);
        expect(largeBatch.get(42)?.issue_number).toBe(101);
    });

    test("atomically reserves, hides pending placeholder from readers, blocks concurrent creation, and commits via UPDATE", async () => {
        const { db } = createSqliteFeedbackD1();
        const env: EnvRecord = { DB: db };
        const nowSec = 1_766_534_400;

        // First caller acquires reservation in a single atomic D1 batch RTT
        db.batchCalls = 0;
        const r1 = await reserveFeedbackIssueCreation(env, 77, nowSec);
        expect(r1).toEqual({ status: "reserved" });
        expect(db.batchCalls).toBe(1);

        // Concurrent caller sees creation in progress
        const r2 = await reserveFeedbackIssueCreation(env, 77, nowSec + 5);
        expect(r2).toEqual({ status: "in_progress" });

        // Readers NEVER expose pending (issue_number = 0) placeholder rows
        expect(await getFeedbackIssueLink(env, 77)).toBeNull();
        expect((await listFeedbackIssueLinks(env, [77])).size).toBe(0);
        expect((await listRecentFeedbackIssueLinks(env, 50)).links.size).toBe(0);

        // Commit updates the reserved row to the real GitHub Issue
        const committed = await commitFeedbackIssueReservation(env, {
            feedback_id: 77,
            repo: "liria24/voicett",
            issue_number: 205,
            issue_url: "https://github.com/liria24/voicett/issues/205",
            issue_title: "[Feature] Better pitch control",
            created_at: "2026-12-24T00:00:10.000Z",
        });
        expect(committed).toBe(true);

        // Now all readers return the committed link
        const fetched = await getFeedbackIssueLink(env, 77);
        expect(fetched?.issue_number).toBe(205);
        expect(fetched?.issue_url).toBe("https://github.com/liria24/voicett/issues/205");
        expect((await listRecentFeedbackIssueLinks(env, 50)).links.get(77)?.issue_number).toBe(205);

        // Subsequent reservation attempts see the committed link
        const r3 = await reserveFeedbackIssueCreation(env, 77, nowSec + 20);
        expect(r3.status).toBe("already_linked");
        if (r3.status === "already_linked") {
            expect(r3.linkedIssue.issue_number).toBe(205);
        }

        // Release cannot delete a committed row
        expect(await releaseFeedbackIssueReservation(env, 77)).toBe(false);
        expect((await getFeedbackIssueLink(env, 77))?.issue_number).toBe(205);
    });

    test("releases pending reservation on failure and cleans up expired reservations after crash", async () => {
        const { db } = createSqliteFeedbackD1();
        const env: EnvRecord = { DB: db };
        const t0 = 1_766_534_400;

        // Reserve then release after GitHub API error -> retry succeeds immediately
        expect(await reserveFeedbackIssueCreation(env, 88, t0)).toEqual({ status: "reserved" });
        expect(await releaseFeedbackIssueReservation(env, 88)).toBe(true);
        expect(await reserveFeedbackIssueCreation(env, 88, t0 + 1)).toEqual({ status: "reserved" });

        // Simulate worker crash leaving pending row behind; before TTL it blocks, after TTL it expires
        expect(await reserveFeedbackIssueCreation(env, 88, t0 + 30)).toEqual({
            status: "in_progress",
        });
        expect(
            await reserveFeedbackIssueCreation(
                env,
                88,
                t0 + PENDING_ISSUE_RESERVATION_TTL_SECONDS + 2,
            ),
        ).toEqual({ status: "reserved" });

        // saveFeedbackIssueLink also cleanly overwrites a pending (issue_number = 0) row
        const savedOverPending = await saveFeedbackIssueLink(env, {
            feedback_id: 88,
            repo: "liria24/voicett",
            issue_number: 310,
            issue_url: "https://github.com/liria24/voicett/issues/310",
            issue_title: "Recovered issue",
            created_at: "2026-12-24T00:02:00.000Z",
        });
        expect(savedOverPending).toBe(true);
        expect((await getFeedbackIssueLink(env, 88))?.issue_number).toBe(310);
    });

    test("degrades cleanly when DB binding is absent or write fails", async () => {
        expect(await getFeedbackIssueLink({}, 1)).toBeNull();
        expect((await listFeedbackIssueLinks({}, [1, 2])).size).toBe(0);
        expect(await reserveFeedbackIssueCreation({}, 1)).toEqual({ status: "no_db" });
        expect(await releaseFeedbackIssueReservation({}, 1)).toBe(false);
        expect(
            await commitFeedbackIssueReservation(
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
        expect(await deleteFeedbackIssueLink({}, 1)).toBe(false);
    });

    test("deletes existing feedback issue link when feedback is permanently removed", async () => {
        const { db } = createSqliteFeedbackD1();
        const env: EnvRecord = { DB: db };

        await saveFeedbackIssueLink(env, {
            feedback_id: 99,
            repo: "liria24/voicett",
            issue_number: 512,
            issue_url: "https://github.com/liria24/voicett/issues/512",
            issue_title: "[Bug] Test",
            created_at: "2026-12-24T00:00:00.000Z",
        });
        expect((await getFeedbackIssueLink(env, 99))?.issue_number).toBe(512);

        expect(await deleteFeedbackIssueLink(env, 99)).toBe(true);
        expect(await getFeedbackIssueLink(env, 99)).toBeNull();
        expect(await deleteFeedbackIssueLink(env, 99)).toBe(false);
    });
});
