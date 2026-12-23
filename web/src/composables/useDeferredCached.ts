import type { Deferred } from "@void/vue";
import { type Ref, computed, ref, watch } from "vue";

export interface DeferredCachedOptions<T> {
    readCache: () => T | null;
    writeCache: (value: T) => void;
    shouldApply?: (value: T) => boolean;
}

/**
 * Synchronizes a Void `Deferred<T | null>` loader prop with the browser-only SWR cache.
 * Renders cached data instantly on revisit and updates seamlessly as fresh data streams in.
 */
export function useDeferredCached<T>(
    deferredGetter: () => Deferred<T>,
    options: DeferredCachedOptions<NonNullable<T>>,
) {
    type Value = NonNullable<T>;
    const rawInitial = deferredGetter().value;
    const initial: Value | null =
        rawInitial !== null && rawInitial !== undefined
            ? (rawInitial as Value)
            : options.readCache();
    const data = ref<Value | null>(initial) as Ref<Value | null>;

    watch(
        () => deferredGetter().value,
        (val) => {
            if (val === null || val === undefined) {
                return;
            }
            const nonNull = val as Value;
            options.writeCache(nonNull);
            if (!options.shouldApply || options.shouldApply(nonNull)) {
                data.value = nonNull;
            }
        },
        { immediate: true },
    );

    const pending = computed(() => deferredGetter().loading && data.value === null);

    return {
        data,
        pending,
    };
}
