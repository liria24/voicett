import type { PromptInjectionAssessment } from "./security";
import type { FeedbackLinkedIssue } from "./source-control";

export type TimeRange = "24h" | "7d" | "30d";

export interface VoicevoxPoolPolicy {
    base_slots: number;
    max_slots: number;
    base_idle_ttl_seconds: number;
    burst_idle_ttl_seconds: number;
    min_dwell_ttl_seconds?: number;
    max_rss_mb: number;
    purge_on_evict: boolean;
    free_os_mem_on_idle: boolean;
}

export interface ResidencySnapshot {
    active_vcs: number;
    tier: string;
    recent_vvms: number;
    single_engine_active: boolean;
    child_budget_mb?: number;
    policy: VoicevoxPoolPolicy;
}

export interface TelemetryRuntimeSnapshot {
    residency: ResidencySnapshot;
    parent_rss_mb: number;
    voicevox_running: boolean;
    voicevox_rss_mb: number;
    voicevox_loaded_slots: number;
    ojt_running: boolean;
    ojt_rss_mb: number;
    chibi_running?: boolean;
    chibi_rss_mb?: number;
}

export interface TelemetryProviderSummary {
    requests: number;
    cache_hits: number;
    cache_hit_rate: number;
    errors: number;
    synth_ms_sum: number;
    audio_ms_sum: number;
    load_ms_sum: number;
    rtf: number;
    p50_ms: number;
    p95_ms: number;
    vvm_loads: number;
    vvm_evictions: number;
}

export interface TelemetryPrewarmSourceSummary {
    attempts: number;
    hits: number;
    hit_rate: number;
    skipped_guard: number;
    skipped_cooldown: number;
    errors: number;
}

export interface TelemetryPrewarmSummary {
    attempts: number;
    hits: number;
    hit_rate: number;
    skipped_guard: number;
    skipped_cooldown: number;
    errors: number;
    by_source?: Record<string, TelemetryPrewarmSourceSummary>;
}

export interface TelemetryWindowSummary {
    window_start?: number;
    window_seconds?: number;
    requests: number;
    cache_hits: number;
    cache_hit_rate: number;
    errors: number;
    rtf: number;
    p50_ms: number;
    p95_ms: number;
    vvm_loads: number;
    vvm_evictions: number;
    peak_active_vcs: number;
    peak_parent_rss_mb: number;
    peak_voicevox_rss_mb: number;
    peak_ojt_rss_mb: number;
    peak_chibi_rss_mb?: number;
    providers?: Record<string, TelemetryProviderSummary>;
    prewarm?: TelemetryPrewarmSummary;
}

export interface TelemetryResponse {
    timestamp: string;
    runtime: TelemetryRuntimeSnapshot;
    current_window: TelemetryWindowSummary;
    last_24h: TelemetryWindowSummary;
    last_7d: TelemetryWindowSummary;
}

export interface PopularVoiceStat {
    provider: string;
    voice_id?: string;
    style_id?: number;
    label: string;
    user_count: number;
    auto_count: number;
    manual_count: number;
}

export interface AudioCacheStats {
    total_bytes: number;
    window_bytes: number;
    main_bytes: number;
    total_entries: number;
    window_entries: number;
    main_entries: number;
    max_entries: number;
}

export interface AdminStoreStats {
    configured_guilds: number;
    guild_default_providers: Record<string, number>;
    auto_assign_guilds: number;
    read_vc_members_only_guilds: number;
    allow_member_dict_guilds: number;
    auto_read_tiv_guilds: number;
    total_user_prefs: number;
    manual_user_prefs: number;
    auto_user_prefs: number;
    user_pref_providers: Record<string, number>;
    total_dict_entries: number;
    dict_guilds: number;
    popular_voices: PopularVoiceStat[];
    audio_cache: AudioCacheStats;
}

export interface ActiveVCSessionInfo {
    guild_key: string;
    banned?: boolean;
    member_count: number;
    queue_depth: number;
    auto_read_vc_chat: boolean;
    joined_at?: string;
    duration_seconds: number;
}

export interface AdminOwnersResponse {
    timestamp: string;
    application_id?: string;
    owner_ids: string[];
    synced: boolean;
}

export interface UsageTotals30d {
    requests: number;
    active_vc_seconds: number;
}

export type BotOnlineStatus = "online" | "idle" | "dnd" | "invisible";
export type BotActivityType =
    | "none"
    | "custom"
    | "playing"
    | "listening"
    | "watching"
    | "competing";

export interface BotPresenceConfig {
    status: BotOnlineStatus;
    activity_type: BotActivityType;
    activity_text: string;
}

