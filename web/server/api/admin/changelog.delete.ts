import {
    defineAdminApiHandler,
    readJsonObjectBody,
    requirePositiveSafeInt,
} from "../../utils/admin-api";
import { mapChangelogUpstreamError } from "../../utils/changelog-validation";
import { deleteVoicettChangelog } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ event, env }) => {
        const body = await readJsonObjectBody(event);
        const id = requirePositiveSafeInt(
            body.id,
            "invalid_id",
            "Changelog id must be a positive integer.",
        );

        try {
            // Published entries cannot be deleted (Go returns 400), so public /changelog caches are unaffected.
            return await deleteVoicettChangelog(env, id);
        } catch (err) {
            mapChangelogUpstreamError(err, "delete");
        }
    },
    {
        error: "changelog_delete_failed",
        message: "Unable to delete changelog entry.",
    },
);
