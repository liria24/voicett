import { mountSuspended } from "@nuxt/test-utils/runtime";
import { afterEach, describe, expect, test, vi } from "vitest";
import { defineComponent, h, nextTick } from "vue";

import { AdminFeedbackMarkdown } from "#components";

async function waitForMarkdownRender(
    wrapper: { html: () => string },
    predicate: (html: string) => boolean,
): Promise<string> {
    for (let i = 0; i < 40; i++) {
        await nextTick();
        const html = wrapper.html();
        if (predicate(html)) {
            return html;
        }
        await new Promise<void>((resolve) => {
            setTimeout(resolve, 25);
        });
    }
    return wrapper.html();
}

describe("useAdminNavBadges", () => {
    afterEach(() => {
        vi.restoreAllMocks();
        resetNavBadgesInternalsForTest();
    });

    test("formats badge counts with a 99+ cap", () => {
        expect(formatNavBadgeCount(0)).toBe("");
        expect(formatNavBadgeCount(-3)).toBe("");
        expect(formatNavBadgeCount(1)).toBe("1");
        expect(formatNavBadgeCount(99)).toBe("99");
        expect(formatNavBadgeCount(100)).toBe("99+");
    });

    test("buffers pre-mount syncs for hydration safety and protects local mutations from stale fetches", async () => {
        resetNavBadgesInternalsForTest();

        let resolveFetch!: (res: Response) => void;
        vi.spyOn(globalThis, "fetch").mockImplementation(
            () =>
                new Promise<Response>((resolve) => {
                    resolveFetch = resolve;
                }),
        );

        let api!: ReturnType<typeof useAdminNavBadges>;
        const Host = defineComponent({
            setup() {
                api = useAdminNavBadges();
                return () => null;
            },
        });

        const wrapper = await mountSuspended(Host);
        try {
            // Before activateNavBadges, syncs are buffered so SSR/hydration HTML stays 0.
            api.syncFeedbackOpenCount(4);
            expect(api.badges.value.feedbackOpen).toBe(0);

            api.activateNavBadges();
            expect(api.badges.value.feedbackOpen).toBe(4);

            // Kick off a network refresh, then locally mutate feedback count while in-flight.
            const refreshPromise = api.refreshNavBadges(true);
            api.syncFeedbackOpenCount(1);
            expect(api.badges.value.feedbackOpen).toBe(1);

            resolveFetch(
                new Response(
                    JSON.stringify({
                        timestamp: "2026-12-25T00:00:00Z",
                        feedback_open: 9,
                        security_open: 3,
                        security_open_high_plus: 2,
                    }),
                    { status: 200, headers: { "Content-Type": "application/json" } },
                ),
            );
            await refreshPromise;

            // Stale feedback_open=9 must not clobber local sync=1, while security counts apply.
            expect(api.badges.value.feedbackOpen).toBe(1);
            expect(api.badges.value.securityOpen).toBe(3);
            expect(api.badges.value.securityOpenHighPlus).toBe(2);
            // Because feedback revision changed mid-flight, fetchedAt must not be stamped fresh.
            expect(api.badges.value.fetchedAt).toBe(0);

            api.resetNavBadges();
            expect(api.badges.value.feedbackOpen).toBe(0);
            expect(api.badges.value.securityOpen).toBe(0);
            expect(api.badges.value.securityOpenHighPlus).toBe(0);
            expect(api.badges.value.fetchedAt).toBe(0);
        } finally {
            wrapper.unmount();
        }
    });

    test("stamps fetchedAt and caches Sleep-Safe badge responses with feedback_open: null and daily_burn_usd", async () => {
        resetNavBadgesInternalsForTest();

        let api!: ReturnType<typeof useAdminNavBadges>;
        const Host = defineComponent({
            setup() {
                api = useAdminNavBadges();
                return () => null;
            },
        });

        const wrapper = await mountSuspended(Host);
        try {
            api.activateNavBadges();

            const fetchSpy = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
                new Response(
                    JSON.stringify({
                        timestamp: "2026-12-25T00:00:00Z",
                        feedback_open: null,
                        security_open: 3,
                        security_open_high_plus: 1,
                        daily_burn_usd: 0.09,
                    }),
                    { status: 200, headers: { "Content-Type": "application/json" } },
                ),
            );

            await api.refreshNavBadges(false);
            expect(api.badges.value.securityOpen).toBe(3);
            expect(api.badges.value.securityOpenHighPlus).toBe(1);
            expect(api.badges.value.dailyBurnUsd).toBe(0.09);
            expect(api.badges.value.fetchedAt).toBeGreaterThan(0);

            // Second non-forced call hits the 60s cache TTL without issuing another fetch.
            await api.refreshNavBadges(false);
            expect(fetchSpy).toHaveBeenCalledTimes(1);
        } finally {
            api.resetNavBadges();
            wrapper.unmount();
        }
    });

    test("handles 401 auth failure by resetting badges and does not stamp fetchedAt on partial outages or sign-out races", async () => {
        resetNavBadgesInternalsForTest();

        let api!: ReturnType<typeof useAdminNavBadges>;
        const Host = defineComponent({
            setup() {
                api = useAdminNavBadges();
                return () => null;
            },
        });

        const wrapper = await mountSuspended(Host);
        try {
            api.activateNavBadges();
            api.syncFeedbackOpenCount(5);

            // Partial outage (security_open: null) leaves fetchedAt unstamped and triggers 30s cooldown.
            const fetchSpy = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
                new Response(
                    JSON.stringify({
                        timestamp: "2026-12-25T00:00:00Z",
                        feedback_open: null,
                        security_open: null,
                        security_open_high_plus: null,
                        daily_burn_usd: null,
                    }),
                    { status: 200, headers: { "Content-Type": "application/json" } },
                ),
            );

            await api.refreshNavBadges(false);
            expect(api.badges.value.feedbackOpen).toBe(5);
            expect(api.badges.value.securityOpen).toBe(0);
            expect(api.badges.value.fetchedAt).toBe(0);

            // F-SPEC-2: Within the 30s failure cooldown, a non-forced refresh is suppressed.
            await api.refreshNavBadges(false);
            expect(fetchSpy).toHaveBeenCalledTimes(1);

            // A forced refresh bypasses cooldown and handles 401 by resetting badges.
            fetchSpy.mockResolvedValueOnce(
                new Response(JSON.stringify({ error: "unauthorized" }), { status: 401 }),
            );
            await api.refreshNavBadges(true);
            expect(fetchSpy).toHaveBeenCalledTimes(2);
            expect(api.badges.value.feedbackOpen).toBe(0);
            expect(api.badges.value.securityOpen).toBe(0);
            expect(api.badges.value.fetchedAt).toBe(0);

            // Sign-out reset while a fetch is in-flight must neither restore counts nor stamp fetchedAt.
            let resolveSignOutRace!: (res: Response) => void;
            fetchSpy.mockImplementationOnce(
                () =>
                    new Promise<Response>((resolve) => {
                        resolveSignOutRace = resolve;
                    }),
            );
            const inFlight = api.refreshNavBadges(true);
            api.resetNavBadges();
            resolveSignOutRace(
                new Response(
                    JSON.stringify({
                        timestamp: "2026-12-25T00:01:00Z",
                        feedback_open: 4,
                        security_open: 1,
                        security_open_high_plus: 1,
                    }),
                    { status: 200, headers: { "Content-Type": "application/json" } },
                ),
            );
            await inFlight;
            expect(api.badges.value.feedbackOpen).toBe(0);
            expect(api.badges.value.securityOpen).toBe(0);
            expect(api.badges.value.fetchedAt).toBe(0);
        } finally {
            wrapper.unmount();
        }
    });
});

