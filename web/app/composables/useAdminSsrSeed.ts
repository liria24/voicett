/**
 * Seeds the client-side SWR cache from SSR `useAsyncData` payloads on hydration
 * when the cache slot is not already fresh.
 */
export function seedClientCache<T>(
    value: T | null | undefined,
    isFresh: () => boolean,
    setter: (val: T) => void,
): void {
    if (import.meta.client && value !== null && value !== undefined && !isFresh()) {
        setter(value);
    }
}