export interface BotPresenceUpdatePayload {
    status: BotOnlineStatus;
    activity_type: BotActivityType;
    activity_text: string;
}

export interface AdminPresenceResponse {
    timestamp: string;
    presence: BotPresenceConfig;
    default_presence: BotPresenceConfig;
    is_default: boolean;
    discord_connected: boolean;
    applied_live: boolean;
    pending_sync: boolean;
    live_warning?: string;
    updated_at?: string;
}

export type FeatureFlagRolloutScope = "guild" | "user";

export interface FeatureFlagConfig {
    enabled: boolean;
    rollout_percent: number;
    rollout_scope: FeatureFlagRolloutScope;
    guild_overrides: Record<string, boolean>;
    user_overrides: Record<string, boolean>;
}

export interface FeatureFlagItem {
    key: string;
    title: string;
    description: string;
    config: FeatureFlagConfig;
    default_config: FeatureFlagConfig;
    is_default: boolean;
    runtime_gate_active: boolean;
    runtime_gate_note?: string;
    updated_at?: string;
}

export interface AdminFeatureFlagsResponse {
    timestamp: string;
    flags: FeatureFlagItem[];
}

export type FeatureFlagUpdatePayload = FeatureFlagConfig;

export interface AdminOverviewResponse {
    timestamp: string;
    started_at: string;
    uptime_seconds: number;
    discord_connected: boolean;
    application_id?: string;
    bot_presence?: BotPresenceConfig;
    total_guilds: number;
    active_guilds_24h: number;
    active_guilds_7d: number;
    usage_30d?: UsageTotals30d;
    chibi_loaded: boolean;
    audio_cache_max_bytes: number;
    telemetry: TelemetryResponse;
    active_live_sessions?: number;
    active_sessions: ActiveVCSessionInfo[];
    store: AdminStoreStats;
}

export interface TelemetryTimeBucket {
    window_start: number;
    window_seconds: number;
    requests: number;
    cache_hits: number;
    cache_hit_rate: number;
    errors: number;
    rtf: number;
    p50_ms: number;
    p95_ms: number;
    peak_active_vcs: number;
    peak_parent_rss_mb: number;
    peak_voicevox_rss_mb: number;
    peak_ojt_rss_mb: number;
    voicevox_requests: number;
    chibi_requests: number;
    openjtalk_requests: number;
}

export interface AdminTimeSeriesResponse {
    timestamp: string;
    range: TimeRange;
    buckets: TelemetryTimeBucket[];
}

export interface AdminGuildItem {
    guild_key: string;
    banned?: boolean;
    member_count: number;
    active_vc: boolean;
    default_provider: string;
    auto_assign_voice: boolean;
    read_vc_members_only: boolean;
    allow_member_dict: boolean;
    auto_read_text_in_voice: boolean;
    dict_count: number;
    user_pref_count: number;
    requests: number;
    cache_hits: number;
    cache_hit_rate: number;
    errors: number;
    audio_ms_sum: number;
    active_vc_seconds: number;
    last_active_day?: string;
}

export interface AdminGuildsResponse {
    timestamp: string;
    range: TimeRange;
    total_guilds: number;
    guilds: AdminGuildItem[];
}

export type BootMode = "cold" | "handoff_pending" | "handoff_resumed" | "handoff_fallback";

export interface HealthResponse {
    status: string;
    boot_id?: string;
    boot_mode?: BootMode;
    draining?: boolean;
    modules?: Record<string, boolean>;
}

export type UptimeWindow = "72h" | "30d" | "90d";
export type UptimeStatus = "operational" | "degraded" | "down" | "no_data";

export interface AdminUptimeBucket {
    start_unix: number;
    end_unix: number;
    label: string;
    status: UptimeStatus;
    uptime_pct: number;
    online_minutes: number;
    expected_minutes: number;
    downtime_minutes: number;
    degraded_minutes?: number;
    down_minutes?: number;
    restart_count?: number;
}

export interface AdminUptimeResponse {
    timestamp: string;
    window: UptimeWindow;
    overall_pct: number;
    has_data: boolean;
    tracked_since?: string;
    total_downtime_minutes: number;
    buckets: AdminUptimeBucket[];
}

export type PublicServiceStatus = "operational" | "degraded" | "outage" | "unknown";

export interface PublicUptimeResponse {
    status: PublicServiceStatus;
    checked_at: string;
    window: UptimeWindow;
    uptime: AdminUptimeResponse | null;
    stale: boolean;
}

export interface DailyActivityItem {
    day: string;
    requests: number;
    cache_hits: number;
    errors: number;
    audio_ms_sum: number;
    active_vc_seconds: number;
    active_guilds: number;
}

