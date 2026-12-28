import type { ChangelogCategory, PublicChangelogEntry } from "../types/voicett";

export const CHANGELOG_CATEGORIES: readonly ChangelogCategory[] = [
    "feature",
    "improvement",
    "fix",
    "announcement",
] as const;

export const MAX_CHANGELOG_VERSION_RUNES = 32;
export const MAX_CHANGELOG_TITLE_RUNES = 100;
export const MAX_CHANGELOG_BODY_RUNES = 12000;

const PRIDE_VERSION_RE = /^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/;
const ORDERED_LIST_PREFIX_RE = /^\d+[.)]\s+/;
const MD_IMAGE_RE = /!\[([^\]]*)\]\([^)]*\)/g;
const MD_LINK_RE = /\[([^\]]+)\]\([^)]*\)/g;
const MD_INLINE_CODE_RE = /`([^`]+)`/g;
const MD_STRONG_STAR_RE = /\*\*([^*]+)\*\*/g;
const MD_STRONG_UND_RE = /(^|[^\p{L}\p{N}_])__([^_]+)__([^\p{L}\p{N}_]|$)/gu;
const MD_EM_STAR_RE = /\*([^*\n]+)\*/g;
const MD_EM_UND_RE = /(^|[^\p{L}\p{N}_])_([^_\n]+)_([^\p{L}\p{N}_]|$)/gu;
const MD_STRIKE_RE = /~~([^~]+)~~/g;
const MD_ESCAPE_RE = /\\([\\`*_~#[\]()>+-])/g;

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
 * Validates and normalizes a Pride Versioning identifier (`vX.Y.Z`), matching Go `store.NormalizeChangelogVersion`.
 * Accepts bare `1.2.3` or uppercase `V1.2.3` and normalizes to lowercase `v1.2.3`.
 */
export function normalizeChangelogVersion(raw: unknown): string | null {
    if (typeof raw !== "string") {
        return null;
    }
    let s = raw.trim();
    if (!s) {
        return null;
    }
    if (s.startsWith("V")) {
        s = `v${s.slice(1)}`;
    } else if (!s.startsWith("v") && s.charCodeAt(0) >= 48 && s.charCodeAt(0) <= 57) {
        s = `v${s}`;
    }
    if (countCodePoints(s) > MAX_CHANGELOG_VERSION_RUNES) {
        return null;
    }
    return PRIDE_VERSION_RE.test(s) ? s : null;
}

export function normalizeChangelogCategoryValue(raw: unknown): ChangelogCategory | null {
    if (typeof raw !== "string") {
        return null;
    }
    switch (raw.trim().toLowerCase()) {
        case "feature":
            return "feature";
        case "improvement":
            return "improvement";
        case "fix":
            return "fix";
        case "announcement":
            return "announcement";
        default:
            return null;
    }
}

/**
 * Validates and deduplicates a non-empty list of changelog categories while preserving order.
 */
export function normalizeChangelogCategories(raw: unknown): ChangelogCategory[] | null {
    if (!Array.isArray(raw) || raw.length === 0) {
        return null;
    }
    const seen = new Set<ChangelogCategory>();
    const out: ChangelogCategory[] = [];
    for (const item of raw) {
        const norm = normalizeChangelogCategoryValue(item);
        if (!norm) {
            return null;
        }
        if (!seen.has(norm)) {
            seen.add(norm);
            out.push(norm);
        }
    }
    return out.length > 0 ? out : null;
}

/**
 * Suggests the next Pride Versioning patch / minor / major versions based on the latest release.
 * Defaults to `v1.0.0` for initial launch when no prior published release exists.
 */
