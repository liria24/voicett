import {
    createAdminHttpError,
    defineAdminApiHandler,
    readJsonObjectBody,
} from "../../../utils/admin-api";
import { dispatchChangelogDraftWorkflow } from "../../../utils/changelog-github";
import { validateVersionOrThrow } from "../../../utils/changelog-validation";

const SAFE_GIT_REF_RE = /^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$/;

export default defineAdminApiHandler(
    async ({ event, env }) => {
        const body = await readJsonObjectBody(event);
        const version = validateVersionOrThrow(body.version);
        const notes = typeof body.notes === "string" ? body.notes.trim().slice(0, 1000) : undefined;
        let fromRef: string | undefined;
        if (typeof body.from_ref === "string" && body.from_ref.trim()) {
            const candidate = body.from_ref.trim();
            if (!SAFE_GIT_REF_RE.test(candidate) || candidate.includes("..")) {
                throw createAdminHttpError(
                    400,
                    "invalid_from_ref",
                    "from_ref must be a valid Git tag, branch, or commit SHA.",
                );
            }
            fromRef = candidate;
        }

        try {
            return await dispatchChangelogDraftWorkflow(env, {
                version,
                ...(notes ? { notes } : {}),
                ...(fromRef ? { from_ref: fromRef } : {}),
            });
        } catch (err) {
            throw createAdminHttpError(
                502,
                "workflow_dispatch_failed",
                err instanceof Error
                    ? err.message
                    : "Unable to trigger GitHub Actions draft workflow.",
            );
        }
    },
    {
        error: "changelog_generate_failed",
        message: "Unable to start changelog draft generation.",
    },
);
