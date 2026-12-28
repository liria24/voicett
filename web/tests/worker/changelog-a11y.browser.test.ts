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

function attachRuntimeErrorCollector(page: Page): string[] {
    const errors: string[] = [];
    page.on("pageerror", (err) => errors.push(`pageerror: ${err.message}`));
    page.on("console", (msg) => {
        if (msg.type() === "error") {
            errors.push(`console.error: ${msg.text()}`);
        }
    });
    return errors;
}

describe.runIf(process.env.VOICETT_TEST_BUILT_WORKER === "true")(
    "/changelog Playwright + axe-core accessibility & i18n audit",
    () => {
        let app: Worker;
        let browser: Browser;

        beforeAll(async () => {
            app = await builtWorker();
            const nowSec = Math.floor(Date.now() / 1000);
            const seededPayload = JSON.stringify({
                checked_at: new Date(nowSec * 1000).toISOString(),
                stale: false,
                items: [
                    {
                        id: 1,
                        slug: "v1.0.0",
                        version: "v1.0.0",
                        categories: ["feature", "improvement"],
                        title_ja: "更新履歴と日本語ファースト対応を追加しました",
                        body_ja:
                            "Discord の `/join` と Web で新着アップデートを確認できます。\n\n## 主な変更\n\n- Web ページで過去の更新を検索可能\n- 英語への切り替えにも対応",
                        body_ja_nodes: [
                            [
                                "p",
                                {},
                                "Discord の ",
                                ["code", {}, "/join"],
                                " と Web で新着アップデートを確認できます。",
                            ],
                            ["h2", {}, "主な変更"],
                            [
                                "ul",
                                {},
                                ["li", {}, "Web ページで過去の更新を検索可能"],
                                ["li", {}, "英語への切り替えにも対応"],
                            ],
                        ],
                        title_en: "Added changelog and Japanese-first localization",
                        body_en:
                            "View release notes right inside `/join` or on the web.\n\n## Highlights\n\n- Browse past releases on the web\n- Switch languages anytime",
                        body_en_nodes: [
                            [
                                "p",
                                {},
                                "View release notes right inside ",
                                ["code", {}, "/join"],
                                " or on the web.",
                            ],
                            ["h2", {}, "Highlights"],
                            [
                                "ul",
                                {},
                                ["li", {}, "Browse past releases on the web"],
                                ["li", {}, "Switch languages anytime"],
                            ],
                        ],
                        published_at: "2026-12-25T00:00:00Z",
                    },
                    {
                        id: 2,
                        slug: "v0.9.0",
                        version: "v0.9.0",
                        categories: ["fix"],
                        title_ja: "ボイスチャンネル再接続時の安定性を修正しました",
                        body_ja: "回線切り替え時に読み上げが止まる不具合を解消しました。",
                        body_ja_nodes: [
                            ["p", {}, "回線切り替え時に読み上げが止まる不具合を解消しました。"],
                        ],
                        title_en: "",
                        body_en: "",
                        body_en_nodes: [],
                        published_at: "2026-12-24T00:00:00Z",
                    },
                ],
            });
            await app.env.DB.prepare(
                "INSERT INTO changelog_cache (cache_key, payload_json, fetched_at, expires_at) VALUES ('published:v2', ?, ?, ?)",
            )
                .bind(seededPayload, nowSec, nowSec + 3600)
                .run();
            browser = await chromium.launch();
        }, 60_000);

        afterAll(async () => {
            await browser?.close();
            await app?.close();
        });

        const matrices = [
            {
                label: "light / ja",
                colorScheme: "light" as const,
                browserLocale: "ja-JP",
                expectedLang: "ja",
                expectedHeading: "更新履歴",
                expectedEntryTitle: "更新履歴と日本語ファースト対応を追加しました",
            },
            {
                label: "dark / ja",
                colorScheme: "dark" as const,
                browserLocale: "ja-JP",
                expectedLang: "ja",
                expectedHeading: "更新履歴",
                expectedEntryTitle: "更新履歴と日本語ファースト対応を追加しました",
            },
            {
                label: "light / en",
                colorScheme: "light" as const,
                browserLocale: "en-US",
                expectedLang: "en",
                expectedHeading: "Changelog",
                expectedEntryTitle: "Added changelog and Japanese-first localization",
            },
            {
                label: "dark / en",
                colorScheme: "dark" as const,
                browserLocale: "en-US",
                expectedLang: "en",
                expectedHeading: "Changelog",
                expectedEntryTitle: "Added changelog and Japanese-first localization",
            },
        ];

        for (const matrix of matrices) {
            test(`/changelog passes WCAG 2.1 AA with entries, JA fallback, and no overflow (${matrix.label})`, async () => {
                const context = await browser.newContext({
                    colorScheme: matrix.colorScheme,
                    locale: matrix.browserLocale,
                    viewport: { width: 1280, height: 800 },
                });
                const page = await context.newPage();
                const runtimeErrors = attachRuntimeErrorCollector(page);

                try {
                    const url = new URL("/changelog", app.url).toString();
                    const res = await page.goto(url, { waitUntil: "networkidle" });
                    expect(res?.status()).toBe(200);
                    expect(await page.locator("html").getAttribute("lang")).toBe(
                        matrix.expectedLang,
                    );
                    expect(await page.locator("h1").textContent()).toContain(
                        matrix.expectedHeading,
                    );

                    const mainText = await page.locator("main").textContent();
                    expect(mainText).toContain(matrix.expectedEntryTitle);
                    if (matrix.expectedLang === "en") {
                        expect(mainText).toContain("Showing Japanese release notes");
                        const jaFallbackHeading = page.locator(
                            "article[id='v0.9.0'] h2[lang='ja']",
                        );
                        expect(await jaFallbackHeading.count()).toBe(1);
                    }

                    const desktopViolations = await runAxeAudit(page);
                    expect(desktopViolations, JSON.stringify(desktopViolations, null, 2)).toEqual(
                        [],
                    );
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
                    expect(mobileViolations, JSON.stringify(mobileViolations, null, 2)).toEqual([]);

                    expect(runtimeErrors).toEqual([]);
                } finally {
                    await context.close();
                }
            }, 30_000);
        }

        test("filters by multi-category and switches locale between ja and en without runtime errors", async () => {
            const context = await browser.newContext({
                colorScheme: "light",
                locale: "ja-JP",
                viewport: { width: 1280, height: 800 },
            });
            const page = await context.newPage();
            const runtimeErrors = attachRuntimeErrorCollector(page);

            try {
                await page.goto(new URL("/changelog", app.url).toString(), {
                    waitUntil: "networkidle",
                });
                expect(await page.locator("article").count()).toBe(2);

                // Multi-category entry matches both 新機能 and 改善
                await page.getByRole("button", { name: "改善" }).click();
                expect(await page.locator("article").count()).toBe(1);
                expect(await page.locator("article").first().getAttribute("id")).toBe("v1.0.0");

                await page.getByRole("button", { name: "修正" }).click();
                expect(await page.locator("article").count()).toBe(1);
                expect(await page.locator("article").first().getAttribute("id")).toBe("v0.9.0");

                await page.getByRole("button", { name: "お知らせ" }).click();
                expect(await page.locator("article").count()).toBe(0);
                expect(await page.locator("main").textContent()).toContain(
                    "該当するカテゴリの更新履歴はありません。",
                );

                await page.getByRole("button", { name: "すべて" }).click();
                expect(await page.locator("article").count()).toBe(2);

                await page.getByRole("button", { name: /English/ }).click();
                await page.waitForFunction(() => document.documentElement.lang === "en");
                expect(await page.locator("h1").textContent()).toContain("Changelog");

                expect(runtimeErrors).toEqual([]);
            } finally {
                await context.close();
            }
        }, 30_000);

        test("empty /changelog state passes WCAG 2.1 AA in ja and en", async () => {
            const emptyApp = await builtWorker();
            try {
                const nowSec = Math.floor(Date.now() / 1000);
                await emptyApp.env.DB.prepare(
                    "INSERT INTO changelog_cache (cache_key, payload_json, fetched_at, expires_at) VALUES ('published:v2', ?, ?, ?)",
                )
                    .bind(
                        JSON.stringify({
                            checked_at: new Date(nowSec * 1000).toISOString(),
                            stale: false,
                            items: [],
                        }),
                        nowSec,
                        nowSec + 3600,
                    )
                    .run();

                for (const cfg of [
                    { locale: "ja-JP", expected: "まだ公開された更新履歴はありません" },
                    { locale: "en-US", expected: "No published updates yet" },
                ]) {
                    const context = await browser.newContext({
                        colorScheme: "dark",
                        locale: cfg.locale,
                        viewport: { width: 1280, height: 800 },
                    });
                    const page = await context.newPage();
                    const runtimeErrors = attachRuntimeErrorCollector(page);
                    try {
                        await page.goto(new URL("/changelog", emptyApp.url).toString(), {
                            waitUntil: "networkidle",
                        });
                        expect(await page.locator("main").textContent()).toContain(cfg.expected);
                        const violations = await runAxeAudit(page);
                        expect(violations, JSON.stringify(violations, null, 2)).toEqual([]);
                        expect(runtimeErrors).toEqual([]);
                    } finally {
                        await context.close();
                    }
                }
            } finally {
                await emptyApp.close();
            }
        }, 45_000);
    },
);
