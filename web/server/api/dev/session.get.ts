import { defineHandler, HTTPError } from "vite-hub/server";

import {
    isDevLocalAuthEnabled,
    isLoopbackLocalRequest,
    resolveDevLocalOwnerId,
} from "../../utils/dev-local-auth";
import { getRuntimeEnv } from "../../utils/runtime-env";

/**
 * Local-development-only capability probe used by `/login` to decide whether to render
 * the opt-in local owner sign-in button. Dead-code eliminated in production builds.
 */
export default defineHandler((event) => {
    if (!import.meta.dev) {
        throw new HTTPError({ status: 404, message: "Not Found" });
    }

    event.res.headers.set("Cache-Control", "no-store");

    if (!isDevLocalAuthEnabled(import.meta.dev) || !isLoopbackLocalRequest(event.req)) {
        return { enabled: false };
    }

    const env = getRuntimeEnv(event);
    const ownerId = resolveDevLocalOwnerId(env);
    return {
        enabled: ownerId !== null,
    };
});
