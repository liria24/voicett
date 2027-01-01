import { mountSuspended } from "@nuxt/test-utils/runtime";
import { afterEach, describe, expect, test, vi } from "vitest";
import { nextTick, ref } from "vue";
import type { LiveSession, LiveWorkspace } from "~~/shared/types/live";

import {
    PublicLiveBindingsPanel,
    PublicLiveObsPanel,
    PublicLiveOnboardingModal,
    PublicLiveVoiceSettings,
    PublicLiveWorkspaceRenameModal,
    PublicPageFooter,
    PublicPageHeader,
    SegmentedControl,
} from "#components";

import { UIconStub, UModalStub } from "../helpers/nuxt-ui-stubs";

vi.mock("vite-hub/i18n", () => ({
    t: (strings: TemplateStringsArray, ...values: unknown[]): string =>
        strings.reduce(
            (acc, part, idx) => acc + part + (idx < values.length ? String(values[idx] ?? "") : ""),
            "",
        ),
}));

vi.mock("vite-hub/i18n/vue", () => ({
    useLocale: () => ({
        locale: ref("ja"),
        setLocale: vi.fn(async () => [null, undefined] as const),
    }),
}));

const sampleWorkspace: LiveWorkspace = {
    workspace_id: "ws_0123456789abcdef",
    name: "メイン配信",
    kind: "stream_channel",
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

const sampleSession: LiveSession = {
    session_id: "sess_0123456789abcdef",
    workspace_id: "ws_0123456789abcdef",
    status: "active",
    speaker_mode: "fixed",
    role_voices_json: "{}",
    caption_enabled: false,
    credit_badge_enabled: false,
    updated_at: "2026-12-29T00:00:00Z",
};

describe("Live UI, Public Header/Footer & SegmentedControl runtime behavior", () => {
    afterEach(() => {
        vi.useRealTimers();
        vi.restoreAllMocks();
    });

    test("FE-04 & OBS layout: checkboxes stay server-controlled, eye icon toggles reveal, rotate fires immediately without confirm, and issue/delete buttons are absent", async () => {
        const wrapper = await mountSuspended(PublicLiveObsPanel, {
            props: {
                sessions: [sampleSession],
                transientTokens: {
                    [sampleSession.session_id]: "secret_obs_tok_12345",
                },
                busy: false,
            },
            global: {
                stubs: { UIcon: UIconStub },
            },
        });

        try {
            const checkboxes = wrapper.findAll('input[type="checkbox"]');
            expect(checkboxes).toHaveLength(2);
            const captionBox = checkboxes[0]!.element as HTMLInputElement;
            const creditBox = checkboxes[1]!.element as HTMLInputElement;
            expect(captionBox.checked).toBe(false);
            expect(creditBox.checked).toBe(false);

            // Simulate user toggling caption ON while parent PATCH fails (props stay false).
            captionBox.checked = true;
            await checkboxes[0]!.trigger("change");
            expect(wrapper.emitted("toggleCaption")?.[0]).toEqual([sampleSession.session_id, true]);
            expect(captionBox.checked).toBe(false);

            // No "新しい OBS URL を発行" or per-session "削除" button.
            expect(wrapper.text()).not.toContain("新しい OBS URL を発行");
            expect(wrapper.findAll("button").some((btn) => btn.text().trim() === "削除")).toBe(
                false,
            );

            // Transient OBS URL stays masked by default in readonly input with focus-within ring, and reveals via eye icon.
            const urlInput = wrapper.find<HTMLInputElement>('input[type="text"][readonly]');
            expect(urlInput.exists()).toBe(true);
            expect(urlInput.element.value).not.toContain("secret_obs_tok_12345");
            expect(urlInput.element.parentElement?.className).toContain("focus-within:outline-2");

            const revealBtn = wrapper.find('button[aria-label="URL を表示"]');
            expect(revealBtn.exists()).toBe(true);
            await revealBtn.trigger("click");
            expect(urlInput.element.value).toContain("/overlay/v1#token=secret_obs_tok_12345");

            // Copy icon button is present.
            expect(wrapper.find('button[aria-label="URL をコピー"]').exists()).toBe(true);

            // Regenerate fires immediately without a 2-step confirmation.
            const rotateBtn = wrapper
                .findAll("button")
                .find((btn) => btn.text().includes("URL を再発行"));
            expect(rotateBtn).toBeDefined();
            await rotateBtn!.trigger("click");
            expect(wrapper.emitted("rotate")?.[0]).toEqual([sampleSession.session_id]);
        } finally {
            wrapper.unmount();
        }
    });

    test("LiveBindingsPanel integrates bound ID and disconnect inside each platform card without bottom list or redundant connect buttons", async () => {
        const wrapper = await mountSuspended(PublicLiveBindingsPanel, {
            props: {
                connectedAccounts: [
                    {
                        account_id: "acct_tw",
                        provider: "twitch",
                        provider_account_id: "123456789",
                        scopes: "user:read:chat",
                        expires_at: 2_000_000_000,
                        updated_at: 1_900_000_000,
                    },
                    {
                        account_id: "acct_gg",
                        provider: "google",
                        provider_account_id: "sub_google_1",
                        scopes: "youtube.readonly",
                        expires_at: 2_000_000_000,
                        updated_at: 1_900_000_000,
                    },
                ],
                providersEnabled: { twitch: true, google: true },
                bindings: [
                    {
                        binding_id: 11,
                        workspace_id: sampleWorkspace.workspace_id,
                        platform: "twitch",
                        external_id: "123456789",
                        role: "source",
                        enabled: true,
                        config_json: "{}",
                        has_api_key: false,
                        updated_at: "2026-12-29T00:00:00Z",
                    },
                    {
                        binding_id: 22,
                        workspace_id: sampleWorkspace.workspace_id,
                        platform: "youtube",
                        external_id: "UC_x5XG1OV2P6uZZ5FSM9Ttw",
                        role: "source",
                        enabled: true,
                        config_json: "{}",
                        has_api_key: true,
                        updated_at: "2026-12-29T00:00:00Z",
                    },
                ],
                sources: [],
                busy: false,
                resetCounter: 0,
            },
        });

        try {
            // Separate bottom <ul> is gone.
            expect(wrapper.find("ul").exists()).toBe(false);
            // Both bound IDs and disconnect buttons are rendered inside cards, with zero connect buttons.
            expect(wrapper.text()).toContain("123456789");
            expect(wrapper.text()).toContain("UC_x5XG1OV2P6uZZ5FSM9Ttw");
            expect(wrapper.text()).toContain("独自 API キー使用中");
            expect(wrapper.text()).not.toContain("Twitch を連携");
            expect(wrapper.text()).not.toContain("Twitch を再連携");
            expect(wrapper.text()).not.toContain("Google を連携");
            expect(wrapper.text()).not.toContain("Google を再連携");

            const removeButtons = wrapper
                .findAll("button")
                .filter((btn) => btn.text().trim() === "解除");
            expect(removeButtons).toHaveLength(2);
            await removeButtons[0]!.trigger("click");
            expect(wrapper.emitted("removeBinding")?.[0]).toEqual([11]);
            await removeButtons[1]!.trigger("click");
            expect(wrapper.emitted("removeBinding")?.[1]).toEqual([22]);
        } finally {
            wrapper.unmount();
        }
    });

    test("LiveBindingsPanel surfaces reconnect recovery actions and revoked status for Twitch and OAuth YouTube bindings", async () => {
        const wrapper = await mountSuspended(PublicLiveBindingsPanel, {
            props: {
                connectedAccounts: [],
                providersEnabled: { twitch: true, google: true },
                bindings: [
                    {
                        binding_id: 11,
                        workspace_id: sampleWorkspace.workspace_id,
                        platform: "twitch",
                        external_id: "123456789",
                        role: "source",
                        enabled: true,
                        config_json: "{}",
                        has_api_key: false,
                        updated_at: "2026-12-29T00:00:00Z",
                    },
                    {
                        binding_id: 22,
                        workspace_id: sampleWorkspace.workspace_id,
                        platform: "youtube",
                        external_id: "UC_x5XG1OV2P6uZZ5FSM9Ttw",
                        role: "source",
                        enabled: true,
                        config_json: "{}",
                        has_api_key: false,
                        updated_at: "2026-12-29T00:00:00Z",
                    },
                ],
                sources: [
                    {
                        platform: "twitch",
                        external_id: "123456789",
                        connected: false,
                        last_error_code: "token_revoked",
                    },
                    {
                        platform: "youtube",
                        external_id: "UC_x5XG1OV2P6uZZ5FSM9Ttw",
                        connected: false,
                        last_error_code: "token_revoked",
                    },
                ],
                busy: false,
                resetCounter: 0,
            },
        });

        try {
            expect(wrapper.text()).toContain("要再連携");
            expect(wrapper.text()).not.toContain("連携中");

            const reconnectTwitch = wrapper
                .findAll("button")
                .find((btn) => btn.text().trim() === "Twitch を再連携");
            const reconnectGoogle = wrapper
                .findAll("button")
                .find((btn) => btn.text().trim() === "Google を再連携");
            expect(reconnectTwitch).toBeDefined();
            expect(reconnectGoogle).toBeDefined();

            await reconnectTwitch!.trigger("click");
            await reconnectGoogle!.trigger("click");
            expect(wrapper.emitted("linkProvider")).toEqual([["twitch"], ["google"]]);
        } finally {
            wrapper.unmount();
        }
    });

    test("LiveVoiceSettings uses unified optgroup voice select without engine dropdown or workspace name input, preserves unsaved edits across rename, and preserves unknown policy_json keys", async () => {
        const wrapper = await mountSuspended(PublicLiveVoiceSettings, {
            props: {
                workspace: sampleWorkspace,
                saving: false,
            },
        });

        try {
            expect(wrapper.text()).not.toContain("音声エンジン");
            expect(wrapper.text()).not.toContain("ワークスペース名");
            expect(wrapper.findAll("optgroup")).toHaveLength(3);

            const voiceSelect = wrapper.findAll("select")[0]!;
            await voiceSelect.setValue("chibi:mio");
            await nextTick();

            // Renaming the workspace (only name/updated_at change) must not discard unsaved voice edits.
            await wrapper.setProps({
                workspace: {
                    ...sampleWorkspace,
                    name: "リネーム後",
                    updated_at: "2026-12-30T00:00:00Z",
                },
            });
            await nextTick();
            expect((voiceSelect.element as HTMLSelectElement).value).toBe("chibi:mio");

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
            expect(JSON.parse(emitted!.policy_json)).toMatchObject({
                wait_ttl_sec: 90,
                url_policy: "strip",
            });
        } finally {
            wrapper.unmount();
        }
    });

    test("LiveOnboardingModal enforces non-dismissible UModal, toggles YouTube channel input, disables logout on signOutBusy, and emits structured workspace setup", async () => {
        const wrapper = await mountSuspended(PublicLiveOnboardingModal, {
            props: {
                open: true,
                linkedTwitch: false,
                busy: false,
                signOutBusy: true,
                errorMessage: null,
            },
            global: {
                stubs: { UModal: UModalStub },
            },
        });

        try {
            const dialog = wrapper.find('[role="dialog"]');
            expect(dialog.exists()).toBe(true);
            expect(dialog.attributes("data-dismissible")).toBe("false");
            expect(dialog.attributes("data-close")).toBe("false");
            expect(wrapper.findAll("optgroup")).toHaveLength(3);

            const signOutBtn = wrapper
                .findAll("button")
                .find((btn) => btn.text().trim() === "ログアウト");
            expect(signOutBtn?.attributes("disabled")).toBeDefined();

            await wrapper.find("#live-ob-ws-name").setValue("YouTube 雑談枠");
            await wrapper.find("#live-ob-yt-channel").setValue("UC_x5XG1OV2P6uZZ5FSM9Ttw");
            await wrapper.find("#live-ob-voice-preset").setValue("openjtalk:mei_happy");
            await wrapper.find("form").trigger("submit");

            expect(wrapper.emitted("submit")?.[0]?.[0]).toMatchObject({
                name: "YouTube 雑談枠",
                default_provider: "openjtalk",
                default_voice_id: "mei_happy",
                youtube_channel_id: "UC_x5XG1OV2P6uZZ5FSM9Ttw",
            });
        } finally {
            wrapper.unmount();
        }

        // Twitch login hides the YouTube channel ID input.
        const twitchWrapper = await mountSuspended(PublicLiveOnboardingModal, {
            props: {
                open: true,
                linkedTwitch: true,
                busy: false,
                errorMessage: null,
            },
            global: {
                stubs: { UModal: UModalStub },
            },
        });
        try {
            expect(twitchWrapper.find("#live-ob-yt-channel").exists()).toBe(false);
        } finally {
            twitchWrapper.unmount();
        }
    });

    test("LiveWorkspaceRenameModal edits and emits trimmed workspace name and displays errorMessage alert", async () => {
        const wrapper = await mountSuspended(PublicLiveWorkspaceRenameModal, {
            props: {
                open: true,
                currentName: "旧ワークスペース",
                busy: false,
                errorMessage: "ワークスペース名を更新できませんでした。",
            },
            global: {
                stubs: { UModal: UModalStub },
            },
        });

        try {
            const alert = wrapper.find('[role="alert"]');
            expect(alert.exists()).toBe(true);
            expect(alert.text()).toContain("ワークスペース名を更新できませんでした。");

            const input = wrapper.find<HTMLInputElement>("#live-rename-ws-input");
            expect(input.element.value).toBe("旧ワークスペース");
            await input.setValue("  新しい名前  ");
            await wrapper.find("form").trigger("submit");
            expect(wrapper.emitted("save")?.[0]).toEqual(["新しい名前"]);
        } finally {
            wrapper.unmount();
        }
    });

    test("Public ja/en language switcher lives in PublicPageFooter rather than PublicPageHeader", async () => {
        const headerWrapper = await mountSuspended(PublicPageHeader, {
            props: { activePage: "live" },
        });
        const footerWrapper = await mountSuspended(PublicPageFooter, {
            props: { activePage: "live" },
        });

        try {
            expect(headerWrapper.find('button[lang="ja"]').exists()).toBe(false);
            expect(headerWrapper.find('button[lang="en"]').exists()).toBe(false);
            expect(footerWrapper.find('button[lang="ja"]').exists()).toBe(true);
            expect(footerWrapper.find('button[lang="en"]').exists()).toBe(true);
        } finally {
            headerWrapper.unmount();
            footerWrapper.unmount();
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

            await buttons[1]!.trigger("pointerenter", { pointerType: "mouse" });
            vi.advanceTimersByTime(100);
            await buttons[1]!.trigger("pointerleave");
            vi.advanceTimersByTime(100);
            expect(wrapper.emitted("hover")).toBeUndefined();

            await buttons[1]!.trigger("pointerenter", { pointerType: "touch" });
            vi.advanceTimersByTime(250);
            expect(wrapper.emitted("hover")).toBeUndefined();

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
