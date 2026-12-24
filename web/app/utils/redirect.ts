const INTERNAL_ORIGIN = "https://internal.invalid";
const DANGEROUS_REDIRECT_SCHEMES = new Set(["javascript:", "data:", "vbscript:"]);

/**
 * Validates an internal redirect query target for `/login`.
 * Rejects protocol-relative URLs (`//...`), backslash bypasses (`/\...`),
 * control characters, and absolute external URLs.
 */
export function resolveSafeRedirectTarget(raw: unknown, fallback = "/admin"): string {
    if (typeof raw !== "string" || raw.length === 0) {
        return fallback;
    }
    // Reject ASCII control characters and backslashes (browsers treat `/\host` as `//host`).
    for (let i = 0; i < raw.length; i++) {
        const code = raw.charCodeAt(i);
        if (code <= 0x1f || code === 0x7f || code === 0x5c) {
            return fallback;
        }
    }
    if (!/^\/(?!\/|\\)/.test(raw)) {
        return fallback;
    }
    try {
        const parsed = new URL(raw, INTERNAL_ORIGIN);
        if (
            parsed.origin !== INTERNAL_ORIGIN ||
            !parsed.pathname.startsWith("/") ||
            parsed.pathname.startsWith("//")
        ) {
            return fallback;
        }
        return `${parsed.pathname}${parsed.search}${parsed.hash}`;
    } catch {
        return fallback;
    }
}

/**
 * Defense-in-depth check for OAuth consent redirect URLs.
 * Uses a dangerous-scheme blocklist ONLY (never an http/https allowlist) so
 * RFC 8252 native MCP clients using custom schemes (`cursor://`, `vscode://`,
 * `claude://`, etc.) continue to work seamlessly.
 */
export function isSafeOAuthRedirectUrl(raw: unknown): raw is string {
    if (typeof raw !== "string") {
        return false;
    }
    const trimmed = raw.trim();
    if (trimmed.length === 0) {
        return false;
    }
    // Strip ASCII C0 controls, whitespace, and DEL to defeat scheme smuggling such as `java\tscript:`.
    let normalized = "";
    for (let i = 0; i < trimmed.length; i++) {
        const code = trimmed.charCodeAt(i);
        if (code > 0x20 && code !== 0x7f) {
            normalized += trimmed[i]!.toLowerCase();
        }
    }
    for (const scheme of DANGEROUS_REDIRECT_SCHEMES) {
        if (normalized.startsWith(scheme)) {
            return false;
        }
    }
    try {
        const parsed = new URL(trimmed);
        if (DANGEROUS_REDIRECT_SCHEMES.has(parsed.protocol.toLowerCase())) {
            return false;
        }
        return true;
    } catch {
        // Allow safe same-origin relative paths only; reject malformed strings.
        return resolveSafeRedirectTarget(trimmed, "") === trimmed;
    }
}
