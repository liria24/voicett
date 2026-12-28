import type { ParsedManifestDependency } from "./manifest-parsers";
import { extractConcreteCargoVersion } from "./semver";

/**
 * Walks unquoted characters of a TOML string slice, handling double-quote escapes and single-quoted
 * literals consistently across comment stripping, brace counting, and inline table parsing.
 * Return `false` from `onChar` to stop scanning early (e.g., on `#` or top-level `,`).
 */
function scanUnquotedToml(
    input: string,
    startIdx: number,
    onChar: (ch: string, idx: number) => boolean | void,
): number {
    let inDouble = false;
    let inSingle = false;
    let escaped = false;
    let i = startIdx;
    for (; i < input.length; i++) {
        const ch = input.charAt(i);
        if (escaped) {
            escaped = false;
            continue;
        }
        if (inDouble) {
            if (ch === "\\") {
                escaped = true;
            } else if (ch === '"') {
                inDouble = false;
            }
            continue;
        }
        if (inSingle) {
            if (ch === "'") {
                inSingle = false;
            }
            continue;
        }
        if (ch === '"') {
            inDouble = true;
            continue;
        }
        if (ch === "'") {
            inSingle = true;
            continue;
        }
        if (onChar(ch, i) === false) {
            return i;
        }
    }
    return i;
}

function stripTomlComment(line: string): string {
    const end = scanUnquotedToml(line, 0, (ch) => (ch === "#" ? false : undefined));
    return end < line.length ? line.slice(0, end) : line;
}

function countBraceDelta(line: string): number {
    let delta = 0;
    scanUnquotedToml(line, 0, (ch) => {
        if (ch === "{") {
            delta++;
        } else if (ch === "}") {
            delta--;
        }
    });
    return delta;
}

function readTomlQuotedString(
    input: string,
    startIdx: number,
): { value: string; nextIdx: number } | null {
    const quote = input.charAt(startIdx);
    if (quote !== '"' && quote !== "'") {
        return null;
    }
    let out = "";
    let i = startIdx + 1;
    while (i < input.length) {
        const ch = input.charAt(i);
        if (quote === '"' && ch === "\\" && i + 1 < input.length) {
            const next = input.charAt(i + 1);
            out += next === "n" ? "\n" : next === "t" ? "\t" : next;
            i += 2;
            continue;
        }
        if (ch === quote) {
            return { value: out, nextIdx: i + 1 };
        }
        out += ch;
        i++;
    }
    return null;
}

function parseTomlStringLiteral(raw: string): string | null {
    const trimmed = raw.trim();
    if (trimmed.length < 2) {
        return null;
    }
    const parsed = readTomlQuotedString(trimmed, 0);
    if (!parsed || parsed.nextIdx !== trimmed.length) {
        return null;
    }
    return parsed.value;
}

function skipHorizontalSpace(input: string, idx: number): number {
    let i = idx;
    while (i < input.length && (input.charAt(i) === " " || input.charAt(i) === "\t")) {
        i++;
    }
    return i;
}

function readTomlKeyToken(
    input: string,
    startIdx: number,
): { key: string; nextIdx: number } | null {
    if (startIdx >= input.length) {
        return null;
    }
    const ch = input.charAt(startIdx);
    if (ch === '"' || ch === "'") {
        const quoted = readTomlQuotedString(input, startIdx);
        return quoted ? { key: quoted.value, nextIdx: quoted.nextIdx } : null;
    }
    let i = startIdx;
    while (i < input.length && /[A-Za-z0-9_-]/.test(input.charAt(i))) {
        i++;
    }
    const key = input.slice(startIdx, i);
    return key ? { key, nextIdx: i } : null;
}