export function suggestNextPrideVersions(latestVersion?: string | null): {
    initial: boolean;
    patch: string;
    minor: string;
    major: string;
} {
    const norm = normalizeChangelogVersion(latestVersion ?? "");
    if (!norm) {
        return {
            initial: true,
            patch: "v1.0.0",
            minor: "v1.0.0",
            major: "v1.0.0",
        };
    }
    const match = PRIDE_VERSION_RE.exec(norm);
    if (!match) {
        return { initial: true, patch: "v1.0.0", minor: "v1.0.0", major: "v1.0.0" };
    }
    const major = Number.parseInt(match[1] ?? "1", 10);
    const minor = Number.parseInt(match[2] ?? "0", 10);
    const patch = Number.parseInt(match[3] ?? "0", 10);
    return {
        initial: false,
        patch: `v${major}.${minor}.${patch + 1}`,
        minor: `v${major}.${minor + 1}.0`,
        major: `v${major + 1}.0.0`,
    };
}

function isThematicBreak(trimmed: string): boolean {
    if (trimmed.length < 3) {
        return false;
    }
    let ch = "";
    let count = 0;
    for (let i = 0; i < trimmed.length; i++) {
        const c = trimmed[i] ?? "";
        if (c === " " || c === "\t") {
            continue;
        }
        if (c !== "-" && c !== "*" && c !== "_") {
            return false;
        }
        if (!ch) {
            ch = c;
        } else if (c !== ch) {
            return false;
        }
        count++;
    }
    return count >= 3;
}

function isCodeFence(trimmed: string): boolean {
    return trimmed.startsWith("```") || trimmed.startsWith("~~~");
}

function isATXHeading(trimmed: string): boolean {
    if (!trimmed.startsWith("#")) {
        return false;
    }
    let n = 0;
    while (n < trimmed.length && n < 6 && trimmed[n] === "#") {
        n++;
    }
    return n < trimmed.length && (trimmed[n] === " " || trimmed[n] === "\t");
}

function isUnorderedListItem(trimmed: string): boolean {
    if (trimmed.length < 2) {
        return false;
    }
    const first = trimmed[0];
    const second = trimmed[1];
    return (first === "-" || first === "*" || first === "+") && (second === " " || second === "\t");
}

function isBlockStarter(trimmed: string): boolean {
    return (
        isATXHeading(trimmed) ||
        isThematicBreak(trimmed) ||
        isCodeFence(trimmed) ||
        isUnorderedListItem(trimmed) ||
        ORDERED_LIST_PREFIX_RE.test(trimmed) ||
        trimmed.startsWith(">") ||
        trimmed.startsWith("|")
    );
}

/**
 * Strips inline Markdown syntax and collapses whitespace into a single plain-text line,
 * mirroring Go `store.StripInlineMarkdown`.
 */
export function stripInlineMarkdown(text: string): string {
    let s = text.trim();
    if (!s) {
        return "";
    }
    s = s.replaceAll(MD_IMAGE_RE, "$1");
    s = s.replaceAll(MD_LINK_RE, "$1");
    s = s.replaceAll(MD_INLINE_CODE_RE, "$1");
    s = s.replaceAll(MD_STRONG_STAR_RE, "$1");
    s = s.replaceAll(MD_STRONG_UND_RE, "$1$2$3");
    s = s.replaceAll(MD_EM_STAR_RE, "$1");
    s = s.replaceAll(MD_EM_UND_RE, "$1$2$3");
    s = s.replaceAll(MD_STRIKE_RE, "$1");
    s = s.replaceAll(MD_ESCAPE_RE, "$1");
    return s.split(/\s+/).filter(Boolean).join(" ");
}

/**
 * Extracts the leading plain-text paragraph from structured release Markdown, matching
 * Go `store.ExtractChangelogLeadParagraph` and `comark/plugins/title-description`.
 */
