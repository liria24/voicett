import { readdir, readFile, stat, writeFile } from "node:fs/promises";
import path from "node:path";
import { pathToFileURL } from "node:url";

import { __unstable__loadDesignSystem } from "@tailwindcss/node";
import type {
    Argument,
    CallExpression,
    Expression,
    FunctionBody,
    ObjectExpression,
    Program,
    PropertyKey,
    TemplateLiteral,
} from "oxc-parser";
import { parseSync, Visitor } from "oxc-parser";
import { parse as parseSfc } from "vue/compiler-sfc";

export interface CanonicalClassIssue {
    file: string;
    line: number;
    column: number;
    start: number;
    end: number;
    original: string;
    canonical: string;
}

export interface DesignSystemLike {
    candidatesToCss(classes: Array<string>): Array<string | null>;
    canonicalizeCandidates(candidates: Array<string>, options?: { rem?: number }): Array<string>;
}

interface TokenSpan {
    token: string;
    start: number;
    end: number;
}

type VueTemplateRoot = NonNullable<
    NonNullable<ReturnType<typeof parseSfc>["descriptor"]["template"]>["ast"]
>;
type VueTemplateNode = VueTemplateRoot | VueTemplateRoot["children"][number];

const DEFAULT_SCAN_ROOTS = ["app"] as const;
const DEFAULT_STYLESHEET = "app/assets/css/main.css";
const SKIPPED_DIRECTORIES = new Set(["node_modules", ".nuxt", ".output", ".vitehub", "dist"]);
const SUPPORTED_EXTENSIONS = new Set([".vue", ".ts", ".css"]);
const CLASS_HELPER_NAMES = new Set(["cn"]);
const VUE_NODE_ROOT = 0;
const VUE_NODE_ELEMENT = 1;
const VUE_NODE_SIMPLE_EXPRESSION = 4;
const VUE_NODE_ATTRIBUTE = 6;
const VUE_NODE_DIRECTIVE = 7;
const VUE_NODE_IF = 9;
const VUE_NODE_IF_BRANCH = 10;
const VUE_NODE_FOR = 11;

function createLineIndex(content: string): Array<number> {
    const starts = [0];
    for (let index = 0; index < content.length; index++) {
        if (content.charCodeAt(index) === 10) {
            starts.push(index + 1);
        }
    }
    return starts;
}

function getLineColumn(lineStarts: ReadonlyArray<number>, offset: number) {
    let low = 0;
    let high = lineStarts.length - 1;
    while (low <= high) {
        const mid = (low + high) >> 1;
        if ((lineStarts[mid] ?? 0) <= offset) {
            low = mid + 1;
        } else {
            high = mid - 1;
        }
    }
    const lineIndex = Math.max(0, high);
    const lineStart = lineStarts[lineIndex] ?? 0;
    return { line: lineIndex + 1, column: offset - lineStart + 1 };
}

function extractClassTokensFromSlice(
    content: string,
    sliceStart: number,
    sliceEnd: number,
    options: {
        skipLeadingBoundary?: boolean;
        skipTrailingBoundary?: boolean;
        skipEscapedTokens?: boolean;
    } = {},
): Array<TokenSpan> {
    if (sliceEnd <= sliceStart) {
        return [];
    }
    const raw = content.slice(sliceStart, sliceEnd);
    const matches = Array.from(raw.matchAll(/\S+/gu));
    if (matches.length === 0) {
        return [];
    }

    const hasLeadingWhitespace = /^\s/u.test(raw);
    const hasTrailingWhitespace = /\s$/u.test(raw);
    const startIdx = options.skipLeadingBoundary && !hasLeadingWhitespace ? 1 : 0;
    const endIdx =
        options.skipTrailingBoundary && !hasTrailingWhitespace
            ? matches.length - 1
            : matches.length;

    const spans: Array<TokenSpan> = [];
    for (let index = startIdx; index < endIdx; index++) {
        const match = matches[index];
        if (!match || match.index === undefined) {
            continue;
        }
        const token = match[0];
        if (options.skipEscapedTokens && token.includes("\\")) {
            continue;
        }
        spans.push({
            token,
            start: sliceStart + match.index,
            end: sliceStart + match.index + token.length,
        });
    }
    return spans;
}

function unwrapExpressionNode(node: Expression): Expression {
    if (
        node.type === "ParenthesizedExpression" ||
        node.type === "TSAsExpression" ||
        node.type === "TSSatisfiesExpression" ||
        node.type === "TSNonNullExpression" ||
        node.type === "TSTypeAssertion"
    ) {
        return unwrapExpressionNode(node.expression);
    }
    return node;
}