export interface AdminDailyActivityResponse {
    timestamp: string;
    days: number;
    total_requests: number;
    active_days: number;
    max_requests: number;
    items: DailyActivityItem[];
}

export type FeedbackCategory = "bug" | "feature" | "other";
export type FeedbackStatus = "open" | "resolved";
export type FeedbackFilter = "open" | "resolved" | "all";

export interface AdminFeedbackCounts {
    open: number;
    resolved: number;
    total: number;
}

export interface AdminFeedbackItem {
    id: number;
    category: FeedbackCategory;
    message: string;
    status: FeedbackStatus;
    guild_key: string;
    user_key: string;
    guild_banned?: boolean;
    user_banned?: boolean;
    created_at: string;
    resolved_at?: string;
    linked_issue?: FeedbackLinkedIssue;
    security_risk?: PromptInjectionAssessment;
}

export interface AdminFeedbackListResponse {
    timestamp: string;
    status: FeedbackFilter;
    counts: AdminFeedbackCounts;
    items: AdminFeedbackItem[];
    issue_creation_enabled?: boolean;
    issue_repo?: string;
}

export interface AdminFeedbackUpdateResponse {
    timestamp: string;
    item: AdminFeedbackItem;
    counts: AdminFeedbackCounts;
}

export interface AdminFeedbackDeleteResponse {
    timestamp: string;
    deleted: boolean;
    id: number;
    counts: AdminFeedbackCounts;
}

export type ModerationBanTargetType =
    | "discord_guild"
    | "discord_user"
    | "stream_account"
    | "stream_source"
    | "stream_viewer";

export type ModerationBanTargetFilter = "all" | ModerationBanTargetType;
export type ModerationBanScope = "all" | "feedback" | "tts";
export type ModerationBanStreamPlatform = "twitch" | "youtube";

export interface ModerationBanItem {
    id: number;
    target_type: ModerationBanTargetType;
    subject_key: string;
    scope: ModerationBanScope;
    reason?: string;
    created_by?: string;
    created_at: string;
    expires_at?: string;
    expired: boolean;
}

export interface AdminBanListResponse {
    timestamp: string;
    target_type: ModerationBanTargetFilter;
    include_expired: boolean;
    total: number;
    items: ModerationBanItem[];
}

export interface AdminBanCreatePayload {
    target_type: ModerationBanTargetType;
    subject_key?: string;
    raw_id?: string;
    platform?: ModerationBanStreamPlatform;
    scope?: ModerationBanScope;
    reason?: string;
    created_by?: string;
    duration_seconds?: number | null;
    expires_at?: string;
}

export interface AdminBanCreateResponse {
    timestamp: string;
    item: ModerationBanItem;
    disconnected_sessions: number;
}

export interface AdminBanDeleteResponse {
    timestamp: string;
    deleted: boolean;
    id: number;
}

export interface AdminFeedbackIssueCreateResponse {
    linked_issue: FeedbackLinkedIssue;
    already_existed: boolean;
    resolved_feedback: boolean;
    link_saved?: boolean;
    link_save_warning?: string;
    resolve_warning?: string;
    feedback_update?: AdminFeedbackUpdateResponse;
}

export type ChangelogCategory = "feature" | "improvement" | "fix" | "announcement";
export type ChangelogStatus = "draft" | "published" | "archived";
export type ChangelogFilter = "all" | ChangelogStatus;

/** Minimal JSON representation of a sanitized Comark AST node for SSR-safe rendering without v-html. */
export type ChangelogMarkdownNode =
    | string
    | [string, Record<string, unknown>, ...ChangelogMarkdownNode[]];

export interface AdminChangelogCounts {
    draft: number;
    published: number;
    archived: number;
    total: number;
}

export interface AdminChangelogItem {
    id: number;
    slug: string;
    version: string;
    categories: ChangelogCategory[];
    status: ChangelogStatus;
    notify_on_join: boolean;
    publish_seq: number;
    title_ja: string;
    body_ja: string;
    title_en: string;
    body_en: string;
    git_from_ref?: string;
    git_to_sha?: string;
    github_release_id?: number;
    github_release_url?: string;
    review_channel_id?: string;
    review_message_id?: string;
    announce_channel_id?: string;
    announce_message_id?: string;
    external_synced_at?: string;
    published_at?: string;
    created_at: string;
    updated_at: string;
}

export interface AdminChangelogListResponse {
    timestamp: string;
    status: ChangelogFilter;
    counts: AdminChangelogCounts;
    items: AdminChangelogItem[];
}

