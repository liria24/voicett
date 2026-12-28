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
 * Normalizes an unknown/string enum candidate against an `as const` tuple (trim + lowercase),
 * returning `null` if not present.
 */
export function normalizeEnumOrNull<T extends string>(
    raw: unknown,
    allowed: readonly T[],
): T | null {
    if (typeof raw !== "string") {
        return null;
    }
    const candidate = raw.trim().toLowerCase();
    return (allowed as readonly string[]).includes(candidate) ? (candidate as T) : null;
}

/**
 * Normalizes an unknown/string enum candidate against an `as const` tuple (trim + lowercase),
 * falling back to `fallback` when missing or unrecognized.
 */
export function normalizeEnum<T extends string>(
    raw: unknown,
    allowed: readonly T[],
    fallback: T,
): T {
    return normalizeEnumOrNull(raw, allowed) ?? fallback;
}
