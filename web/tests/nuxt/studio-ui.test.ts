import { mountSuspended } from "@nuxt/test-utils/runtime";
import { afterEach, describe, expect, test, vi } from "vitest";
import { nextTick } from "vue";
import type { StudioSession, StudioWorkspace } from "~~/shared/types/studio";

import { PublicStudioObsPanel, PublicStudioVoiceSettings, SegmentedControl } from "#components";

vi.mock("vite-hub/i18n", () => ({
    t: (strings: TemplateStringsArray, ...values: unknown[]): string =>
        strings.reduce(
            (acc, part, idx) => acc + part + (idx < values.length ? String(values[idx] ?? "") : ""),
            "",
        ),
}));

const sampleWorkspace: StudioWorkspace = {
    workspace_id: "ws_0123456789abcdef",
    kind: "stream",
    default_provider: "voicevox",
    default_voice_id: "mei_normal",
    default_style_id: 3,
    speed_scale: 1.15,
    volume_percent: 100,
    max_chars: 60,
    locale: "ja",
    policy_json: JSON.stringify({
        url_policy: "strip",
        filter_commands: true,
        strip_mentions: true,
        fold_runs: true,
        user_cooldown_sec: 3,
        wait_ttl_sec: 90,
    }),
    updated_at: "2026-12-29T00:00:00Z",
};

const sampleSession: StudioSession = {
    session_id: "sess_0123456789abcdef",
    workspace_id: "ws_0123456789abcdef",
    status: "active",
    speaker_mode: "fixed",
    role_voices_json: "{}",
    caption_enabled: false,
    credit_badge_enabled: true,
    updated_at: "2026-12-29T00:00:00Z",
};

describe("Studio UI & SegmentedControl runtime behavior", () => {
    afterEach(() => {
        vi.useRealTimers();
        vi.restoreAllMocks();
    });

    test("FE-04: StudioObsPanel checkboxes stay strictly server-controlled and revert DOM state when PATCH does not update props", async () => {
        const wrapper = await mountSuspended(PublicStudioObsPanel, {
            props: {
                sessions: [sampleSession],
                sessionStatuses: [
                    {
                        session_id: sampleSession.session_id,
                        status: "active",
                        obs_clients: 1,
                        has_audible_leader: true,
                        caption_enabled: false,
                        credit_badge_enabled: true,
                    },
                ],
                transientTokens: {
                    [sampleSession.session_id]: "secret_obs_tok_12345",
                },
                busy: false,
            },
        });

        try {
            const checkboxes = wrapper.findAll('input[type="checkbox"]');
            expect(checkboxes).toHaveLength(2);
            const captionBox = checkboxes[0]!.element as HTMLInputElement;
            const creditBox = checkboxes[1]!.element as HTMLInputElement;
            expect(captionBox.checked).toBe(false);
            expect(creditBox.checked).toBe(true);

            // Simulate user toggling caption ON, while parent PATCH fails (props stay caption_enabled: false).
            captionBox.checked = true;
            await checkboxes[0]!.trigger("change");
            expect(wrapper.emitted("toggleCaption")?.[0]).toEqual([sampleSession.session_id, true]);
            // DOM checked state MUST immediately roll back to server prop (false) until parent confirms.
            expect(captionBox.checked).toBe(false);

            // Transient OBS URL stays masked by default and toggles visibility on demand.
            expect(wrapper.text()).not.toContain("secret_obs_tok_12345");
            const revealBtn = wrapper.findAll("button").find((btn) => btn.text().includes("表示"));
            expect(revealBtn).toBeDefined();
            await revealBtn!.trigger("click");
            expect(wrapper.text()).toContain("/overlay/v1#token=secret_obs_tok_12345");
        } finally {
            wrapper.unmount();
        }
    });

    test("StudioVoiceSettings preserves unknown policy_json keys on save and switches provider presets safely", async () => {
        const wrapper = await mountSuspended(PublicStudioVoiceSettings, {
            props: {
                workspace: sampleWorkspace,
                saving: false,
            },
        });

        try {
            const selects = wrapper.findAll("select");
            expect(selects.length).toBeGreaterThanOrEqual(2);
            // Switch provider from voicevox -> chibi; voiceId should automatically default to "mio".
            await selects[0]!.setValue("chibi");
            await nextTick();
            await wrapper.find("form").trigger("submit");

            const emitted = wrapper.emitted("save")?.[0]?.[0] as
                | {
                      default_provider: string;
                      default_voice_id: string;
                      policy_json: string;
                  }
                | undefined;
            expect(emitted).toBeDefined();
            expect(emitted?.default_provider).toBe("chibi");
            expect(emitted?.default_voice_id).toBe("mio");
            // Existing wait_ttl_sec inside policy_json MUST be preserved (M-4).
            expect(JSON.parse(emitted!.policy_json)).toMatchObject({
                wait_ttl_sec: 90,
                url_policy: "strip",
            });
        } finally {
            wrapper.unmount();
        }
    });

    test("F-PERF-2: SegmentedControl debounces hover prefetch by 150ms, cancels on pointerleave, and skips touch pointers", async () => {
        const wrapper = await mountSuspended(SegmentedControl, {
            props: {
                modelValue: "24h",
                label: "Time range",
                options: [
                    { value: "24h", label: "24h" },
                    { value: "7d", label: "7d" },
                    { value: "30d", label: "30d" },
                ],
            },
        });
        vi.useFakeTimers();

        try {
            const buttons = wrapper.findAll("button");
            expect(buttons).toHaveLength(3);

            // Rapid pass-through: enter -> leave before 150ms emits NOTHING.
            await buttons[1]!.trigger("pointerenter", { pointerType: "mouse" });
            vi.advanceTimersByTime(100);
            await buttons[1]!.trigger("pointerleave");
            vi.advanceTimersByTime(100);
            expect(wrapper.emitted("hover")).toBeUndefined();

            // Touch pointerenter is ignored completely.
            await buttons[1]!.trigger("pointerenter", { pointerType: "touch" });
            vi.advanceTimersByTime(250);
            expect(wrapper.emitted("hover")).toBeUndefined();

            // Dwelling for >=150ms emits hover once for that option.
            await buttons[2]!.trigger("pointerenter", { pointerType: "mouse" });
            vi.advanceTimersByTime(149);
            expect(wrapper.emitted("hover")).toBeUndefined();
            vi.advanceTimersByTime(1);
            expect(wrapper.emitted("hover")).toEqual([["30d"]]);
        } finally {
            wrapper.unmount();
        }
    });
});
