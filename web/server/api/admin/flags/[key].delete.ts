import { getRouterParam } from "vite-hub/server";

import { defineAdminApiHandler } from "../../../utils/admin-api";
import {
    mapFeatureFlagUpstreamError,
    parseFeatureFlagKeyParam,
} from "../../../utils/flag-validation";
import { resetVoicettFlag } from "../../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ event, env }) => {
        const key = parseFeatureFlagKeyParam(getRouterParam(event, "key"));

        try {
            return await resetVoicettFlag(env, key);
        } catch (err) {
            mapFeatureFlagUpstreamError(err);
        }
    },
    {
        error: "flag_reset_failed",
        message: "Unable to reset feature flag.",
    },
);
