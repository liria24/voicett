import type { PublicChangelogEntry } from "../types/voicett";

export type ChangelogTextBlock =
    | { kind: "paragraph"; text: string }
    | { kind: "list"; items: string[] };

const BULLET_RE = /^\s*(?:[-*•・])\s+(.*)$/;

/**
 * Counts Unicode code points (matching Go `utf8.RuneCountInString`) without string spread.
 */
export function countCodePoints(raw: string): number {
    let count = 0;
    for (const _ch of raw) {
        count++;
    }
    return count;
}

/**
 * Truncates text to at most `maxCodePoints` Unicode code points with an ellipsis (`…`).
 */
export function truncateCodePoints(raw: string, maxCodePoints: number): string {
    if (maxCodePoints <= 0) {
        return "";
    }
    let count = 0;
    let prefix = "";
    let last = "";
    for (const ch of raw) {
        count++;
        if (count < maxCodePoints) {
            prefix += ch;
        } else if (count === maxCodePoints) {
            last = ch;
        } else {
            return `${prefix}…`;
        }
    }
    return count === maxCodePoints ? `${prefix}${last}` : raw;
}

/**
 * Parses plain release-note text into structured paragraphs and bullet lists without ever
 * interpreting raw HTML, keeping public rendering strictly XSS-safe.
 */
export function parseChangelogBlocks(raw: string): ChangelogTextBlock[] {
    const normalized = raw.replaceAll("\r\n", "\n").replaceAll("\r", "\n").trim();
    if (!normalized) {
        return [];
    }

    const blocks: ChangelogTextBlock[] = [];
    let paragraphLines: string[] = [];
    let listItems: string[] = [];

    const flushParagraph = (): void => {
        if (paragraphLines.length > 0) {
            blocks.push({ kind: "paragraph", text: paragraphLines.join("\n") });
            paragraphLines = [];
        }
    };

    const flushList = (): void => {
        if (listItems.length > 0) {
            blocks.push({ kind: "list", items: listItems });
            listItems = [];
        }
    };

    for (const line of normalized.split("\n")) {
        const trimmed = line.trim();
        if (!trimmed) {
            flushParagraph();
            flushList();
            continue;
        }
        const bulletMatch = BULLET_RE.exec(line);
        if (bulletMatch?.[1]) {
            flushParagraph();
            const item = bulletMatch[1].trim();
            if (item) {
                listItems.push(item);
            }
            continue;
        }
        flushList();
        paragraphLines.push(trimmed);
    }

    flushParagraph();
    flushList();
    return blocks;
}

export interface LocalizedChangelogContent {
    title: string;
    summary: string;
    body: string;
    titleFallbackJa: boolean;
    summaryFallbackJa: boolean;
    bodyFallbackJa: boolean;
    anyFallbackJa: boolean;
}

export function resolveLocalizedChangelogContent(
    entry: Pick<
        PublicChangelogEntry,
        "title_ja" | "summary_ja" | "body_ja" | "title_en" | "summary_en" | "body_en"
    >,
    locale: string,
): LocalizedChangelogContent {
    const isEn = locale.toLowerCase().startsWith("en");
    if (!isEn) {
        return {
            title: entry.title_ja,
            summary: entry.summary_ja,
            body: entry.body_ja,
            titleFallbackJa: false,
            summaryFallbackJa: false,
            bodyFallbackJa: false,
            anyFallbackJa: false,
        };
    }

    const hasTitleEn = entry.title_en.trim().length > 0;
    const hasSummaryEn = entry.summary_en.trim().length > 0;
    const hasBodyEn = entry.body_en.trim().length > 0;
    const hasBodyJa = entry.body_ja.trim().length > 0;

    const titleFallbackJa = !hasTitleEn;
    const summaryFallbackJa = !hasSummaryEn;
    const bodyFallbackJa = !hasBodyEn && hasBodyJa;

    return {
        title: hasTitleEn ? entry.title_en : entry.title_ja,
        summary: hasSummaryEn ? entry.summary_en : entry.summary_ja,
        body: hasBodyEn ? entry.body_en : entry.body_ja,
        titleFallbackJa,
        summaryFallbackJa,
        bodyFallbackJa,
        anyFallbackJa: titleFallbackJa || summaryFallbackJa || bodyFallbackJa,
    };
}
