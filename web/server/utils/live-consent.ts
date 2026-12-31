import { eq } from "drizzle-orm";

import { LEGAL_CONSENT_VERSION } from "../../shared/content/legal";
import type { LiveLegalConsentState } from "../../shared/types/live";
import { liveLegalConsents } from "../databases/default";
import { createAdminHttpError } from "./admin-api";
import { toAppDatabase } from "./d1";
import type { VoicettDatabaseInput } from "./d1";

function resolveUnixSec(nowSec?: number): number {
    return typeof nowSec === "number" && Number.isFinite(nowSec)
        ? Math.floor(nowSec)
        : Math.floor(Date.now() / 1000);
}

/**
 * Reads a Live TTS user's recorded legal consent version from D1 `live_legal_consents`
 * and compares it against the active `currentVersion`.
 */
export async function getLiveLegalConsentState(
    dbInput: VoicettDatabaseInput,
    userId: string,
    currentVersion: string = LEGAL_CONSENT_VERSION,
): Promise<LiveLegalConsentState> {
    const cleanUserId = userId.trim();
    if (!cleanUserId) {
        return {
            current_version: currentVersion,
            accepted_version: null,
            accepted_at: null,
            requires_reconsent: true,
        };
    }

    const db = toAppDatabase(dbInput);
    const rows = await db
        .select({
            acceptedVersion: liveLegalConsents.acceptedVersion,
            acceptedAt: liveLegalConsents.acceptedAt,
        })
        .from(liveLegalConsents)
        .where(eq(liveLegalConsents.userId, cleanUserId))
        .limit(1);

    const row = rows[0];
    const acceptedVersion = row?.acceptedVersion ?? null;
    const acceptedAt = typeof row?.acceptedAt === "number" ? row.acceptedAt : null;
    return {
        current_version: currentVersion,
        accepted_version: acceptedVersion,
        accepted_at: acceptedAt,
        requires_reconsent: acceptedVersion !== currentVersion,
    };
}

/**
 * Records or updates a Live TTS user's explicit acceptance of `version` (Unix seconds).
 */
export async function recordLiveLegalConsent(
    dbInput: VoicettDatabaseInput,
    userId: string,
    version: string = LEGAL_CONSENT_VERSION,
    options?: { nowSec?: number; currentVersion?: string },
): Promise<LiveLegalConsentState> {
    const cleanUserId = userId.trim();
    const cleanVersion = version.trim();
    const currentVersion = options?.currentVersion ?? LEGAL_CONSENT_VERSION;
    if (!cleanUserId || !cleanVersion) {
        throw createAdminHttpError(400, "invalid_consent_request", "Valid version is required.");
    }

    const ts = resolveUnixSec(options?.nowSec);
    const db = toAppDatabase(dbInput);
    await db
        .insert(liveLegalConsents)
        .values({
            userId: cleanUserId,
            acceptedVersion: cleanVersion,
            acceptedAt: ts,
            updatedAt: ts,
        })
        .onConflictDoUpdate({
            target: liveLegalConsents.userId,
            set: {
                acceptedVersion: cleanVersion,
                acceptedAt: ts,
                updatedAt: ts,
            },
        });

    return {
        current_version: currentVersion,
        accepted_version: cleanVersion,
        accepted_at: ts,
        requires_reconsent: cleanVersion !== currentVersion,
    };
}

/**
 * Records initial legal acceptance when a brand-new Live TTS user signs up via `/live/login`.
 * Uses `onConflictDoNothing` so an existing user's prior version is never silently overwritten.
 */
export async function recordInitialLiveLegalConsentIfMissing(
    dbInput: VoicettDatabaseInput,
    userId: string,
    version: string = LEGAL_CONSENT_VERSION,
    options?: { nowSec?: number },
): Promise<void> {
    const cleanUserId = userId.trim();
    const cleanVersion = version.trim();
    if (!cleanUserId || !cleanVersion) {
        return;
    }

    const ts = resolveUnixSec(options?.nowSec);
    const db = toAppDatabase(dbInput);
    await db
        .insert(liveLegalConsents)
        .values({
            userId: cleanUserId,
            acceptedVersion: cleanVersion,
            acceptedAt: ts,
            updatedAt: ts,
        })
        .onConflictDoNothing({
            target: liveLegalConsents.userId,
        });
}

/**
 * Enforces that a Live TTS user has accepted the active material legal version before mutating
 * workspaces, sessions, bindings, or dictionaries (opt-out `DELETE`, OBS token rotation, and
 * active OBS playback remain unobstructed).
 */
export async function assertLiveLegalConsentAccepted(
    dbInput: VoicettDatabaseInput,
    userId: string,
    currentVersion: string = LEGAL_CONSENT_VERSION,
): Promise<void> {
    const state = await getLiveLegalConsentState(dbInput, userId, currentVersion);
    if (state.requires_reconsent) {
        throw createAdminHttpError(
            403,
            "legal_reconsent_required",
            "Please review and accept the updated Terms of Service and Privacy Policy before modifying Live TTS settings.",
            {
                current_version: state.current_version,
            },
        );
    }
}
