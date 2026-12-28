import type { PublicChangelogEntry } from "../../shared/types/voicett";
import { resolveLocalizedChangelogContent } from "../../shared/utils/changelog-text";
import { renderChangelogMarkdownHtml, renderChangelogNodesToHtml } from "./changelog-markdown";

function escapeXml(raw: string): string {
    return raw
        .replaceAll("&", "&amp;")
        .replaceAll("<", "&lt;")
        .replaceAll(">", "&gt;")
        .replaceAll('"', "&quot;")
        .replaceAll("'", "&apos;");
}

function toIsoTimestamp(raw: string | undefined, fallback: string): string {
    if (!raw) {
        return fallback;
    }
    const ms = Date.parse(raw);
    return Number.isFinite(ms) ? new Date(ms).toISOString() : fallback;
}

/**
 * Generates an RFC 4287 Atom 1.0 XML feed for published voicett changelog entries in `ja` or `en`.
 * Uses version anchors (`/changelog#vX.Y.Z`) as stable entry IDs and comark-sanitized HTML content.
 */
export async function buildChangelogAtomXml(
    entries: readonly PublicChangelogEntry[],
    locale: "ja" | "en",
    siteBaseUrl: string,
    checkedAt?: string,
): Promise<string> {
    const base = siteBaseUrl.trim().replace(/\/+$/, "") || "https://voicett.liria.me";
    const isEn = locale === "en";
    const feedPath = isEn ? "/changelog.en.xml" : "/changelog.xml";
    const selfUrl = `${base}${feedPath}`;
    const pageUrl = `${base}/changelog`;
    const fallbackNow = toIsoTimestamp(checkedAt, new Date().toISOString());
    const latestUpdated = entries[0]?.published_at
        ? toIsoTimestamp(entries[0].published_at, fallbackNow)
        : fallbackNow;

    const feedTitle = isEn ? "voicett Changelog" : "voicett 更新履歴";
    const feedSubtitle = isEn
        ? "New features, improvements, and fixes for voicett."
        : "Discord 読み上げ Bot「voicett」の新機能・改善・不具合修正のお知らせ。";

    const lines: string[] = [
        '<?xml version="1.0" encoding="UTF-8"?>',
        `<feed xmlns="http://www.w3.org/2005/Atom" xml:lang="${locale}">`,
        `  <id>${escapeXml(selfUrl)}</id>`,
        `  <title>${escapeXml(feedTitle)}</title>`,
        `  <subtitle>${escapeXml(feedSubtitle)}</subtitle>`,
        `  <updated>${escapeXml(latestUpdated)}</updated>`,
        `  <link rel="self" type="application/atom+xml" href="${escapeXml(selfUrl)}"/>`,
        `  <link rel="alternate" type="text/html" href="${escapeXml(pageUrl)}"/>`,
        `  <author><name>voicett</name></author>`,
    ];

    for (const item of entries) {
        const localized = resolveLocalizedChangelogContent(item, locale);
        const anchorUrl = `${pageUrl}#${encodeURIComponent(item.version)}`;
        const entryTitle = `${item.version}: ${localized.title}`;
        const updated = toIsoTimestamp(item.published_at, latestUpdated);
        const htmlContent =
            localized.bodyNodes && localized.bodyNodes.length > 0
                ? renderChangelogNodesToHtml(localized.bodyNodes)
                : await renderChangelogMarkdownHtml(localized.body);

        lines.push(
            "  <entry>",
            `    <id>${escapeXml(anchorUrl)}</id>`,
            `    <title>${escapeXml(entryTitle)}</title>`,
            `    <link rel="alternate" type="text/html" href="${escapeXml(anchorUrl)}"/>`,
            `    <updated>${escapeXml(updated)}</updated>`,
            `    <published>${escapeXml(updated)}</published>`,
        );
        for (const cat of item.categories) {
            lines.push(`    <category term="${escapeXml(cat)}"/>`);
        }
        if (localized.lead) {
            lines.push(`    <summary type="text">${escapeXml(localized.lead)}</summary>`);
        }
        if (htmlContent) {
            lines.push(`    <content type="html">${escapeXml(htmlContent)}</content>`);
        }
        lines.push("  </entry>");
    }

    lines.push("</feed>");
    return `${lines.join("\n")}\n`;
}