export interface AdminChangelogMutationResponse {
    timestamp: string;
    created?: boolean;
    transitioned_to_published?: boolean;
    crossposted?: boolean;
    discord_warning?: string;
    github_synced?: boolean;
    github_warning?: string;
    item: AdminChangelogItem;
    counts: AdminChangelogCounts;
}

export interface AdminChangelogDeleteResponse {
    timestamp: string;
    deleted_id: number;
    counts: AdminChangelogCounts;
}

export interface ChangelogUpsertPayload {
    slug?: string;
    version: string;
    categories?: ChangelogCategory[];
    status?: ChangelogStatus;
    notify_on_join?: boolean;
    title_ja: string;
    body_ja: string;
    title_en?: string;
    body_en?: string;
    git_from_ref?: string;
    git_to_sha?: string;
    notify_review?: boolean;
    reject_if_published?: boolean;
}

export interface ChangelogPatchPayload {
    slug?: string;
    version?: string;
    categories?: ChangelogCategory[];
    status?: ChangelogStatus;
    notify_on_join?: boolean;
    title_ja?: string;
    body_ja?: string;
    title_en?: string;
    body_en?: string;
    git_from_ref?: string;
    git_to_sha?: string;
    github_release_id?: number;
    github_release_url?: string;
    external_synced_at?: string;
    skip_discord_notify?: boolean;
}

export interface ChangelogDraftFailurePayload {
    version: string;
    reason: string;
    workflow_run_url?: string;
}

export interface AdminChangelogDraftFailureResponse {
    timestamp: string;
    notified: boolean;
    message_id?: string;
}

export interface PublicChangelogEntry {
    id: number;
    slug: string;
    version: string;
    categories: ChangelogCategory[];
    title_ja: string;
    lead_ja?: string;
    body_ja: string;
    body_ja_nodes?: ChangelogMarkdownNode[];
    title_en: string;
    lead_en?: string;
    body_en: string;
    body_en_nodes?: ChangelogMarkdownNode[];
    published_at: string;
}

export interface PublicChangelogResponse {
    checked_at: string;
    stale: boolean;
    items: PublicChangelogEntry[];
}

export interface OfficialServerConfigPayload {
    guild_id: string;
    review_channel_id: string;
    announce_channel_id: string;
    auto_crosspost: boolean;
    updated_at?: string;
}

export interface OfficialServerGuildOption {
    id: string;
    name: string;
    icon_url?: string;
    member_count: number;
    permission_role: "owner" | "administrator" | "manage_guild" | "configured";
    bot_joined: boolean;
}

export interface OfficialServerChannelOption {
    id: string;
    name: string;
    type: "text" | "announcement";
    category_name?: string;
    position: number;
    can_view: boolean;
    can_send: boolean;
    can_crosspost: boolean;
}

export interface OfficialServerChannelStatus {
    channel_id: string;
    channel_name?: string;
    channel_type?: string;
    ready: boolean;
    missing_permissions: string[];
    warning?: string;
}

export interface OfficialServerReadiness {
    guild_joined: boolean;
    review_channel: OfficialServerChannelStatus;
    announce_channel: OfficialServerChannelStatus;
}

export interface AdminOfficialServerResponse {
    timestamp: string;
    configured: boolean;
    discord_connected: boolean;
    settings: OfficialServerConfigPayload;
    selected_guild?: OfficialServerGuildOption;
    inspected_guild_id?: string;
    eligible_guilds: OfficialServerGuildOption[];
    channels: OfficialServerChannelOption[];
    readiness: OfficialServerReadiness;
}

export interface AdminOfficialServerUpdatePayload {
    guild_id: string;
    review_channel_id: string;
    announce_channel_id: string;
    auto_crosspost: boolean;
}

export interface AdminOfficialServerTestResponse {
    timestamp: string;
    ok: boolean;
    channel_id: string;
    message_id: string;
}

export interface ChangelogWorkflowRun {
    id: number;
    run_number: number;
    status: string;
    conclusion: string | null;
    display_title: string;
    html_url: string;
    created_at: string;
    updated_at: string;
}

export interface AdminChangelogRunsResponse {
    configured: boolean;
    repo?: string;
    workflow: string;
    runs: ChangelogWorkflowRun[];
    error?: string;
}

export interface AdminChangelogGeneratePayload {
    version: string;
    notes?: string;
    from_ref?: string;
}

export interface AdminChangelogGenerateResponse {
    dispatched: boolean;
    version: string;
    repo: string;
    workflow: string;
    actions_url: string;
}

export interface AdminChangelogResyncResponse {
    timestamp: string;
    item: AdminChangelogItem;
    discord_synced: boolean;
    discord_warning?: string;
    github_synced: boolean;
    github_warning?: string;
    crossposted?: boolean;
}
