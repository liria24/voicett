import { createRequire } from "node:module";

import { chromium } from "playwright";
import type { Browser, Page } from "playwright";
import { afterAll, beforeAll, describe, expect, test } from "vitest";

import { builtWorker } from "../helpers/built-worker";

type Worker = Awaited<ReturnType<typeof builtWorker>>;

interface AxeNodeSummary {
    target: string[];
    failureSummary?: string;
}

interface AxeViolationSummary {
    id: string;
    impact?: string | null;
    help: string;
    nodes: AxeNodeSummary[];
}

interface AxeRunResult {
    violations: AxeViolationSummary[];
}

const require = createRequire(import.meta.url);
const axeScriptPath = require.resolve("axe-core");

async function runAxeAudit(page: Page): Promise<AxeViolationSummary[]> {
    await page.addScriptTag({ path: axeScriptPath });
    const result = await page.evaluate(async (): Promise<AxeRunResult> => {
        const axe = (
            globalThis as unknown as {
                axe: {
                    run: (
                        context: Document,
                        options: { runOnly: { type: string; values: string[] } },
                    ) => Promise<AxeRunResult>;
                };
            }
        ).axe;
        return axe.run(document, {
            runOnly: {
                type: "tag",
                values: ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"],
            },
        });
    });
    return result.violations;
}

describe.runIf(process.env.VOICETT_TEST_BUILT_WORKER === "true")(
    "/uptime Playwright + axe-core accessibility & i18n audit",
    () => {
        let app: Worker;
        let browser: Browser;

        beforeAll(async () => {
            app = await builtWorker();
            const nowSec = Math.floor(Date.now() / 1000);
            const minuteUnix = Math.floor(nowSec / 60) * 60;
            const hourUnix = Math.floor(nowSec / 3600) * 3600;
            await app.env.DB.batch([
                app.env.DB.prepare(
                    "INSERT INTO uptime_minutes (minute_unix, status, reason, boot_id, latency_ms, checked_at) VALUES (?, 'operational', NULL, 'boot-a11y-test', 16, ?)",
                ).bind(minuteUnix, nowSec),
                app.env.DB.prepare(
                    "INSERT INTO uptime_hourly (hour_unix, total_minutes, operational_minutes, degraded_minutes, down_minutes, restart_count, first_minute_unix) VALUES (?, 60, 60, 0, 0, 0, ?)",
                ).bind(hourUnix, minuteUnix),
                app.env.DB.prepare(
                    "INSERT INTO uptime_monitor_state (id, last_minute_unix, last_status, last_reason, last_boot_id, last_checked_at, last_latency_ms) VALUES (1, ?, 'operational', NULL, 'boot-a11y-test', ?, 16)",
                ).bind(minuteUnix, nowSec),
            ]);
            browser = await chromium.launch();
        }, 60_000);

        afterAll(async () => {
            await browser?.close();
            await app?.close();
        });

        const matrices = [
            {
                label: "light / en",
                colorScheme: "light" as const,
                browserLocale: "en-US",
                expectedLang: "en",
                expectedHeading: "All systems operational",
            },
            {
                label: "dark / en",
                colorScheme: "dark" as const,
                browserLocale: "en-US",
                expectedLang: "en",
                expectedHeading: "All systems operational",
            },
            {
                label: "light / ja",
                colorScheme: "light" as const,
                browserLocale: "ja-JP",
                expectedLang: "ja",
                expectedHeading: "すべてのシステムが正常に稼働中",
            },
            {
                label: "dark / ja",
                colorScheme: "dark" as const,
                browserLocale: "ja-JP",
                expectedLang: "ja",
                expectedHeading: "すべてのシステムが正常に稼働中",
            },
        ];

        for (const matrix of matrices) {
            test(`passes WCAG 2.1 AA with zero errors and no overflow (${matrix.label})`, async () => {
                const context = await browser.newContext({
                    colorScheme: matrix.colorScheme,
                    locale: matrix.browserLocale,
                    viewport: { width: 1280, height: 800 },
                });
                const page = await context.newPage();
                const runtimeErrors: string[] = [];
                page.on("pageerror", (err) => runtimeErrors.push(`pageerror: ${err.message}`));
                page.on("console", (msg) => {
                    if (msg.type() === "error") {
                        runtimeErrors.push(`console.error: ${msg.text()}`);
                    }
                });

                try {
                    const uptimeUrl = new URL("/uptime", app.url).toString();
                    const response = await page.goto(uptimeUrl, {
                        waitUntil: "networkidle",
                    });
                    expect(response?.status()).toBe(200);

                    const htmlLang = await page.locator("html").getAttribute("lang");
                    expect(htmlLang).toBe(matrix.expectedLang);
                    const headingText = await page.locator("h1").textContent();
                    expect(headingText).toContain(matrix.expectedHeading);

                    const desktopViolations = await runAxeAudit(page);
                    expect(desktopViolations, JSON.stringify(desktopViolations, null, 2)).toEqual(
                        [],
                    );

                    const desktopOverflow = await page.evaluate(
                        () => document.documentElement.scrollWidth > window.innerWidth,
                    );
                    expect(desktopOverflow).toBe(false);

                    await page.setViewportSize({ width: 390, height: 844 });
                    const mobileOverflow = await page.evaluate(
                        () => document.documentElement.scrollWidth > window.innerWidth,
                    );
                    expect(mobileOverflow).toBe(false);

                    const mobileViolations = await runAxeAudit(page);
                    expect(mobileViolations, JSON.stringify(mobileViolations, null, 2)).toEqual([]);

                    expect(runtimeErrors).toEqual([]);
                } finally {
                    await context.close();
                }
            }, 30_000);
        }

        test("switches locales interactively, persists cookie across reload, and supports keyboard timeline inspection", async () => {
            const context = await browser.newContext({
                colorScheme: "light",
                locale: "en-US",
                viewport: { width: 1280, height: 800 },
            });
            const page = await context.newPage();

            try {
                const uptimeUrl = new URL("/uptime", app.url).toString();
                await page.goto(uptimeUrl, { waitUntil: "networkidle" });
                expect(await page.locator("html").getAttribute("lang")).toBe("en");
                expect(await page.locator("h1").textContent()).toContain("All systems operational");

                await page.getByRole("button", { name: "日本語" }).click();
                await page.waitForFunction(() => document.documentElement.lang === "ja");
                expect(await page.locator("h1").textContent()).toContain(
                    "すべてのシステムが正常に稼働中",
                );

                const cookies = await context.cookies();
                const localeCookie = cookies.find((c) => c.name === "voicett_locale");
                expect(localeCookie?.value).toBe("ja");

                await page.reload({ waitUntil: "networkidle" });
                expect(await page.locator("html").getAttribute("lang")).toBe("ja");
                expect(await page.locator("h1").textContent()).toContain(
                    "すべてのシステムが正常に稼働中",
                );

                const thirtyDaysBtn = page.getByRole("button", { name: "30日" });
                await thirtyDaysBtn.click();
                expect(await thirtyDaysBtn.getAttribute("aria-pressed")).toBe("true");

                const timeline = page.getByRole("img", { name: /サービスの稼働履歴/ });
                await timeline.focus();
                await page.keyboard.press("ArrowRight");
                const liveText = await page.locator("p.sr-only[aria-live='polite']").textContent();
                expect((liveText ?? "").trim().length).toBeGreaterThan(0);

                await page.getByRole("button", { name: "English" }).click();
                await page.waitForFunction(() => document.documentElement.lang === "en");
                expect(await page.locator("h1").textContent()).toContain("All systems operational");
            } finally {
                await context.close();
            }
        }, 30_000);
    },
);
