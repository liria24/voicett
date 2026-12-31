import { getRouterParam } from "vite-hub/server";

import type { LiveSession } from "../../../../../../../shared/types/live";
import {
    defineLiveApiHandler,
    parseLiveSessionId,
    parseLiveWorkspaceId,
} from "../../../../../../utils/live-api";
import { requestVoicettLiveJson } from "../../../../../../utils/live-delegation";

export default defineLiveApiHandler<LiveSession>(
    async ({ event, env, user }) => {
        const wsId = parseLiveWorkspaceId(getRouterParam(event, "id"));
        const sid = parseLiveSessionId(getRouterParam(event, "sid"));
        return requestVoicettLiveJson<LiveSession>(
            env,
            `/v1/live/workspaces/${wsId}/sessions/${sid}/rotate-token`,
            { sub: user.id, workspaceId: wsId, scope: "live:token:rotate" },
            { method: "POST" },
        );
    },
    {
        error: "live_session_rotate_failed",
        message: "Unable to rotate OBS session token.",
    },
    {
        allowWithoutLegalConsent: true,
    },
);
