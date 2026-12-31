import type { LiveWorkspace } from "../../../shared/types/live";
import { readJsonObjectBody } from "../../utils/admin-api";
import { defineLiveApiHandler } from "../../utils/live-api";
import { requestVoicettLiveJson } from "../../utils/live-delegation";

export default defineLiveApiHandler<LiveWorkspace>(
    async ({ event, env, user }) => {
        const body = await readJsonObjectBody(event);
        return requestVoicettLiveJson<LiveWorkspace>(
            env,
            "/v1/live/workspaces",
            { sub: user.id, scope: "live:write" },
            { method: "POST", body },
        );
    },
    {
        error: "live_workspace_create_failed",
        message: "Unable to create workspace.",
    },
);