function unwrapArgument(arg: Argument): Expression {
    return arg.type === "SpreadElement" ? arg.argument : arg;
}

function getPropertyKeyName(key: PropertyKey): string | undefined {
    if (key.type === "Identifier") {
        return key.name;
    }
    if (key.type === "Literal" && typeof key.value === "string") {
        return key.value;
    }
    return undefined;
}

function isClassHelperCall(node: CallExpression): boolean {
    if (node.callee.type !== "Identifier") {
        return false;
    }
    return CLASS_HELPER_NAMES.has(node.callee.name);
}

function extractStringLiteralSpan(
    node: Expression,
    content: string,
    offsetShift: number,
    out: Array<TokenSpan>,
): boolean {
    if (node.type !== "Literal" || typeof node.value !== "string") {
        return false;
    }
    const start = node.start + offsetShift;
    const end = node.end + offsetShift;
    if (end - start < 2) {
        return true;
    }
    out.push(
        ...extractClassTokensFromSlice(content, start + 1, end - 1, { skipEscapedTokens: true }),
    );
    return true;
}

function extractTemplateLiteral(
    node: TemplateLiteral,
    content: string,
    offsetShift: number,
    out: Array<TokenSpan>,
) {
    for (let index = 0; index < node.quasis.length; index++) {
        const quasi = node.quasis[index];
        if (!quasi) {
            continue;
        }
        const sliceStart = quasi.start + offsetShift + 1;
        const sliceEnd = quasi.end + offsetShift - (quasi.tail ? 1 : 2);
        out.push(
            ...extractClassTokensFromSlice(content, sliceStart, sliceEnd, {
                skipLeadingBoundary: index > 0,
                skipTrailingBoundary: !quasi.tail,
                skipEscapedTokens: true,
            }),
        );
    }

    for (const expr of node.expressions) {
        extractFromExpression(expr, content, offsetShift, out, "class");
    }
}

function extractFromUiBlockBody(
    body: FunctionBody,
    content: string,
    offsetShift: number,
    out: Array<TokenSpan>,
) {
    for (const statement of body.body) {
        if (statement.type === "ReturnStatement" && statement.argument) {
            extractFromExpression(statement.argument, content, offsetShift, out, "ui");
        }
    }
}

function extractFromExpression(
    rawNode: Expression,
    content: string,
    offsetShift: number,
    out: Array<TokenSpan>,
    mode: "class" | "ui",
) {
    const node = unwrapExpressionNode(rawNode);

    if (extractStringLiteralSpan(node, content, offsetShift, out)) {
        return;
    }

    if (node.type === "TemplateLiteral") {
        extractTemplateLiteral(node, content, offsetShift, out);
        return;
    }

    if (node.type === "ArrayExpression") {
        for (const element of node.elements) {
            if (element) {
                extractFromExpression(unwrapArgument(element), content, offsetShift, out, mode);
            }
        }
        return;
    }

    if (node.type === "ObjectExpression") {
        for (const prop of node.properties) {
            if (prop.type !== "Property") {
                continue;
            }
            if (mode === "ui") {
                extractFromExpression(prop.value, content, offsetShift, out, "ui");
                continue;
            }
            if (prop.computed) {
                continue;
            }
            if (prop.key.type === "Literal" && typeof prop.key.value === "string") {
                extractStringLiteralSpan(prop.key, content, offsetShift, out);
                continue;
            }
            if (prop.key.type === "Identifier") {
                out.push({
                    token: prop.key.name,
                    start: prop.key.start + offsetShift,
                    end: prop.key.end + offsetShift,
                });
            }
        }
        return;
    }

    if (node.type === "ConditionalExpression") {
        extractFromExpression(node.consequent, content, offsetShift, out, mode);
        extractFromExpression(node.alternate, content, offsetShift, out, mode);
        return;
    }

    if (node.type === "LogicalExpression") {
        if (node.operator !== "&&" || node.left.type === "LogicalExpression") {
            extractFromExpression(node.left, content, offsetShift, out, mode);
        }
        extractFromExpression(node.right, content, offsetShift, out, mode);
        return;
    }

    if (node.type === "CallExpression") {
        if (isClassHelperCall(node)) {
            for (const arg of node.arguments) {
                extractFromExpression(unwrapArgument(arg), content, offsetShift, out, "class");
            }
            return;
        }
        if (mode === "ui") {
            for (const arg of node.arguments) {
                const unwrapped = unwrapArgument(arg);
                if (
                    unwrapped.type === "ArrowFunctionExpression" ||
                    unwrapped.type === "FunctionExpression"
                ) {
                    extractFromExpression(unwrapped, content, offsetShift, out, "ui");
                }
            }
        }
        return;
    }

    if (mode !== "ui") {
        return;
    }

    if (node.type === "ArrowFunctionExpression") {
        if (node.body.type === "BlockStatement") {
            extractFromUiBlockBody(node.body, content, offsetShift, out);
        } else {
            extractFromExpression(node.body, content, offsetShift, out, "ui");
        }
        return;
    }

    if (node.type === "FunctionExpression" && node.body) {
        extractFromUiBlockBody(node.body, content, offsetShift, out);
    }
}

