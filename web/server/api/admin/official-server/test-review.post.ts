import { HTTPError } from "vite-hub/server";

import { defineAdminApiHandler } from "../../../utils/admin-api";
import { testVoicettOfficialReviewChannel, VoicettApiError } from "../../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ env }) => {
        try {
            return await testVoicettOfficialReviewChannel(env);
        } catch (err) {
            if (err instanceof VoicettApiError && err.status === 400) {
                throw new HTTPError({
                    status: 400,
                    message: err.message || "Unable to send test notification to review channel.",
                    data: {
                        error: "test_review_failed",
                        message:
                            err.message || "Unable to send test notification to review channel.",
                    },
                });
            }
            throw err;
        }
    },
    {
        error: "official_server_test_failed",
        message: "Unable to send review channel test message.",
    },
);
