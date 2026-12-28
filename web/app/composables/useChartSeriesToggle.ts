export interface ChartSeriesToggleState<T extends { id: string }> {
    canToggleLegend: ComputedRef<boolean>;
    hiddenSeriesIds: Ref<ReadonlySet<string>>;
    isFiltered: ComputedRef<boolean>;
    isSoleVisibleSeries: (id: string) => boolean;
    toggleSeries: (id: string) => void;
    visibleSeries: ComputedRef<T[]>;
}

export function useChartSeriesToggle<T extends { id: string }>(
    series: MaybeRefOrGetter<readonly T[]>,
    interactive: MaybeRefOrGetter<boolean>,
): ChartSeriesToggleState<T> {
    const canToggleLegend = computed(() => toValue(interactive) && toValue(series).length > 1);
    const hiddenSeriesIds = ref<ReadonlySet<string>>(new Set());
    const isFiltered = computed(() => hiddenSeriesIds.value.size > 0);

    const seriesIdSignature = computed(() =>
        toValue(series)
            .map((s) => s.id)
            .join("|"),
    );
    watch(seriesIdSignature, () => {
        if (hiddenSeriesIds.value.size > 0) {
            hiddenSeriesIds.value = new Set();
        }
    });

    function isSoleVisibleSeries(id: string): boolean {
        return (
            canToggleLegend.value &&
            !hiddenSeriesIds.value.has(id) &&
            toValue(series).length - hiddenSeriesIds.value.size === 1
        );
    }

    function toggleSeries(id: string): void {
        if (!canToggleLegend.value) {
            return;
        }
        const total = toValue(series).length;
        const next = new Set(hiddenSeriesIds.value);
        if (next.has(id)) {
            next.delete(id);
        } else if (total - next.size <= 1) {
            // Clicking the sole remaining visible series restores all series.
            next.clear();
        } else {
            next.add(id);
        }
        hiddenSeriesIds.value = next;
    }

    const visibleSeries = computed<T[]>(() => {
        const current = toValue(series);
        if (hiddenSeriesIds.value.size === 0) {
            return [...current];
        }
        const filtered = current.filter((s) => !hiddenSeriesIds.value.has(s.id));
        return filtered.length > 0 ? filtered : [...current];
    });

    return {
        canToggleLegend,
        hiddenSeriesIds,
        isFiltered,
        isSoleVisibleSeries,
        toggleSeries,
        visibleSeries,
    };
}