function walkJsProgram(
    program: Program,
    content: string,
    offsetShift: number,
    out: Array<TokenSpan>,
) {
    const skippedRanges: Array<{ start: number; end: number }> = [];
    const isSkipped = (start: number, end: number) =>
        skippedRanges.some((range) => start >= range.start && end <= range.end);

    new Visitor({
        CallExpression(node: CallExpression) {
            if (isSkipped(node.start, node.end) || !isClassHelperCall(node)) {
                return;
            }
            for (const arg of node.arguments) {
                extractFromExpression(unwrapArgument(arg), content, offsetShift, out, "class");
            }
            skippedRanges.push({ start: node.start, end: node.end });
        },
        ObjectExpression(node: ObjectExpression) {
            if (isSkipped(node.start, node.end)) {
                return;
            }
            for (const prop of node.properties) {
                if (prop.type !== "Property" || prop.computed || isSkipped(prop.start, prop.end)) {
                    continue;
                }
                const keyName = getPropertyKeyName(prop.key);
                if (keyName === "ui") {
                    extractFromExpression(prop.value, content, offsetShift, out, "ui");
                    skippedRanges.push({ start: prop.start, end: prop.end });
                } else if (keyName === "class") {
                    extractFromExpression(prop.value, content, offsetShift, out, "class");
                    skippedRanges.push({ start: prop.start, end: prop.end });
                }
            }
        },
    }).visit(program);
}

function extractVueTemplateExpression(
    expression: string,
    kind: "class" | "ui",
    content: string,
    expStartOffset: number,
    out: Array<TokenSpan>,
) {
    if (!expression.trim()) {
        return;
    }
    const wrapped = `(${expression})`;
    const parsed = parseSync("template-expr.ts", wrapped, { lang: "ts" });
    const shift = expStartOffset - 1;
    for (const statement of parsed.program.body) {
        if (statement.type !== "ExpressionStatement") {
            continue;
        }
        extractFromExpression(statement.expression, content, shift, out, kind);
    }
}

function walkVueTemplateNode(node: VueTemplateNode, content: string, out: Array<TokenSpan>) {
    if (node.type === VUE_NODE_ELEMENT) {
        for (const prop of node.props) {
            if (prop.type === VUE_NODE_ATTRIBUTE) {
                if ((prop.name !== "class" && prop.name !== "ui") || !prop.value) {
                    continue;
                }
                const startOffset = prop.value.loc.start.offset;
                const endOffset = prop.value.loc.end.offset;
                const rawAttr = content.slice(startOffset, endOffset);
                const isQuoted =
                    (rawAttr.startsWith('"') && rawAttr.endsWith('"')) ||
                    (rawAttr.startsWith("'") && rawAttr.endsWith("'"));
                const innerStart = isQuoted ? startOffset + 1 : startOffset;
                const innerEnd = isQuoted ? endOffset - 1 : endOffset;
                out.push(...extractClassTokensFromSlice(content, innerStart, innerEnd));
                continue;
            }

            if (
                prop.type === VUE_NODE_DIRECTIVE &&
                prop.name === "bind" &&
                prop.arg?.type === VUE_NODE_SIMPLE_EXPRESSION &&
                prop.arg.isStatic &&
                (prop.arg.content === "class" || prop.arg.content === "ui") &&
                prop.exp?.type === VUE_NODE_SIMPLE_EXPRESSION
            ) {
                extractVueTemplateExpression(
                    prop.exp.content,
                    prop.arg.content,
                    content,
                    prop.exp.loc.start.offset,
                    out,
                );
            }
        }
    }

    if (
        node.type === VUE_NODE_ROOT ||
        node.type === VUE_NODE_ELEMENT ||
        node.type === VUE_NODE_IF_BRANCH ||
        node.type === VUE_NODE_FOR
    ) {
        for (const child of node.children) {
            walkVueTemplateNode(child, content, out);
        }
    }

    if (node.type === VUE_NODE_IF) {
        for (const branch of node.branches) {
            walkVueTemplateNode(branch, content, out);
        }
    }
}

