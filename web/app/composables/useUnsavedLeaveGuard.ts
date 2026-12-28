import type { RouteLocationRaw } from "vue-router";

export function useUnsavedLeaveGuard(isDirty: MaybeRefOrGetter<boolean>) {
    const router = useRouter();
    const leaveModalOpen = ref(false);
    const pendingDestination = ref<RouteLocationRaw | null>(null);
    let bypassGuard = false;

    function onBeforeUnload(event: BeforeUnloadEvent): void {
        if (!toValue(isDirty) || bypassGuard) {
            return;
        }
        event.preventDefault();
    }

    onMounted(() => {
        window.addEventListener("beforeunload", onBeforeUnload);
    });

    onBeforeUnmount(() => {
        window.removeEventListener("beforeunload", onBeforeUnload);
    });

    onBeforeRouteLeave((to) => {
        if (!toValue(isDirty) || bypassGuard) {
            return true;
        }
        pendingDestination.value = to.fullPath;
        leaveModalOpen.value = true;
        return false;
    });

    async function navigateWithoutGuard(to: RouteLocationRaw): Promise<void> {
        bypassGuard = true;
        try {
            await router.push(to);
        } finally {
            bypassGuard = false;
        }
    }

    function confirmLeave(): void {
        const dest = pendingDestination.value;
        leaveModalOpen.value = false;
        pendingDestination.value = null;
        if (!dest) {
            return;
        }
        void navigateWithoutGuard(dest);
    }

    return {
        leaveModalOpen,
        navigateWithoutGuard,
        confirmLeave,
    };
}
