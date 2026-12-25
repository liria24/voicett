const SAFE_EXTERNAL_PROTOCOLS = new Set(["http:", "https:"]);

function hasControlChar(value: string): boolean {
    for (let i = 0; i < value.length; i++) {
        const code = value.charCodeAt(i);
        if (code <= 0x1f || code === 0x7f) {
            return true;
        }
    }
    return false;
}

/**
 * Validates user-submitted Markdown link URLs so untrusted Discord feedback
 * can only produce absolute http(s) links (blocking javascript:, data:, relative admin paths, etc.).
 */
export function sanitizeExternalMarkdownHref(raw: string | undefined | null): string | null {
    if (typeof raw !== "string") {
        return null;
    }
    const trimmed = raw.trim();
    if (!trimmed || hasControlChar(trimmed)) {
        return null;
    }
    // Reject protocol-relative URLs (`//example.com`) and relative paths (`/api/admin/...`).
    if (trimmed.startsWith("//") || !/^[a-zA-Z][a-zA-Z0-9+.-]*:/.test(trimmed)) {
        return null;
    }
    try {
        const parsed = new URL(trimmed);
        if (!SAFE_EXTERNAL_PROTOCOLS.has(parsed.protocol)) {
            return null;
        }
        return parsed.href;
    } catch {
        return null;
    }
}

/**
 * Strips common Markdown syntax from a single line of user feedback so auto-generated
 * GitHub issue titles stay readable while preserving the full raw Markdown in the issue body.
 */
export function stripMarkdownForIssueTitle(message: string): string {
    const lines = message.split(/\r?\n/);
    for (const rawLine of lines) {
        const trimmed = rawLine.trim();
        if (!trimmed || /^```|^~~~|^[-*_]{3,}$/.test(trimmed)) {
            continue;
        }
        const cleaned = trimmed
            // Blockquote & heading prefixes
            .replace(/^(?:>\s*)+/, "")
            .replace(/^#{1,6}\s+/, "")
            // Unordered / ordered list & task list markers
            .replace(/^(?:[-*+]|\d+[.)])\s+(?:\[[ xX]\]\s+)?/, "")
            // Markdown images ![alt](url) -> alt (handles one level of balanced parens in URL)
            .replaceAll(/!\[([^\]]*)\]\((?:\([^()]*\)|[^()])*\)/g, "$1")
            // Markdown links [text](url) -> text (handles one level of balanced parens in URL)
            .replaceAll(/\[([^\]]+)\]\((?:\([^()]*\)|[^()])*\)/g, "$1")
            // Inline code spans
            .replaceAll(/`([^`]+)`/g, "$1")
            // Bold / italic / strikethrough markers
            .replaceAll(/(\*\*|__|~~)(.*?)\1/g, "$2")
            .replaceAll(/(^|\s)([*_])(\S(?:.*?\S)?)\2(?=\s|$|[.,!?;:。、）)」』】])/g, "$1$3")
            .replaceAll(/\s+/g, " ")
            .trim();
        if (cleaned.length > 0) {
            return cleaned;
        }
    }
    return "User feedback";
}
