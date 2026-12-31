import type {
    AdminBanCreatePayload,
    AdminBanCreateResponse,
    ModerationBanScope,
    ModerationBanTargetType,
} from "~~/shared/types/voicett";

import { readAdminResponseError } from "~/utils/admin-resources";

export interface BanModalPreset {
    targetType: ModerationBanTargetType;
    subjectKey?: string;
    scope?: ModerationBanScope;
}

export function useAdminBanAction(options?: { onCreated?: (res: AdminBanCreateResponse) => void }) {
    const { handleAuthFailure } = useAdminAuth();

    const open = ref(false);
    const targetType = ref<ModerationBanTargetType>("discord_user");
    const subjectKey = ref<string | undefined>(undefined);
    const scope = ref<ModerationBanScope>("all");
    const submitting = ref(false);
    const error = ref<string | null>(null);
    let modalGen = 0;

    watch(open, (isOpen) => {
        if (!isOpen) {
            modalGen++;
        }
    });

    function openBanModal(preset?: BanModalPreset): void {
        modalGen++;
        targetType.value = preset?.targetType ?? "discord_user";
        subjectKey.value = preset?.subjectKey;
        scope.value = preset?.scope ?? "all";
        submitting.value = false;
        error.value = null;
        open.value = true;
    }

    async function submitBan(payload: AdminBanCreatePayload): Promise<void> {
        if (submitting.value) {
            return;
        }
        const myGen = modalGen;
        submitting.value = true;
        error.value = null;

        try {
            const res = await fetch("/api/admin/bans", {
                method: "POST",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify(payload),
            });
            if (handleAuthFailure(res)) {
                return;
            }
            if (!res.ok) {
                const msg = await readAdminResponseError(res, "Failed to create moderation ban.");
                if (myGen === modalGen) {
                    error.value = msg;
                }
                return;
            }
            const created = (await res.json()) as AdminBanCreateResponse;
            if (myGen === modalGen) {
                open.value = false;
            }
            options?.onCreated?.(created);
        } catch {
            if (myGen === modalGen) {
                error.value = "Failed to create moderation ban. Check your connection.";
            }
        } finally {
            if (myGen === modalGen) {
                submitting.value = false;
            }
        }
    }

    return {
        open,
        targetType,
        subjectKey,
        scope,
        submitting,
        error,
        openBanModal,
        submitBan,
    };
}
