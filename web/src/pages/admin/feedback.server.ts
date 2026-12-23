import { defer, defineHandler, defineHead } from "void";
import type { EnvRecord } from "../../server/env";
import { OwnerForbiddenError, requireOwner } from "../../server/owner";
import { fetchVoicettFeedback } from "../../server/voicett-client";
import type { OwnerProfile } from "../../types/dashboard";

export const head = defineHead(() => ({
    title: "Feedback - voicett",
}));

export const loader = defineHandler(async (c) => {
    let owner: OwnerProfile;
    try {
        owner = await requireOwner(c, { throwRedirect: "/login" });
    } catch (err) {
        if (err instanceof OwnerForbiddenError) {
            return c.redirect("/login?error=forbidden");
        }
        throw err;
    }

    const env = c.env as unknown as EnvRecord;

    return {
        owner,
        initialFeedback: defer(async () =>
            fetchVoicettFeedback(env, "open", 100).catch(() => null),
        ),
    };
});