export function extractChangelogLeadParagraph(markdown: string): string {
    const normalized = markdown.replaceAll("\r\n", "\n").replaceAll("\r", "\n");
    const lines = normalized.split("\n");

    let i = 0;
    while (i < lines.length) {
        const trimmed = (lines[i] ?? "").trim();
        if (!trimmed || isThematicBreak(trimmed) || trimmed.startsWith("# ")) {
            i++;
            continue;
        }
        break;
    }
    if (i < lines.length) {
        const first = (lines[i] ?? "").trim();
        if (first && !isBlockStarter(first)) {
            const parts = [first];
            for (let j = i + 1; j < lines.length; j++) {
                const next = (lines[j] ?? "").trim();
                if (!next || isBlockStarter(next)) {
                    break;
                }
                parts.push(next);
            }
            const lead = stripInlineMarkdown(parts.join(" "));
            if (lead) {
                return lead;
            }
        }
    }

    let inFence = false;
    for (const raw of lines) {
        const trimmed = raw.trim();
        if (isCodeFence(trimmed)) {
            inFence = !inFence;
            continue;
        }
        if (
            inFence ||
            !trimmed ||
            isThematicBreak(trimmed) ||
            isATXHeading(trimmed) ||
            trimmed.startsWith("|")
        ) {
            continue;
        }
        let candidate = trimmed;
        if (candidate.startsWith(">")) {
            candidate = candidate.replace(/^>+\s*/, "");
        } else if (isUnorderedListItem(candidate)) {
            candidate = candidate.slice(2).trim();
        } else if (ORDERED_LIST_PREFIX_RE.test(candidate)) {
            candidate = candidate.replace(ORDERED_LIST_PREFIX_RE, "").trim();
        }
        const lead = stripInlineMarkdown(candidate);
        if (lead) {
            return lead;
        }
    }
    return "";
}

export interface LocalizedChangelogContent {
    title: string;
    lead: string;
    body: string;
    bodyNodes?: PublicChangelogEntry["body_ja_nodes"];
    titleFallbackJa: boolean;
    bodyFallbackJa: boolean;
    anyFallbackJa: boolean;
}

export function resolveLocalizedChangelogContent(
    entry: Pick<
        PublicChangelogEntry,
        | "title_ja"
        | "lead_ja"
        | "body_ja"
        | "body_ja_nodes"
        | "title_en"
        | "lead_en"
        | "body_en"
        | "body_en_nodes"
    >,
    locale: string,
    options?: { includeLead?: boolean },
): LocalizedChangelogContent {
    const includeLead = options?.includeLead ?? true;
    const isEn = locale.toLowerCase().startsWith("en");
    if (!isEn) {
        const lead = includeLead
            ? entry.lead_ja !== undefined
                ? entry.lead_ja
                : extractChangelogLeadParagraph(entry.body_ja)
            : "";
        return {
            title: entry.title_ja,
            lead,
            body: entry.body_ja,
            bodyNodes: entry.body_ja_nodes,
            titleFallbackJa: false,
            bodyFallbackJa: false,
            anyFallbackJa: false,
        };
    }

    const hasTitleEn = entry.title_en.trim().length > 0;
    const hasBodyEn = entry.body_en.trim().length > 0 || (entry.body_en_nodes?.length ?? 0) > 0;
    const hasBodyJa = entry.body_ja.trim().length > 0 || (entry.body_ja_nodes?.length ?? 0) > 0;

    const titleFallbackJa = !hasTitleEn;
    const bodyFallbackJa = !hasBodyEn && hasBodyJa;
    const resolvedBody = hasBodyEn ? entry.body_en : entry.body_ja;
    const resolvedPrecomputedLead = hasBodyEn ? entry.lead_en : entry.lead_ja;
    const lead = includeLead
        ? resolvedPrecomputedLead !== undefined
            ? resolvedPrecomputedLead
            : extractChangelogLeadParagraph(resolvedBody)
        : "";

    return {
        title: hasTitleEn ? entry.title_en : entry.title_ja,
        lead,
        body: resolvedBody,
        bodyNodes: hasBodyEn ? entry.body_en_nodes : entry.body_ja_nodes,
        titleFallbackJa,
        bodyFallbackJa,
        anyFallbackJa: titleFallbackJa || bodyFallbackJa,
    };
}
