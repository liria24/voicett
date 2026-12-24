import { resolve } from "node:path";

import { defineVitestProject } from "@nuxt/test-utils/config";
import unimport from "unimport/unplugin";
import type { Alias } from "vite";
import { defineConfig } from "vitest/config";

const root = `${import.meta.dirname}/`;

function isAliasEntry(value: unknown): value is Alias {
    return (
        typeof value === "object" &&
        value !== null &&
        "find" in value &&
        "replacement" in value &&
        (typeof value.find === "string" ||
            (typeof value.find === "object" && value.find !== null && "exec" in value.find)) &&
        typeof value.replacement === "string"
    );
}

const capturedNuxtAliases: Alias[] = [];

const nuxtProject = await defineVitestProject({
    root,
    test: {
        name: "nuxt",
        fsModuleCache: process.platform !== "win32",
        include: ["tests/nuxt/**/*.test.ts"],
        environment: "nuxt",
        environmentOptions: {
            nuxt: {
                rootDir: resolve(import.meta.dirname, "tests/fixtures/runtime"),
                domEnvironment: "happy-dom",
                overrides: {
                    hooks: {
                        "vite:configResolved"(
                            viteConfig: { resolve?: { alias?: unknown } },
                            { isClient }: { isClient: boolean },
                        ) {
                            if (!isClient || !Array.isArray(viteConfig.resolve?.alias)) {
                                return;
                            }
                            for (const entry of viteConfig.resolve.alias) {
                                if (isAliasEntry(entry)) {
                                    capturedNuxtAliases.push(entry);
                                }
                            }
                        },
                    },
                },
            },
        },
    },
});

function normalizeAliases(raw: unknown): Alias[] {
    if (Array.isArray(raw)) {
        return raw.filter(isAliasEntry);
    }
    if (typeof raw !== "object" || raw === null) {
        return [];
    }
    const result: Alias[] = [];
    for (const [find, replacement] of Object.entries(raw)) {
        if (typeof replacement === "string") {
            result.push({ find, replacement });
        }
    }
    return result;
}

const existingAliases = normalizeAliases(nuxtProject.resolve?.alias);

function stripNonCloneableNuxtOverrides(project: { test?: { environmentOptions?: unknown } }) {
    const envOptions = project.test?.environmentOptions;
    if (typeof envOptions !== "object" || envOptions === null || !("nuxt" in envOptions)) {
        return;
    }
    const nuxtOptions = envOptions.nuxt;
    if (typeof nuxtOptions !== "object" || nuxtOptions === null) {
        return;
    }
    const cleanNuxt = Object.fromEntries(
        Object.entries(nuxtOptions).filter(([key]) => key !== "overrides"),
    );
    if (project.test) {
        project.test.environmentOptions = { ...envOptions, nuxt: cleanNuxt };
    }
}

stripNonCloneableNuxtOverrides(nuxtProject);

nuxtProject.resolve = {
    ...nuxtProject.resolve,
    alias: [...existingAliases, ...capturedNuxtAliases],
};

export default defineConfig({
    envDir: false,
    test: {
        projects: [
            {
                plugins: [
                    unimport.vite({
                        include: /\/app\/(?:utils|composables)\/.*\.ts$/,
                        presets: ["vue"],
                    }),
                ],
                resolve: {
                    dedupe: ["vue"],
                    alias: {
                        "~~": root,
                        "~": `${root}app`,
                        "#server": `${root}server`,
                    },
                },
                test: {
                    name: "node",
                    include: ["tests/**/*.test.ts"],
                    exclude: ["tests/nuxt/**", "tests/browser/**", "tests/fixtures/**"],
                },
            },
            nuxtProject,
        ],
    },
});
