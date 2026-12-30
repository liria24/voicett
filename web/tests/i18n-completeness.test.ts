import { readdirSync, readFileSync } from "node:fs";
import { join, relative, resolve } from "node:path";

import { describe, expect, test } from "vitest";

const WEB_ROOT = resolve(import.meta.dirname, "..");
const APP_DIR = join(WEB_ROOT, "app");
const EN_SEGMENTS_DIR = join(WEB_ROOT, "locales/en/segments");

const TAGGED_T_RE = /(?<![\w$])t`((?:\\.|[^`\\])*)`/gs;
const INTERPOLATION_RE = /\$\{([^}]+)\}/g;
const PLACEHOLDER_RE = /\{([a-zA-Z0-9_]+)\}/g;

interface SegmentRecord {
    hash?: string;
    source?: string;
    text?: string;
}

function collectFiles(dir: string, exts: readonly string[]): string[] {
    const results: string[] = [];
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
        const full = join(dir, entry.name);
        if (entry.isDirectory()) {
            results.push(...collectFiles(full, exts));
        } else if (exts.some((ext) => entry.name.endsWith(ext))) {
            results.push(full);
        }
    }
    return results;
}

function extractPlaceholders(value: string): string[] {
    const found = new Set<string>();
    for (const match of value.matchAll(PLACEHOLDER_RE)) {
        if (match[1]) {
            found.add(match[1]);
        }
    }
    return [...found].sort();
}

describe("i18n English catalog completeness", () => {
    test("every t`...` message in web/app/ has a non-empty English translation preserving placeholders", () => {
        const segmentFiles = collectFiles(EN_SEGMENTS_DIR, [".json"]);
        const catalog = new Map<string, { text: string; file: string }>();
        const emptySegments: string[] = [];

        for (const file of segmentFiles) {
            const parsed = JSON.parse(readFileSync(file, "utf8")) as SegmentRecord;
            const rel = relative(WEB_ROOT, file);
            if (!parsed.source || !parsed.text || parsed.text.trim().length === 0) {
                emptySegments.push(rel);
                continue;
            }
            catalog.set(parsed.source, { text: parsed.text, file: rel });
        }

        expect(emptySegments, "English segment files must have non-empty source and text").toEqual(
            [],
        );

        const sourceFiles = collectFiles(APP_DIR, [".vue", ".ts"]);
        const missing: string[] = [];
        const mismatchedPlaceholders: string[] = [];
        let checkedMessages = 0;

        for (const file of sourceFiles) {
            const content = readFileSync(file, "utf8");
            const rel = relative(WEB_ROOT, file);
            for (const match of content.matchAll(TAGGED_T_RE)) {
                const raw = match[1] ?? "";
                const normalized = raw.replaceAll(
                    INTERPOLATION_RE,
                    (_full, expr: string) => `{${expr.trim()}}`,
                );
                checkedMessages++;
                const entry = catalog.get(normalized);
                if (!entry) {
                    missing.push(`${rel}: ${normalized}`);
                    continue;
                }
                const expectedPlaceholders = extractPlaceholders(normalized);
                const actualPlaceholders = extractPlaceholders(entry.text);
                if (expectedPlaceholders.join(",") !== actualPlaceholders.join(",")) {
                    mismatchedPlaceholders.push(
                        `${rel} (${entry.file}): expected [${expectedPlaceholders.join(", ")}] got [${actualPlaceholders.join(", ")}]`,
                    );
                }
            }
        }

        expect(checkedMessages).toBeGreaterThan(200);
        expect(missing, "All t`...` messages must be translated in locales/en/segments/").toEqual(
            [],
        );
        expect(
            mismatchedPlaceholders,
            "English translations must preserve all interpolation placeholders",
        ).toEqual([]);
    });
});
