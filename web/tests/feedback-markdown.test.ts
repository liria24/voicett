import { describe, expect, test } from "vitest";

import {
    sanitizeExternalMarkdownHref,
    stripMarkdownForIssueTitle,
} from "../shared/utils/feedback-markdown";

describe("sanitizeExternalMarkdownHref", () => {
    test("allows http and https absolute URLs", () => {
        expect(sanitizeExternalMarkdownHref("https://example.com/docs?q=1#top")).toBe(
            "https://example.com/docs?q=1#top",
        );
        expect(sanitizeExternalMarkdownHref("  http://example.org/path  ")).toBe(
            "http://example.org/path",
        );
    });

    test("blocks dangerous schemes, control chars, and relative or protocol-relative paths", () => {
        expect(sanitizeExternalMarkdownHref("javascript:alert(1)")).toBeNull();
        expect(sanitizeExternalMarkdownHref("JAVASCRIPT:alert(1)")).toBeNull();
        expect(sanitizeExternalMarkdownHref("data:text/html,<script>alert(1)</script>")).toBeNull();
        expect(sanitizeExternalMarkdownHref("vbscript:msgbox(1)")).toBeNull();
        expect(sanitizeExternalMarkdownHref("//evil.example/phish")).toBeNull();
        expect(sanitizeExternalMarkdownHref("/api/admin/feedback")).toBeNull();
        expect(sanitizeExternalMarkdownHref("https://example.com/\u0000bad")).toBeNull();
        expect(sanitizeExternalMarkdownHref("")).toBeNull();
        expect(sanitizeExternalMarkdownHref(undefined)).toBeNull();
    });
});

describe("stripMarkdownForIssueTitle", () => {
    test("strips heading, emphasis, link, code, and list formatting from the first content line", () => {
        expect(stripMarkdownForIssueTitle("## **Bug** in `/join` command\n- step 1")).toBe(
            "Bug in /join command",
        );
        expect(
            stripMarkdownForIssueTitle("- [x] Fix [voice menu](https://example.com) timeout"),
        ).toBe("Fix voice menu timeout");
        expect(stripMarkdownForIssueTitle("> ~~old~~ _broken_ `voicevox`")).toBe(
            "old broken voicevox",
        );
        expect(stripMarkdownForIssueTitle("```\nerror log\n```\nActual summary")).toBe("error log");
        expect(stripMarkdownForIssueTitle("![screenshot](https://evil.example/a.png)")).toBe(
            "screenshot",
        );
        expect(
            stripMarkdownForIssueTitle(
                "See [Discord](https://en.wikipedia.org/wiki/Discord_(software)) docs",
            ),
        ).toBe("See Discord docs");
        expect(stripMarkdownForIssueTitle("これは *注意*、または _設定_。")).toBe(
            "これは 注意、または 設定。",
        );
    });

    test("falls back to default title when no readable text remains", () => {
        expect(stripMarkdownForIssueTitle("   \n---\n```\n")).toBe("User feedback");
    });
});
