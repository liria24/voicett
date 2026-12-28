import assert from "node:assert/strict";
import test from "node:test";

import {
    buildGeminiRequestBody,
    callGeminiGenerateDraft,
    extractPrUserFacingSection,
    normalizeVersion,
    parseAndValidateGeminiDraft,
    runChangelogDraftPipeline,
    validateExplicitFromRef,
} from "./generate-changelog-draft.mjs";

test("normalizeVersion enforces Pride Versioning vX.Y.Z", () => {
    assert.equal(normalizeVersion("1.0.0"), "v1.0.0");
    assert.equal(normalizeVersion("V1.2.3"), "v1.2.3");
    assert.equal(normalizeVersion(" v2.0.10 "), "v2.0.10");
    assert.equal(normalizeVersion("v01.0.0"), null);
    assert.equal(normalizeVersion("2026-12-update"), null);
    assert.equal(normalizeVersion(""), null);
});

test("validateExplicitFromRef blocks option flags, range operators, and whitespace", () => {
    assert.equal(validateExplicitFromRef(""), "");
    assert.equal(validateExplicitFromRef(" v1.0.0 "), "v1.0.0");
    assert.equal(validateExplicitFromRef("main"), "main");
    assert.equal(validateExplicitFromRef("abc1234"), "abc1234");
    assert.equal(validateExplicitFromRef("release/1.2"), "release/1.2");

    assert.throws(() => validateExplicitFromRef("--output=/tmp/evil"), /Invalid from_ref/);
    assert.throws(() => validateExplicitFromRef("-n1"), /Invalid from_ref/);
    assert.throws(() => validateExplicitFromRef("v1.0.0..HEAD"), /Invalid from_ref/);
    assert.throws(() => validateExplicitFromRef("main branch"), /Invalid from_ref/);
});

test("callGeminiGenerateDraft ignores thought parts before structured JSON output", async () => {
    const draft = await callGeminiGenerateDraft({
        apiKey: "test-key",
        requestBody: { contents: [] },
        fetchImpl: async () =>
            new Response(
                JSON.stringify({
                    candidates: [
                        {
                            content: {
                                parts: [
                                    { thought: true, text: "Let me summarize the commits first..." },
                                    {
                                        text: JSON.stringify({
                                            title_ja: "新着通知を改善しました",
                                            body_ja: "折りたたみ表示でスッキリ確認できます。",
                                            title_en: "Improved join updates",
                                            body_en: "Join updates are now compact and collapsible.",
                                            categories: ["improvement"],
                                            notify_on_join: true,
                                        }),
                                    },
                                ],
                            },
                        },
                    ],
                }),
                { status: 200 },
            ),
    });
    assert.equal(draft.title_ja, "新着通知を改善しました");
    assert.equal(draft.title_en, "Improved join updates");
    assert.deepEqual(draft.categories, ["improvement"]);
});

test("extractPrUserFacingSection parses notes and detects internal-only checkbox", () => {
    const normalPr = [
        "## 概要 / Summary",
        "Voice quality improvements",
        "",
        "## ユーザー向け変更点 / User-facing changes",
        "<!-- comment -->",
        "- [ ] 内部変更のみ（変更履歴への記載不要 / Internal only, skip changelog）",
        "- 読み上げの初回応答を高速化しました",
        "",
        "## 確認項目 / Verification",
        "- [x] テスト済み",
    ].join("\n");
    const parsedNormal = extractPrUserFacingSection(normalPr);
    assert.equal(parsedNormal.internalOnly, false);
    assert.equal(parsedNormal.notes, "- 読み上げの初回応答を高速化しました");

    const internalPr = [
        "## ユーザー向け変更点 / User-facing changes",
        "- [x] 内部変更のみ（変更履歴への記載不要 / Internal only, skip changelog）",
        "- ",
    ].join("\n");
    const parsedInternal = extractPrUserFacingSection(internalPr);
    assert.equal(parsedInternal.internalOnly, true);
    assert.equal(parsedInternal.notes, "");
});

test("buildGeminiRequestBody never passes thinkingBudget, temperature, topP, or topK", () => {
    const req = buildGeminiRequestBody({
        version: "v1.0.0",
        fromRef: "v0.9.0",
        toSha: "abcdef1234567890",
        commits: [{ sha: "abcdef1", subject: "feat: faster join", paths: ["internal/bot/bot.go"] }],
        pullRequests: [
            { number: 70, title: "Improve /join", internalOnly: false, userNotes: "- Faster join" },
        ],
        notes: "Focus on /join UX",
    });

    assert.equal(req.generationConfig.responseMimeType, "application/json");
    assert.ok(req.generationConfig.responseSchema);
    assert.equal("thinkingConfig" in req.generationConfig, false);
    assert.equal("thinkingBudget" in req.generationConfig, false);
    assert.equal("thinking_budget" in req.generationConfig, false);
    assert.equal("temperature" in req.generationConfig, false);
    assert.equal("topP" in req.generationConfig, false);
    assert.equal("top_p" in req.generationConfig, false);
    assert.equal("topK" in req.generationConfig, false);
    assert.equal("top_k" in req.generationConfig, false);
});

