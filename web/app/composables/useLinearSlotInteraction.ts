import type { CSSProperties, WatchSource } from "vue";

export interface LinearSlotRect {
    left: number;
    width: number;
}

export interface LinearSlotInteractionOptions {
    containerRef: Ref<HTMLElement | null>;
    interactionElRef?: Ref<Element | null>;
    slotCount: MaybeRefOrGetter<number>;
    resolveIndex: (clientX: number, rect: LinearSlotRect, count: number) => number | null;
    resetKey: WatchSource<unknown>;
    keepHoverOnNullMove?: boolean;
    activateOnPointerEnter?: boolean;
    dismissOnOutsidePointerDown?: boolean;
    onResize?: (el: HTMLElement) => void;
}

export function computeHorizontalTooltipStyle(
    xPct: number,
    options: {
        flipThreshold: number;
        maxRight: number;
        maxLeft: number;
        minEdge: number;
        offset: number;
    },
): CSSProperties {
    if (xPct > options.flipThreshold) {
        const rightPct = Math.min(
            options.maxRight,
            Math.max(options.minEdge, 100 - xPct + options.offset),
        );
        return { right: `${rightPct.toFixed(1)}%` };
    }
    const leftPct = Math.min(options.maxLeft, Math.max(options.minEdge, xPct + options.offset));
    return { left: `${leftPct.toFixed(1)}%` };
}

export function useLinearSlotInteraction(options: LinearSlotInteractionOptions) {
    const activeIndex = ref<number | null>(null);
    const pinnedIndex = ref<number | null>(null);
    let cachedRect: LinearSlotRect | null = null;
    let resizeObserver: ResizeObserver | null = null;

    function clear(): void {
        pinnedIndex.value = null;
        activeIndex.value = null;
    }

    function syncRect(): LinearSlotRect | null {
        const el = options.interactionElRef
            ? options.interactionElRef.value
            : options.containerRef.value;
        if (!el) {
            cachedRect = null;
            return null;
        }
        const rect = el.getBoundingClientRect();
        cachedRect = rect.width > 0 ? { left: rect.left, width: rect.width } : null;
        return cachedRect;
    }

    function resolveIndexFromClientX(clientX: number): number | null {
        const count = toValue(options.slotCount);
        if (count === 0) {
            return null;
        }
        const rect = cachedRect ?? syncRect();
        if (!rect || rect.width <= 0) {
            return null;
        }
        return options.resolveIndex(clientX, rect, count);
    }

    function onPointerEnter(event?: PointerEvent): void {
        syncRect();
        if (options.activateOnPointerEnter && event && event.pointerType !== "touch") {
            const idx = resolveIndexFromClientX(event.clientX);
            if (idx !== null) {
                activeIndex.value = idx;
            }
        }
    }

    function onPointerMove(event: PointerEvent): void {
        if (event.pointerType === "touch") {
            return;
        }
        const idx = resolveIndexFromClientX(event.clientX);
        if (options.keepHoverOnNullMove) {
            if (idx !== null && activeIndex.value !== idx) {
                activeIndex.value = idx;
            }
            return;
        }
        activeIndex.value = idx;
    }

    function onPointerLeave(event?: PointerEvent): void {
        if (event?.pointerType === "touch") {
            return;
        }
        activeIndex.value = pinnedIndex.value;
        cachedRect = null;
    }

    function onClick(event: MouseEvent): void {
        const idx = resolveIndexFromClientX(event.clientX);
        if (idx === null || pinnedIndex.value === idx) {
            clear();
            return;
        }
        pinnedIndex.value = idx;
        activeIndex.value = idx;
    }

    function onKeyDown(event: KeyboardEvent): void {
        const count = toValue(options.slotCount);
        if (count === 0) {
            return;
        }
        const cur = activeIndex.value ?? count - 1;
        let next: number;
        if (event.key === "ArrowLeft") {
            next = Math.max(0, cur - 1);
        } else if (event.key === "ArrowRight") {
            next = Math.min(count - 1, cur + 1);
        } else if (event.key === "Home") {
            next = 0;
        } else if (event.key === "End") {
            next = count - 1;
        } else if (event.key === "Escape") {
            clear();
            return;
        } else {
            return;
        }
        event.preventDefault();
        pinnedIndex.value = next;
        activeIndex.value = next;
    }

    function onBlur(): void {
        clear();
    }

    function onDocumentPointerDown(event: PointerEvent): void {
        if (activeIndex.value === null && pinnedIndex.value === null) {
            return;
        }
        const el = options.containerRef.value;
        const target = event.target;
        if (el && target instanceof Node && el.contains(target)) {
            return;
        }
        clear();
    }

    function bindResizeObserver(): void {
        resizeObserver?.disconnect();
        resizeObserver = null;
        const el = options.containerRef.value;
        if (!el) {
            return;
        }
        options.onResize?.(el);
        if (typeof ResizeObserver === "undefined") {
            return;
        }
        resizeObserver = new ResizeObserver(() => {
            cachedRect = null;
            options.onResize?.(el);
        });
        resizeObserver.observe(el);
    }

    onMounted(() => {
        bindResizeObserver();
        if (options.dismissOnOutsidePointerDown) {
            window.addEventListener("pointerdown", onDocumentPointerDown, { passive: true });
        }
    });

    watch(options.containerRef, () => {
        cachedRect = null;
        bindResizeObserver();
    });

    watch(options.resetKey, () => {
        clear();
        cachedRect = null;
    });

    onBeforeUnmount(() => {
        resizeObserver?.disconnect();
        resizeObserver = null;
        if (options.dismissOnOutsidePointerDown) {
            window.removeEventListener("pointerdown", onDocumentPointerDown);
        }
    });

    return {
        activeIndex,
        pinnedIndex,
        clear,
        onPointerEnter,
        onPointerMove,
        onPointerLeave,
        onClick,
        onKeyDown,
        onBlur,
    };
}
