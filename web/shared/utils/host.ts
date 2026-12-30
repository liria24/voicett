const LOOPBACK_HOSTS = new Set(["localhost", "127.0.0.1", "::1"]);

/**
 * Extracts a lowercase hostname from a Host / X-Forwarded-Host header value or bare host string,
 * handling bare `::1` and IPv6 bracket notation (`[::1]:3000`) while rejecting comma-lists,
 * userinfo/path smuggling (`evil.test@localhost`, `localhost/evil.test`), or malformed values.
 */
function extractHostHeaderHostname(rawHost: string): string | null {
    const trimmed = rawHost.trim();
    if (trimmed.length === 0 || trimmed.includes(",") || /[\s@/?#\\]/.test(trimmed)) {
        return null;
    }
    if (trimmed === "::1") {
        return "::1";
    }
    try {
        const parsed = new URL(`http://${trimmed}`);
        if (
            parsed.username !== "" ||
            parsed.password !== "" ||
            parsed.pathname !== "/" ||
            parsed.search !== "" ||
            parsed.hash !== ""
        ) {
            return null;
        }
        return parsed.hostname.toLowerCase();
    } catch {
        return null;
    }
}

/**
 * Returns true only for loopback hostnames (`localhost`, `127.0.0.1`, `::1`, `[::1]`),
 * with optional port suffix. Rejects spoofed suffixes such as `localhost.attacker.test`.
 */
export function isLoopbackHost(rawHost: string): boolean {
    const hostname = extractHostHeaderHostname(rawHost);
    if (!hostname) {
        return false;
    }
    const bare =
        hostname.startsWith("[") && hostname.endsWith("]") ? hostname.slice(1, -1) : hostname;
    return LOOPBACK_HOSTS.has(bare);
}
