import { chromium } from "playwright";
import type { Browser } from "playwright";
import { afterAll, beforeAll, describe, expect, test } from "vitest";

import { attachRuntimeErrorCollector, runAxeAudit } from "../helpers/a11y";
import { builtWorker } from "../helpers/built-worker";

type Worker = Awaited<ReturnType<typeof builtWorker>>;

describe.runIf(process.env.VOICETT_TEST_BUILT_WORKER === "true")(
    "/terms and /privacy Playwright + axe-core accessibility & i18n audit",
    () => {
        let app: Worker;
        let browser: Browser;

        beforeAll(async () => {
            app = await builtWorker();
            browser = await chromium.launch();
        }, 60_000);

        afterAll(async () => {
            await browser?.close();
            await app?.close();
        });

        const pages = [
            {
                path: "/terms",
                jaHeading: "利用規約",
                enHeading: "Terms of Service",
                jaArticle: "第1条（適用）",
            },
            {
                path: "/privacy",
                jaHeading: "プライバシーポリシー",
                enHeading: "Privacy Policy",
                jaArticle: "第1条（個人情報）",
            },
        ] as const;

        const matrices = [
            {
                label: "light / ja",
                colorScheme: "light" as const,
                browserLocale: "ja-JP",
                expectedLang: "ja",
            },
            {
                label: "dark / ja",
                colorScheme: "dark" as const,
                browserLocale: "ja-JP",
                expectedLang: "ja",
            },
            {
                label: "light / en",
                colorScheme: "light" as const,
                browserLocale: "en-US",
                expectedLang: "en",
            },
            {
                label: "dark / en",
                colorScheme: "dark" as const,
                browserLocale: "en-US",
                expectedLang: "en",
            },
        ] as const;

        for (const target of pages) {
            for (const matrix of matrices) {
                test(`${target.path} passes WCAG 2.1 AA with desktop & mobile viewports (${matrix.label})`, async () => {
                    const context = await browser.newContext({
                        colorScheme: matrix.colorScheme,
                        locale: matrix.browserLocale,
                        viewport: { width: 1280, height: 800 },
                    });
                    const page = await context.newPage();
                    const runtimeErrors = attachRuntimeErrorCollector(page);

                    try {
                        const url = new URL(target.path, app.url).toString();
                        const res = await page.goto(url, { waitUntil: "networkidle" });
                        expect(res?.status()).toBe(200);
                        expect(await page.locator("html").getAttribute("lang")).toBe(
                            matrix.expectedLang,
                        );
                        expect(await page.locator("h1").textContent()).toContain(
                            matrix.expectedLang === "en" ? target.enHeading : target.jaHeading,
                        );

                        const mainText = await page.locator("main").textContent();
                        expect(mainText).toContain(target.jaArticle);
                        if (matrix.expectedLang === "en") {
                            expect(mainText).toContain(
                                "An English translation is not yet available",
                            );
                            expect(await page.locator("article[lang='ja']").count()).toBe(1);
                        } else {
                            expect(mainText).not.toContain(
                                "An English translation is not yet available",
                            );
                        }

                        const desktopViolations = await runAxeAudit(page);
                        expect(
                            desktopViolations,
                            JSON.stringify(desktopViolations, null, 2),
                        ).toEqual([]);
                        expect(
                            await page.evaluate(
                                () => document.documentElement.scrollWidth > window.innerWidth,
                            ),
                        ).toBe(false);

                        await page.setViewportSize({ width: 390, height: 844 });
                        expect(
                            await page.evaluate(
                                () => document.documentElement.scrollWidth > window.innerWidth,
                            ),
                        ).toBe(false);
                        const mobileViolations = await runAxeAudit(page);
                        expect(mobileViolations, JSON.stringify(mobileViolations, null, 2)).toEqual(
                            [],
                        );

                        expect(runtimeErrors).toEqual([]);
                    } finally {
                        await context.close();
                    }
                }, 30_000);
            }
        }

        test("switches locale dynamically between ja and en on /terms and navigates to /privacy", async () => {
            const context = await browser.newContext({
                colorScheme: "light",
                locale: "ja-JP",
                viewport: { width: 1280, height: 800 },
            });
            const page = await context.newPage();
            const runtimeErrors = attachRuntimeErrorCollector(page);

            try {
                await page.goto(new URL("/terms", app.url).toString(), {
                    waitUntil: "networkidle",
                });
                expect(await page.locator("h1").textContent()).toContain("利用規約");

                await page.getByRole("button", { name: /English/ }).click();
                await page.waitForFunction(() => document.documentElement.lang === "en");
                expect(await page.locator("h1").textContent()).toContain("Terms of Service");
                expect(await page.locator("main").textContent()).toContain(
                    "An English translation is not yet available",
                );

                await page.locator("footer").getByRole("link", { name: "Privacy Policy" }).click();
                await page.waitForURL("**/privacy");
                expect(await page.locator("html").getAttribute("lang")).toBe("en");
                expect(await page.locator("h1").textContent()).toContain("Privacy Policy");
                expect(await page.locator("main").textContent()).toContain("第1条（個人情報）");

                expect(runtimeErrors).toEqual([]);
            } finally {
                await context.close();
            }
        }, 30_000);
    },
);
