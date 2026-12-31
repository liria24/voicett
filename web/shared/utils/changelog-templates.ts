import type { ChangelogCategory } from "../types/voicett";
import { extractChangelogLeadParagraph } from "./changelog-text";
import { countCodePoints } from "./text";

export type PolicyChangelogTemplateId =
    | "legal_both_material"
    | "legal_terms_update"
    | "legal_privacy_minor";

export interface PolicyChangelogTemplatePreset {
    id: PolicyChangelogTemplateId;
    label: string;
    labelJa: string;
    joinBadge: "/join ON" | "/join OFF";
    description: string;
    notifyOnJoin: boolean;
}

export interface ChangelogTemplatePayload {
    categories: ChangelogCategory[];
    notifyOnJoin: boolean;
    titleJa: string;
    bodyJa: string;
    titleEn: string;
    bodyEn: string;
}

export interface CivilCodeCheckItem {
    id:
        | "change_notice"
        | "document_link"
        | "effective_date"
        | "no_placeholders"
        | "join_lead_length";
    label: string;
    ok: boolean;
}

export const DEFAULT_PUBLIC_SITE_ORIGIN = "https://voicett.liria.me";
export const DISCORD_JOIN_LEAD_MAX_RUNES = 180;

const ALLOWED_PUBLIC_TEMPLATE_HOSTS: ReadonlySet<string> = new Set(["voicett.liria.me"]);
const ISO_DATE_RE = /^(\d{4})-(\d{2})-(\d{2})$/;
const TEMPLATE_PLACEHOLDER_RE =
    /第○条|（ここに変更概要|（変更内容|（表記の整理|\(Summarize|Article X:/;
const JA_WEEKDAYS = ["日", "月", "火", "水", "木", "金", "土"] as const;
const EN_MONTHS_LONG = [
    "January",
    "February",
    "March",
    "April",
    "May",
    "June",
    "July",
    "August",
    "September",
    "October",
    "November",
    "December",
] as const;
const EN_MONTHS_SHORT = [
    "Jan",
    "Feb",
    "Mar",
    "Apr",
    "May",
    "Jun",
    "Jul",
    "Aug",
    "Sep",
    "Oct",
    "Nov",
    "Dec",
] as const;

export const POLICY_CHANGELOG_TEMPLATES: readonly PolicyChangelogTemplatePreset[] = [
    {
        id: "legal_both_material",
        label: "Terms & Privacy (Material)",
        labelJa: "利用規約＋プライバシーポリシー（重要改定）",
        joinBadge: "/join ON",
        description:
            "Civil Code §548-4 notice for material changes to both documents. Enables Discord /join collapsible notice.",
        notifyOnJoin: true,
    },
    {
        id: "legal_terms_update",
        label: "Terms of Service update",
        labelJa: "利用規約のみ改定",
        joinBadge: "/join ON",
        description:
            "Notice for Terms of Service updates under Civil Code §548-4 with /terms link and opt-out steps.",
        notifyOnJoin: true,
    },
    {
        id: "legal_privacy_minor",
        label: "Privacy Policy (Minor / Clarification)",
        labelJa: "プライバシーポリシー改定（軽微・表現整理）",
        joinBadge: "/join OFF",
        description:
            "Non-material wording clarification. Keeps Discord /join quiet and posts only to /changelog and #announcements.",
        notifyOnJoin: false,
    },
];

/**
 * Resolves a safe production public origin for legal document URLs in published announcements.
 * Strictly allowlists known production hosts so localhost, staging, or preview origins are never embedded.
 */
export function resolvePublicTemplateOrigin(rawOrigin?: string): string {
    const trimmed = (rawOrigin ?? "").trim().replace(/\/+$/, "");
    if (!trimmed) {
        return DEFAULT_PUBLIC_SITE_ORIGIN;
    }
    try {
        const parsed = new URL(trimmed);
        const host = parsed.hostname.toLowerCase();
        if (parsed.protocol !== "https:" || !ALLOWED_PUBLIC_TEMPLATE_HOSTS.has(host)) {
            return DEFAULT_PUBLIC_SITE_ORIGIN;
        }
        return parsed.origin;
    } catch {
        return DEFAULT_PUBLIC_SITE_ORIGIN;
    }
}

/**
 * Computes a default effective date (`YYYY-MM-DD`, Asia/Tokyo) 14 days from `now`
 * to provide a standard prior notice period under Civil Code §548-4.
 */
export function defaultPolicyEffectiveDateIso(now: Date = new Date()): string {
    const jstMs = now.getTime() + 9 * 60 * 60 * 1000 + 14 * 24 * 60 * 60 * 1000;
    const target = new Date(jstMs);
    const y = target.getUTCFullYear();
    const m = String(target.getUTCMonth() + 1).padStart(2, "0");
    const d = String(target.getUTCDate()).padStart(2, "0");
    return `${y}-${m}-${d}`;
}

function parseIsoDateParts(iso: string): { year: number; month: number; day: number } | null {
    const match = ISO_DATE_RE.exec(iso.trim());
    if (!match) {
        return null;
    }
    const year = Number.parseInt(match[1] ?? "", 10);
    const month = Number.parseInt(match[2] ?? "", 10);
    const day = Number.parseInt(match[3] ?? "", 10);
    if (!Number.isFinite(year) || month < 1 || month > 12 || day < 1 || day > 31) {
        return null;
    }
    const probe = new Date(Date.UTC(year, month - 1, day));
    if (
        probe.getUTCFullYear() !== year ||
        probe.getUTCMonth() !== month - 1 ||
        probe.getUTCDate() !== day
    ) {
        return null;
    }
    return { year, month, day };
}

export function isValidPolicyEffectiveDateIso(iso: string): boolean {
    return parseIsoDateParts(iso) !== null;
}

export function formatPolicyDateJa(iso: string, withWeekday = false): string {
    const parts = parseIsoDateParts(iso);
    if (!parts) {
        return iso.trim();
    }
    const base = `${parts.year}年${parts.month}月${parts.day}日`;
    if (!withWeekday) {
        return base;
    }
    const weekdayIdx = new Date(Date.UTC(parts.year, parts.month - 1, parts.day)).getUTCDay();
    return `${base}（${JA_WEEKDAYS[weekdayIdx] ?? ""}）`;
}

export function formatPolicyDateEn(iso: string, shortMonth = false): string {
    const parts = parseIsoDateParts(iso);
    if (!parts) {
        return iso.trim();
    }
    const monthList = shortMonth ? EN_MONTHS_SHORT : EN_MONTHS_LONG;
    const label = monthList[parts.month - 1] ?? String(parts.month);
    return `${label} ${parts.day}, ${parts.year}`;
}

export function buildPolicyChangelogTemplate(
    presetId: PolicyChangelogTemplateId,
    effectiveDateIso: string,
    siteOrigin?: string,
): ChangelogTemplatePayload {
    const origin = resolvePublicTemplateOrigin(siteOrigin);
    const termsUrl = `${origin}/terms`;
    const privacyUrl = `${origin}/privacy`;
    const jaDate = formatPolicyDateJa(effectiveDateIso, false);
    const jaDateWd = formatPolicyDateJa(effectiveDateIso, true);
    const enLong = formatPolicyDateEn(effectiveDateIso, false);
    const enShort = formatPolicyDateEn(effectiveDateIso, true);

    switch (presetId) {
        case "legal_both_material":
            return {
                categories: ["announcement"],
                notifyOnJoin: true,
                titleJa: `利用規約・プライバシーポリシー改定のお知らせ（${jaDate}施行）`,
                bodyJa: [
                    `${jaDateWd}より、voicett の利用規約およびプライバシーポリシーを改定します。主な変更点は、（ここに変更概要を簡潔に記載してください）。`,
                    "",
                    "## 主な変更点",
                    "- 利用規約 第○条: （変更内容と理由を記載）",
                    "- プライバシーポリシー 第○条: （変更内容と理由を記載）",
                    "",
                    "## 効力発生日・対象文書",
                    `- 効力発生日: ${jaDate}`,
                    `- 利用規約: ${termsUrl}`,
                    `- プライバシーポリシー: ${privacyUrl}`,
                    "",
                    "## 変更に同意されない場合",
                    "効力発生日以降も本サービスを継続して利用された場合、改定後の規約・ポリシーが適用されます。ご同意いただけない場合は、効力発生日までに Discord サーバーからの Bot 退室（キック）、または配信コメント読み上げ画面（/live）上でのワークスペース削除を行ってください。",
                ].join("\n"),
                titleEn: `Terms of Service & Privacy Policy Update (Effective ${enShort})`,
                bodyEn: [
                    `Effective ${enLong}, we are updating the voicett Terms of Service and Privacy Policy. (Summarize the key updates briefly here.)`,
                    "",
                    "## Key Changes",
                    "- Terms of Service: (Summarize changes)",
                    "- Privacy Policy: (Summarize changes)",
                    "",
                    "## Effective Date & Documents",
                    `- Effective date: ${enLong}`,
                    `- Terms of Service (Japanese): ${termsUrl}`,
                    `- Privacy Policy (Japanese): ${privacyUrl}`,
                    "",
                    "## If You Do Not Agree",
                    "Continued use after the effective date is governed by the updated documents. If you do not agree, please remove the bot from your Discord server or delete your workspace in Live TTS (/live) before the effective date.",
                ].join("\n"),
            };

        case "legal_terms_update":
            return {
                categories: ["announcement"],
                notifyOnJoin: true,
                titleJa: `利用規約改定のお知らせ（${jaDate}施行）`,
                bodyJa: [
                    `${jaDateWd}より、voicett の利用規約を改定します。主な変更点は、（ここに変更概要を簡潔に記載してください）。`,
                    "",
                    "## 主な変更点",
                    "- 第○条: （変更内容と理由を記載）",
                    "",
                    "## 効力発生日・対象文書",
                    `- 効力発生日: ${jaDate}`,
                    `- 改定後の利用規約: ${termsUrl}`,
                    "",
                    "## 変更に同意されない場合",
                    "効力発生日以降も本サービスを継続して利用された場合、改定後の利用規約が適用されます。ご同意いただけない場合は、効力発生日までに Discord サーバーからの Bot 退室（キック）、または配信コメント読み上げ画面（/live）上でのワークスペース削除を行ってください。",
                ].join("\n"),
                titleEn: `Terms of Service Update (Effective ${enShort})`,
                bodyEn: [
                    `Effective ${enLong}, we are updating the voicett Terms of Service. (Summarize the key updates briefly here.)`,
                    "",
                    "## Key Changes",
                    "- Article X: (Summarize changes)",
                    "",
                    "## Effective Date & Document",
                    `- Effective date: ${enLong}`,
                    `- Terms of Service (Japanese): ${termsUrl}`,
                    "",
                    "## If You Do Not Agree",
                    "Continued use after the effective date is governed by the updated Terms. If you do not agree, please remove the bot from your Discord server or delete your workspace in Live TTS (/live) before the effective date.",
                ].join("\n"),
            };

        case "legal_privacy_minor":
            return {
                categories: ["announcement"],
                notifyOnJoin: false,
                titleJa: "プライバシーポリシーの記載整理のお知らせ",
                bodyJa: [
                    `${jaDateWd}付で、プライバシーポリシーの表記を一部整理します。収集する情報や利用目的の実質的な変更はなく、お客様への追加のお手続きは不要です。`,
                    "",
                    "## 主な変更点",
                    "- 第○条: （表記の整理内容を記載）",
                    "",
                    "## 対象文書",
                    `- 効力発生日: ${jaDate}`,
                    `- プライバシーポリシー: ${privacyUrl}`,
                ].join("\n"),
                titleEn: "Privacy Policy Clarification Notice",
                bodyEn: [
                    `Effective ${enLong}, we are clarifying wording in our Privacy Policy. No new data is collected, existing purposes are unchanged, and no action is required.`,
                    "",
                    "## Summary",
                    "- Article X: (Summarize wording clarifications)",
                    "",
                    "## Document",
                    `- Effective date: ${enLong}`,
                    `- Privacy Policy (Japanese): ${privacyUrl}`,
                ].join("\n"),
            };
    }
}

export function isPolicyAnnouncementDraft(
    categories: readonly ChangelogCategory[],
    titleJa: string,
    bodyJa: string,
): boolean {
    if (!categories.includes("announcement")) {
        return false;
    }
    const combined = `${titleJa}\n${bodyJa}`;
    return /利用規約|プライバシーポリシー|\/terms\b|\/privacy\b/.test(combined);
}

export function evaluateCivilCodeNoticeChecklist(
    titleJa: string,
    bodyJa: string,
    titleEn = "",
    bodyEn = "",
): readonly CivilCodeCheckItem[] {
    const combined = `${titleJa}\n${bodyJa}`;
    const allText = `${titleJa}\n${bodyJa}\n${titleEn}\n${bodyEn}`;
    const lead = extractChangelogLeadParagraph(bodyJa);
    const leadRunes = countCodePoints(lead);

    const mentionsTerms = /利用規約/.test(combined);
    const mentionsPrivacy = /プライバシーポリシー/.test(combined);
    const hasTermsLink = /\/terms\b/.test(bodyJa);
    const hasPrivacyLink = /\/privacy\b/.test(bodyJa);
    let documentLinkOk = hasTermsLink || hasPrivacyLink;
    if (mentionsTerms && mentionsPrivacy) {
        documentLinkOk = hasTermsLink && hasPrivacyLink;
    } else if (mentionsTerms) {
        documentLinkOk = hasTermsLink;
    } else if (mentionsPrivacy) {
        documentLinkOk = hasPrivacyLink;
    }

    return [
        {
            id: "change_notice",
            label: "States revision / update",
            ok: /改定|変更|整理/.test(combined),
        },
        {
            id: "document_link",
            label: "Links referenced /terms & /privacy",
            ok: documentLinkOk,
        },
        {
            id: "effective_date",
            label: "Includes effective date",
            ok: /\d{4}年\d{1,2}月\d{1,2}日/.test(combined),
        },
        {
            id: "no_placeholders",
            label: "No unfilled template placeholders",
            ok: !TEMPLATE_PLACEHOLDER_RE.test(allText),
        },
        {
            id: "join_lead_length",
            label: `Lead fits /join (<= ${DISCORD_JOIN_LEAD_MAX_RUNES} chars)`,
            ok: leadRunes > 0 && leadRunes <= DISCORD_JOIN_LEAD_MAX_RUNES,
        },
    ];
}
