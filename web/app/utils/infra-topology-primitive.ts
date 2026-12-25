import {
    createChange,
    createController,
    createRovingFocus,
    createViewport,
    css,
    definePrimitive,
    live,
    selects,
    spatialMove,
} from "@ui-sdk/core";
import type {
    CanvasRect,
    ChangeDetails,
    PrimitiveOptions,
    Viewport,
    ViewportPadding,
    ViewportReason,
} from "@ui-sdk/core";
import { createParts } from "@ui-sdk/vue/primitive";

export type InfraTopologySelectReason = "node-press" | "imperative";

export interface InfraTopologyController {
    fit: (rect: CanvasRect, options?: { padding?: ViewportPadding; maxZoom?: number }) => boolean;
    zoomBy: (factor: number) => boolean;
    zoomTo: (zoom: number) => boolean;
    getViewport: () => Viewport;
    select: (value: string | null) => boolean;
}

export interface InfraTopologyOptions extends PrimitiveOptions {
    value?: string | null;
    defaultValue?: string | null;
    onValueChange?: (
        value: string | null,
        details: ChangeDetails<InfraTopologySelectReason>,
    ) => void;
    onViewportChange?: (viewport: Viewport, reason: ViewportReason) => void;
    controller?: InfraTopologyController;
}

interface InfraTopologyState {
    value: string | null;
    focused: string | null;
    viewport: Viewport;
}

const DEFAULT_VIEWPORT: Viewport = { x: 0, y: 0, zoom: 1 };
const TOUCH_DRAG_THRESHOLD_PX = 5;

export function createInfraTopologyController(): InfraTopologyController {
    return createController<InfraTopologyController>();
}

function isInteractiveControl(target: Element | null): boolean {
    if (!target) {
        return false;
    }
    return (
        target.closest("[data-slot='infra-topology-node']") !== null ||
        target.closest("button, a, input") !== null
    );
}

function isToolbarTarget(target: Element | null): boolean {
    return target !== null && target.closest("[data-topology-toolbar='true']") !== null;
}

