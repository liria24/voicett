import { getRouterParam } from "vite-hub/server";

import type { LiveDictEntry } from "../../../../../shared/types/live";
import { defineLiveApiHandler, parseLiveWorkspaceId } from "../../../../utils/live-api";
import { requestVoicettLiveJson } from "../../../../utils/live-delegation";

export default defineLiveApiHandler<{ entries: LiveDictEntry[] }>(
    async ({ event, env, user }) => {
        const wsId = parseLiveWorkspaceId(getRouterParam(event, "id"));
        return requestVoicettLiveJson<{ entries: LiveDictEntry[] }>(
            env,
            `/v1/live/workspaces/${wsId}/dict`,
            { sub: user.id, workspaceId: wsId, scope: "live:read" },
            { method: "GET" },
        );
    },
    {
        error: "live_dict_list_failed",
        message: "Unable to load reading dictionary.",
    },
);
