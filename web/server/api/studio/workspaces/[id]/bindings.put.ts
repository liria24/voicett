import { getRouterParam } from "vite-hub/server";

import type { StudioBinding } from "../../../../../shared/types/studio";
import { readJsonObjectBody } from "../../../../utils/admin-api";
import { resolveAppDatabase } from "../../../../utils/d1";
import {
    assertOwnedStreamSourceBinding,
    defineStudioApiHandler,
    parseStudioWorkspaceId,
} from "../../../../utils/studio-api";
import { requestVoicettStudioJson } from "../../../../utils/studio-delegation";

export default defineStudioApiHandler<StudioBinding>(
    async ({ event, env, user }) => {
        const wsId = parseStudioWorkspaceId(getRouterParam(event, "id"));
        const body = await readJsonObjectBody(event);
        await assertOwnedStreamSourceBinding(resolveAppDatabase(env), user.id, body);
        return requestVoicettStudioJson<StudioBinding>(
            env,
            `/v1/studio/workspaces/${wsId}/bindings`,
            { sub: user.id, workspaceId: wsId, scope: "studio:write" },
            { method: "PUT", body },
        );
    },
    {
        error: "studio_binding_save_failed",
        message: "Unable to save workspace binding.",
    },
);
