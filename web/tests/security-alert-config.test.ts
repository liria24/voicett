import type { DatabaseSync } from "node:sqlite";

import { describe, expect, test } from "vitest";

import type { EnvRecord } from "../server/utils/env";
import { resetOwnerCacheForTest } from "../server/utils/owner";
import {
    SecurityAlertConfigError,
    SecurityIncidentValidationError,
    deleteSecurityAlertWebhook,
    formatMaskedDiscordWebhookUrl,
    listAssignableSecurityOwners,
    normalizeSecurityStatusFilter,
    parseDiscordWebhookUrl,
    querySecurityAlertConfigResponse,
    querySecuritySnapshot,
    resetSecuritySnapshotCacheForTest,
    resolveSecurityAlertDeliveryTarget,
    sealSecurityWebhookUrl,
    unsealSecurityWebhookUrl,
    updateSecurityIncident,
    upsertSecurityAlertConfig,
    upsertSecurityIncident,
    validateSecurityAssignee,
} from "../server/utils/security-store";
import { openMigratedTestD1 } from "./helpers/sqlite-d1";

const VALID_PRIMARY_SECRET = "primary-security-seal-secret-0123456789abcdef";
const VALID_ROTATED_SECRET = "rotated-security-seal-secret-fedcba9876543210";
const VALID_VITEHUB_SECRET = "fallback-vitehub-seal-secret-0123456789abcdef";
const ENV_WEBHOOK_TOKEN = "envWebhookToken1234567890abcdefghij";
const ENV_WEBHOOK_URL = `https://discord.com/api/webhooks/111111111111111111/${ENV_WEBHOOK_TOKEN}`;
const D1_WEBHOOK_TOKEN = "dynamicWebhookSecretToken9876543210xyz";
const D1_WEBHOOK_URL = `https://canary.discord.com/api/webhooks/222222222222222222/${D1_WEBHOOK_TOKEN}?thread_id=333333333333333333`;

function insertUser(
    sqlite: DatabaseSync,
    row: {
        id: string;
        name: string;
        email: string;
        discordId: string | null;
        image?: string | null;
    },
): void {
    const nowMs = Date.UTC(2026, 11, 25, 0, 0, 0);
    sqlite
        .prepare(
            `INSERT INTO user (id, name, email, email_verified, image, created_at, updated_at, discord_id)
             VALUES (?, ?, ?, 1, ?, ?, ?, ?)`,
        )
        .run(row.id, row.name, row.email, row.image ?? null, nowMs, nowMs, row.discordId);
}

