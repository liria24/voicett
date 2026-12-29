import type { StudioWorkspace } from "../../../shared/types/studio";
import { readJsonObjectBody } from "../../utils/admin-api";
import { defineStudioApiHandler } from "../../utils/studio-api";
import { requestVoicettStudioJson } from "../../utils/studio-delegation";

export default defineStudioApiHandler<StudioWorkspace>(
    async ({ event, env, user }) => {
        const body = await readJsonObjectBody(event);
        return requestVoicettStudioJson<StudioWorkspace>(
            env,
            "/v1/studio/workspaces",
            { sub: user.id, scope: "studio:write" },
            { method: "POST", body },
        );
    },
    {
        error: "studio_workspace_create_failed",
        message: "Unable to create workspace.",
    },
);