export const infraTopology = definePrimitive({
    name: "infra-topology",
    options: {
        value: "string",
        defaultValue: "string",
        onValueChange: "callback",
        onViewportChange: "callback",
        controller: "value",
    },
    state: (options: InfraTopologyOptions): InfraTopologyState => ({
        value: options.value ?? options.defaultValue ?? null,
        focused: options.value ?? options.defaultValue ?? null,
        viewport: { ...DEFAULT_VIEWPORT },
    }),
    live: ["viewport"],
    controlled: ["value"],
    sync: (options) => (options.value === undefined ? {} : { value: options.value }),
    api: (context) => {
        const change = createChange(context);

        const viewport = createViewport<InfraTopologyState>(context, {
            key: "viewport",
            surface: () => context.element("frame"),
            minZoom: () => 0.25,
            maxZoom: () => 2.5,
            set: (next, details) => {
                context.store.set({ viewport: next });
                context.options().onViewportChange?.(next, details.reason);
                return true;
            },
        });

        const roving = createRovingFocus<InfraTopologyState, { value: string }>(context, {
            slot: "node",
            key: "focused",
            move: spatialMove(),
        });

        const select = (
            next: string | null,
            reason: InfraTopologySelectReason = "imperative",
            event?: Event,
        ): boolean => {
            if (next !== null) {
                context.store.set({ focused: next });
            }
            return change("value", next, { reason, event });
        };

        return {
            viewport,
            roving,
            select,
            fit: (rect: CanvasRect, options?: { padding?: ViewportPadding; maxZoom?: number }) =>
                viewport.fit(rect, options),
            zoomBy: (factor: number) => viewport.zoomBy(factor),
            zoomTo: (zoom: number) => viewport.zoomTo(zoom),
            getViewport: () => viewport.get(),
        };
    },
    slots: (slot) => ({
        frame: slot({
            attrs: () => ({
                tabindex: "0",
                role: "region",
                style: css({
                    position: "relative",
                    overflow: "clip",
                    "touch-action": "none",
                }),
            }),
            on: {
                wheel: (event, { api }) => api.viewport.wheel(event),
                pointerdown: (event, { el, api }) => {
                    // Touch gestures are coordinated in capture phase inside `bind` so two-finger
                    // pinch and drag work even when fingers land directly on top of node cards.
                    if (event.pointerType === "touch") {
                        return;
                    }
                    const target = event.target as Element | null;
                    if (event.target === el || !isInteractiveControl(target)) {
                        api.viewport.pointerdown(event);
                    }
                },
                keydown: (event, { api }) => api.viewport.keydown(event),
            },
            bind: (el, { api }) => {
                const unbindPan = api.viewport.bindPan(el);

                // Coordinate mobile touch gestures so:
                // - Single-finger tap on a node selects it
                // - Single-finger drag anywhere (including starting on a node) pans smoothly
                // - Two-finger pinch anywhere (even when fingers land on nodes) zooms smoothly
                interface TrackedTouch {
                    downEvent: PointerEvent;
                    handedToViewport: boolean;
                }
                const activeTouches = new Map<number, TrackedTouch>();

                const handAllTouchesToViewport = (): void => {
                    for (const entry of activeTouches.values()) {
                        if (!entry.handedToViewport) {
                            entry.handedToViewport = true;
                            api.viewport.pointerdown(entry.downEvent);
                        }
                    }
                };

                const onTouchPointerDown = (event: PointerEvent): void => {
                    if (event.pointerType !== "touch") {
                        return;
                    }
                    const target = event.target as Element | null;
                    if (isToolbarTarget(target)) {
                        return;
                    }
                    const onNode = target !== null && isInteractiveControl(target);
                    const entry: TrackedTouch = {
                        downEvent: event,
                        handedToViewport: false,
                    };
                    activeTouches.set(event.pointerId, entry);

                    if (activeTouches.size >= 2 || !onNode) {
                        handAllTouchesToViewport();
                    }
                };

                const onTouchPointerMove = (event: PointerEvent): void => {
                    if (event.pointerType !== "touch") {
                        return;
                    }
                    const entry = activeTouches.get(event.pointerId);
                    if (!entry || entry.handedToViewport) {
                        return;
                    }
                    const dx = event.clientX - entry.downEvent.clientX;
                    const dy = event.clientY - entry.downEvent.clientY;
                    if (Math.hypot(dx, dy) >= TOUCH_DRAG_THRESHOLD_PX) {
                        handAllTouchesToViewport();
                    }
                };

                const onTouchPointerEnd = (event: PointerEvent): void => {
                    if (event.pointerType !== "touch") {
                        return;
                    }
                    activeTouches.delete(event.pointerId);
                };

                const win = el.ownerDocument.defaultView ?? window;
                el.addEventListener("pointerdown", onTouchPointerDown, { capture: true });
                el.addEventListener("pointermove", onTouchPointerMove, { capture: true });
                win.addEventListener("pointerup", onTouchPointerEnd, { capture: true });
                win.addEventListener("pointercancel", onTouchPointerEnd, { capture: true });

                return () => {
                    activeTouches.clear();
                    el.removeEventListener("pointerdown", onTouchPointerDown, { capture: true });
                    el.removeEventListener("pointermove", onTouchPointerMove, { capture: true });
                    win.removeEventListener("pointerup", onTouchPointerEnd, { capture: true });
                    win.removeEventListener("pointercancel", onTouchPointerEnd, { capture: true });
                    unbindPan();
                };
            },
        }),
        world: slot({
            attrs: () => ({
                style: css({
                    position: "absolute",
                    left: "0",
                    top: "0",
                }),
            }),
            live: live((state, { api }) => ({
                style: api.viewport.style(state),
            })),
        }),
        node: slot<{ value: string }>({
            props: { value: "string" },
            selects: selects({
                value: ({ props }) => [props.value],
                focused: ({ key }) => [key, null],
            }),
            attrs: (state, part) => ({
                type: "button",
                tabindex: part.api.roving.tabIndex(state, part),
                "aria-pressed": String(state.value === part.props.value),
                "data-selected": state.value === part.props.value ? "" : undefined,
                style: css({ "touch-action": "none" }),
            }),
            press: ({ api, props }, event) => api.select(props.value, "node-press", event),
            on: {
                keydown: (event, { el, api }) => {
                    if (api.roving.keydown(event, el!)) {
                        return;
                    }
                    api.viewport.keydown(event);
                },
                focus: (_event, { el, api }) => {
                    if (el) {
                        api.viewport.reveal(api.viewport.rectOf(el), { padding: 36 });
                    }
                },
            },
            bind: (el, part) => part.api.roving.bind(el, part),
        }),
    }),
});

const parts = createParts(infraTopology, {
    frame: "div",
    world: "div",
    node: "button",
});

export const InfraTopology = parts.Root;
export const InfraTopologyFrame = parts.Frame;
export const InfraTopologyWorld = parts.World;
export const InfraTopologyNode = parts.Node;
