import { readonly, shallowRef } from "vue";

/**
 * Tracks in-flight per-item mutations (e.g. incident updates, feedback toggles)
 * without deep-proxying the underlying Set.
 */
export function useBusySet<T>() {
    const busy = shallowRef<Set<T>>(new Set());

    function has(key: T): boolean {
        return busy.value.has(key);
    }

    function add(key: T): void {
        const next = new Set(busy.value);
        next.add(key);
        busy.value = next;
    }

    function remove(key: T): void {
        const next = new Set(busy.value);
        next.delete(key);
        busy.value = next;
    }

    async function run(key: T, task: () => Promise<void>): Promise<void> {
        if (busy.value.has(key)) {
            return;
        }
        add(key);
        try {
            await task();
        } finally {
            remove(key);
        }
    }

    return {
        busy: readonly(busy),
        has,
        add,
        remove,
        run,
    };
}
