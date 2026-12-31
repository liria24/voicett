import { getRouterParam } from "vite-hub/server";

import type { LiveDictEntry } from "../../../../../shared/types/live";
import { readJsonObjectBody } from "../../../../utils/admin-api";
import { defineLiveApiHandler, parseLiveWorkspaceId } from "../../../../utils/live-api";
import { requestVoicettLiveJson } from "../../../../utils/live-delegation";

export default defineLiveApiHandler<LiveDictEntry>(
    async ({ event, env, user }) => {
        const wsId = parseLiveWorkspaceId(getRouterParam(event, "id"));
        const body = await readJsonObjectBody(event);
        return requestVoicettLiveJson<LiveDictEntry>(
            env,
            `/v1/live/workspaces/${wsId}/dict`,
            { sub: user.id, workspaceId: wsId, scope: "live:write" },
            { method: "PUT", body },
        );
    },
    {
        error: "live_dict_save_failed",
        message: "Unable to save dictionary entry.",
    },
);
