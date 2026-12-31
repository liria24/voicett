import type { LiveWorkspace } from "../../../shared/types/live";
import { defineLiveApiHandler } from "../../utils/live-api";
import { requestVoicettLiveJson } from "../../utils/live-delegation";

export default defineLiveApiHandler<{ workspaces: LiveWorkspace[] }>(
    async ({ env, user }) =>
        requestVoicettLiveJson<{ workspaces: LiveWorkspace[] }>(
            env,
            "/v1/live/workspaces",
            { sub: user.id, scope: "live:read" },
            { method: "GET" },
        ),
    {
        error: "live_workspaces_list_failed",
        message: "Unable to list workspaces.",
    },
);
