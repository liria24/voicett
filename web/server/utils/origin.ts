import { readEnvString } from "./env";
import type { EnvRecord } from "./env";

/**
 * Resolves the public origin for OAuth redirect URIs and trusted origins without hardcoding
 * a domain name, enabling zero-code-change domain migrations (e.g., voicett.liria.me -> new domain).
 */
export function resolvePublicOrigin(requestUrl: string, env?: EnvRecord): string {
    const override = env ? readEnvString(env, "PUBLIC_BASE_URL") : undefined;
    if (override) {
        try {
            const parsed = new URL(override);
            if (parsed.protocol === "https:" || parsed.protocol === "http:") {
                return parsed.origin;
            }
        } catch {
            // Fall back to request URL origin below.
        }
    }
    const parsedReq = new URL(requestUrl);
    return parsedReq.origin;
}

export function resolveTrustedOrigins(origin: string, env: EnvRecord): string[] {
    const set = new Set<string>();
    const pushIfValid = (raw: string | undefined): void => {
        if (!raw) {
            return;
        }
        try {
            const parsed = new URL(raw);
            if (parsed.protocol === "https:" || parsed.protocol === "http:") {
                set.add(parsed.origin);
            }
        } catch {
            // Ignore malformed origin strings.
        }
    };
    pushIfValid(origin);
    pushIfValid(readEnvString(env, "PUBLIC_BASE_URL"));
    return Array.from(set);
}
