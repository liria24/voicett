import { describe, expect, test } from "bun:test";

import {
    applyCanonicalFixes,
    checkContentForCanonicalClasses,
} from "../scripts/check-tailwind-canonical";
import type { DesignSystemLike } from "../scripts/check-tailwind-canonical";

function createFakeDesignSystem(replacements: Record<string, string>): DesignSystemLike {
    return {
        candidatesToCss(classes) {
            return classes.map((cls) => (cls in replacements ? `.${cls}{}` : null));
        },
        canonicalizeCandidates(candidates) {
            return candidates.map((cls) => replacements[cls] ?? cls);
        },
    };
}

describe("check-tailwind-canonical", () => {
    test("detects and fixes non-canonical Tailwind classes in Vue templates and TS ui maps", () => {
        const ds = createFakeDesignSystem({
            "bg-[var(--ui-bg)]": "bg-(--ui-bg)",
            "min-w-[172px]": "min-w-43",
        });

        const vue = `<template>\n  <div class="flex bg-[var(--ui-bg)]" :class="ok ? 'min-w-[172px]' : ''" />\n</template>\n`;
        const issues = checkContentForCanonicalClasses(vue, "Sample.vue", ds);
        expect(issues).toHaveLength(2);
        expect(issues[0]?.original).toBe("bg-[var(--ui-bg)]");
        expect(issues[0]?.canonical).toBe("bg-(--ui-bg)");
        expect(issues[1]?.original).toBe("min-w-[172px]");
        expect(issues[1]?.canonical).toBe("min-w-43");

        const fixed = applyCanonicalFixes(vue, issues);
        expect(fixed).toBe(
            `<template>\n  <div class="flex bg-(--ui-bg)" :class="ok ? 'min-w-43' : ''" />\n</template>\n`,
        );
    });
});
