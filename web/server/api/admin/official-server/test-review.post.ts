import { createAdminHttpError, defineAdminApiHandler } from "../../../utils/admin-api";
import { testVoicettOfficialReviewChannel, VoicettApiError } from "../../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ env }) => {
        try {
            return await testVoicettOfficialReviewChannel(env);
        } catch (err) {
            if (err instanceof VoicettApiError && err.status === 400) {
                throw createAdminHttpError(
                    400,
                    "test_review_failed",
                    err.message || "Unable to send test notification to review channel.",
                );
            }
            throw err;
        }
    },
    {
        error: "official_server_test_failed",
        message: "Unable to send review channel test message.",
    },
);
