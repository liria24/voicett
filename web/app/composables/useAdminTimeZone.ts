import { getTimeZoneShortLabel } from "~~/shared/utils/format";

const resolvedTimeZone = ref<string>("UTC");
let timeZoneHydrated = false;

/**
 * Hydrates the operator's browser IANA timezone strictly after mount so SSR HTML and
 * initial client hydration always match deterministically in UTC with zero hydration warnings.
 */
export function useAdminTimeZone() {
    onMounted(() => {
        if (timeZoneHydrated || typeof window === "undefined") {
            return;
        }
        timeZoneHydrated = true;
        try {
            const detected = Intl.DateTimeFormat().resolvedOptions().timeZone;
            if (typeof detected === "string" && detected.trim().length > 0) {
                resolvedTimeZone.value = detected.trim();
            }
        } catch {
            // Fall back to UTC in restricted environments.
        }
    });

    const timeZoneLabel = computed(() => getTimeZoneShortLabel(resolvedTimeZone.value));

    return {
        timeZone: readonly(resolvedTimeZone),
        timeZoneLabel,
    };
}

export function resetAdminTimeZoneForTest(): void {
    resolvedTimeZone.value = "UTC";
    timeZoneHydrated = false;
}
