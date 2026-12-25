import type { MarkdownDocumentProps } from "@comark/vue/components/MarkdownDocument";
import { createMarkdownParser } from "comark/core";
import type {
    ComarkParseTokensState,
    ComarkPlugin,
    MarkdownDocument as ComarkDocument,
    MarkdownExitPlugin,
} from "comark/core";
import linkify from "comark/plugins/linkify";
import security from "comark/plugins/security";
import taskList from "comark/plugins/task-list";
import { sanitizeExternalMarkdownHref } from "~~/shared/utils/feedback-markdown";

type MarkdownComponents = NonNullable<MarkdownDocumentProps["components"]>;

/**
 * Configures markdown-exit on top of Comark's `linkify` plugin so untrusted Discord feedback:
 * 1. Never tokenizes raw HTML tags (`html_block` / `html_inline` stay visible literal text).
 * 2. Only auto-linkifies explicit `http://` and `https://` URLs (no fuzzy emails, `mailto:`,
 *    `ftp:`, or protocol-relative `//` links that would mangle plain addresses or spam warnings).
 */
const configureFeedbackMarkdownIt: MarkdownExitPlugin = (md) => {
    md.disable(["html_block", "html_inline"]);
    md.linkify.set({ fuzzyLink: false, fuzzyEmail: false, fuzzyIP: false });
    md.linkify.add("mailto:", null).add("ftp:", null).add("//", null);
};

/**
 * Neutralizes `<!--` text tokens before `tokenListToTree()` runs `tryCommentTag()`.
 * Without this, closed HTML comments silently disappear from Formatted view and an unclosed
 * `<!--` swallows the entire remainder of the feedback card. Splitting `"<!--..."` into
 * `"<"` + `"!--..."` prevents comment matching and lets Comark merge them back into exact
 * literal escaped text.
 */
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

const feedbackHardeningPlugin: ComarkPlugin = {
    name: "feedback-hardening",
    markdownItPlugins: [configureFeedbackMarkdownIt],
    markdownItPost: neutralizeHtmlCommentTokens,
};

/**
 * Core-only Comark parser for saved, untrusted Discord `/feedback` messages.
 * Uses `comark/core` directly so streaming `autoClose`, YAML frontmatter (`js-yaml`),
 * MDC components, attribute braces, and raw HTML plugins are neither executed nor bundled.
 */
const feedbackMarkdownParser = createMarkdownParser({
    autoUnwrap: false,
    headingIds: false,
    plugins: [
        linkify(),
        feedbackHardeningPlugin,
        taskList(),
        security({
            allowedTags: [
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
                "img",
                "input",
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
            ],
            allowedProtocols: ["http", "https"],
            allowedLinkPrefixes: ["http://", "https://"],
            allowDataImages: false,
        }),
    ],
});

export function parseFeedbackMarkdown(content: string): Promise<ComarkDocument> {
    return feedbackMarkdownParser(content.trim());
}

const SafeMarkdownLink = defineComponent({
    name: "SafeMarkdownLink",
    inheritAttrs: false,
    props: {
        href: { type: String, default: undefined },
        title: { type: String, default: undefined },
    },
    setup(linkProps, { slots }) {
        return () => {
            const safeHref = sanitizeExternalMarkdownHref(linkProps.href);
            if (!safeHref) {
                return h(
                    "span",
                    { class: "text-neutral-500 dark:text-neutral-400" },
                    slots.default?.() ?? linkProps.href ?? "",
                );
            }
            return h(
                "a",
                {
                    href: safeHref,
                    title: linkProps.title,
                    target: "_blank",
                    rel: "noopener noreferrer nofollow",
                },
                slots.default?.() ?? safeHref,
            );
        };
    },
});

/**
 * Prevents untrusted Discord feedback from triggering automatic outbound browser requests
 * (tracking pixels / IP leaks / markdown_image_exfil) by rendering an inert placeholder.
 */
const SafeMarkdownImage = defineComponent({
    name: "SafeMarkdownImage",
    inheritAttrs: false,
    props: {
        src: { type: String, default: "" },
        alt: { type: String, default: "" },
        title: { type: String, default: undefined },
    },
    setup(imgProps) {
        return () => {
            const label = (imgProps.alt || imgProps.title || "").trim();
            const safeSrc = sanitizeExternalMarkdownHref(imgProps.src);
            const text = label ? `Image omitted: ${label}` : "Image omitted";
            return h(
                "span",
                {
                    "data-feedback-image-blocked": "",
                    class: "inline-flex max-w-full items-center gap-1 rounded border border-neutral-200 bg-neutral-50 px-1.5 py-0.5 align-baseline text-[12px] text-neutral-600 dark:border-neutral-800 dark:bg-neutral-900 dark:text-neutral-400",
                    title: safeSrc ?? "Blocked external image",
                },
                text,
            );
        };
    },
});

const SafeTaskCheckbox = defineComponent({
    name: "SafeTaskCheckbox",
    inheritAttrs: false,
    props: {
        type: { type: String, default: undefined },
        checked: { type: [Boolean, String], default: false },
    },
    setup(inputProps) {
        return () => {
            if (inputProps.type !== "checkbox") {
                return null;
            }
            const isChecked =
                inputProps.checked === true ||
                inputProps.checked === "" ||
                inputProps.checked === "true" ||
                inputProps.checked === "checked";
            return h("input", {
                type: "checkbox",
                class: "task-list-item-checkbox",
                disabled: true,
                checked: isChecked,
                tabindex: -1,
                "aria-label": isChecked ? "Completed task" : "Incomplete task",
            });
        };
    },
});

const SafeMarkdownPre = defineComponent({
    name: "SafeMarkdownPre",
    inheritAttrs: false,
    setup(_preProps, { slots }) {
        return () => h("pre", { tabindex: 0 }, slots.default?.());
    },
});

const SafeMarkdownTable = defineComponent({
    name: "SafeMarkdownTable",
    inheritAttrs: false,
    setup(_tableProps, { slots }) {
        return () =>
            h("div", { class: "voicett-fb-table-wrap", tabindex: 0 }, [
                h("table", {}, slots.default?.()),
            ]);
    },
});

function createShiftedHeading(tag: "h3" | "h4" | "h5" | "h6", levelClass: string) {
    return defineComponent({
        name: `FeedbackMarkdown${tag.toUpperCase()}`,
        inheritAttrs: false,
        setup(_headingProps, { slots }) {
            return () => h(tag, { class: levelClass }, slots.default?.());
        },
    });
}

export const FEEDBACK_MARKDOWN_COMPONENTS: MarkdownComponents = {
    a: SafeMarkdownLink,
    img: SafeMarkdownImage,
    input: SafeTaskCheckbox,
    pre: SafeMarkdownPre,
    table: SafeMarkdownTable,
    h1: createShiftedHeading("h3", "voicett-fb-h1"),
    h2: createShiftedHeading("h4", "voicett-fb-h2"),
    h3: createShiftedHeading("h5", "voicett-fb-h3"),
    h4: createShiftedHeading("h6", "voicett-fb-h4"),
    h5: createShiftedHeading("h6", "voicett-fb-h4"),
    h6: createShiftedHeading("h6", "voicett-fb-h4"),
};
