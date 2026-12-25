export const TEMPORARY_FP_SUPPRESSION_SECONDS = 24 * 60 * 60;

/**
 * Fingerprint prefixes representing a specific immutable advisory, alert, or entity instance.
 * Marking one of these incidents as `false_positive` permanently suppresses re-creation until
 * an operator explicitly reopens it.
 */
export const PERMANENT_FP_FINGERPRINT_PREFIXES = [
    "cve:",
    "secret:",
    "feedback:prompt_injection:",
    "railway:deploy:",
    "oauth:new_client:",
] as const;

export function isPermanentSuppressionFingerprint(fingerprint: string): boolean {
    const normalized = fingerprint.trim().toLowerCase();
    return PERMANENT_FP_FINGERPRINT_PREFIXES.some((prefix) => normalized.startsWith(prefix));
}

function advisoryIdPriority(id: string): number {
    if (id.startsWith("GHSA-")) {
        return 0;
    }
    if (id.startsWith("CVE-")) {
        return 1;
    }
    if (id.startsWith("GO-")) {
        return 2;
    }
    if (id.startsWith("RUSTSEC-")) {
        return 3;
    }
    return 4;
}

/**
 * Normalizes, deduplicates, and canonically orders advisory identifiers so overlapping
 * GitHub Dependabot and OSV.dev advisories resolve to identical primary IDs regardless of
 * input order (`GHSA-` > `CVE-` > `GO-` > `RUSTSEC-` > lexical).
 */
export function orderCanonicalAdvisoryIds(advisoryIds: readonly string[]): string[] {
    const unique = new Set<string>();
    for (const raw of advisoryIds) {
        const clean = raw.trim().toUpperCase();
        if (clean.length > 0) {
            unique.add(clean);
        }
    }
    return Array.from(unique).sort((a, b) => {
        const rankDiff = advisoryIdPriority(a) - advisoryIdPriority(b);
        if (rankDiff !== 0) {
            return rankDiff;
        }
        return a.localeCompare(b);
    });
}

export function selectCanonicalAdvisoryId(
    advisoryIds: readonly string[],
    fallbackId: string,
): string {
    const ordered = orderCanonicalAdvisoryIds(advisoryIds);
    return ordered[0] ?? fallbackId.trim();
}
