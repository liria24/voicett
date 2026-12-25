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

function attachRuntimeErrorCollector(page: Page, expected404Path?: string): string[] {
    const errors: string[] = [];
    page.on("pageerror", (err) => errors.push(`pageerror: ${err.message}`));
    page.on("console", (msg) => {
        if (msg.type() === "error") {
            const text = msg.text();
            if (
                expected404Path &&
                text.includes("status of 404") &&
                text.includes(expected404Path)
            ) {
                return;
            }
            errors.push(`console.error: ${text}`);
        }
    });
    return errors;
}

describe.runIf(process.env.VOICETT_TEST_BUILT_WORKER === "true")(
    "Public pages Playwright + axe-core accessibility & i18n audit",
    () => {
        let app: Worker;
        let browser: Browser;

        beforeAll(async () => {
            app = await builtWorker();
            const nowSec = Math.floor(Date.now() / 1000);
            const minuteUnix = Math.floor(nowSec / 60) * 60;
            const hourUnix = Math.floor(nowSec / 3600) * 3600;
            const prevHourUnix = hourUnix - 3600;
            await app.env.DB.batch([
                app.env.DB.prepare(
                    "INSERT INTO uptime_minutes (minute_unix, status, reason, boot_id, latency_ms, checked_at) VALUES (?, 'operational', NULL, 'boot-a11y-test', 16, ?)",
                ).bind(minuteUnix, nowSec),
                app.env.DB.prepare(
                    "INSERT INTO uptime_hourly (hour_unix, total_minutes, operational_minutes, degraded_minutes, down_minutes, restart_count, first_minute_unix) VALUES (?, 60, 49, 10, 1, 2, ?)",
                ).bind(prevHourUnix, prevHourUnix),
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
                expectedSummary: "1m outage · 10m degraded",
            },
            {
                label: "dark / en",
                colorScheme: "dark" as const,
                browserLocale: "en-US",
                expectedLang: "en",
                expectedHeading: "All systems operational",
                expectedSummary: "1m outage · 10m degraded",
            },
            {
                label: "light / ja",
                colorScheme: "light" as const,
                browserLocale: "ja-JP",
                expectedLang: "ja",
                expectedHeading: "正常に稼働しています",
                expectedSummary: "停止 1分・不安定 10分",
            },
            {
                label: "dark / ja",
                colorScheme: "dark" as const,
                browserLocale: "ja-JP",
                expectedLang: "ja",
                expectedHeading: "正常に稼働しています",
                expectedSummary: "停止 1分・不安定 10分",
            },
        ];

        for (const matrix of matrices) {
            test(`/uptime passes WCAG 2.1 AA with accurate mixed downtime summary and no overflow (${matrix.label})`, async () => {
                const context = await browser.newContext({
                    colorScheme: matrix.colorScheme,
                    locale: matrix.browserLocale,
                    viewport: { width: 1280, height: 800 },
                });
                const page = await context.newPage();
                const runtimeErrors = attachRuntimeErrorCollector(page);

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

                    const bodyText = await page.locator("main").textContent();
                    expect(bodyText).toContain(matrix.expectedSummary);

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

        test("switches locales, supports keyboard & touch timeline inspection, and keeps hover aligned after viewport resize", async () => {
            const context = await browser.newContext({
                colorScheme: "light",
                locale: "en-US",
                viewport: { width: 1400, height: 800 },
            });
            const page = await context.newPage();
            const runtimeErrors = attachRuntimeErrorCollector(page);

            try {
                const uptimeUrl = new URL("/uptime", app.url).toString();
                await page.goto(uptimeUrl, { waitUntil: "networkidle" });
                expect(await page.locator("html").getAttribute("lang")).toBe("en");
                expect(await page.locator("h1").textContent()).toContain("All systems operational");

                // Hover rightmost bar at 1400px, then resize to 1000px and verify hover stays aligned
                const timelineEn = page.getByRole("img", { name: /Service uptime history/ });
                const box1 = await timelineEn.boundingBox();
                expect(box1).not.toBeNull();
                await page.mouse.move(box1!.x + box1!.width - 2, box1!.y + box1!.height / 2);
                const summaryBeforeResize =
                    (await page.locator("p.sr-only[aria-live='polite']").textContent()) ?? "";
                expect(summaryBeforeResize).toContain("Operational");

                await page.setViewportSize({ width: 1000, height: 800 });
                const box2 = await timelineEn.boundingBox();
                expect(box2).not.toBeNull();
                await page.mouse.move(box2!.x + box2!.width - 2, box2!.y + box2!.height / 2);
                const summaryAfterResize =
                    (await page.locator("p.sr-only[aria-live='polite']").textContent()) ?? "";
                expect(summaryAfterResize).toBe(summaryBeforeResize);

                await page.getByRole("button", { name: /日本語/ }).click();
                await page.waitForFunction(() => document.documentElement.lang === "ja");
                expect(await page.locator("h1").textContent()).toContain("正常に稼働しています");

                const cookies = await context.cookies();
                const localeCookie = cookies.find((c) => c.name === "voicett_locale");
                expect(localeCookie?.value).toBe("ja");

                await page.reload({ waitUntil: "networkidle" });
                expect(await page.locator("html").getAttribute("lang")).toBe("ja");
                expect(await page.locator("h1").textContent()).toContain("正常に稼働しています");

                const timelineJa = page.getByRole("img", { name: /サービスの稼働履歴/ });
                await timelineJa.focus();
                await page.keyboard.press("ArrowRight");
                const liveText = await page.locator("p.sr-only[aria-live='polite']").textContent();
                expect((liveText ?? "").trim().length).toBeGreaterThan(0);

                await page.getByRole("button", { name: /English/ }).click();
                await page.waitForFunction(() => document.documentElement.lang === "en");
                expect(await page.locator("h1").textContent()).toContain("All systems operational");
                expect(runtimeErrors).toEqual([]);
            } finally {
                await context.close();
            }

            // Touch inspection on mobile (390x844, hasTouch: true)
            const touchContext = await browser.newContext({
                colorScheme: "light",
                locale: "ja-JP",
                viewport: { width: 390, height: 844 },
                hasTouch: true,
            });
            const touchPage = await touchContext.newPage();
            const touchErrors = attachRuntimeErrorCollector(touchPage);
            try {
                await touchPage.goto(new URL("/uptime", app.url).toString(), {
                    waitUntil: "networkidle",
                });
                const timeline = touchPage.getByRole("img", { name: /サービスの稼働履歴/ });
                const box = await timeline.boundingBox();
                expect(box).not.toBeNull();
                await touchPage.touchscreen.tap(box!.x + box!.width - 4, box!.y + box!.height / 2);
                const tappedSummary =
                    (await touchPage.locator("p.sr-only[aria-live='polite']").textContent()) ?? "";
                expect(tappedSummary).toContain("正常");

                // Tapping outside the timeline clears active selection
                await touchPage.touchscreen.tap(16, 120);
                const clearedSummary =
                    (await touchPage.locator("p.sr-only[aria-live='polite']").textContent()) ?? "";
                expect(clearedSummary).toBe("");
                expect(touchErrors).toEqual([]);
            } finally {
                await touchContext.close();
            }
        }, 45_000);

        test("/invite/callback and 404 error page pass WCAG 2.1 AA in light/dark and en/ja without overflow or runtime errors", async () => {
            const cases = [
                {
                    path: "/invite/callback?error=access_denied",
                    expectedStatus: 200,
                    colorScheme: "light" as const,
                    browserLocale: "ja-JP",
                    expectedHeading: "招待をキャンセルしました",
                },
                {
                    path: "/invite/callback?code=fake-expired",
                    expectedStatus: 200,
                    colorScheme: "dark" as const,
                    browserLocale: "en-US",
                    expectedHeading: "Session expired",
                },
                {
                    path: "/definitely-missing-page-a11y",
                    expectedStatus: 404,
                    colorScheme: "light" as const,
                    browserLocale: "ja-JP",
                    expectedHeading: "ページが見つかりません",
                },
                {
                    path: "/definitely-missing-page-a11y",
                    expectedStatus: 404,
                    colorScheme: "dark" as const,
                    browserLocale: "en-US",
                    expectedHeading: "Page not found",
                },
            ];

            for (const item of cases) {
                const context = await browser.newContext({
                    colorScheme: item.colorScheme,
                    locale: item.browserLocale,
                    viewport: { width: 1280, height: 800 },
                });
                const page = await context.newPage();
                const runtimeErrors = attachRuntimeErrorCollector(
                    page,
                    item.expectedStatus === 404 ? item.path : undefined,
                );
                try {
                    const targetUrl = new URL(item.path, app.url).toString();
                    const response = await page.goto(targetUrl, { waitUntil: "networkidle" });
                    expect(response?.status()).toBe(item.expectedStatus);
                    expect(await page.locator("h1").textContent()).toContain(item.expectedHeading);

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

                    if (item.expectedStatus === 404) {
                        const statusHref = await page
                            .locator("main a", { hasText: /稼働状況を見る|View service status/ })
                            .getAttribute("href");
                        expect(statusHref).toBe("/uptime");
                    }

                    // PageHeader en/ja buttons meet WCAG 2.2 minimum 24x24 target size
                    const langButtons = page.locator("header [role='group'] button");
                    const langCount = await langButtons.count();
                    expect(langCount).toBe(2);
                    for (let i = 0; i < langCount; i++) {
                        const box = await langButtons.nth(i).boundingBox();
                        expect(box).not.toBeNull();
                        expect(box!.width).toBeGreaterThanOrEqual(24);
                        expect(box!.height).toBeGreaterThanOrEqual(24);
                    }

                    expect(runtimeErrors).toEqual([]);
                } finally {
                    await context.close();
                }
            }
        }, 45_000);
    },
);
