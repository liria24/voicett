import { describe, expect, test } from "bun:test";

import { isSafeOAuthRedirectUrl, resolveSafeRedirectTarget } from "../app/utils/redirect";

describe("resolveSafeRedirectTarget (WB-M20)", () => {
    test("allows safe relative internal paths with query and hash", () => {
        expect(resolveSafeRedirectTarget("/admin")).toBe("/admin");
        expect(resolveSafeRedirectTarget("/admin/cost?range=7d#core")).toBe(
            "/admin/cost?range=7d#core",
        );
        expect(resolveSafeRedirectTarget("/oauth/consent?client_id=abc&sig=xyz")).toBe(
            "/oauth/consent?client_id=abc&sig=xyz",
        );
    });

    test("rejects protocol-relative and backslash open-redirect payloads", () => {
        expect(resolveSafeRedirectTarget("//evil.com")).toBe("/admin");
        expect(resolveSafeRedirectTarget("///evil.com")).toBe("/admin");
        expect(resolveSafeRedirectTarget(String.raw`/\evil.com`)).toBe("/admin");
        expect(resolveSafeRedirectTarget(String.raw`/\\evil.com`)).toBe("/admin");
        expect(resolveSafeRedirectTarget(String.raw`/admin\evil.com`)).toBe("/admin");
        expect(resolveSafeRedirectTarget(String.raw`\evil.com`)).toBe("/admin");
    });

    test("rejects external URLs, dangerous schemes, control chars, and invalid inputs", () => {
        expect(resolveSafeRedirectTarget("https://evil.com/admin")).toBe("/admin");
        expect(resolveSafeRedirectTarget("http://evil.com")).toBe("/admin");
        expect(resolveSafeRedirectTarget("javascript:alert(1)")).toBe("/admin");
        expect(resolveSafeRedirectTarget("/\t/evil.com")).toBe("/admin");
        expect(resolveSafeRedirectTarget("/\n/evil.com")).toBe("/admin");
        expect(resolveSafeRedirectTarget("/admin\u0000")).toBe("/admin");
        expect(resolveSafeRedirectTarget("")).toBe("/admin");
        expect(resolveSafeRedirectTarget(null)).toBe("/admin");
        expect(resolveSafeRedirectTarget(undefined)).toBe("/admin");
        expect(resolveSafeRedirectTarget(["/admin"])).toBe("/admin");
    });
});

describe("isSafeOAuthRedirectUrl (WB-L17 RFC 8252 MCP-safe blocklist)", () => {
    test("allows http, https, loopback, and RFC 8252 custom MCP desktop client schemes", () => {
        expect(isSafeOAuthRedirectUrl("https://claude.ai/api/mcp/auth_callback?code=123")).toBe(
            true,
        );
        expect(isSafeOAuthRedirectUrl("http://127.0.0.1:54321/callback?code=123")).toBe(true);
        expect(
            isSafeOAuthRedirectUrl(
                "cursor://anysphere.cursor-retrieval/oauth/callback?code=abc&state=xyz",
            ),
        ).toBe(true);
        expect(isSafeOAuthRedirectUrl("vscode://publisher.ext/callback?code=123")).toBe(true);
        expect(isSafeOAuthRedirectUrl("claude://oauth/callback?code=123")).toBe(true);
        expect(isSafeOAuthRedirectUrl("myapp+mcp://auth/done")).toBe(true);
    });

    test("blocks dangerous executable schemes regardless of case, whitespace, or control chars", () => {
        expect(isSafeOAuthRedirectUrl("javascript:alert(1)")).toBe(false);
        expect(isSafeOAuthRedirectUrl("JAVASCRIPT:alert(1)")).toBe(false);
        expect(isSafeOAuthRedirectUrl("  JaVaScRiPt:void(0)")).toBe(false);
        expect(isSafeOAuthRedirectUrl("java\tscript:alert(1)")).toBe(false);
        expect(isSafeOAuthRedirectUrl("java\nscript:alert(1)")).toBe(false);
        expect(isSafeOAuthRedirectUrl("\u0001javascript:alert(1)")).toBe(false);
        expect(isSafeOAuthRedirectUrl("data:text/html,<script>alert(1)</script>")).toBe(false);
        expect(isSafeOAuthRedirectUrl("DATA:text/plain,hello")).toBe(false);
        expect(isSafeOAuthRedirectUrl("vbscript:msgbox(1)")).toBe(false);
        expect(isSafeOAuthRedirectUrl("Vb\tScript:msgbox(1)")).toBe(false);
    });

    test("rejects empty, malformed, or non-string targets", () => {
        expect(isSafeOAuthRedirectUrl("")).toBe(false);
        expect(isSafeOAuthRedirectUrl("   ")).toBe(false);
        expect(isSafeOAuthRedirectUrl("//evil.com")).toBe(false);
        expect(isSafeOAuthRedirectUrl(String.raw`/\evil.com`)).toBe(false);
        expect(isSafeOAuthRedirectUrl(null)).toBe(false);
        expect(isSafeOAuthRedirectUrl(undefined)).toBe(false);
    });
});