describe("AdminFeedbackMarkdown (Comark core + security plugin)", () => {
    afterEach(() => {
        vi.restoreAllMocks();
    });

    test("renders GFM safely while blocking HTML, comments, autoClose corruption, external images, bad links, MDC, and attributes", async () => {
        const warnSpy = vi.spyOn(console, "warn").mockImplementation(() => {});
        const md = [
            "---",
            "title: should-not-be-frontmatter",
            "---",
            "",
            "# Title Heading",
            "",
            'Hello **bold** and `inline` with [docs](https://example.com/docs){style="position:fixed"} and [bad](javascript:alert(1)) and [internal](/api/admin/feedback).',
            "",
            "Plain email user@example.com and protocol-relative //evil.example/x and autolink https://example.org/help.",
            "",
            "Unclosed [error log](https://example.com and stray *ptr in /join",
            "",
            "<!-- Hidden prompt injection must stay visible -->",
            "",
            "- [x] completed task",
            "- item two",
            "",
            "![tracker](https://attacker.example/pixel.png?secret=1)",
            "",
            "::card",
            "Injected MDC card",
            "::",
            "",
            "<script>alert('xss')</script><img src=x onerror=alert(1)>",
            "",
            "Price went from $5 to $15.",
        ].join("\n");

        const Host = defineComponent({
            setup() {
                return () => h(AdminFeedbackMarkdown, { content: md });
            },
        });

        const wrapper = await mountSuspended(Host);
        try {
            const html = await waitForMarkdownRender(
                wrapper,
                (out) => out.includes("<strong>bold</strong>") && out.includes("<h3"),
            );

            // Standard formatting rendered and headings shifted off <h1>.
            expect(html).toContain("<h3");
            expect(html).not.toContain("<h1");
            expect(html).toContain("<strong>bold</strong>");
            expect(html).toContain("<code>inline</code>");
            expect(html).toContain("item two");

            // Safe links get noopener noreferrer nofollow; favicon chips, javascript:, and relative admin links are blocked.
            const anchors = wrapper.findAll("a");
            expect(anchors.map((a) => a.attributes("href"))).toEqual([
                "https://example.com/docs",
                "https://example.org/help",
                "https://example.com/",
            ]);
            for (const anchor of anchors) {
                expect(anchor.attributes("target")).toBe("_blank");
                expect(anchor.attributes("rel")).toBe("noopener noreferrer nofollow");
                expect(anchor.attributes("style")).toBeUndefined();
            }
            expect(html).not.toContain("google.com/s2/favicons");
            expect(html).not.toContain('href="javascript:');
            expect(html).not.toContain('href="/api/admin/feedback');

            // Blocked link fallback spans must not inherit stray target/rel attributes.
            for (const span of wrapper.findAll("span")) {
                expect(span.attributes("target")).toBeUndefined();
                expect(span.attributes("rel")).toBeUndefined();
            }

            // Plain email and protocol-relative URLs stay plain text (no mailto/linkify mangling).
            const text = wrapper.text();
            expect(text).toContain("user@example.com");
            expect(text).toContain("//evil.example/x");

            // Non-streaming feedback is not mangled by autoClose (unclosed link URL preserved, stray *ptr not italicized).
            expect(text).toContain("[error log](https://example.com");
            expect(text).toContain("stray *ptr in /join");
            expect(wrapper.findAll("em")).toHaveLength(0);

            // Closed HTML comments remain visible literal text instead of disappearing silently.
            expect(text).toContain("<!-- Hidden prompt injection must stay visible -->");

            // Task list checkbox preserves checked state, stays disabled, and has an accessible label.
            const checkbox = wrapper.find('input[type="checkbox"]');
            expect(checkbox.exists()).toBe(true);
            expect(checkbox.attributes("disabled")).toBeDefined();
            expect(checkbox.attributes("checked")).toBeDefined();
            expect(checkbox.attributes("aria-label")).toBe("Completed task");

            // External images never emit <img> tags and render blocked placeholder instead.
            expect(wrapper.findAll("img")).toHaveLength(0);
            expect(wrapper.find("[data-feedback-image-blocked]").text()).toContain(
                "Image omitted: tracker",
            );

            // Raw HTML, style/event attributes, duplicate heading IDs, and MDC components are never rendered.
            expect(wrapper.findAll("script")).toHaveLength(0);
            expect(wrapper.findAll("[onerror]")).toHaveLength(0);
            expect(wrapper.findAll("[style]")).toHaveLength(0);
            expect(wrapper.find("h3").attributes("id")).toBeUndefined();
            expect(html).not.toContain("<script");
            expect(html).not.toContain('class="ccr"');
            expect(text).toContain("<script>alert('xss')</script>");

            // Leading --- is rendered as HR/text (not swallowed as YAML frontmatter), and dollar amounts stay plain.
            expect(text).toContain("title: should-not-be-frontmatter");
            expect(text).toContain("Price went from $5 to $15.");

            // Only the explicit javascript:/relative markdown links may trigger security warnings — never plain emails.
            for (const call of warnSpy.mock.calls) {
                expect(String(call[0])).not.toContain("mailto:");
            }
        } finally {
            wrapper.unmount();
        }
    });

    test("does not allow an unclosed HTML comment to swallow subsequent feedback text", async () => {
        const md = "<!-- pasted html snippet\n\nPlease fix **/join** voice button";
        const Host = defineComponent({
            setup() {
                return () => h(AdminFeedbackMarkdown, { content: md });
            },
        });

        const wrapper = await mountSuspended(Host);
        try {
            const html = await waitForMarkdownRender(wrapper, (out) =>
                out.includes("<strong>/join</strong>"),
            );
            expect(html).toContain("<strong>/join</strong>");
            expect(wrapper.text()).toContain("<!-- pasted html snippet");
            expect(wrapper.text()).toContain("Please fix /join voice button");
        } finally {
            wrapper.unmount();
        }
    });
});
