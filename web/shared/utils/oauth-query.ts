const GENERIC_CALLBACK_ERRORS = new Set(["oauth_failed", "link_failed", "forbidden"]);

/**
 * Extracts a normalized lowercase OAuth error code from Vue Router's `route.query.error`,
 * handling repeated `?error=...&error=...` query parameters that Vue Router parses as arrays.
 * When multiple values are present, prefers a specific provider/callback code over generic fallbacks.
 */
export function extractOAuthQueryError(raw: unknown): string {
    const normalized: string[] = [];
    const pushIfNonEmpty = (value: unknown): void => {
        if (typeof value !== "string") {
            return;
        }
        const trimmed = value.trim().toLowerCase();
        if (trimmed) {
            normalized.push(trimmed);
        }
    };

    if (typeof raw === "string") {
        pushIfNonEmpty(raw);
    } else if (Array.isArray(raw)) {
        for (const item of raw) {
            pushIfNonEmpty(item);
        }
    }

    if (normalized.length === 0) {
        return "";
    }
    const specific = normalized.find((code) => !GENERIC_CALLBACK_ERRORS.has(code));
    return specific ?? normalized.at(-1) ?? "";
}
