import { getRouterParam } from "vite-hub/server";

import { defineAdminApiHandler, readJsonObjectBody } from "../../../utils/admin-api";
import {
    mapFeatureFlagUpstreamError,
    parseFeatureFlagKeyParam,
    parseFeatureFlagUpdateBody,
} from "../../../utils/flag-validation";
import { updateVoicettFlag } from "../../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ event, env }) => {
        const key = parseFeatureFlagKeyParam(getRouterParam(event, "key"));
        const body = await readJsonObjectBody(event);
        const payload = parseFeatureFlagUpdateBody(body);

        try {
            return await updateVoicettFlag(env, key, payload);
        } catch (err) {
            mapFeatureFlagUpstreamError(err);
        }
    },
    {
        error: "flag_update_failed",
        message: "Unable to update feature flag.",
    },
);
