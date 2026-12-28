<script lang="ts">
import type { VNodeArrayChildren } from "vue";
import type { ChangelogMarkdownNode } from "~~/shared/types/voicett";
import { sanitizeExternalMarkdownHref } from "~~/shared/utils/feedback-markdown";

const ALLOWED_TAGS = new Set([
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
]);

function mapHeadingTag(tag: string): string {
    switch (tag) {
        case "h1":
        case "h2":
            return "h3";
        case "h3":
            return "h4";
        case "h4":
        case "h5":
        case "h6":
            return "h5";
        default:
            return tag;
    }
}

function renderNode(node: ChangelogMarkdownNode, key: string): VNode | string | null {
    if (typeof node === "string") {
        return node;
    }
    if (!Array.isArray(node) || node.length < 2 || typeof node[0] !== "string") {
        return null;
    }
    const [rawTag, rawProps = {}, ...rawChildren] = node;
    if (typeof rawTag !== "string" || !ALLOWED_TAGS.has(rawTag)) {
        return null;
    }
    const children: VNodeArrayChildren = [];
    for (let i = 0; i < rawChildren.length; i++) {
        const child = rawChildren[i];
        if (child === undefined) {
            continue;
        }
        const rendered = renderNode(child, `${key}-${i}`);
        if (rendered !== null) {
            children.push(rendered);
        }
    }

    if (rawTag === "a") {
        const safeHref =
            typeof rawProps.href === "string" ? sanitizeExternalMarkdownHref(rawProps.href) : null;
        if (!safeHref) {
            return h("span", { key }, children);
        }
        const attrs: Record<string, unknown> = {
            key,
            href: safeHref,
            target: "_blank",
            rel: "noopener noreferrer",
        };
        if (typeof rawProps.title === "string" && rawProps.title.trim()) {
            attrs.title = rawProps.title.trim();
        }
        return h("a", attrs, children);
    }

    if (rawTag === "table") {
        return h("div", { key, class: "voicett-pub-table-wrap", tabindex: 0 }, [
            h("table", {}, children),
        ]);
    }

    if (rawTag === "pre") {
        return h("pre", { key, tabindex: 0 }, children);
    }

    if (rawTag === "ol") {
        const attrs: Record<string, unknown> = { key };
        if (typeof rawProps.start === "number" && Number.isFinite(rawProps.start)) {
            attrs.start = rawProps.start;
        }
        return h("ol", attrs, children);
    }

    if (rawTag === "br" || rawTag === "hr") {
        return h(rawTag, { key });
    }

    const mappedTag = mapHeadingTag(rawTag);
    return h(mappedTag, { key }, children);
}

function renderFallbackParagraphs(text: string): VNode[] {
    const chunks = text
        .replaceAll("\r\n", "\n")
        .split(/\n{2,}/)
        .map((s) => s.trim())
        .filter(Boolean);
    return chunks.map((chunk, idx) =>
        h("p", { key: `fb-${idx}`, class: "whitespace-pre-line" }, chunk),
    );
}

export default defineComponent({
    name: "PublicChangelogMarkdown",
    props: {
        nodes: {
            type: Array as PropType<ChangelogMarkdownNode[] | undefined>,
            default: undefined,
        },
        fallbackText: {
            type: String,
            default: "",
        },
    },
    setup(props) {
        return () => {
            if (props.nodes && props.nodes.length > 0) {
                const rendered: VNodeArrayChildren = [];
                for (let i = 0; i < props.nodes.length; i++) {
                    const node = props.nodes[i];
                    if (node === undefined) {
                        continue;
                    }
                    const vnode = renderNode(node, `n-${i}`);
                    if (vnode !== null) {
                        rendered.push(vnode);
                    }
                }
                return h("div", { class: "voicett-public-markdown" }, rendered);
            }
            if (props.fallbackText.trim().length > 0) {
                return h(
                    "div",
                    { class: "voicett-public-markdown" },
                    renderFallbackParagraphs(props.fallbackText),
                );
            }
            return null;
        };
    },
});
</script>