function stripCssCommentsPreservingOffsets(css: string): string {
    return css.replaceAll(/\/\*[\s\S]*?\*\//gu, (comment) => comment.replaceAll(/[^\r\n]/gu, " "));
}

function extractCssApplyTokens(
    css: string,
    fullContent: string,
    offsetShift: number,
    out: Array<TokenSpan>,
) {
    const cleaned = stripCssCommentsPreservingOffsets(css);
    for (const match of cleaned.matchAll(/@apply\s+([^;{}]+);/gu)) {
        if (match.index === undefined) {
            continue;
        }
        const body = match[1];
        if (!body) {
            continue;
        }
        const bodyOffsetInMatch = match[0].indexOf(body);
        if (bodyOffsetInMatch < 0) {
            continue;
        }
        const sliceStart = offsetShift + match.index + bodyOffsetInMatch;
        const sliceEnd = sliceStart + body.length;
        out.push(...extractClassTokensFromSlice(fullContent, sliceStart, sliceEnd));
    }
}

function extractTokensFromFile(content: string, filePath: string): Array<TokenSpan> {
    const extension = path.extname(filePath).toLowerCase();
    const spans: Array<TokenSpan> = [];

    if (extension === ".css") {
        extractCssApplyTokens(content, content, 0, spans);
        return spans;
    }

    if (extension === ".ts") {
        const parsed = parseSync(filePath, content, { lang: "ts" });
        walkJsProgram(parsed.program, content, 0, spans);
        return spans;
    }

    if (extension === ".vue") {
        const { descriptor } = parseSfc(content, { filename: filePath });
        if (descriptor.template?.ast) {
            walkVueTemplateNode(descriptor.template.ast, content, spans);
        }

        for (const block of [descriptor.script, descriptor.scriptSetup]) {
            if (!block) {
                continue;
            }
            const lang = block.lang === "ts" ? "ts" : "js";
            const parsed = parseSync(`${filePath}.${lang}`, block.content, { lang });
            walkJsProgram(parsed.program, content, block.loc.start.offset, spans);
        }

        for (const style of descriptor.styles) {
            extractCssApplyTokens(style.content, content, style.loc.start.offset, spans);
        }
    }

    return spans;
}

export async function loadTailwindDesignSystem(
    stylesheetPath = path.resolve(process.cwd(), DEFAULT_STYLESHEET),
): Promise<DesignSystemLike> {
    const css = await readFile(stylesheetPath, "utf8");
    return await __unstable__loadDesignSystem(css, { base: path.dirname(stylesheetPath) });
}

const canonicalCacheBySystem = new WeakMap<DesignSystemLike, Map<string, string | null>>();

function resolveCanonicalToken(designSystem: DesignSystemLike, token: string): string | null {
    let cache = canonicalCacheBySystem.get(designSystem);
    if (!cache) {
        cache = new Map();
        canonicalCacheBySystem.set(designSystem, cache);
    }

    const cached = cache.get(token);
    if (cached !== undefined) {
        return cached;
    }

    const [compiled] = designSystem.candidatesToCss([token]);
    if (!compiled) {
        cache.set(token, null);
        return null;
    }

    const [canonical] = designSystem.canonicalizeCandidates([token], { rem: 16 });
    const resolved = canonical && canonical !== token ? canonical : null;
    cache.set(token, resolved);
    return resolved;
}

export function checkContentForCanonicalClasses(
    content: string,
    filePath: string,
    designSystem: DesignSystemLike,
): Array<CanonicalClassIssue> {
    const spans = extractTokensFromFile(content, filePath);
    if (spans.length === 0) {
        return [];
    }

    const lineStarts = createLineIndex(content);
    const seen = new Set<string>();
    const issues: Array<CanonicalClassIssue> = [];

    for (const { token, start, end } of spans) {
        if (!token || token.includes("{{") || token.includes("}}") || token.includes("${")) {
            continue;
        }
        const key = `${start}:${end}`;
        if (seen.has(key)) {
            continue;
        }
        seen.add(key);

        const canonical = resolveCanonicalToken(designSystem, token);
        if (!canonical) {
            continue;
        }

        const { line, column } = getLineColumn(lineStarts, start);
        issues.push({
            file: filePath,
            line,
            column,
            start,
            end,
            original: token,
            canonical,
        });
    }

    return issues;
}

export function applyCanonicalFixes(
    content: string,
    issues: ReadonlyArray<CanonicalClassIssue>,
): string {
    if (issues.length === 0) {
        return content;
    }
    const ordered = [...issues].sort((a, b) => b.start - a.start);
    let result = content;
    let lastStart = result.length + 1;

    for (const issue of ordered) {
        if (issue.end > lastStart) {
            continue;
        }
        if (result.slice(issue.start, issue.end) !== issue.original) {
            continue;
        }
        result = result.slice(0, issue.start) + issue.canonical + result.slice(issue.end);
        lastStart = issue.start;
    }

    return result;
}

async function collectFiles(roots: ReadonlyArray<string>): Promise<Array<string>> {
    const files = new Set<string>();

    async function walk(directory: string) {
        let entries;
        try {
            entries = await readdir(directory, { withFileTypes: true });
        } catch {
            return;
        }
        for (const entry of entries) {
            if (entry.isDirectory()) {
                if (!SKIPPED_DIRECTORIES.has(entry.name)) {
                    await walk(path.join(directory, entry.name));
                }
                continue;
            }
            if (
                entry.isFile() &&
                SUPPORTED_EXTENSIONS.has(path.extname(entry.name).toLowerCase())
            ) {
                files.add(path.join(directory, entry.name));
            }
        }
    }

    for (const root of roots) {
        const resolved = path.resolve(process.cwd(), root);
        let info;
        try {
            info = await stat(resolved);
        } catch {
            continue;
        }
        if (info.isDirectory()) {
            await walk(resolved);
        } else if (
            info.isFile() &&
            SUPPORTED_EXTENSIONS.has(path.extname(resolved).toLowerCase())
        ) {
            files.add(resolved);
        }
    }

    return Array.from(files).sort();
}

async function runCli(argv: ReadonlyArray<string>): Promise<number> {
    const fix = argv.includes("--fix");
    const roots = argv.filter((arg) => !arg.startsWith("-"));
    const scanRoots = roots.length > 0 ? roots : DEFAULT_SCAN_ROOTS;

    const designSystem = await loadTailwindDesignSystem();
    const files = await collectFiles(scanRoots);
    const allIssues: Array<CanonicalClassIssue> = [];
    let fixedCount = 0;
    let fixedFiles = 0;

    for (const file of files) {
        const content = await readFile(file, "utf8");
        const issues = checkContentForCanonicalClasses(content, file, designSystem);
        if (issues.length === 0) {
            continue;
        }

        if (fix) {
            const updated = applyCanonicalFixes(content, issues);
            if (updated !== content) {
                await writeFile(file, updated, "utf8");
                fixedFiles += 1;
                fixedCount += issues.length;
                const rel = path.relative(process.cwd(), file).replaceAll("\\", "/");
                process.stdout.write(`Fixed ${issues.length} class(es) in ${rel}\n`);
            }
        } else {
            allIssues.push(...issues);
        }
    }

    if (fix) {
        const summary =
            fixedCount > 0
                ? `Fixed ${fixedCount} non-canonical Tailwind class(es) across ${fixedFiles} file(s).`
                : "No non-canonical Tailwind classes found.";
        process.stdout.write(`${summary}\n`);
        return 0;
    }

    if (allIssues.length > 0) {
        for (const issue of allIssues) {
            const rel = path.relative(process.cwd(), issue.file).replaceAll("\\", "/");
            process.stderr.write(
                `${rel}:${issue.line}:${issue.column}: ${issue.original} -> ${issue.canonical}\n`,
            );
        }
        process.stderr.write(
            `\nFound ${allIssues.length} non-canonical Tailwind class(es). Run \`bun run lint:tailwind:fix\` to update them.\n`,
        );
        return 1;
    }

    process.stdout.write(`Checked ${files.length} file(s): all Tailwind classes are canonical.\n`);
    return 0;
}

const entryArg = process.argv[1];
const isMain =
    entryArg !== undefined && import.meta.url === pathToFileURL(path.resolve(entryArg)).href;

if (isMain) {
    const exitCode = await runCli(process.argv.slice(2));
    process.exitCode = exitCode;
}
