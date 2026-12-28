import { createMarkdownParser } from "comark/core";
import type {
    ComarkParseTokensState,
    ComarkPlugin,
    MarkdownDocument as ComarkDocument,
    MarkdownExitPlugin,
    Node as ComarkNode,
} from "comark/core";
import linkify from "comark/plugins/linkify";
import security from "comark/plugins/security";
import { renderHtmlFromDocument } from "comark/render/html";

import type { ChangelogMarkdownNode } from "../../shared/types/voicett";
import { sanitizeExternalMarkdownHref } from "../../shared/utils/feedback-markdown";

const ALLOWED_CHANGELOG_TAGS = [
    "a",
    "blockquote",
    "br",
    "code",
    "del",
    "em",
    "h1",
    "h2",
    "h3",
    "h4",
    "h5",
    "h6",
    "hr",
    "li",
    "ol",
    "p",
    "pre",
    "s",
    "strong",
    "sub",
    "sup",
    "table",
    "tbody",
    "td",
    "th",
    "thead",
    "tr",
    "ul",
];

const configureChangelogMarkdownIt: MarkdownExitPlugin = (md) => {
    // Disallow raw HTML blocks/inline tags so release notes cannot inject unverified HTML.
    md.disable(["html_block", "html_inline"]);
    md.linkify.set({ fuzzyLink: false, fuzzyEmail: false, fuzzyIP: false });
    md.linkify.add("mailto:", null).add("ftp:", null).add("//", null);
};

function neutralizeHtmlCommentTokens(state: ComarkParseTokensState): void {
    for (const token of state.tokens) {
        if (token.type !== "inline" || !token.children || token.children.length === 0) {
            continue;
        }
        const children = token.children;
        for (let i = 0; i < children.length; i++) {
            const child = children[i];
            if (child?.type !== "text" || !child.content.startsWith("<!--")) {
                continue;
            }
            const rest = Object.assign(
                Object.create(Object.getPrototypeOf(child) as object) as typeof child,
                child,
                { content: child.content.slice(1) },
            );
            child.content = "<";
            children.splice(i + 1, 0, rest);
            i++;
        }
    }
}

const changelogHardeningPlugin: ComarkPlugin = {
    name: "changelog-hardening",
    markdownItPlugins: [configureChangelogMarkdownIt],
    markdownItPost: neutralizeHtmlCommentTokens,
};

/**
 * Core-only Comark parser for voicett release notes.
 * Runs cleanly on Cloudflare Workers SSR and Node/Vitest without js-yaml, autoClose, or raw HTML.
 */
const changelogParser = createMarkdownParser({
    autoUnwrap: false,
    headingIds: false,
    plugins: [
        linkify(),
        changelogHardeningPlugin,
        security({
            allowedTags: ALLOWED_CHANGELOG_TAGS,
            allowedProtocols: ["http", "https"],
            allowedLinkPrefixes: ["http://", "https://"],
            allowDataImages: false,
        }),
    ],
});

function sanitizeAstNode(node: ComarkNode): ChangelogMarkdownNode | null {
    if (typeof node === "string") {
        return node;
    }
    if (!Array.isArray(node) || node.length < 2 || typeof node[0] !== "string") {
        return null;
    }
    const [tag, rawProps = {}, ...rawChildren] = node;
    const safeProps: Record<string, unknown> = {};

    if (tag === "a") {
        const href =
            typeof rawProps.href === "string" ? sanitizeExternalMarkdownHref(rawProps.href) : null;
        if (href) {
            safeProps.href = href;
        }
        if (typeof rawProps.title === "string" && rawProps.title.trim()) {
            safeProps.title = rawProps.title.trim();
        }
    } else if (tag === "ol" && typeof rawProps.start === "number") {
        safeProps.start = rawProps.start;
    }

    const children: ChangelogMarkdownNode[] = [];
    for (const child of rawChildren) {
        if (child === undefined) {
            continue;
        }
        const cleaned = sanitizeAstNode(child);
        if (cleaned !== null) {
            children.push(cleaned);
        }
    }
    return [tag, safeProps, ...children];
}

export async function parseChangelogMarkdownNodes(
    markdown: string,
): Promise<ChangelogMarkdownNode[]> {
    const trimmed = markdown.trim();
    if (!trimmed) {
        return [];
    }
    const doc: ComarkDocument = await changelogParser(trimmed);
    const out: ChangelogMarkdownNode[] = [];
    for (const node of doc.nodes) {
        const cleaned = sanitizeAstNode(node);
        if (cleaned !== null) {
            out.push(cleaned);
        }
    }
    return out;
}

const ALLOWED_CHANGELOG_TAG_SET = new Set(ALLOWED_CHANGELOG_TAGS);

function escapeHtmlText(raw: string): string {
    return raw
        .replaceAll("&", "&amp;")
        .replaceAll("<", "&lt;")
        .replaceAll(">", "&gt;")
        .replaceAll('"', "&quot;")
        .replaceAll("'", "&#39;");
}

function serializeAstNodeHtml(node: ChangelogMarkdownNode): string {
    if (typeof node === "string") {
        return escapeHtmlText(node);
    }
    if (!Array.isArray(node) || node.length < 2 || typeof node[0] !== "string") {
        return "";
    }
    const [tag, props = {}, ...children] = node;
    if (!ALLOWED_CHANGELOG_TAG_SET.has(tag)) {
        return "";
    }
    if (tag === "br" || tag === "hr") {
        return `<${tag}/>`;
    }
    const inner = children.map(serializeAstNodeHtml).join("");
    if (tag === "a") {
        const safeHref =
            typeof props.href === "string" ? sanitizeExternalMarkdownHref(props.href) : null;
        if (!safeHref) {
            return inner;
        }
        const titleAttr =
            typeof props.title === "string" && props.title.trim()
                ? ` title="${escapeHtmlText(props.title.trim())}"`
                : "";
        return `<a href="${escapeHtmlText(safeHref)}" rel="noopener noreferrer"${titleAttr}>${inner}</a>`;
    }
    if (tag === "ol" && typeof props.start === "number" && Number.isFinite(props.start)) {
        return `<ol start="${Math.trunc(props.start)}">${inner}</ol>`;
    }
    return `<${tag}>${inner}</${tag}>`;
}

/**
 * Synchronously serializes pre-sanitized Comark AST nodes into safe HTML (used by Atom feeds
 * so cached entries do not require raw Markdown duplication or a second Comark parse pass).
 */
export function renderChangelogNodesToHtml(nodes: readonly ChangelogMarkdownNode[]): string {
    return nodes.map(serializeAstNodeHtml).join("");
}

export async function renderChangelogMarkdownHtml(markdown: string): Promise<string> {
    const trimmed = markdown.trim();
    if (!trimmed) {
        return "";
    }
    const doc: ComarkDocument = await changelogParser(trimmed);
    return renderHtmlFromDocument(doc, {
        components: {
            a: async ([, attrs, ...children], { render }) => {
                const safeHref =
                    typeof attrs.href === "string"
                        ? sanitizeExternalMarkdownHref(attrs.href)
                        : null;
                const inner = await render(children);
                if (!safeHref) {
                    return inner;
                }
                return `<a href="${escapeHtmlText(safeHref)}" rel="noopener noreferrer">${inner}</a>`;
            },
        },
    });
}
