import { createRequire } from "node:module";

import type { Page } from "playwright";

export interface AxeNodeSummary {
    target: string[];
    failureSummary?: string;
}

export interface AxeViolationSummary {
    id: string;
    impact?: string | null;
    help: string;
    nodes: AxeNodeSummary[];
}

interface AxeRunResult {
    violations: AxeViolationSummary[];
}

const require = createRequire(import.meta.url);
const axeScriptPath = require.resolve("axe-core");

export async function runAxeAudit(page: Page): Promise<AxeViolationSummary[]> {
    await page.addScriptTag({ path: axeScriptPath });
    const result = await page.evaluate(async (): Promise<AxeRunResult> => {
        const axe = (
            globalThis as unknown as {
                axe: {
                    run: (
                        context: Document,
                        options: { runOnly: { type: string; values: string[] } },
                    ) => Promise<AxeRunResult>;
                };
            }
        ).axe;
        return axe.run(document, {
            runOnly: {
                type: "tag",
                values: ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"],
            },
        });
    });
    return result.violations;
}

export function attachRuntimeErrorCollector(page: Page, expected404Path?: string): string[] {
    const errors: string[] = [];
    page.on("pageerror", (err) => errors.push(`pageerror: ${err.message}`));
    page.on("console", (msg) => {
        if (msg.type() === "error") {
            const text = msg.text();
            if (
                expected404Path &&
                text.includes("status of 404") &&
                text.includes(expected404Path)
            ) {
                return;
            }
            errors.push(`console.error: ${text}`);
        }
    });
    return errors;
}
