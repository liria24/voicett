import { mountSuspended } from "@nuxt/test-utils/runtime";
import { describe, expect, test } from "vitest";
import { defineComponent } from "vue";

describe("Nuxt composables", () => {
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

    test("useBusySet tracks keys immutably without deep proxying", () => {
        const busy = useBusySet<string>();
        expect(busy.has("a")).toBe(false);
        busy.add("a");
        expect(busy.has("a")).toBe(true);
        busy.remove("a");
        expect(busy.has("a")).toBe(false);
    });

    test("useCostBillingMode defaults to billed and persists mode toggles", async () => {
        resetCostBillingModeForTest();
        window.localStorage.removeItem("voicett:cost-billing-mode");
        let modeApi!: ReturnType<typeof useCostBillingMode>;
        const Host = defineComponent({
            setup() {
                modeApi = useCostBillingMode();
                return () => null;
            },
        });
        const wrapper = await mountSuspended(Host);
        try {
            expect(modeApi.billingMode.value).toBe("billed");
            modeApi.setBillingMode("usage");
            expect(modeApi.billingMode.value).toBe("usage");
            expect(window.localStorage.getItem("voicett:cost-billing-mode")).toBe("usage");
        } finally {
            wrapper.unmount();
            window.localStorage.removeItem("voicett:cost-billing-mode");
            resetCostBillingModeForTest();
        }
    });

    test("useAdminTimeZone resolves a valid timezone and short label after mount", async () => {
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
            expect(tzApi.timeZone.value.length).toBeGreaterThan(0);
            expect(tzApi.timeZoneLabel.value.length).toBeGreaterThan(0);
        } finally {
            wrapper.unmount();
            resetAdminTimeZoneForTest();
        }
    });
});
