import type { StudioWorkspace } from "../../../shared/types/studio";
import { defineStudioApiHandler } from "../../utils/studio-api";
import { requestVoicettStudioJson } from "../../utils/studio-delegation";

export default defineStudioApiHandler<{ workspaces: StudioWorkspace[] }>(
    async ({ env, user }) =>
        requestVoicettStudioJson<{ workspaces: StudioWorkspace[] }>(
            env,
            "/v1/studio/workspaces",
            { sub: user.id, scope: "studio:read" },
            { method: "GET" },
        ),
    {
        error: "studio_workspaces_list_failed",
        message: "Unable to list workspaces.",
    },
);
