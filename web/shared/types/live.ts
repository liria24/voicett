export type LiveProvider = "voicevox" | "chibi" | "openjtalk";
export type LiveLocale = "ja" | "en";
export type LiveSpeakerMode = "fixed" | "role_tiered";
export type LiveBindingPlatform = "twitch" | "youtube" | "discord";
export type LiveBindingRole = "source" | "control" | "sink";

export interface LiveWorkspace {
    workspace_id: string;
    name?: string;
    kind: string;
    default_provider: LiveProvider;
    default_voice_id: string;
    default_style_id: number;
    speed_scale: number;
    volume_percent: number;
    max_chars: number;
    locale: LiveLocale;
    policy_json: string;
    updated_at: string;
}

export interface LiveSession {
    session_id: string;
    workspace_id: string;
    status: string;
    speaker_mode: LiveSpeakerMode;
    role_voices_json: string;
    caption_enabled: boolean;
    credit_badge_enabled: boolean;
    last_connected_at?: string;
    updated_at: string;
    /** Present ONCE on creation or token rotation; never persisted in browser storage. */
    obs_token?: string;
}

export interface LiveBinding {
    binding_id: number;
    workspace_id: string;
    platform: LiveBindingPlatform;
    external_id: string;
    role: LiveBindingRole;
    enabled: boolean;
    config_json: string;
    has_api_key: boolean;
    updated_at: string;
}

export interface LiveDictEntry {
    entry_id: number;
    workspace_id: string;
    pattern: string;
    is_regex: boolean;
    replacement: string;
    priority: number;
    updated_at: string;
}

export interface LiveSessionStatus {
    session_id: string;
    status: string;
    obs_clients: number;
    has_audible_leader: boolean;
    caption_enabled: boolean;
    credit_badge_enabled: boolean;
    last_connected_at?: string;
}

export interface LiveSourceStatus {
    platform: string;
    external_id: string;
    connected: boolean;
    last_event_at?: string;
    last_error_code?: string;
}

export interface LiveWorkspaceStatus {
    workspace_id: string;
    sessions: LiveSessionStatus[];
    sources: LiveSourceStatus[];
}

export interface LiveConnectedAccount {
    account_id: string;
    provider: "twitch" | "google";
    provider_account_id: string;
    scopes: string;
    expires_at: number;
    updated_at: number;
}

export interface LiveLegalConsentState {
    current_version: string;
    accepted_version: string | null;
    accepted_at: number | null;
    requires_reconsent: boolean;
}

export interface LiveMeResponse {
    user: {
        id: string;
        name: string;
        image: string | null;
    };
    connected_accounts: LiveConnectedAccount[];
    providers_enabled: {
        twitch: boolean;
        google: boolean;
    };
    legal_consent: LiveLegalConsentState;
}

export interface LiveConsentAcceptResponse {
    legal_consent: LiveLegalConsentState;
}

export interface LiveWorkspaceBundle {
    workspace_id: string;
    sessions: LiveSession[];
    bindings: LiveBinding[];
    entries: LiveDictEntry[];
    status: LiveWorkspaceStatus | null;
}

export interface LiveBootstrapResponse {
    profile: LiveMeResponse;
    workspaces: LiveWorkspace[];
    active_workspace_id: string;
    bundle: LiveWorkspaceBundle | null;
}

export interface LiveWorkspacePolicy {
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