describe("security alert config URL validation & ViteHub sealing", () => {
    test("validates Discord webhook URLs strictly and formats masked display URLs", () => {
        const parsed = parseDiscordWebhookUrl(D1_WEBHOOK_URL);
        expect(parsed).not.toBeNull();
        expect(parsed?.host).toBe("canary.discord.com");
        expect(parsed?.webhookId).toBe("222222222222222222");
        expect(parsed?.threadId).toBe("333333333333333333");
        expect(parsed?.maskedUrl).toBe(
            "https://canary.discord.com/api/webhooks/222222222222222222/[redacted]?thread_id=333333333333333333",
        );
        expect(parsed?.maskedUrl).not.toContain(D1_WEBHOOK_TOKEN);

        expect(formatMaskedDiscordWebhookUrl("discord.com", "111111111111111111")).toBe(
            "https://discord.com/api/webhooks/111111111111111111/[redacted]",
        );

        const ptb = parseDiscordWebhookUrl(
            "https://ptb.discord.com/api/webhooks/123456789012345678/abcdefghijklmnopqrstuvwxyz1234567890",
        );
        expect(ptb?.host).toBe("ptb.discord.com");
        expect(ptb?.threadId).toBeNull();

        // Reject SSRF, HTTP, arbitrary hosts, invalid paths, and invalid thread_id.
        expect(
            parseDiscordWebhookUrl(
                "http://discord.com/api/webhooks/123456789012345678/abcdefghijklmnopqrstuvwxyz1234567890",
            ),
        ).toBeNull();
        expect(
            parseDiscordWebhookUrl(
                "https://evil.example/api/webhooks/123456789012345678/abcdefghijklmnopqrstuvwxyz1234567890",
            ),
        ).toBeNull();
        expect(parseDiscordWebhookUrl("https://discord.com/api/webhooks/123/short")).toBeNull();
        expect(
            parseDiscordWebhookUrl(
                "https://discord.com/api/webhooks/123456789012345678/abcdefghijklmnopqrstuvwxyz1234567890?thread_id=not-a-snowflake",
            ),
        ).toBeNull();
    });

    test("seals and unseals webhook URLs with rotation and isolated secret fallback", async () => {
        const primaryEnv: EnvRecord = {
            SECURITY_CONFIG_SEAL_SECRET: VALID_PRIMARY_SECRET,
        };
        const sealed = await sealSecurityWebhookUrl(primaryEnv, D1_WEBHOOK_URL);
        expect(sealed).not.toContain(D1_WEBHOOK_TOKEN);
        expect(await unsealSecurityWebhookUrl(primaryEnv, sealed)).toBe(D1_WEBHOOK_URL);

        // Key rotation: primary rotates while previous holds the old secret.
        const rotatedEnv: EnvRecord = {
            SECURITY_CONFIG_SEAL_SECRET: VALID_ROTATED_SECRET,
            SECURITY_CONFIG_SEAL_SECRET_PREVIOUS: VALID_PRIMARY_SECRET,
        };
        expect(await unsealSecurityWebhookUrl(rotatedEnv, sealed)).toBe(D1_WEBHOOK_URL);

        // Once previous secret is dropped, ciphertext sealed with the old key fails to unseal.
        const droppedPrevEnv: EnvRecord = {
            SECURITY_CONFIG_SEAL_SECRET: VALID_ROTATED_SECRET,
        };
        await expect(unsealSecurityWebhookUrl(droppedPrevEnv, sealed)).rejects.toMatchObject({
            code: "unseal_failed",
        });

        // Falls back to VITEHUB_SECRET only when SECURITY_CONFIG_SEAL_SECRET is completely unset.
        const vitehubEnv: EnvRecord = {
            VITEHUB_SECRET: VALID_VITEHUB_SECRET,
        };
        const sealedWithFallback = await sealSecurityWebhookUrl(vitehubEnv, ENV_WEBHOOK_URL);
        expect(await unsealSecurityWebhookUrl(vitehubEnv, sealedWithFallback)).toBe(
            ENV_WEBHOOK_URL,
        );
        // SEC-04: Rotating VITEHUB_SECRET with VITEHUB_SECRET_PREVIOUS keeps fallback-sealed webhooks readable,
        // including comma-separated multi-rotation lists matching @vite-hub/env's format.
        const rotatedVitehubEnv: EnvRecord = {
            VITEHUB_SECRET: "rotated-vitehub-fallback-secret-9876543210fedcba",
            VITEHUB_SECRET_PREVIOUS: `another-retired-secret-0000000000000000000000, ${VALID_VITEHUB_SECRET}`,
        };
        expect(await unsealSecurityWebhookUrl(rotatedVitehubEnv, sealedWithFallback)).toBe(
            ENV_WEBHOOK_URL,
        );

        // Short SECURITY_CONFIG_SEAL_SECRET rejects explicitly instead of silently falling back.
        const shortPrimaryEnv: EnvRecord = {
            SECURITY_CONFIG_SEAL_SECRET: "too-short",
            VITEHUB_SECRET: VALID_VITEHUB_SECRET,
        };
        await expect(sealSecurityWebhookUrl(shortPrimaryEnv, ENV_WEBHOOK_URL)).rejects.toThrow(
            SecurityAlertConfigError,
        );
        await expect(
            sealSecurityWebhookUrl(shortPrimaryEnv, ENV_WEBHOOK_URL),
        ).rejects.toMatchObject({
            status: 503,
            code: "seal_secret_invalid",
        });

        // Isolated from BETTER_AUTH_SECRET: never uses BETTER_AUTH_SECRET as a sealing key.
        const authOnlyEnv: EnvRecord = {
            BETTER_AUTH_SECRET: "better-auth-secret-0123456789abcdef0123456789",
        };
        await expect(sealSecurityWebhookUrl(authOnlyEnv, ENV_WEBHOOK_URL)).rejects.toMatchObject({
            status: 503,
            code: "seal_secret_missing",
        });
    });
});