function parseTomlHeaderSegments(header: string): string[] {
    const segments: string[] = [];
    let i = 0;
    const len = header.length;

    while (i < len) {
        i = skipHorizontalSpace(header, i);
        if (i >= len) {
            break;
        }
        const ch = header.charAt(i);
        if (ch === '"' || ch === "'") {
            const quoted = readTomlQuotedString(header, i);
            if (!quoted) {
                return [];
            }
            segments.push(quoted.value);
            i = quoted.nextIdx;
        } else {
            const start = i;
            while (
                i < len &&
                header.charAt(i) !== "." &&
                header.charAt(i) !== " " &&
                header.charAt(i) !== "\t"
            ) {
                i++;
            }
            const bare = header.slice(start, i);
            if (!bare) {
                return [];
            }
            segments.push(bare);
        }
        i = skipHorizontalSpace(header, i);
        if (i < len) {
            if (header.charAt(i) !== ".") {
                return [];
            }
            i++;
        }
    }

    return segments;
}

function splitTopLevelTomlKeyValue(line: string): { key: string; value: string } | null {
    const keyToken = readTomlKeyToken(line, skipHorizontalSpace(line, 0));
    if (!keyToken) {
        return null;
    }
    const eqIdx = skipHorizontalSpace(line, keyToken.nextIdx);
    if (eqIdx >= line.length || line.charAt(eqIdx) !== "=") {
        return null;
    }
    return { key: keyToken.key, value: line.slice(eqIdx + 1).trim() };
}

function parseInlineTomlTable(
    inner: string,
): Map<string, { raw: string; stringValue: string | null }> {
    const result = new Map<string, { raw: string; stringValue: string | null }>();
    let i = 0;
    const len = inner.length;

    while (i < len) {
        while (i < len && /[\s,]/.test(inner.charAt(i))) {
            i++;
        }
        if (i >= len) {
            break;
        }

        const keyToken = readTomlKeyToken(inner, i);
        if (!keyToken) {
            if (inner.charAt(i) === '"' || inner.charAt(i) === "'") {
                break;
            }
            while (i < len && inner.charAt(i) !== ",") {
                i++;
            }
            continue;
        }
        i = skipHorizontalSpace(inner, keyToken.nextIdx);
        if (i >= len || inner.charAt(i) !== "=") {
            break;
        }
        const valStart = skipHorizontalSpace(inner, i + 1);

        let braceDepth = 0;
        let bracketDepth = 0;
        i = scanUnquotedToml(inner, valStart, (c) => {
            if (c === "{") {
                braceDepth++;
            } else if (c === "}") {
                braceDepth = Math.max(0, braceDepth - 1);
            } else if (c === "[") {
                bracketDepth++;
            } else if (c === "]") {
                bracketDepth = Math.max(0, bracketDepth - 1);
            } else if (c === "," && braceDepth === 0 && bracketDepth === 0) {
                return false;
            }
        });

        const rawValue = inner.slice(valStart, i).trim();
        result.set(keyToken.key, {
            raw: rawValue,
            stringValue: parseTomlStringLiteral(rawValue),
        });
        if (i < len && inner.charAt(i) === ",") {
            i++;
        }
    }

    return result;
}

function classifyDepTableSection(segment: string): "direct" | "dev" | null {
    if (segment === "dependencies" || segment === "build-dependencies") {
        return "direct";
    }
    if (segment === "dev-dependencies") {
        return "dev";
    }
    return null;
}

type CargoTableMode =
    | { kind: "none" }
    | { kind: "deps"; section: "direct" | "dev" }
    | {
          kind: "subdep";
          section: "direct" | "dev";
          keyName: string;
          packageName?: string;
          version?: string;
          isLocalOrGit: boolean;
      };

function classifyCargoHeader(header: string): CargoTableMode {
    const segs = parseTomlHeaderSegments(header.trim());
    if (segs.length === 0) {
        return { kind: "none" };
    }
    if (segs.length === 1) {
        const section = classifyDepTableSection(segs[0]!);
        return section ? { kind: "deps", section } : { kind: "none" };
    }
    if (segs.length === 2) {
        if (segs[0] === "workspace") {
            const section = classifyDepTableSection(segs[1]!);
            return section ? { kind: "deps", section } : { kind: "none" };
        }
        const section = classifyDepTableSection(segs[0]!);
        return section
            ? { kind: "subdep", section, keyName: segs[1]!, isLocalOrGit: false }
            : { kind: "none" };
    }
    if (segs.length === 3) {
        if (segs[0] === "workspace") {
            const section = classifyDepTableSection(segs[1]!);
            if (section) {
                return { kind: "subdep", section, keyName: segs[2]!, isLocalOrGit: false };
            }
        }
        if (segs[0] === "target") {
            const section = classifyDepTableSection(segs[2]!);
            if (section) {
                return { kind: "deps", section };
            }
        }
        return { kind: "none" };
    }
    if (segs.length === 4 && segs[0] === "target") {
        const section = classifyDepTableSection(segs[2]!);
        if (section) {
            return { kind: "subdep", section, keyName: segs[3]!, isLocalOrGit: false };
        }
    }
    return { kind: "none" };
}

