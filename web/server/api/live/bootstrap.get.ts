import type { LiveBootstrapResponse, LiveWorkspace } from "../../../shared/types/live";
import {
    defineLiveApiHandler,
    loadLiveProfile,
    loadLiveWorkspaceBundle,
} from "../../utils/live-api";
import { requestVoicettLiveJson } from "../../utils/live-delegation";

export default defineLiveApiHandler<LiveBootstrapResponse>(
    async ({ event, env, user }) => {
        const [profile, workspacesRes] = await Promise.all([
            loadLiveProfile(env, user),
            requestVoicettLiveJson<{ workspaces: LiveWorkspace[] }>(
                env,
                "/v1/live/workspaces",
                { sub: user.id, scope: "live:read" },
                { method: "GET" },
            ),
        ]);

        const workspaces = workspacesRes.workspaces ?? [];
        if (workspaces.length === 0) {
            return {
                profile,
                workspaces: [],
                active_workspace_id: "",
                bundle: null,
            };
        }

        const requestedId = new URL(event.req.url, "https://voicett.invalid").searchParams
            .get("workspace_id")
            ?.trim();
        const activeWorkspace =
            (requestedId ? workspaces.find((ws) => ws.workspace_id === requestedId) : undefined) ??
            workspaces[0]!;
        const bundle = await loadLiveWorkspaceBundle(env, user.id, activeWorkspace.workspace_id);

        return {
            profile,
            workspaces,
            active_workspace_id: activeWorkspace.workspace_id,
            bundle,
        };
    },
    {
        error: "live_bootstrap_failed",
        message: "Unable to load Live TTS settings.",
    },
);
