import { getRouterParam } from "vite-hub/server";

import type { LiveBinding } from "../../../../../shared/types/live";
import { readJsonObjectBody } from "../../../../utils/admin-api";
import { resolveAppDatabase } from "../../../../utils/d1";
import {
    assertOwnedStreamSourceBinding,
    defineLiveApiHandler,
    parseLiveWorkspaceId,
} from "../../../../utils/live-api";
import { requestVoicettLiveJson } from "../../../../utils/live-delegation";

export default defineLiveApiHandler<LiveBinding>(
    async ({ event, env, user }) => {
        const wsId = parseLiveWorkspaceId(getRouterParam(event, "id"));
        const body = await readJsonObjectBody(event);
        await assertOwnedStreamSourceBinding(resolveAppDatabase(env), user.id, body);
        return requestVoicettLiveJson<LiveBinding>(
            env,
            `/v1/live/workspaces/${wsId}/bindings`,
            { sub: user.id, workspaceId: wsId, scope: "live:write" },
            { method: "PUT", body },
        );
    },
    {
        error: "live_binding_save_failed",
        message: "Unable to save workspace binding.",
    },
);
