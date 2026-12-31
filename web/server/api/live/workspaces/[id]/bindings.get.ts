import { getRouterParam } from "vite-hub/server";

import type { LiveBinding } from "../../../../../shared/types/live";
import { defineLiveApiHandler, parseLiveWorkspaceId } from "../../../../utils/live-api";
import { requestVoicettLiveJson } from "../../../../utils/live-delegation";

export default defineLiveApiHandler<{ bindings: LiveBinding[] }>(
    async ({ event, env, user }) => {
        const wsId = parseLiveWorkspaceId(getRouterParam(event, "id"));
        return requestVoicettLiveJson<{ bindings: LiveBinding[] }>(
            env,
            `/v1/live/workspaces/${wsId}/bindings`,
            { sub: user.id, workspaceId: wsId, scope: "live:read" },
            { method: "GET" },
        );
    },
    {
        error: "live_bindings_list_failed",
        message: "Unable to list workspace bindings.",
    },
);
