import { FEEDBACK_STATUSES } from "../../../shared/constants/domain";
import { normalizeEnumOrNull } from "../../../shared/utils/text";
import {
    createAdminHttpError,
    defineAdminApiHandler,
    readJsonObjectBody,
    requirePositiveSafeInt,
} from "../../utils/admin-api";
import { VoicettApiError, updateVoicettFeedbackStatus } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ event, env }) => {
        const body = await readJsonObjectBody(event);

        const id = requirePositiveSafeInt(
            body.id,
            "invalid_id",
            "Feedback id must be a positive integer.",
        );
        const status = normalizeEnumOrNull(body.status, FEEDBACK_STATUSES);
        if (!status) {
            throw createAdminHttpError(400, "invalid_status", "Status must be open or resolved.");
        }

        try {
            return await updateVoicettFeedbackStatus(env, id, status);
        } catch (err) {
            if (err instanceof VoicettApiError && (err.status === 400 || err.status === 404)) {
                throw createAdminHttpError(err.status, err.code, err.message);
            }
            throw err;
        }
    },
    {
        error: "feedback_update_failed",
        message: "Unable to update feedback status.",
    },
);
