import { getRouterParam } from "vite-hub/server";

import type { StudioSession } from "../../../../../../../shared/types/studio";
import {
    defineStudioApiHandler,
    parseStudioSessionId,
    parseStudioWorkspaceId,
} from "../../../../../../utils/studio-api";
import { requestVoicettStudioJson } from "../../../../../../utils/studio-delegation";

export default defineStudioApiHandler<StudioSession>(
    async ({ event, env, user }) => {
        const wsId = parseStudioWorkspaceId(getRouterParam(event, "id"));
        const sid = parseStudioSessionId(getRouterParam(event, "sid"));
        return requestVoicettStudioJson<StudioSession>(
            env,
            `/v1/studio/workspaces/${wsId}/sessions/${sid}/rotate-token`,
            { sub: user.id, workspaceId: wsId, scope: "studio:token:rotate" },
            { method: "POST" },
        );
    },
    {
        error: "studio_session_rotate_failed",
        message: "Unable to rotate OBS session token.",
    },
);