describe("security alert config D1 precedence & runtime delivery", () => {
    test("enforces D1 vs env precedence, never leaks tokens, and uses dynamic config for incident alerts", async () => {
        resetSecuritySnapshotCacheForTest();
        const { db } = openMigratedTestD1();
        const env: EnvRecord = {
            DB: db,
            SECURITY_CONFIG_SEAL_SECRET: VALID_PRIMARY_SECRET,
            SECURITY_WEBHOOK_URL: ENV_WEBHOOK_URL,
            SECURITY_ALERT_MIN_SEVERITY: "high",
        };

        // 1. No D1 row yet -> read-only env fallback for both webhook and min severity.
        const initial = await querySecurityAlertConfigResponse(env);
        expect(initial.webhook_configured).toBe(true);
        expect(initial.webhook_source).toBe("env");
        expect(initial.masked_url).toBe(
            "https://discord.com/api/webhooks/111111111111111111/[redacted]",
        );
        expect(initial.alert_min_severity).toBe("high");
        expect(initial.alert_min_severity_source).toBe("env");
        expect(JSON.stringify(initial)).not.toContain(ENV_WEBHOOK_TOKEN);

        // 2. Updating ONLY alert_min_severity preserves env webhook fallback (sealedWebhookUrl stays null).
        const afterSeverity = await upsertSecurityAlertConfig(
            env,
            { alertMinSeverity: "low" },
            "owner-1",
            { nowSec: 1_766_800_000 },
        );
        expect(afterSeverity.webhook_configured).toBe(true);
        expect(afterSeverity.webhook_source).toBe("env");
        expect(afterSeverity.alert_min_severity).toBe("low");
        expect(afterSeverity.alert_min_severity_source).toBe("d1");

        // 3. Saving dynamic webhook overrides env, masks response, and keeps raw token out of D1 audit events.
        const afterSave = await upsertSecurityAlertConfig(
            env,
            { webhookUrl: D1_WEBHOOK_URL, alertMinSeverity: "medium" },
            "owner-1",
            { nowSec: 1_766_800_060 },
        );
        expect(afterSave.webhook_configured).toBe(true);
        expect(afterSave.webhook_source).toBe("d1");
        expect(afterSave.webhook_host).toBe("canary.discord.com");
        expect(afterSave.webhook_id).toBe("222222222222222222");
        expect(afterSave.webhook_thread_id).toBe("333333333333333333");
        expect(afterSave.masked_url).toBe(
            "https://canary.discord.com/api/webhooks/222222222222222222/[redacted]?thread_id=333333333333333333",
        );
        expect(afterSave.alert_min_severity).toBe("medium");
        expect(JSON.stringify(afterSave)).not.toContain(D1_WEBHOOK_TOKEN);

        const delivery = await resolveSecurityAlertDeliveryTarget(env);
        expect(delivery.source).toBe("d1");
        expect(delivery.webhookUrl).toBe(D1_WEBHOOK_URL);
        expect(delivery.alertMinSeverity).toBe("medium");

        // Verify upsertSecurityIncident delivers to the dynamic D1 webhook and honors dynamic min severity.
        const deliveredUrls: string[] = [];
        const fakeFetch = async (input: RequestInfo | URL) => {
            deliveredUrls.push(String(input));
            return new Response(null, { status: 204 });
        };

        // Low severity is below dynamic medium threshold -> not notified.
        const lowRes = await upsertSecurityIncident(env, {
            fingerprint: "test:low-signal",
            category: "unauthorized_access",
            severity: "low",
            title: "Low probe",
            description: "Below threshold",
            nowSec: 1_766_800_120,
            fetchImpl: fakeFetch,
        });
        expect(lowRes.notified).toBe(false);
        expect(deliveredUrls).toEqual([]);

        // Medium severity meets dynamic threshold -> delivered to dynamic D1 webhook (not env webhook).
        const medRes = await upsertSecurityIncident(env, {
            fingerprint: "test:med-signal",
            category: "unauthorized_access",
            severity: "medium",
            title: "Medium probe",
            description: "Meets threshold",
            nowSec: 1_766_800_130,
            fetchImpl: fakeFetch,
        });
        expect(medRes.notified).toBe(true);
        expect(deliveredUrls).toEqual([D1_WEBHOOK_URL]);

        // Audit events must never contain raw webhook token.
        const snap = await querySecuritySnapshot(env, { status: "all", refresh: true });
        expect(JSON.stringify(snap.recent_events)).not.toContain(D1_WEBHOOK_TOKEN);
        expect(JSON.stringify(snap.recent_events)).not.toContain(ENV_WEBHOOK_TOKEN);

        // 4. Deleting webhook writes "" sentinel -> stays unset (never silently reverts to env),
        //    while preserving alert_min_severity.
        const afterDelete = await deleteSecurityAlertWebhook(env, "owner-1", {
            nowSec: 1_766_800_200,
        });
        expect(afterDelete.webhook_configured).toBe(false);
        expect(afterDelete.webhook_source).toBe("unset");
        expect(afterDelete.masked_url).toBeUndefined();
        expect(afterDelete.alert_min_severity).toBe("medium");
        expect(afterDelete.alert_min_severity_source).toBe("d1");

        const afterDeleteDelivery = await resolveSecurityAlertDeliveryTarget(env);
        expect(afterDeleteDelivery.source).toBe("unset");
        expect(afterDeleteDelivery.webhookUrl).toBeNull();
    });
});

