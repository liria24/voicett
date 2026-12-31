import { getRouterParam } from "vite-hub/server";

import { defineLiveApiHandler, parseLiveWorkspaceId } from "../../../utils/live-api";
import { requestVoicettLiveJson } from "../../../utils/live-delegation";

export default defineLiveApiHandler<{ deleted: boolean; workspace_id: string }>(
    async ({ event, env, user }) => {
        const wsId = parseLiveWorkspaceId(getRouterParam(event, "id"));
        return requestVoicettLiveJson<{ deleted: boolean; workspace_id: string }>(
            env,
            `/v1/live/workspaces/${wsId}`,
            { sub: user.id, workspaceId: wsId, scope: "live:write" },
            { method: "DELETE" },
        );
    },
    {
        error: "live_workspace_delete_failed",
        message: "Unable to delete workspace.",
    },
);
