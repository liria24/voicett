import { describe, expect, test } from "vitest";

import { buildChangelogAtomXml } from "../server/utils/changelog-atom";
import { formatGitHubReleaseBody } from "../server/utils/changelog-github";
import {
    parseChangelogMarkdownNodes,
    renderChangelogMarkdownHtml,
    renderChangelogNodesToHtml,
} from "../server/utils/changelog-markdown";
import type { AdminChangelogItem, PublicChangelogEntry } from "../shared/types/voicett";
import {
    extractChangelogLeadParagraph,
    normalizeChangelogCategories,
    normalizeChangelogVersion,
    suggestNextPrideVersions,
} from "../shared/utils/changelog-text";

describe("Changelog Markdown (comark), Atom feed, Pride Versioning, and GitHub Release formatting", () => {
    test("normalizes Pride Versioning and suggests next versions cleanly", () => {
        expect(normalizeChangelogVersion("v1.0.0")).toBe("v1.0.0");
        expect(normalizeChangelogVersion("1.2.3")).toBe("v1.2.3");
        expect(normalizeChangelogVersion("V2.0.1")).toBe("v2.0.1");
        expect(normalizeChangelogVersion("v01.0.0")).toBeNull();
        expect(normalizeChangelogVersion("release-1")).toBeNull();

        expect(suggestNextPrideVersions(null)).toEqual({
            initial: true,
            patch: "v1.0.0",
            minor: "v1.0.0",
            major: "v1.0.0",
        });
        expect(suggestNextPrideVersions("v1.2.3")).toEqual({
            initial: false,
            patch: "v1.2.4",
            minor: "v1.3.0",
            major: "v2.0.0",
        });

        expect(normalizeChangelogCategories(["fix", "feature", "fix"])).toEqual(["fix", "feature"]);
        expect(normalizeChangelogCategories([])).toBeNull();
    });

    test("extracts lead paragraph matching Go store.ExtractChangelogLeadParagraph", () => {
        expect(
            extractChangelogLeadParagraph(
                "読み上げの応答速度を**大幅に改善**し、[`/voice`](https://voicett.liria.me) を見直しました。\n\n## 詳細\n- 改善1",
            ),
        ).toBe("読み上げの応答速度を大幅に改善し、/voice を見直しました。");

        expect(
            extractChangelogLeadParagraph("## Fixes\n```txt\nignored\n```\n- Fixed **cutoff**."),
        ).toBe("Fixed cutoff.");
    });

    test("sanitizes Markdown with comark/core and strips raw HTML / javascript links", async () => {
        const md =
            "リード文です。\n\n<script>alert(1)</script>\n\n[Click](javascript:alert(1)) [Safe](https://voicett.liria.me/uptime)";
        const nodes = await parseChangelogMarkdownNodes(md);
        const serialized = JSON.stringify(nodes);
        expect(serialized).not.toContain('["script"');
        expect(serialized).not.toContain('"href":"javascript:');
        expect(serialized).toContain('["a",{"href":"https://voicett.liria.me/uptime"},"Safe"]');

        const nodeHtml = renderChangelogNodesToHtml(nodes);
        expect(nodeHtml).not.toContain("<script>");
        expect(nodeHtml).not.toContain('href="javascript:');
        expect(nodeHtml).toContain(
            '<a href="https://voicett.liria.me/uptime" rel="noopener noreferrer">Safe</a>',
        );

        const html = await renderChangelogMarkdownHtml(md);
        expect(html).not.toContain("<script>");
        expect(html).not.toContain('href="javascript:');
        expect(html).toContain('href="https://voicett.liria.me/uptime"');
    });

    test("builds valid JA and EN Atom 1.0 feeds from pre-hydrated AST entries with stripped raw Markdown", async () => {
        const jaBody = "voicett を正式公開しました。\n\n## 主な機能\n- 読み上げ機能";
        const enBody = "voicett is officially live.\n\n## Highlights\n- Voice reading";
        const entries: PublicChangelogEntry[] = [
            {
                id: 1,
                slug: "v1.0.0",
                version: "v1.0.0",
                categories: ["announcement", "feature"],
                title_ja: "正式公開リリース",
                lead_ja: extractChangelogLeadParagraph(jaBody),
                body_ja: "",
                body_ja_nodes: await parseChangelogMarkdownNodes(jaBody),
                title_en: "Official Launch",
                lead_en: extractChangelogLeadParagraph(enBody),
                body_en: "",
                body_en_nodes: await parseChangelogMarkdownNodes(enBody),
                published_at: "2026-12-28T00:00:00Z",
            },
        ];

        const jaXml = await buildChangelogAtomXml(entries, "ja", "https://voicett.liria.me");
        expect(jaXml).toContain('xml:lang="ja"');
        expect(jaXml).toContain("<id>https://voicett.liria.me/changelog#v1.0.0</id>");
        expect(jaXml).toContain("<title>v1.0.0: 正式公開リリース</title>");
        expect(jaXml).toContain('<summary type="text">voicett を正式公開しました。</summary>');
        expect(jaXml).toContain("&lt;h2&gt;主な機能&lt;/h2&gt;");
        expect(jaXml).toContain('<category term="announcement"/>');
        expect(jaXml).toContain('<category term="feature"/>');

        const enXml = await buildChangelogAtomXml(entries, "en", "https://voicett.liria.me");
        expect(enXml).toContain('xml:lang="en"');
        expect(enXml).toContain("<title>v1.0.0: Official Launch</title>");
        expect(enXml).toContain('<summary type="text">voicett is officially live.</summary>');
        expect(enXml).toContain("&lt;h2&gt;Highlights&lt;/h2&gt;");
    });

    test("formats GitHub Release body with English primary, Japanese section, and compare link", () => {
        const entry: Pick<
            AdminChangelogItem,
            "version" | "title_ja" | "body_ja" | "title_en" | "body_en" | "git_from_ref"
        > = {
            version: "v1.1.0",
            title_ja: "新着通知を改善",
            body_ja: "折りたたみ式に変更しました。",
            title_en: "Collapsible join updates",
            body_en: "Join updates are now compact and collapsible.",
            git_from_ref: "v1.0.0",
        };
        const body = formatGitHubReleaseBody(entry, "liria24/voicett", "https://voicett.liria.me");
        expect(body.indexOf("Collapsible join updates")).toBeLessThan(body.indexOf("## 日本語"));
        expect(body).toContain("https://voicett.liria.me/changelog#v1.1.0");
        expect(body).toContain("https://github.com/liria24/voicett/compare/v1.0.0...v1.1.0");
    });
});