describe("security incident assignees & strict owner boundary", () => {
    test("lists and validates only live Bot Owners, rejects Studio/revoked users, and supports closed filter", async () => {
        resetSecuritySnapshotCacheForTest();
        resetOwnerCacheForTest();
        const { sqlite, db } = openMigratedTestD1();
        const env: EnvRecord = {
            DB: db,
            OWNER_USER_IDS: "111111111111111111",
        };

        insertUser(sqlite, {
            id: "usr-owner",
            name: "Liria",
            email: "liria@example.invalid",
            discordId: "111111111111111111",
            image: "https://cdn.discordapp.com/avatars/111/abc.png",
        });
        insertUser(sqlite, {
            id: "usr-revoked",
            name: "Former Owner",
            email: "former@example.invalid",
            discordId: "222222222222222222",
        });
        insertUser(sqlite, {
            id: "usr-studio",
            name: "Twitch Broadcaster",
            email: "studio@example.invalid",
            discordId: null,
        });

        const assignable = await listAssignableSecurityOwners(env);
        expect(assignable).toEqual([
            {
                id: "usr-owner",
                discord_id: "111111111111111111",
                name: "Liria",
                image: "https://cdn.discordapp.com/avatars/111/abc.png",
            },
        ]);

        expect(await validateSecurityAssignee(env, "usr-owner")).toMatchObject({
            id: "usr-owner",
            discord_id: "111111111111111111",
        });
        expect(await validateSecurityAssignee(env, "usr-revoked")).toBeNull();
        expect(await validateSecurityAssignee(env, "usr-studio")).toBeNull();
        expect(await validateSecurityAssignee(env, "usr-missing")).toBeNull();

        const incOpen = await upsertSecurityIncident(env, {
            fingerprint: "test:open-inc",
            category: "infra_anomaly",
            severity: "high",
            title: "Open incident",
            description: "Needs triage",
            nowSec: 1_766_900_000,
            notify: false,
        });
        const incResolved = await upsertSecurityIncident(env, {
            fingerprint: "test:resolved-inc",
            category: "infra_anomaly",
            severity: "medium",
            title: "Resolved incident",
            description: "Fixed",
            nowSec: 1_766_900_010,
            notify: false,
        });
        const incDismissed = await upsertSecurityIncident(env, {
            fingerprint: "test:dismissed-inc",
            category: "unauthorized_access",
            severity: "low",
            title: "Dismissed incident",
            description: "Expected scanner",
            nowSec: 1_766_900_020,
            notify: false,
        });

        // Reject Studio broadcaster and revoked Discord user on partial update.
        await expect(
            updateSecurityIncident(env, {
                id: incOpen.incident!.id,
                assigneeId: "usr-studio",
                actor: "owner-1",
            }),
        ).rejects.toThrow(SecurityIncidentValidationError);
        await expect(
            updateSecurityIncident(env, {
                id: incOpen.incident!.id,
                assigneeId: "usr-studio",
                actor: "owner-1",
            }),
        ).rejects.toMatchObject({ code: "invalid_assignee" });
        await expect(
            updateSecurityIncident(env, {
                id: incOpen.incident!.id,
                assigneeId: "usr-revoked",
                actor: "owner-1",
            }),
        ).rejects.toMatchObject({ code: "invalid_assignee" });

        // Assign active Bot Owner without changing status.
        const assigned = await updateSecurityIncident(env, {
            id: incOpen.incident!.id,
            assigneeId: "usr-owner",
            actor: "owner-1",
            nowSec: 1_766_900_030,
        });
        expect(assigned.incident?.status).toBe("open");
        expect(assigned.incident?.assignee).toMatchObject({
            id: "usr-owner",
            name: "Liria",
            discord_id: "111111111111111111",
        });

        // Snapshot includes assignable_owners and populates incident.assignee.
        const openSnap = await querySecuritySnapshot(env, { status: "open", refresh: true });
        expect(openSnap.assignable_owners ?? []).toHaveLength(1);
        expect(openSnap.assignable_owners?.[0]?.id).toBe("usr-owner");
        const snapOpenInc = openSnap.incidents.find((i) => i.id === incOpen.incident!.id);
        expect(snapOpenInc?.assignee?.name).toBe("Liria");

        // Unassign cleanly.
        const unassigned = await updateSecurityIncident(env, {
            id: incOpen.incident!.id,
            assigneeId: null,
            actor: "owner-1",
            nowSec: 1_766_900_040,
        });
        expect(unassigned.incident?.assignee).toBeUndefined();

        // Transition second & third incidents to resolved and dismissed and verify `closed` filter.
        await updateSecurityIncident(env, {
            id: incResolved.incident!.id,
            status: "resolved",
            resolutionNote: "Patched",
            actor: "owner-1",
            nowSec: 1_766_900_050,
        });
        await updateSecurityIncident(env, {
            id: incDismissed.incident!.id,
            status: "dismissed",
            resolutionNote: "False alarm",
            actor: "owner-1",
            nowSec: 1_766_900_060,
        });

        const closedSnap = await querySecuritySnapshot(env, { status: "closed", refresh: true });
        expect(closedSnap.incidents.map((i) => i.status).sort()).toEqual(["dismissed", "resolved"]);
        expect(closedSnap.counts.open_total).toBe(1);
        expect(closedSnap.counts.resolved_total).toBe(1);
        expect(closedSnap.counts.dismissed_total).toBe(1);

        // Legacy `active` query param maps cleanly to `open`.
        const legacyActiveSnap = await querySecuritySnapshot(env, {
            status: normalizeSecurityStatusFilter("active"),
            refresh: true,
        });
        expect(legacyActiveSnap.incidents.map((i) => i.id)).toEqual([incOpen.incident!.id]);
    });
});
