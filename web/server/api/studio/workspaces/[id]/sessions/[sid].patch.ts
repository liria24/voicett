import { getRouterParam } from "vite-hub/server";

import type { StudioSession } from "../../../../../../shared/types/studio";
import { readJsonObjectBody } from "../../../../../utils/admin-api";
import {
    defineStudioApiHandler,
    parseStudioSessionId,
    parseStudioWorkspaceId,
} from "../../../../../utils/studio-api";
import { requestVoicettStudioJson } from "../../../../../utils/studio-delegation";

export default defineStudioApiHandler<StudioSession>(
    async ({ event, env, user }) => {
        const wsId = parseStudioWorkspaceId(getRouterParam(event, "id"));
        const sid = parseStudioSessionId(getRouterParam(event, "sid"));
        const body = await readJsonObjectBody(event);
        return requestVoicettStudioJson<StudioSession>(
            env,
            `/v1/studio/workspaces/${wsId}/sessions/${sid}`,
            { sub: user.id, workspaceId: wsId, scope: "studio:write" },
            { method: "PATCH", body },
        );
    },
    {
        error: "studio_session_update_failed",
        message: "Unable to update OBS session.",
    },
);
