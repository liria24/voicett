import { getRouterParam } from "vite-hub/server";

import type { LiveWorkspace } from "../../../../shared/types/live";
import { readJsonObjectBody } from "../../../utils/admin-api";
import { defineLiveApiHandler, parseLiveWorkspaceId } from "../../../utils/live-api";
import { requestVoicettLiveJson } from "../../../utils/live-delegation";

export default defineLiveApiHandler<LiveWorkspace>(
    async ({ event, env, user }) => {
        const wsId = parseLiveWorkspaceId(getRouterParam(event, "id"));
        const body = await readJsonObjectBody(event);
        return requestVoicettLiveJson<LiveWorkspace>(
            env,
            `/v1/live/workspaces/${wsId}`,
            { sub: user.id, workspaceId: wsId, scope: "live:write" },
            { method: "PATCH", body },
        );
    },
    {
        error: "live_workspace_update_failed",
        message: "Unable to update workspace settings.",
    },
);
