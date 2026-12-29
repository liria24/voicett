import { mountSuspended } from "@nuxt/test-utils/runtime";
import { describe, expect, test } from "vitest";
import { defineComponent, h, nextTick } from "vue";
import type { AdminPresenceResponse } from "~~/shared/types/voicett";

import { AdminSettingsBotPresenceCard } from "#components";

const UInputStub = defineComponent({
    name: "UInput",
    props: {
        id: { type: String, default: undefined },
        modelValue: { type: String, default: "" },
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
                value: props.modelValue,
                disabled: props.disabled,
                placeholder: props.placeholder,
                "aria-invalid": props.ariaInvalid ?? attrs["aria-invalid"],
                "aria-describedby": props.ariaDescribedby ?? attrs["aria-describedby"],
                onInput: (e: Event) =>
                    emit("update:modelValue", (e.target as HTMLInputElement).value),
            });
    },
});

const USelectStub = defineComponent({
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

const USkeletonStub = defineComponent({
    name: "USkeleton",
    setup() {
        return () => h("div", { class: "skeleton" });
    },
});

const UAlertStub = defineComponent({
    name: "UAlert",
    props: {
        title: { type: String, default: undefined },
        description: { type: String, default: undefined },
    },
    setup(props) {
        return () =>
            h("div", { role: "alert" }, [
                props.title ? h("p", props.title) : null,
                props.description ? h("p", props.description) : null,
            ]);
    },
});

const globalConfig = {
    stubs: {
        UAlert: UAlertStub,
        UButton: UButtonStub,
        UInput: UInputStub,
        USelect: USelectStub,
        USkeleton: USkeletonStub,
    },
};

function makePresenceResponse(overrides?: Partial<AdminPresenceResponse>): AdminPresenceResponse {
    return {
        timestamp: "2026-12-26T12:00:00Z",
        presence: {
            status: "online",
            activity_type: "custom",
            activity_text: "Let me in with /join",
        },
        default_presence: {
            status: "online",
            activity_type: "custom",
            activity_text: "Let me in with /join",
        },
        is_default: true,
        discord_connected: true,
        applied_live: true,
        pending_sync: false,
        ...overrides,
    };
}

describe("AdminSettingsBotPresenceCard", () => {
    test("preserves unsaved edits across passive background prop refreshes and disables reset when already default", async () => {
        const wrapper = await mountSuspended(AdminSettingsBotPresenceCard, {
            props: {
                data: makePresenceResponse(),
                loading: false,
                saving: false,
                resetting: false,
                syncVersion: 0,
            },
            global: globalConfig,
        });
        try {
            const input = wrapper.find("#bot-presence-message");
            expect((input.element as HTMLInputElement).value).toBe("Let me in with /join");

            // Reset is disabled when server state is already default.
            const resetBtn = wrapper
                .findAll("button")
                .find((btn) => btn.text().includes("Reset to default"));
            expect(resetBtn?.attributes("disabled")).toBeDefined();

            // User types an unsaved draft.
            await input.setValue("メンテナンス中");
            await nextTick();
            expect(wrapper.text()).toContain("Unsaved draft");
            expect(resetBtn?.attributes("disabled")).toBeDefined();

            // Background SWR refresh updates props.data without bumping syncVersion: draft must survive.
            await wrapper.setProps({
                data: makePresenceResponse({ timestamp: "2026-12-26T12:01:00Z" }),
            });
            await nextTick();
            expect((input.element as HTMLInputElement).value).toBe("メンテナンス中");

            // Explicit syncVersion bump re-hydrates from server data.
            await wrapper.setProps({
                data: makePresenceResponse({
                    presence: {
                        status: "dnd",
                        activity_type: "listening",
                        activity_text: "Updated from server",
                    },
                    is_default: false,
                }),
                syncVersion: 1,
            });
            await nextTick();
            expect((input.element as HTMLInputElement).value).toBe("Updated from server");
            expect(resetBtn?.attributes("disabled")).toBeUndefined();
        } finally {
            wrapper.unmount();
        }
    });

    test("validates 128-code-point limit with aria-invalid, clears on activity_type=none, and restores remembered text", async () => {
        const wrapper = await mountSuspended(AdminSettingsBotPresenceCard, {
            props: {
                data: makePresenceResponse({
                    presence: {
                        status: "invisible",
                        activity_type: "custom",
                        activity_text: "Hello",
                    },
                    is_default: false,
                }),
                loading: false,
                saving: false,
                resetting: false,
                syncVersion: 0,
            },
            global: globalConfig,
        });
        try {
            // Invisible status explains activity is hidden from other users.
            expect(wrapper.text()).toContain("Appears offline · activity hidden");

            const input = wrapper.find("#bot-presence-message");
            const select = wrapper.find("#bot-presence-activity-type");

            // Switching activity_type to "none" clears the input (no ghost text); switching back restores it.
            await select.setValue("none");
            await nextTick();
            expect((input.element as HTMLInputElement).value).toBe("");
            expect(input.attributes("disabled")).toBeDefined();

            await select.setValue("playing");
            await nextTick();
            expect((input.element as HTMLInputElement).value).toBe("Hello");
            expect(input.attributes("disabled")).toBeUndefined();

            // Exceeding 128 code points sets aria-invalid and disables Save.
            await input.setValue("あ".repeat(129));
            await nextTick();
            expect(input.attributes("aria-invalid")).toBe("true");
            expect(wrapper.text()).toContain("129 / 128");

            const saveBtn = wrapper
                .findAll("button")
                .find((btn) => btn.text().includes("Save & apply"));
            expect(saveBtn?.attributes("disabled")).toBeDefined();

            // Clicking Clear empties input and hides activity.
            const clearBtn = wrapper.findAll("button").find((btn) => btn.text().trim() === "Clear");
            expect(clearBtn).toBeDefined();
            await clearBtn!.trigger("click");
            await nextTick();
            expect((input.element as HTMLInputElement).value).toBe("");
            expect(input.attributes("disabled")).toBeDefined();
        } finally {
            wrapper.unmount();
        }
    });
});
