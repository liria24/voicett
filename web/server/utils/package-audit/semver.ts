import type { PackageUpdateKind } from "../../../shared/types/source-control";
import { isRecord } from "../env";

export interface ParsedSemver {
    major: number;
    minor: number;
    patch: number;
    prerelease: string | null;
}

export function escapeGoModulePath(modulePath: string): string {
    return modulePath.replaceAll(/[A-Z]/g, (ch) => `!${ch.toLowerCase()}`);
}

/**
 * Computes the crates.io sparse index path per Cargo RFC 2789.
 */
export function cratesIndexPath(crateName: string): string {
    const lower = crateName.trim().toLowerCase();
    if (lower.length === 1) {
        return `1/${lower}`;
    }
    if (lower.length === 2) {
        return `2/${lower}`;
    }
    if (lower.length === 3) {
        return `3/${lower.charAt(0)}/${lower}`;
    }
    return `${lower.slice(0, 2)}/${lower.slice(2, 4)}/${lower}`;
}

export function parseSemver(raw: string | null | undefined): ParsedSemver | null {
    if (!raw) {
        return null;
    }
    const cleaned = raw.trim().replace(/^v/i, "");
    const match = /^(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$/.exec(cleaned);
    if (!match) {
        return null;
    }
    return {
        major: Number.parseInt(match[1]!, 10),
        minor: Number.parseInt(match[2]!, 10),
        patch: Number.parseInt(match[3]!, 10),
        prerelease: match[4] ?? null,
    };
}

function comparePrerelease(a: string | null, b: string | null): number {
    if (a === b) {
        return 0;
    }
    if (a === null) {
        return 1; // Release > prerelease
    }
    if (b === null) {
        return -1;
    }
    const aParts = a.split(".");
    const bParts = b.split(".");
    const len = Math.max(aParts.length, bParts.length);
    for (let i = 0; i < len; i++) {
        const ap = aParts[i];
        const bp = bParts[i];
        if (ap === undefined) {
            return -1;
        }
        if (bp === undefined) {
            return 1;
        }
        const aNum = /^\d+$/.test(ap) ? Number.parseInt(ap, 10) : null;
        const bNum = /^\d+$/.test(bp) ? Number.parseInt(bp, 10) : null;
        if (aNum !== null && bNum !== null) {
            if (aNum !== bNum) {
                return aNum - bNum;
            }
        } else if (aNum !== null) {
            return -1;
        } else if (bNum !== null) {
            return 1;
        } else if (ap !== bp) {
            return ap < bp ? -1 : 1;
        }
    }
    return 0;
}

export function compareSemver(a: ParsedSemver, b: ParsedSemver): number {
    if (a.major !== b.major) {
        return a.major - b.major;
    }
    if (a.minor !== b.minor) {
        return a.minor - b.minor;
    }
    if (a.patch !== b.patch) {
        return a.patch - b.patch;
    }
    return comparePrerelease(a.prerelease, b.prerelease);
}

/**
 * Extracts a clean concrete version (major.minor.patch[-pre]) from an npm range specifier.
 * Returns null for non-concrete ranges like `latest`, `^4`, `workspace:*`, or git URLs.
 */
export function extractConcreteNpmVersion(spec: string): string | null {
    const trimmed = spec.trim();
    if (
        !trimmed ||
        trimmed === "latest" ||
        trimmed === "*" ||
        trimmed.startsWith("workspace:") ||
        trimmed.startsWith("file:") ||
        trimmed.startsWith("git+") ||
        trimmed.startsWith("github:") ||
        trimmed.startsWith("http://") ||
        trimmed.startsWith("https://")
    ) {
        return null;
    }
    const stripped = trimmed.replace(/^(?:\^|~|>=|<=|>|<|=)\s*/, "");
    return parseSemver(stripped) ? stripped.replace(/^v/i, "") : null;
}

/**
 * Extracts a concrete semver string from a Cargo version requirement such as
 * `"1.0.99"`, `"=0.0.16"`, `"^0.13.1"`, `"3.0.0-beta.2"`, or `"1.40"` (-> `"1.40.0"`).
 */
export function extractConcreteCargoVersion(spec: string): string | null {
    const trimmed = spec.trim();
    if (!trimmed || trimmed === "*" || trimmed.includes(",")) {
        return null;
    }
    const stripped = trimmed.replace(/^(?:\^|~|>=|<=|>|<|=)\s*/, "");
    if (parseSemver(stripped)) {
        return stripped.replace(/^v/i, "");
    }
    const twoPart = /^(\d+)\.(\d+)$/.exec(stripped);
    if (twoPart) {
        return `${twoPart[1]}.${twoPart[2]}.0`;
    }
    return null;
}

export function classifyPackageUpdate(
    currentSpec: string,
    currentVersion: string | null,
    latestVersion: string | null,
): PackageUpdateKind {
    const latest = parseSemver(latestVersion);
    if (!latest) {
        return "unknown";
    }

    const current = parseSemver(currentVersion);
    if (!current) {
        const majorOnlyMatch = /^(?:\^|~|=)?(\d+)$/.exec(currentSpec.trim());
        if (majorOnlyMatch) {
            const pinnedMajor = Number.parseInt(majorOnlyMatch[1]!, 10);
            if (latest.major > pinnedMajor) {
                return "major";
            }
            return "up_to_date";
        }
        return "unknown";
    }

    const cmp = compareSemver(latest, current);
    if (cmp <= 0) {
        return current.prerelease !== null ? "prerelease" : "up_to_date";
    }

    if (latest.major > current.major) {
        return "major";
    }
    if (latest.minor > current.minor) {
        return "minor";
    }
    if (latest.patch > current.patch) {
        return "patch";
    }
    return "patch";
}

const CRATES_INDEX_YANKED_TRUE_RE = /"yanked"\s*:\s*true(?:\s*[,}])/;
const CRATES_INDEX_VERS_RE = /"vers"\s*:\s*"([^"]+)"/;