test("parseAndValidateGeminiDraft validates required bilingual fields and categories", () => {
    const draft = parseAndValidateGeminiDraft(
        JSON.stringify({
            title_ja: "新機能を追加しました",
            body_ja: "リード段落です。\n\n## 新機能\n\n- 詳細",
            title_en: "Added new features",
            body_en: "Lead paragraph.\n\n## Features\n\n- Details",
            categories: ["Feature", "IMPROVEMENT", "feature"],
            notify_on_join: true,
        }),
    );
    assert.deepEqual(draft.categories, ["feature", "improvement"]);
    assert.equal(draft.notify_on_join, true);

    assert.throws(() => parseAndValidateGeminiDraft("not json"), /valid JSON/);
    assert.throws(
        () => parseAndValidateGeminiDraft(JSON.stringify({ title_ja: "x", body_ja: "", categories: ["fix"] })),
        /missing body_ja/,
    );
    assert.throws(
        () => parseAndValidateGeminiDraft(JSON.stringify({ title_ja: "x", body_ja: "y", categories: ["unknown"] })),
        /valid categories/,
    );
});

test("runChangelogDraftPipeline NEVER creates fallback draft when Gemini fails and reports failure via OIDC", async () => {
    const calls = [];
    const fakeFetch = async (url, init = {}) => {
        calls.push({ url: String(url), method: init.method || "GET", body: init.body });
        if (String(url).startsWith("https://oidc.example/token")) {
            return new Response(JSON.stringify({ value: "fake-oidc-jwt" }), { status: 200 });
        }
        if (String(url).includes("generativelanguage.googleapis.com")) {
            return new Response(
                JSON.stringify({ error: { message: "Service unavailable" } }),
                { status: 503 },
            );
        }
        if (String(url).endsWith("/api/internal/changelog/draft-failed")) {
            return new Response(JSON.stringify({ notified: true }), { status: 200 });
        }
        throw new Error(`Unexpected URL called: ${url}`);
    };

    await assert.rejects(
        () =>
            runChangelogDraftPipeline({
                versionRaw: "v1.0.0",
                geminiApiKey: "test-key",
                publicBaseUrl: "https://voicett.liria.me",
                oidcRequestUrl: "https://oidc.example/token?api-version=2.0",
                oidcRequestToken: "oidc-req-token",
                workflowRunUrl: "https://github.com/liria24/voicett/actions/runs/999",
                gitRangeProvider: async () => ({
                    fromRef: "v0.9.0",
                    toSha: "deadbeef",
                    commits: [],
                    prNumbers: [],
                }),
                prFetcher: async () => [],
                fetchImpl: fakeFetch,
            }),
        /Gemini API request failed \(HTTP 503\)/,
    );

    assert.equal(
        calls.some((c) => c.url.endsWith("/api/internal/changelog/draft")),
        false,
        "must never POST fallback draft when Gemini fails",
    );
    const failCall = calls.find((c) => c.url.endsWith("/api/internal/changelog/draft-failed"));
    assert.ok(failCall, "must POST failure alert to /api/internal/changelog/draft-failed");
    const payload = JSON.parse(String(failCall.body));
    assert.equal(payload.version, "v1.0.0");
    assert.match(payload.reason, /503/);
    assert.equal(payload.workflow_run_url, "https://github.com/liria24/voicett/actions/runs/999");
});

test("runChangelogDraftPipeline posts validated draft via OIDC on Gemini success", async () => {
    const calls = [];
    const fakeFetch = async (url, init = {}) => {
        calls.push({
            url: String(url),
            method: init.method || "GET",
            headers: init.headers,
            body: init.body,
        });
        if (String(url).startsWith("https://oidc.example/token")) {
            return new Response(JSON.stringify({ value: "fake-oidc-jwt" }), { status: 200 });
        }
        if (String(url).includes("generativelanguage.googleapis.com")) {
            return new Response(
                JSON.stringify({
                    candidates: [
                        {
                            content: {
                                parts: [
                                    {
                                        text: JSON.stringify({
                                            title_ja: "安定性を向上しました",
                                            body_ja: "音声接続の安定性を改善しました。",
                                            title_en: "Improved voice stability",
                                            body_en: "Improved voice connection stability.",
                                            categories: ["improvement", "fix"],
                                            notify_on_join: true,
                                        }),
                                    },
                                ],
                            },
                        },
                    ],
                }),
                { status: 200 },
            );
        }
        if (String(url).endsWith("/api/internal/changelog/draft")) {
            return new Response(
                JSON.stringify({ item: { id: 42, version: "v1.0.0", status: "draft" } }),
                { status: 200 },
            );
        }
        throw new Error(`Unexpected URL: ${url}`);
    };

    const result = await runChangelogDraftPipeline({
        versionRaw: "1.0.0",
        geminiApiKey: "test-key",
        publicBaseUrl: "https://voicett.liria.me",
        oidcRequestUrl: "https://oidc.example/token?api-version=2.0",
        oidcRequestToken: "oidc-req-token",
        gitRangeProvider: async () => ({
            fromRef: "v0.9.0",
            toSha: "abcdef1234567890",
            commits: [{ sha: "abcdef1", subject: "fix: reconnect", paths: ["internal/voice/vc.go"] }],
            prNumbers: [],
        }),
        prFetcher: async () => [],
        fetchImpl: fakeFetch,
    });

    assert.equal(result.version, "v1.0.0");
    assert.equal(result.saved.item.id, 42);

    const geminiCall = calls.find((c) => c.url.includes("generativelanguage.googleapis.com"));
    assert.ok(geminiCall);
    assert.equal(geminiCall.url.includes("gemini-helium:generateContent"), true);
    assert.equal(geminiCall.url.includes("test-key"), false, "API key must stay in header, not URL");

    const draftCall = calls.find((c) => c.url.endsWith("/api/internal/changelog/draft"));
    assert.ok(draftCall);
    const savedBody = JSON.parse(String(draftCall.body));
    assert.equal(savedBody.version, "v1.0.0");
    assert.deepEqual(savedBody.categories, ["improvement", "fix"]);
    assert.equal(savedBody.git_from_ref, "v0.9.0");
    assert.equal(savedBody.git_to_sha, "abcdef1234567890");
});
