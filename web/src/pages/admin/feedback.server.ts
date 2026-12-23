import { defineHandler, defineHead } from "void";
import { createVoicettDefer, requireAdminPageOwner } from "../../server/admin-guard";
import { fetchVoicettFeedback } from "../../server/voicett-client";

export const head = defineHead(() => ({
    title: "Feedback - voicett",
}));

export const loader = defineHandler(async (c) => {
    const auth = await requireAdminPageOwner(c);
    if (!auth.ok) {
        return auth.response;
    }

    const { env } = auth;
    const voicett = createVoicettDefer(env);

    return {
        initialFeedback: voicett.deferNullable((token) =>
            fetchVoicettFeedback(env, "open", 100, { token }),
        ),
    };
});