/**
 * Parses NDJSON content returned by `https://index.crates.io/...` and selects the
 * highest non-yanked stable semver (falling back to highest non-yanked prerelease).
 * Scans backward from the end and avoids `JSON.parse` on historical lines that cannot
 * improve the best candidate already found.
 */
export function parseCratesIndexLatest(ndjson: string): string | null {
    let bestStable: { raw: string; parsed: ParsedSemver } | null = null;
    let bestPre: { raw: string; parsed: ParsedSemver } | null = null;

    let end = ndjson.length;
    while (end > 0) {
        const nlIdx = ndjson.lastIndexOf("\n", end - 1);
        const start = nlIdx >= 0 ? nlIdx + 1 : 0;
        const trimmed = ndjson.slice(start, end).trim();
        end = nlIdx >= 0 ? nlIdx : 0;

        if (!trimmed) {
            continue;
        }
        if (CRATES_INDEX_YANKED_TRUE_RE.test(trimmed)) {
            continue;
        }

        const versMatch = CRATES_INDEX_VERS_RE.exec(trimmed);
        if (versMatch?.[1]) {
            const peeked = parseSemver(versMatch[1]);
            if (peeked) {
                if (peeked.prerelease === null) {
                    if (bestStable && compareSemver(peeked, bestStable.parsed) <= 0) {
                        continue;
                    }
                } else {
                    if (bestStable !== null) {
                        continue;
                    }
                    if (bestPre && compareSemver(peeked, bestPre.parsed) <= 0) {
                        continue;
                    }
                }
            }
        }

        let entry: unknown;
        try {
            entry = JSON.parse(trimmed);
        } catch {
            continue;
        }
        if (!isRecord(entry) || entry.yanked === true || typeof entry.vers !== "string") {
            continue;
        }
        const parsed = parseSemver(entry.vers);
        if (!parsed) {
            continue;
        }
        if (parsed.prerelease === null) {
            if (!bestStable || compareSemver(parsed, bestStable.parsed) > 0) {
                bestStable = { raw: entry.vers, parsed };
            }
        } else if (!bestPre || compareSemver(parsed, bestPre.parsed) > 0) {
            bestPre = { raw: entry.vers, parsed };
        }
    }

    return bestStable?.raw ?? bestPre?.raw ?? null;
}
