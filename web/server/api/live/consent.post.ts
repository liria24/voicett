import { LEGAL_CONSENT_VERSION } from "../../../shared/content/legal";
import type { LiveConsentAcceptResponse } from "../../../shared/types/live";
import { createAdminHttpError, readJsonObjectBody } from "../../utils/admin-api";
import { resolveAppDatabase } from "../../utils/d1";
import { defineLiveApiHandler } from "../../utils/live-api";
import { recordLiveLegalConsent } from "../../utils/live-consent";

export default defineLiveApiHandler<LiveConsentAcceptResponse>(
    async ({ event, env, user }) => {
        const body = await readJsonObjectBody(event);
        const requestedVersion = typeof body.version === "string" ? body.version.trim() : "";
        if (!requestedVersion) {
            throw createAdminHttpError(
                400,
                "invalid_consent_version",
                "Legal consent version is required.",
            );
        }
        if (requestedVersion !== LEGAL_CONSENT_VERSION) {
            throw createAdminHttpError(
                409,
                "consent_version_mismatch",
                "A newer Terms of Service or Privacy Policy version is active. Reload to review.",
                {
                    current_version: LEGAL_CONSENT_VERSION,
                },
            );
        }

        const db = resolveAppDatabase(env);
        if (!db) {
            throw createAdminHttpError(
                503,
                "database_unavailable",
                "Database binding unavailable.",
            );
        }

        const legalConsent = await recordLiveLegalConsent(db, user.id, requestedVersion);
        return {
            legal_consent: legalConsent,
        };
    },
    {
        error: "live_consent_failed",
        message: "Unable to record legal consent.",
    },
    {
        allowWithoutLegalConsent: true,
    },
);
