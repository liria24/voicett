export type CostBillingMode = "billed" | "usage";

const BILLING_MODE_STORAGE_KEY = "voicett:cost-billing-mode";

const billingModeState = ref<CostBillingMode>("billed");
let billingModeHydrated = false;

/**
 * Persists the operator's preferred Cost view (`billed` including base subscriptions vs
 * `usage` showing voicett marginal spend only). Hydrates in `onMounted` to keep SSR deterministic.
 */
export function useCostBillingMode() {
    onMounted(() => {
        if (billingModeHydrated || typeof window === "undefined") {
            return;
        }
        billingModeHydrated = true;
        try {
            const raw = window.localStorage.getItem(BILLING_MODE_STORAGE_KEY);
            if (raw === "usage" || raw === "billed") {
                billingModeState.value = raw;
            }
        } catch {
            // Ignore restricted storage environments.
        }
    });

    function setBillingMode(next: CostBillingMode): void {
        billingModeState.value = next;
        if (typeof window !== "undefined") {
            try {
                window.localStorage.setItem(BILLING_MODE_STORAGE_KEY, next);
            } catch {
                // Ignore restricted storage environments.
            }
        }
    }

    return {
        billingMode: readonly(billingModeState),
        setBillingMode,
    };
}

export function resetCostBillingModeForTest(): void {
    billingModeState.value = "billed";
    billingModeHydrated = false;
}
