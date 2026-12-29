export type StudioProvider = "voicevox" | "chibi" | "openjtalk";
export type StudioLocale = "ja" | "en";
export type StudioSpeakerMode = "fixed" | "role_tiered";
export type StudioBindingPlatform = "twitch" | "youtube" | "discord";
export type StudioBindingRole = "source" | "control" | "sink";

export interface StudioWorkspace {
    workspace_id: string;
    kind: string;
    default_provider: StudioProvider;
    default_voice_id: string;
    default_style_id: number;
    speed_scale: number;
    volume_percent: number;
    max_chars: number;
    locale: StudioLocale;
    policy_json: string;
    updated_at: string;
}

export interface StudioSession {
    session_id: string;
    workspace_id: string;
    status: string;
    speaker_mode: StudioSpeakerMode;
    role_voices_json: string;
    caption_enabled: boolean;
    credit_badge_enabled: boolean;
    last_connected_at?: string;
    updated_at: string;
    /** Present ONCE on creation or token rotation; never persisted in browser storage. */
    obs_token?: string;
}

export interface StudioBinding {
    binding_id: number;
    workspace_id: string;
    platform: StudioBindingPlatform;
    external_id: string;
    role: StudioBindingRole;
    enabled: boolean;
    config_json: string;
    has_api_key: boolean;
    updated_at: string;
}

export interface StudioDictEntry {
    entry_id: number;
    workspace_id: string;
    pattern: string;
    is_regex: boolean;
    replacement: string;
    priority: number;
    updated_at: string;
}

export interface StudioSessionStatus {
    session_id: string;
    status: string;
    obs_clients: number;
    has_audible_leader: boolean;
    caption_enabled: boolean;
    credit_badge_enabled: boolean;
    last_connected_at?: string;
}

export interface StudioSourceStatus {
    platform: string;
    external_id: string;
    connected: boolean;
    last_event_at?: string;
    last_error_code?: string;
}

export interface StudioWorkspaceStatus {
    workspace_id: string;
    sessions: StudioSessionStatus[];
    sources: StudioSourceStatus[];
}

export interface StudioConnectedAccount {
    account_id: string;
    provider: "twitch" | "google";
    provider_account_id: string;
    scopes: string;
    expires_at: number;
    updated_at: number;
}

export interface StudioMeResponse {
    user: {
        id: string;
        name: string;
        image: string | null;
    };
    connected_accounts: StudioConnectedAccount[];
    providers_enabled: {
        twitch: boolean;
        google: boolean;
    };
}

export interface StudioWorkspacePolicy {
    url_policy?: "strip" | "omit_counted";
    filter_commands?: boolean;
    strip_mentions?: boolean;
    fold_runs?: boolean;
    user_cooldown_sec?: number;
    wait_ttl_sec?: number;
}

/**
 * Builds an OBS Browser Source URL placing the high-entropy token strictly in the URL fragment
 * (`#token=...`) so it is never sent in HTTP request paths, server logs, or Referer headers (C7/H5).
 */
export function buildObsOverlayFragmentUrl(origin: string, rawToken: string): string {
    const cleanOrigin = origin.trim().replace(/\/+$/, "");
    const cleanToken = rawToken.trim();
    if (!cleanOrigin || !cleanToken) {
        return "";
    }
    return `${cleanOrigin}/overlay/v1#token=${encodeURIComponent(cleanToken)}`;
}
