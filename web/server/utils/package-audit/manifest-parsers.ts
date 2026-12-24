import type { PackageEcosystem } from "../../../shared/types/source-control";
import { isRecord } from "../env";
import { extractConcreteCargoVersion, extractConcreteNpmVersion, parseSemver } from "./semver";

export interface ParsedManifestDependency {
    repo: string;
    manifest: string;
    ecosystem: PackageEcosystem;
    name: string;
    section: "direct" | "dev" | "indirect";
    currentSpec: string;
    currentVersion: string | null;
}

interface GoReplaceRule {
    oldPath: string;
    oldVersion?: string;
    newTarget: string;
    newVersion?: string;
    isLocal: boolean;
}

function parseGoReplaceRule(code: string): GoReplaceRule | null {
    const arrowIdx = code.indexOf("=>");
    if (arrowIdx <= 0) {
        return null;
    }
    const leftTokens = code.slice(0, arrowIdx).trim().split(/\s+/).filter(Boolean);
    const rightTokens = code
        .slice(arrowIdx + 2)
        .trim()
        .split(/\s+/)
        .filter(Boolean);
    if (leftTokens.length === 0 || rightTokens.length === 0) {
        return null;
    }
    const oldPath = leftTokens[0]!;
    const oldVersion = leftTokens[1];
    const newTarget = rightTokens[0]!;
    const newVersion = rightTokens[1];
    const isLocal =
        !newVersion ||
        newTarget.startsWith("./") ||
        newTarget.startsWith("../") ||
        newTarget.startsWith("/");
    return {
        oldPath,
        oldVersion,
        newTarget,
        newVersion,
        isLocal,
    };
}

function parseGoRequireEntry(line: string, repo: string): ParsedManifestDependency | null {
    const commentIdx = line.indexOf("//");
    const comment = commentIdx >= 0 ? line.slice(commentIdx + 2) : "";
    const codePart = (commentIdx >= 0 ? line.slice(0, commentIdx) : line).trim();
    const parts = codePart.split(/\s+/);
    if (parts.length < 2) {
        return null;
    }
    const name = parts[0]!;
    const version = parts[1]!;
    if (!name || !version.startsWith("v")) {
        return null;
    }
    const isIndirect = /\bindirect\b/i.test(comment);
    return {
        repo,
        manifest: "go.mod",
        ecosystem: "go",
        name,
        section: isIndirect ? "indirect" : "direct",
        currentSpec: version,
        currentVersion: parseSemver(version) ? version : null,
    };
}

