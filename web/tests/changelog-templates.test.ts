import { describe, expect, test } from "vitest";

import {
    buildPolicyChangelogTemplate,
    DEFAULT_PUBLIC_SITE_ORIGIN,
    defaultPolicyEffectiveDateIso,
    evaluateCivilCodeNoticeChecklist,
    formatPolicyDateEn,
    formatPolicyDateJa,
    isPolicyAnnouncementDraft,
    isValidPolicyEffectiveDateIso,
    POLICY_CHANGELOG_TEMPLATES,
    resolvePublicTemplateOrigin,
} from "../shared/utils/changelog-templates";

describe("changelog policy notice templates", () => {
    test("resolves safe public origin via strict allowlist and rejects localhost, preview, and unknown hosts", () => {
        expect(resolvePublicTemplateOrigin(undefined)).toBe(DEFAULT_PUBLIC_SITE_ORIGIN);
        expect(resolvePublicTemplateOrigin("http://localhost:3000")).toBe(
            DEFAULT_PUBLIC_SITE_ORIGIN,
        );
        expect(resolvePublicTemplateOrigin("https://pr-42.voicett-web.workers.dev")).toBe(
            DEFAULT_PUBLIC_SITE_ORIGIN,
        );
        expect(resolvePublicTemplateOrigin("https://staging.example.com")).toBe(
            DEFAULT_PUBLIC_SITE_ORIGIN,
        );
        expect(resolvePublicTemplateOrigin("http://voicett.liria.me")).toBe(
            DEFAULT_PUBLIC_SITE_ORIGIN,
        );
        expect(resolvePublicTemplateOrigin("https://voicett.liria.me/admin/changelog/new")).toBe(
            "https://voicett.liria.me",
        );
    });

    test("formats Japanese weekday and English dates accurately, validates ISO dates, and defaults +14d JST", () => {
        expect(isValidPolicyEffectiveDateIso("2027-01-15")).toBe(true);
        expect(isValidPolicyEffectiveDateIso("")).toBe(false);
        expect(isValidPolicyEffectiveDateIso("2027-02-30")).toBe(false);

        expect(formatPolicyDateJa("2027-01-15", false)).toBe("2027年1月15日");
        expect(formatPolicyDateJa("2027-01-15", true)).toBe("2027年1月15日（金）");
        expect(formatPolicyDateEn("2027-01-15", false)).toBe("January 15, 2027");
        expect(formatPolicyDateEn("2027-01-15", true)).toBe("Jan 15, 2027");

        // 2026-12-31 16:00 UTC is 2027-01-01 01:00 JST -> +14 days = 2027-01-15
        expect(defaultPolicyEffectiveDateIso(new Date("2026-12-31T16:00:00Z"))).toBe("2027-01-15");
    });

    test("built-in presets satisfy structural §548-4 checks, flag unfilled placeholders, and pass once filled", () => {
        for (const preset of POLICY_CHANGELOG_TEMPLATES) {
            const payload = buildPolicyChangelogTemplate(
                preset.id,
                "2027-01-15",
                "https://voicett.liria.me",
            );
            expect(payload.categories).toEqual(["announcement"]);
            expect(payload.notifyOnJoin).toBe(preset.notifyOnJoin);
            expect(payload.titleEn.length).toBeGreaterThan(0);
            expect(payload.bodyEn.length).toBeGreaterThan(0);
            expect(payload.bodyJa).not.toMatch(/studio|スタジオ/i);
            expect(payload.bodyEn).not.toMatch(/studio/i);
            expect(
                isPolicyAnnouncementDraft(payload.categories, payload.titleJa, payload.bodyJa),
            ).toBe(true);

            const initialChecks = evaluateCivilCodeNoticeChecklist(
                payload.titleJa,
                payload.bodyJa,
                payload.titleEn,
                payload.bodyEn,
            );
            expect(
                initialChecks.find((item) => item.id === "no_placeholders")?.ok,
                `${preset.id} should flag unfilled template placeholders`,
            ).toBe(false);
            expect(
                initialChecks
                    .filter((item) => item.id !== "no_placeholders")
                    .every((item) => item.ok),
                preset.id,
            ).toBe(true);

            const filledJa = payload.bodyJa
                .replaceAll("（ここに変更概要を簡潔に記載してください）", "保存期間の明記です")
                .replaceAll("第○条", "第6条")
                .replaceAll("（変更内容と理由を記載）", "保存期間を明記しました")
                .replaceAll("（表記の整理内容を記載）", "表現を統一しました");
            const filledEn = payload.bodyEn
                .replaceAll("(Summarize the key updates briefly here.)", "Updated retention terms.")
                .replaceAll("Article X:", "Article 6:")
                .replaceAll("(Summarize changes)", "Clarified retention window.")
                .replaceAll("(Summarize wording clarifications)", "Unified wording.");

            const filledChecks = evaluateCivilCodeNoticeChecklist(
                payload.titleJa,
                filledJa,
                payload.titleEn,
                filledEn,
            );
            expect(
                filledChecks.every((item) => item.ok),
                `${preset.id} should pass all checks after filling placeholders`,
            ).toBe(true);
        }
    });

    test("hides policy checklist for normal feature releases and enforces targeted /terms & /privacy links", () => {
        expect(
            isPolicyAnnouncementDraft(["feature"], "新機能追加", "音声合成を高速化しました。"),
        ).toBe(false);
        expect(
            isPolicyAnnouncementDraft(
                ["announcement"],
                "メンテナンスのお知らせ",
                "5分間停止します。",
            ),
        ).toBe(false);

        const incomplete = evaluateCivilCodeNoticeChecklist("利用規約について", "更新予定です。");
        expect(incomplete.find((c) => c.id === "document_link")?.ok).toBe(false);
        expect(incomplete.find((c) => c.id === "effective_date")?.ok).toBe(false);

        // Mentioning both 利用規約 and プライバシーポリシー requires BOTH /terms and /privacy links.
        const missingPrivacyLink = evaluateCivilCodeNoticeChecklist(
            "利用規約・プライバシーポリシー改定のお知らせ（2027年1月15日施行）",
            "2027年1月15日より改定します。https://voicett.liria.me/terms",
        );
        expect(missingPrivacyLink.find((c) => c.id === "document_link")?.ok).toBe(false);
    });
});
