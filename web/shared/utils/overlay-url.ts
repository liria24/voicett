function isLoopbackHost(hostname: string): boolean {
    const normalized = hostname.toLowerCase();
    return (
        normalized === "localhost" ||
        normalized === "127.0.0.1" ||
        normalized === "::1" ||
        normalized === "[::1]"
    );
}

function isInternalOnlyHost(hostname: string): boolean {
    const normalized = hostname.toLowerCase();
    return (
        normalized.endsWith(".internal") ||
        normalized.endsWith(".local") ||
        normalized === "internal"
    );
}

/**
 * Derives the public OBS WebSocket endpoint (`wss://<host>/v1/obs/ws`) from an explicit
 * `VOICETT_OBS_WS_URL` override or public `VOICETT_API_BASE_URL`:
 * - Rejects non-loopback plaintext `ws://` URLs
 * - Strips query parameters and fragments to guarantee clean endpoint URIs
 * - Refuses to expose internal-only hostnames (`*.internal`, `*.local`) derived from `apiBaseUrl`
 */
export function deriveObsWsUrl(configuredWsUrl?: string, apiBaseUrl?: string): string {
    const explicit = configuredWsUrl?.trim();
    if (explicit) {
        try {
            const parsed = new URL(explicit);
            if (
                parsed.protocol === "wss:" ||
                (parsed.protocol === "ws:" && isLoopbackHost(parsed.hostname))
            ) {
                if (!isInternalOnlyHost(parsed.hostname)) {
                    parsed.search = "";
                    parsed.hash = "";
                    return parsed.toString();
                }
            }
        } catch {
            // Fall through to apiBaseUrl derivation.
        }
    }
    const base = apiBaseUrl?.trim();
    if (base) {
        try {
            const parsed = new URL(base);
            if (isInternalOnlyHost(parsed.hostname)) {
                return "";
            }
            if (parsed.protocol === "https:") {
                parsed.protocol = "wss:";
            } else if (parsed.protocol === "http:") {
                if (!isLoopbackHost(parsed.hostname)) {
                    return "";
                }
                parsed.protocol = "ws:";
            } else if (parsed.protocol === "ws:") {
                if (!isLoopbackHost(parsed.hostname)) {
                    return "";
                }
            } else if (parsed.protocol !== "wss:") {
                return "";
            }
            const cleanPath = parsed.pathname.replace(/\/+$/, "");
            parsed.pathname = `${cleanPath}/v1/obs/ws`;
            parsed.search = "";
            parsed.hash = "";
            return parsed.toString();
        } catch {
            return "";
        }
    }
    return "";
}