export function parseGoMod(content: string, repo = ""): ParsedManifestDependency[] {
    const out: ParsedManifestDependency[] = [];
    const replaces: GoReplaceRule[] = [];
    const lines = content.split(/\r?\n/);
    let blockMode: "none" | "require" | "replace" = "none";

    for (const rawLine of lines) {
        const trimmed = rawLine.trim();
        if (!trimmed || trimmed.startsWith("//")) {
            continue;
        }
        const commentIdx = trimmed.indexOf("//");
        const code = (commentIdx >= 0 ? trimmed.slice(0, commentIdx) : trimmed).trim();
        if (!code) {
            continue;
        }

        if (blockMode === "require") {
            if (code === ")") {
                blockMode = "none";
                continue;
            }
            const parsed = parseGoRequireEntry(trimmed, repo);
            if (parsed) {
                out.push(parsed);
            }
            continue;
        }
        if (blockMode === "replace") {
            if (code === ")") {
                blockMode = "none";
                continue;
            }
            const rule = parseGoReplaceRule(code);
            if (rule) {
                replaces.push(rule);
            }
            continue;
        }

        if (/^require\s*\($/.test(code)) {
            blockMode = "require";
            continue;
        }
        if (/^replace\s*\($/.test(code)) {
            blockMode = "replace";
            continue;
        }
        if (code.startsWith("require ")) {
            const rest = trimmed.slice(trimmed.indexOf("require") + "require".length).trim();
            const parsed = parseGoRequireEntry(rest, repo);
            if (parsed) {
                out.push(parsed);
            }
            continue;
        }
        if (code.startsWith("replace ")) {
            const rule = parseGoReplaceRule(code.slice("replace ".length).trim());
            if (rule) {
                replaces.push(rule);
            }
        }
    }

    if (replaces.length === 0) {
        return out;
    }

    const resolved: ParsedManifestDependency[] = [];
    for (const dep of out) {
        const matchedRule =
            replaces.find((r) => r.oldPath === dep.name && r.oldVersion === dep.currentSpec) ??
            replaces.find((r) => r.oldPath === dep.name && !r.oldVersion);
        if (!matchedRule) {
            resolved.push(dep);
            continue;
        }
        if (matchedRule.isLocal || !matchedRule.newVersion) {
            continue;
        }
        resolved.push({
            ...dep,
            name: matchedRule.newTarget,
            currentSpec: matchedRule.newVersion,
            currentVersion: parseSemver(matchedRule.newVersion) ? matchedRule.newVersion : null,
        });
    }

    return resolved;
}

export function parsePackageJson(
    content: string,
    manifestPath: string,
    repo = "",
): ParsedManifestDependency[] {
    let parsed: unknown;
    try {
        parsed = JSON.parse(content);
    } catch {
        return [];
    }
    if (!isRecord(parsed)) {
        return [];
    }

    const out: ParsedManifestDependency[] = [];
    const sections: Array<{ key: "dependencies" | "devDependencies"; section: "direct" | "dev" }> =
        [
            { key: "dependencies", section: "direct" },
            { key: "devDependencies", section: "dev" },
        ];

    for (const { key, section } of sections) {
        const map = parsed[key];
        if (!isRecord(map)) {
            continue;
        }
        for (const [name, rawSpec] of Object.entries(map)) {
            if (typeof rawSpec !== "string") {
                continue;
            }
            out.push({
                repo,
                manifest: manifestPath,
                ecosystem: "npm",
                name,
                section,
                currentSpec: rawSpec,
                currentVersion: extractConcreteNpmVersion(rawSpec),
            });
        }
    }

    return out;
}

function stripTomlComment(line: string): string {
    let inDouble = false;
    let inSingle = false;
    let escaped = false;
    for (let i = 0; i < line.length; i++) {
        const ch = line.charAt(i);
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
        } else if (ch === "'") {
            inSingle = true;
        } else if (ch === "#") {
            return line.slice(0, i);
        }
    }
    return line;
}

function countBraceDelta(line: string): number {
    let delta = 0;
    let inDouble = false;
    let inSingle = false;
    let escaped = false;
    for (let i = 0; i < line.length; i++) {
        const ch = line.charAt(i);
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
        } else if (ch === "'") {
            inSingle = true;
        } else if (ch === "{") {
            delta++;
        } else if (ch === "}") {
            delta--;
        }
    }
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

function parseTomlHeaderSegments(header: string): string[] {
    const segments: string[] = [];
    let i = 0;
    const len = header.length;

    while (i < len) {
        while (i < len && (header.charAt(i) === " " || header.charAt(i) === "\t")) {
            i++;
        }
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
        while (i < len && (header.charAt(i) === " " || header.charAt(i) === "\t")) {
            i++;
        }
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
    let i = 0;
    const len = line.length;
    while (i < len && (line.charAt(i) === " " || line.charAt(i) === "\t")) {
        i++;
    }
    if (i >= len) {
        return null;
    }
    let key: string;
    const first = line.charAt(i);
    if (first === '"' || first === "'") {
        const quoted = readTomlQuotedString(line, i);
        if (!quoted) {
            return null;
        }
        key = quoted.value;
        i = quoted.nextIdx;
    } else {
        const start = i;
        while (i < len && /[A-Za-z0-9_-]/.test(line.charAt(i))) {
            i++;
        }
        key = line.slice(start, i);
        if (!key) {
            return null;
        }
    }
    while (i < len && (line.charAt(i) === " " || line.charAt(i) === "\t")) {
        i++;
    }
    if (i >= len || line.charAt(i) !== "=") {
        return null;
    }
    const value = line.slice(i + 1).trim();
    return { key, value };
}

function parseInlineTomlTable(
    inner: string,
): Map<string, { raw: string; stringValue: string | null }> {
    const result = new Map<string, { raw: string; stringValue: string | null }>();
    let i = 0;
    const len = inner.length;

    while (i < len) {
        while (
            i < len &&
            (inner.charAt(i) === " " ||
                inner.charAt(i) === "\t" ||
                inner.charAt(i) === "\r" ||
                inner.charAt(i) === "\n" ||
                inner.charAt(i) === ",")
        ) {
            i++;
        }
        if (i >= len) {
            break;
        }

        let key: string;
        const ch = inner.charAt(i);
        if (ch === '"' || ch === "'") {
            const quoted = readTomlQuotedString(inner, i);
            if (!quoted) {
                break;
            }
            key = quoted.value;
            i = quoted.nextIdx;
        } else {
            const keyStart = i;
            while (i < len && /[A-Za-z0-9_-]/.test(inner.charAt(i))) {
                i++;
            }
            key = inner.slice(keyStart, i);
            if (!key) {
                while (i < len && inner.charAt(i) !== ",") {
                    i++;
                }
                continue;
            }
        }

        while (i < len && (inner.charAt(i) === " " || inner.charAt(i) === "\t")) {
            i++;
        }
        if (i >= len || inner.charAt(i) !== "=") {
            break;
        }
        i++;
        while (i < len && (inner.charAt(i) === " " || inner.charAt(i) === "\t")) {
            i++;
        }

        const valStart = i;
        let braceDepth = 0;
        let bracketDepth = 0;
        let inDouble = false;
        let inSingle = false;
        let escaped = false;
        while (i < len) {
            const c = inner.charAt(i);
            if (escaped) {
                escaped = false;
                i++;
                continue;
            }
            if (inDouble) {
                if (c === "\\") {
                    escaped = true;
                } else if (c === '"') {
                    inDouble = false;
                }
                i++;
                continue;
            }
            if (inSingle) {
                if (c === "'") {
                    inSingle = false;
                }
                i++;
                continue;
            }
            if (c === '"') {
                inDouble = true;
            } else if (c === "'") {
                inSingle = true;
            } else if (c === "{") {
                braceDepth++;
            } else if (c === "}") {
                braceDepth = Math.max(0, braceDepth - 1);
            } else if (c === "[") {
                bracketDepth++;
            } else if (c === "]") {
                bracketDepth = Math.max(0, bracketDepth - 1);
            } else if (c === "," && braceDepth === 0 && bracketDepth === 0) {
                break;
            }
            i++;
        }

        const rawValue = inner.slice(valStart, i).trim();
        result.set(key, {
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
    const lines = content.split(/\r?\n/);

    type TableMode =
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

    let mode: TableMode = { kind: "none" };

    const flushSubdep = (): void => {
        if (mode.kind !== "subdep") {
            return;
        }
        if (mode.version && !mode.isLocalOrGit) {
            const crateName = mode.packageName ?? mode.keyName;
            out.push({
                repo,
                manifest: manifestPath,
                ecosystem: "cargo",
                name: crateName,
                section: mode.section,
                currentSpec: mode.version,
                currentVersion: extractConcreteCargoVersion(mode.version),
            });
        }
    };

    const classifyHeader = (header: string): TableMode => {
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
            if (section) {
                return {
                    kind: "subdep",
                    section,
                    keyName: segs[1]!,
                    isLocalOrGit: false,
                };
            }
            return { kind: "none" };
        }
        if (segs.length === 3) {
            if (segs[0] === "workspace") {
                const section = classifyDepTableSection(segs[1]!);
                if (section) {
                    return {
                        kind: "subdep",
                        section,
                        keyName: segs[2]!,
                        isLocalOrGit: false,
                    };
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
                return {
                    kind: "subdep",
                    section,
                    keyName: segs[3]!,
                    isLocalOrGit: false,
                };
            }
        }
        return { kind: "none" };
    };

    let pendingLine = "";
    let pendingBraceBalance = 0;
    const logicalLines: string[] = [];
    for (const raw of lines) {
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

    for (const line of logicalLines) {
        if (line.startsWith("[[")) {
            flushSubdep();
            mode = { kind: "none" };
            continue;
        }
        if (line.startsWith("[") && line.endsWith("]")) {
            flushSubdep();
            mode = classifyHeader(line.slice(1, -1));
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
            out.push({
                repo,
                manifest: manifestPath,
                ecosystem: "cargo",
                name: key,
                section: mode.section,
                currentSpec: directSpec,
                currentVersion: extractConcreteCargoVersion(directSpec),
            });
            continue;
        }

        if (value.startsWith("{") && value.endsWith("}")) {
            const fields = parseInlineTomlTable(value.slice(1, -1));
            const version = fields.get("version")?.stringValue ?? null;
            const hasGitOrPath = fields.has("git") || fields.has("path");
            if (!version || hasGitOrPath) {
                continue;
            }
            const renamed = fields.get("package")?.stringValue ?? null;
            out.push({
                repo,
                manifest: manifestPath,
                ecosystem: "cargo",
                name: renamed ?? key,
                section: mode.section,
                currentSpec: version,
                currentVersion: extractConcreteCargoVersion(version),
            });
        }
    }

    flushSubdep();
    return out;
}
