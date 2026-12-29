import { mountSuspended } from "@nuxt/test-utils/runtime";
import { describe, expect, test } from "vitest";
import { defineComponent, h, nextTick } from "vue";
import type { AdminFeatureFlagsResponse, FeatureFlagItem } from "~~/shared/types/voicett";

import { AdminSettingsFeatureFlagsCard } from "#components";

const UInputStub = defineComponent({
    name: "UInput",
    props: {
        id: { type: String, default: undefined },
        modelValue: { type: [String, Number], default: "" },
        disabled: { type: Boolean, default: false },
        placeholder: { type: String, default: undefined },
        ariaInvalid: { type: String, default: undefined },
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
                onInput: (e: Event) =>
                    emit("update:modelValue", (e.target as HTMLInputElement).value),
            });
    },
});

const UCheckboxStub = defineComponent({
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

const USelectStub = defineComponent({
    name: "USelect",
    props: {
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
                    value: props.modelValue,
                    disabled: props.disabled,
                    onChange: (e: Event) =>
                        emit("update:modelValue", (e.target as HTMLSelectElement).value),
                },
                props.items.map((item) => h("option", { value: item.value }, item.label)),
            );
    },
});

const UButtonStub = defineComponent({
    name: "UButton",
    props: {
        type: { type: String, default: "button" },
        disabled: { type: Boolean, default: false },
    },
    setup(props, { slots, attrs }) {
        return () =>
            h(
                "button",
                {
                    ...attrs,
                    type: props.type,
                    disabled: props.disabled,
                },
                slots.default?.(),
            );
    },
});

const UAlertStub = defineComponent({
    name: "UAlert",
    props: {
        title: { type: String, default: "" },
        description: { type: String, default: "" },
    },
    setup(props) {
        return () => h("div", { role: "alert" }, [props.title, " ", props.description]);
    },
});

const USkeletonStub = defineComponent({
    name: "USkeleton",
    setup() {
        return () => h("div", { class: "skeleton" });
    },
});

const USwitchStub = defineComponent({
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

const globalConfig = {
    stubs: {
        UAlert: UAlertStub,
        UButton: UButtonStub,
        UCheckbox: UCheckboxStub,
        UInput: UInputStub,
        USelect: USelectStub,
        USkeleton: USkeletonStub,
        USwitch: USwitchStub,
    },
};

function makeFlagItem(overrides?: Partial<FeatureFlagItem>): FeatureFlagItem {
    return {
        key: "prewarm.typing",
        title: "Typing indicator prewarm",
        description: "Speculatively warms VOICEVOX when a user starts typing in a VC text channel.",
        config: {
            enabled: true,
            rollout_percent: 0,
            rollout_scope: "guild",
            guild_overrides: {},
            user_overrides: {},
        },
        default_config: {
            enabled: true,
            rollout_percent: 0,
            rollout_scope: "guild",
            guild_overrides: {},
            user_overrides: {},
        },
        is_default: true,
        runtime_gate_active: true,
        ...overrides,
    };
}

function makeFlagsResponse(flagOverrides?: Partial<FeatureFlagItem>): AdminFeatureFlagsResponse {
    return {
        timestamp: "2026-12-28T01:00:00Z",
        flags: [makeFlagItem(flagOverrides)],
    };
}

describe("AdminSettingsFeatureFlagsCard", () => {
    test("preserves unsaved edits across passive refreshes, validates Snowflakes, and emits save payload", async () => {
        const wrapper = await mountSuspended(AdminSettingsFeatureFlagsCard, {
            props: {
                data: makeFlagsResponse(),
                loading: false,
                savingKey: null,
                resettingKey: null,
                syncVersion: 0,
            },
            global: globalConfig,
        });
        try {
            // Reset disabled when already at default.
            const resetBtn = wrapper
                .findAll("button")
                .find((b) => b.text().includes("Reset to default"));
            expect(resetBtn?.attributes("disabled")).toBeDefined();

            // Click 25% preset button.
            const preset25 = wrapper.findAll("button").find((b) => b.text().trim() === "25%");
            expect(preset25).toBeDefined();
            await preset25!.trigger("click");
            await nextTick();
            expect(wrapper.text()).toContain("Unsaved");

            // Open on-demand Add override composer and switch scope to guild.
            const toggleAddBtn = wrapper
                .findAll("button")
                .find((b) => b.text().includes("Add override"));
            expect(toggleAddBtn).toBeDefined();
            await toggleAddBtn!.trigger("click");
            await nextTick();

            const scopeSelect = wrapper.find('select[aria-label="Override target scope"]');
            await scopeSelect.setValue("guild");
            await nextTick();

            // Invalid Snowflake ID displays error and does not add entry.
            const overrideInput = wrapper.find("#flag-prewarm-typing-override-id");
            await overrideInput.setValue("not-a-snowflake");
            const addBtn = wrapper.findAll("button").find((b) => b.text().trim() === "Add");
            await addBtn!.trigger("click");
            await nextTick();
            expect(wrapper.text()).toContain("Enter a valid 17–20 digit Discord Snowflake ID.");

            // Valid Snowflake ID adds guild override.
            await overrideInput.setValue("123456789012345678");
            await addBtn!.trigger("click");
            await nextTick();
            expect(wrapper.text()).toContain("123456789012345678");

            // Passive background refresh must not clobber unsaved draft.
            await wrapper.setProps({
                data: {
                    timestamp: "2026-12-28T01:02:00Z",
                    flags: [makeFlagItem()],
                },
            });
            await nextTick();
            expect(
                (wrapper.find("#flag-prewarm-typing-percent").element as HTMLInputElement).value,
            ).toBe("25");

            // Submitting emits save with normalized payload.
            await wrapper.find("form").trigger("submit");
            await nextTick();
            const emitted = wrapper.emitted("save");
            expect(emitted).toBeTruthy();
            expect(emitted![0]).toEqual([
                "prewarm.typing",
                {
                    enabled: true,
                    rollout_percent: 25,
                    rollout_scope: "guild",
                    guild_overrides: { "123456789012345678": true },
                    user_overrides: {},
                },
            ]);

            // Explicit syncVersion bump re-hydrates from server data.
            await wrapper.setProps({
                data: makeFlagsResponse({
                    config: {
                        enabled: false,
                        rollout_percent: 50,
                        rollout_scope: "user",
                        guild_overrides: {},
                        user_overrides: { "987654321098765432": false },
                    },
                    is_default: false,
                }),
                syncVersion: 1,
            });
            await nextTick();
            expect(
                (wrapper.find("#flag-prewarm-typing-percent").element as HTMLInputElement).value,
            ).toBe("50");
            expect(resetBtn?.attributes("disabled")).toBeUndefined();
        } finally {
            wrapper.unmount();
        }
    });

    test("displays warning alert when runtime host gate is disabled", async () => {
        const wrapper = await mountSuspended(AdminSettingsFeatureFlagsCard, {
            props: {
                data: makeFlagsResponse({
                    runtime_gate_active: false,
                    runtime_gate_note: "PREWARM_ON_TYPING is disabled on this instance.",
                }),
                loading: false,
                savingKey: null,
                resettingKey: null,
                syncVersion: 0,
            },
            global: globalConfig,
        });
        try {
            expect(wrapper.text()).toContain("Disabled by host configuration.");
            expect(wrapper.text()).toContain("PREWARM_ON_TYPING is disabled on this instance.");
            expect(wrapper.text()).toContain("Host gate off");
        } finally {
            wrapper.unmount();
        }
    });
});
