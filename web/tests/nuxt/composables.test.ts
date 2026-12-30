import { mountSuspended } from "@nuxt/test-utils/runtime";
import { afterEach, describe, expect, test, vi } from "vitest";
import { computed, defineComponent, nextTick, ref } from "vue";
import type { RailwayDeploymentDetail } from "~~/shared/types/infra";

describe("Nuxt composables", () => {
    afterEach(() => {
        vi.restoreAllMocks();
        resetAdminTimeZoneForTest();
    });

    test("useAbortableTask cancels superseded runs and preserves latest loading state", async () => {
        let task!: ReturnType<typeof useAbortableTask>;
        const Host = defineComponent({
            setup() {
                task = useAbortableTask();
                return () => null;
            },
        });
        const wrapper = await mountSuspended(Host);
        try {
            let firstSignalAborted = false;
            let resolveFirst!: () => void;

            const p1 = task.run(async ({ signal, isCurrent }) => {
                signal.addEventListener("abort", () => {
                    firstSignalAborted = true;
                });
                await new Promise<void>((resolve) => {
                    resolveFirst = resolve;
                });
                return isCurrent() ? "first" : "stale";
            });

            expect(task.loading.value).toBe(true);

            const p2 = task.run(async ({ isCurrent }) => {
                expect(isCurrent()).toBe(true);
                return "second";
            });

            expect(firstSignalAborted).toBe(true);
            expect(await p2).toBe("second");
            expect(task.loading.value).toBe(false);

            resolveFirst();
            expect(await p1).toBe("stale");
            expect(task.loading.value).toBe(false);
        } finally {
            wrapper.unmount();
        }
    });

    test("useBusySet enforces run() per-key mutual exclusion, cleans up on error, and replaces Set immutably", async () => {
        const busy = useBusySet<string>();
        const initialRef = busy.busy.value;
        busy.add("a");
        expect(busy.has("a")).toBe(true);
        // Immutable replacement ensures shallowRef reactivity triggers cleanly.
        expect(busy.busy.value).not.toBe(initialRef);
        expect(initialRef.has("a")).toBe(false);
        busy.remove("a");
        expect(busy.has("a")).toBe(false);

        // Concurrent run() on the same key drops re-entrant duplicate while allowing independent keys.
        let releaseFirst!: () => void;
        let firstExecutions = 0;
        let duplicateExecutions = 0;
        let independentExecutions = 0;

        const first = busy.run("item-1", async () => {
            firstExecutions++;
            await new Promise<void>((resolve) => {
                releaseFirst = resolve;
            });
        });
        expect(busy.has("item-1")).toBe(true);

        await busy.run("item-1", async () => {
            duplicateExecutions++;
        });
        expect(duplicateExecutions).toBe(0);

        await busy.run("item-2", async () => {
            independentExecutions++;
        });
        expect(independentExecutions).toBe(1);
        expect(busy.has("item-2")).toBe(false);

        releaseFirst();
        await first;
        expect(firstExecutions).toBe(1);
        expect(busy.has("item-1")).toBe(false);

        // Rejection must still release the busy key in finally.
        await expect(
            busy.run("item-err", async () => {
                throw new Error("boom");
            }),
        ).rejects.toThrow("boom");
        expect(busy.has("item-err")).toBe(false);
    });

    test("useAdminTimeZone hydrates a valid IANA timezone usable by Intl.DateTimeFormat", async () => {
        resetAdminTimeZoneForTest();
        let tzApi!: ReturnType<typeof useAdminTimeZone>;
        const Host = defineComponent({
            setup() {
                tzApi = useAdminTimeZone();
                return () => null;
            },
        });
        const wrapper = await mountSuspended(Host);
        try {
            const resolved = Intl.DateTimeFormat().resolvedOptions().timeZone;
            expect(tzApi.timeZone.value).toBe(resolved || "UTC");
            expect(
                () => new Intl.DateTimeFormat("en-US", { timeZone: tzApi.timeZone.value }),
            ).not.toThrow();
            expect(tzApi.timeZoneLabel.value).toMatch(/^[A-Za-z0-9+/:-]+$/);
        } finally {
            wrapper.unmount();
            resetAdminTimeZoneForTest();
        }
    });

    test("FE-05: useInfraLogs resets liveEnabled on snapshot failure and auto-stops when deployment leaves active state", async () => {
        const deployments = ref<RailwayDeploymentDetail[]>([
            {
                id: "dep-live-1",
                status: "SUCCESS",
                created_at: "2026-12-29T00:00:00Z",
                updated_at: "2026-12-29T00:01:00Z",
                static_url: null,
                commit_hash: "abcdef12",
                commit_message: "deploy",
                commit_author: "liria",
                branch: "main",
                repo: "liria24/voicett",
                commit_url: null,
                reason: null,
                creator_name: null,
                instances: [],
            },
        ]);

        let snapshotMode: "fail" | "ok" = "fail";
        vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
            const url = String(input);
            if (url.includes("/api/admin/infra/logs/stream")) {
                return new Response(null, {
                    status: 503,
                    headers: { "Content-Type": "text/plain" },
                });
            }
            if (snapshotMode === "fail") {
                return new Response(JSON.stringify({ message: "upstream down" }), { status: 503 });
            }
            return new Response(
                JSON.stringify({
                    deployment_id: "dep-live-1",
                    type: "runtime",
                    fetched_at: "2026-12-29T00:02:00Z",
                    filter: "",
                    entries: [
                        {
                            id: "l1",
                            timestamp: "2026-12-29T00:02:00Z",
                            message: "ready",
                            level: "info",
                            attributes: [],
                        },
                    ],
                    http_entries: [],
                    cursor: "2026-12-29T00:02:00Z",
                }),
                { status: 200, headers: { "Content-Type": "application/json" } },
            );
        });

        let logsApi!: ReturnType<typeof useInfraLogs>;
        const Host = defineComponent({
            setup() {
                logsApi = useInfraLogs({
                    deployments: computed(() => deployments.value),
                    latestDeployment: computed(() => deployments.value[0] ?? null),
                    isLogsTabActive: computed(() => true),
                });
                return () => null;
            },
        });

        const wrapper = await mountSuspended(Host);
        try {
            await nextTick();
            await new Promise<void>((resolve) => {
                setTimeout(resolve, 0);
            });
            expect(logsApi.selectedDeployment.value?.id).toBe("dep-live-1");
            expect(logsApi.canLiveStream.value).toBe(true);
            expect(logsApi.snapshotLoaded.value).toBe(false);

            // 1. Snapshot failure during setLiveEnabled(true) must reset liveEnabled back to false.
            await logsApi.setLiveEnabled(true);
            expect(logsApi.liveEnabled.value).toBe(false);
            expect(logsApi.streamMode.value).toBe("idle");
            expect(logsApi.errorMessage.value).toContain("upstream down");

            // 2. When snapshot succeeds, liveEnabled turns on; transitioning deployment to REMOVED stops it.
            snapshotMode = "ok";
            await logsApi.setLiveEnabled(true);
            expect(logsApi.liveEnabled.value).toBe(true);

            deployments.value = [{ ...deployments.value[0]!, status: "REMOVED" }];
            await nextTick();
            expect(logsApi.canLiveStream.value).toBe(false);
            expect(logsApi.liveEnabled.value).toBe(false);
            expect(logsApi.streamMode.value).toBe("idle");
        } finally {
            wrapper.unmount();
        }
    });
});
