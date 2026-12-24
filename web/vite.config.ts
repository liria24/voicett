import { existsSync, readFileSync } from "node:fs";

import cloudflareConfig from "@cloudflare/oxlint-config/vite-plus";
import { defineConfig } from "vite-plus";

const strippedPrefixes = ["react/", "jsx-a11y/"];
const strippedRules = new Set(["@nkzw/require-use-effect-arguments", "eslint/curly"]);

const baseRules = Object.fromEntries(
    Object.entries(cloudflareConfig.rules ?? {}).filter(
        ([name]) =>
            !strippedRules.has(name) && !strippedPrefixes.some((prefix) => name.startsWith(prefix)),
    ),
);

const autoImportMessage = "Use the Nuxt auto-import directly.";

const readAutoImportPaths = (declarationUrl: URL) => {
    if (!existsSync(declarationUrl)) {
        return [];
    }

    const declarations = readFileSync(declarationUrl, "utf8");
    const paths = new Map<string, Set<string>>();

    for (const [, specifiers, source] of declarations.matchAll(
        /^export \{ (.+) \} from '([^']+)';$/gm,
    )) {
        if (!source || !specifiers || source.startsWith(".")) {
            continue;
        }

        const names = specifiers.split(", ").filter((specifier) => !specifier.includes(" "));
        if (names.length === 0) {
            continue;
        }

        const sources = source.startsWith("#app/") ? [source, "#app", "nuxt/app"] : [source];
        for (const name of sources) {
            let bucket = paths.get(name);
            if (!bucket) {
                bucket = new Set();
                paths.set(name, bucket);
            }
            for (const specifier of names) {
                bucket.add(specifier);
            }
        }
    }

    return Array.from(paths, ([name, importNames]) => ({
        name,
        importNames: Array.from(importNames),
        message: autoImportMessage,
    }));
};

const nuxtDirectory = new URL(".nuxt/", import.meta.url);
const appAutoImportPaths = readAutoImportPaths(new URL("imports.d.ts", nuxtDirectory));
const appImportRestrictions = {
    paths: [{ name: "#imports", message: autoImportMessage }, ...appAutoImportPaths],
};

export default defineConfig({
    fmt: {
        tabWidth: 4,
        semi: true,
        singleQuote: false,
        printWidth: 100,
        sortImports: {},
        sortPackageJson: {},
        ignorePatterns: [
            ".nuxt/**",
            ".output/**",
            ".vitehub/**",
            ".wrangler/**",
            ".tmp/**",
            "node_modules/**",
            "server/databases/default/migrations/**",
        ],
        overrides: [{ files: ["**/*.yml", "**/*.yaml", "**/*.md"], options: { tabWidth: 2 } }],
    },
    lint: {
        ...cloudflareConfig,
        plugins: (cloudflareConfig.plugins ?? []).filter(
            (plugin) => plugin !== "react" && plugin !== "jsx-a11y",
        ),
        ignorePatterns: [
            ".nuxt/**",
            ".output/**",
            ".vitehub/**",
            ".wrangler/**",
            ".tmp/**",
            "node_modules/**",
        ],
        rules: {
            ...baseRules,
            curly: ["error", "all"],
            "@nkzw/no-instanceof": "off",
            "quality/no-chained-type-assertions": "off",
            "quality/no-conditional-empty-object-spread": "off",
            "quality/no-reflect-get": "off",
            "quality/no-unknown-returns": "off",
            "quality/no-unsafe-dictionary-type": "off",
            "typescript/array-type": "off",
            "typescript/no-non-null-assertion": "off",
            "typescript/no-unsafe-type-assertion": "off",
            "unicorn/catch-error-name": "off",
            "unicorn/consistent-function-scoping": "off",
            "unicorn/numeric-separators-style": "off",
            "unicorn/text-encoding-identifier-case": "off",
        },
        overrides: [
            ...(cloudflareConfig.overrides ?? []),
            {
                files: ["**/*.vue"],
                rules: {
                    "no-undef": "off",
                },
            },
            {
                files: ["app/**/*.{ts,vue}"],
                rules: {
                    "no-restricted-imports": ["error", appImportRestrictions],
                },
            },
            {
                // Unit tests import admin-cache directly outside Nuxt auto-imports until Vitest/unimport migration.
                files: ["app/utils/admin-cache.ts"],
                rules: {
                    "no-restricted-imports": "off",
                },
            },
            {
                files: ["**/*.{ts,tsx,mts,cts,vue}"],
                rules: {
                    "typescript/no-explicit-any": "error",
                },
            },
        ],
    },
});