function collectLogicalTomlLines(content: string): string[] {
    let pendingLine = "";
    let pendingBraceBalance = 0;
    const logicalLines: string[] = [];

    for (const raw of content.split(/\r?\n/)) {
        const stripped = stripTomlComment(raw).trim();
        if (!stripped) {
            continue;
        }
        if (pendingLine) {
            pendingLine += ` ${stripped}`;
            pendingBraceBalance += countBraceDelta(stripped);
            if (pendingBraceBalance <= 0) {
                logicalLines.push(pendingLine);
                pendingLine = "";
                pendingBraceBalance = 0;
            }
            continue;
        }
        const delta = countBraceDelta(stripped);
        if (delta > 0) {
            pendingLine = stripped;
            pendingBraceBalance = delta;
            continue;
        }
        logicalLines.push(stripped);
    }
    if (pendingLine) {
        logicalLines.push(pendingLine);
    }
    return logicalLines;
}

/**
 * Parses Cargo.toml `[dependencies]`, `[dev-dependencies]`, `[build-dependencies]`,
 * `[workspace.dependencies]`, target-scoped dependency tables (`[target.'...'.dependencies]`),
 * and sub-table entries (including quoted keys and target sub-tables).
 */
export function parseCargoToml(
    content: string,
    manifestPath = "Cargo.toml",
    repo = "",
): ParsedManifestDependency[] {
    const out: ParsedManifestDependency[] = [];
    let mode: CargoTableMode = { kind: "none" };

    const pushCargoDep = (section: "direct" | "dev", name: string, spec: string): void => {
        out.push({
            repo,
            manifest: manifestPath,
            ecosystem: "cargo",
            name,
            section,
            currentSpec: spec,
            currentVersion: extractConcreteCargoVersion(spec),
        });
    };

    const flushSubdep = (): void => {
        if (mode.kind === "subdep" && mode.version && !mode.isLocalOrGit) {
            pushCargoDep(mode.section, mode.packageName ?? mode.keyName, mode.version);
        }
    };

    for (const line of collectLogicalTomlLines(content)) {
        if (line.startsWith("[[")) {
            flushSubdep();
            mode = { kind: "none" };
            continue;
        }
        if (line.startsWith("[") && line.endsWith("]")) {
            flushSubdep();
            mode = classifyCargoHeader(line.slice(1, -1));
            continue;
        }

        const kv = splitTopLevelTomlKeyValue(line);
        if (!kv) {
            continue;
        }
        const { key, value } = kv;

        if (mode.kind === "subdep") {
            if (key === "version") {
                const str = parseTomlStringLiteral(value);
                if (str) {
                    mode.version = str;
                }
            } else if (key === "package") {
                const str = parseTomlStringLiteral(value);
                if (str) {
                    mode.packageName = str;
                }
            } else if (key === "git" || key === "path") {
                mode.isLocalOrGit = true;
            }
            continue;
        }

        if (mode.kind !== "deps") {
            continue;
        }

        const directSpec = parseTomlStringLiteral(value);
        if (directSpec) {
            pushCargoDep(mode.section, key, directSpec);
            continue;
        }

        if (value.startsWith("{") && value.endsWith("}")) {
            const fields = parseInlineTomlTable(value.slice(1, -1));
            const version = fields.get("version")?.stringValue ?? null;
            if (!version || fields.has("git") || fields.has("path")) {
                continue;
            }
            pushCargoDep(mode.section, fields.get("package")?.stringValue ?? key, version);
        }
    }

    flushSubdep();
    return out;
}
