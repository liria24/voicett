import type { PackageEcosystem } from "../../../shared/types/source-control";
import { isRecord } from "../env";
import { extractConcreteNpmVersion, parseSemver } from "./semver";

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
