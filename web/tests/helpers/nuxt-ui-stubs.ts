import { defineComponent, h } from "vue";

export const UInputStub = defineComponent({
    name: "UInput",
    props: {
        id: { type: String, default: undefined },
        modelValue: { type: [String, Number], default: "" },
        disabled: { type: Boolean, default: false },
        placeholder: { type: String, default: undefined },
        ariaInvalid: { type: String, default: undefined },
        ariaDescribedby: { type: String, default: undefined },
    },
    emits: ["update:modelValue"],
    setup(props, { emit, attrs }) {
        return () =>
            h("input", {
                ...attrs,
                id: props.id,
                value: String(props.modelValue ?? ""),
                disabled: props.disabled,
                placeholder: props.placeholder,
                "aria-invalid": props.ariaInvalid ?? attrs["aria-invalid"],
                "aria-describedby": props.ariaDescribedby ?? attrs["aria-describedby"],
                onInput: (e: Event) =>
                    emit("update:modelValue", (e.target as HTMLInputElement).value),
            });
    },
});

export const USelectStub = defineComponent({
    name: "USelect",
    props: {
        id: { type: String, default: undefined },
        modelValue: { type: String, default: "" },
        items: { type: Array as () => Array<{ value: string; label: string }>, default: () => [] },
        disabled: { type: Boolean, default: false },
    },
    emits: ["update:modelValue"],
    setup(props, { emit, attrs }) {
        return () =>
            h(
                "select",
                {
                    ...attrs,
                    id: props.id,
                    value: props.modelValue,
                    disabled: props.disabled,
                    onChange: (e: Event) =>
                        emit("update:modelValue", (e.target as HTMLSelectElement).value),
                },
                props.items.map((item) => h("option", { value: item.value }, item.label)),
            );
    },
});

export const UCheckboxStub = defineComponent({
    name: "UCheckbox",
    props: {
        id: { type: String, default: undefined },
        modelValue: { type: Boolean, default: false },
        label: { type: String, default: "" },
        description: { type: String, default: "" },
        disabled: { type: Boolean, default: false },
    },
    emits: ["update:modelValue"],
    setup(props, { emit }) {
        return () =>
            h("label", [
                h("input", {
                    id: props.id,
                    type: "checkbox",
                    checked: props.modelValue,
                    disabled: props.disabled,
                    onChange: (e: Event) =>
                        emit("update:modelValue", (e.target as HTMLInputElement).checked),
                }),
                h("span", props.label),
            ]);
    },
});

export const UButtonStub = defineComponent({
    name: "UButton",
    props: {
        type: { type: String, default: "button" },
        label: { type: String, default: undefined },
        disabled: { type: Boolean, default: false },
        loading: { type: Boolean, default: false },
        to: { type: String, default: undefined },
    },
    setup(props, { slots, attrs }) {
        return () => {
            const content = slots.default ? slots.default() : props.label;
            if (props.to) {
                return h("a", { ...attrs, href: props.to }, content);
            }
            return h(
                "button",
                {
                    ...attrs,
                    type: props.type,
                    disabled: props.disabled || props.loading,
                },
                content,
            );
        };
    },
});

export const UAlertStub = defineComponent({
    name: "UAlert",
    props: {
        title: { type: String, default: undefined },
        description: { type: String, default: undefined },
    },
    setup(props, { slots, attrs }) {
        return () =>
            h("div", { ...attrs, role: "alert" }, [
                props.title ? h("p", props.title) : null,
                props.description ? h("p", props.description) : null,
                slots.default?.(),
                slots.actions?.(),
            ]);
    },
});

export const USkeletonStub = defineComponent({
    name: "USkeleton",
    setup(_, { attrs }) {
        return () => h("div", { ...attrs, class: "skeleton", "data-testid": "skeleton" });
    },
});

export const UEmptyStub = defineComponent({
    name: "UEmpty",
    props: {
        title: { type: String, default: undefined },
        description: { type: String, default: "" },
    },
    setup(props) {
        return () =>
            h("div", { class: "empty-state", "data-testid": "empty" }, [
                props.title,
                props.description,
            ]);
    },
});

export const UProgressStub = defineComponent({
    name: "UProgress",
    props: {
        modelValue: { type: Number, default: 0 },
        max: { type: Number, default: 100 },
    },
    setup(props) {
        return () =>
            h("div", {
                "data-testid": "progress",
                "data-value": String(props.modelValue),
                "data-max": String(props.max),
            });
    },
});

export const UTooltipStub = defineComponent({
    name: "UTooltip",
    props: {
        text: { type: String, default: "" },
    },
    setup(props, { slots }) {
        return () => h("div", { "data-tooltip": props.text }, slots.default?.());
    },
});

export const UIconStub = defineComponent({
    name: "UIcon",
    props: { name: { type: String, default: "" } },
    setup(props) {
        return () => h("span", { "data-icon": props.name });
    },
});

export const chartUiStubs = {
    USkeleton: USkeletonStub,
    UEmpty: UEmptyStub,
    UProgress: UProgressStub,
    UTooltip: UTooltipStub,
};

export const USwitchStub = defineComponent({
    name: "USwitch",
    props: {
        id: { type: String, default: undefined },
        modelValue: { type: Boolean, default: false },
        disabled: { type: Boolean, default: false },
    },
    emits: ["update:modelValue"],
    setup(props, { emit, attrs }) {
        return () =>
            h("input", {
                ...attrs,
                id: props.id,
                type: "checkbox",
                role: "switch",
                checked: props.modelValue,
                disabled: props.disabled,
                onChange: (e: Event) =>
                    emit("update:modelValue", (e.target as HTMLInputElement).checked),
            });
    },
});

export const UModalStub = defineComponent({
    name: "UModal",
    props: {
        open: { type: Boolean, default: false },
        dismissible: { type: Boolean, default: true },
        close: { type: [Boolean, Object], default: true },
        title: { type: String, default: undefined },
        ui: { type: Object, default: undefined },
    },
    emits: ["update:open"],
    setup(props, { slots }) {
        return () => {
            if (!props.open) {
                return null;
            }
            return h(
                "div",
                {
                    role: "dialog",
                    "aria-modal": "true",
                    "data-dismissible": String(props.dismissible),
                    "data-close": String(Boolean(props.close)),
                },
                [props.title ? h("h2", props.title) : null, slots.body?.(), slots.footer?.()],
            );
        };
    },
});

export const adminFormUiStubs = {
    UInput: UInputStub,
    USelect: USelectStub,
    UCheckbox: UCheckboxStub,
    UButton: UButtonStub,
    UAlert: UAlertStub,
    USkeleton: USkeletonStub,
    UEmpty: UEmptyStub,
    UIcon: UIconStub,
    USwitch: USwitchStub,
    UModal: UModalStub,
};
