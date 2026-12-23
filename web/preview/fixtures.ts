import type { InviteCallbackProps, OverviewEnvelope, OwnerProfile } from "../src/types/dashboard";
import type { RailwayCostSnapshot } from "../src/types/railway";
import type {
    AdminGuildsResponse,
    AdminTimeSeriesResponse,
    TelemetryTimeBucket,
} from "../src/types/voicett";

const BASE_TS = Math.floor(new Date("2026-12-23T04:00:00Z").getTime() / 1000);

export const PREVIEW_OWNER: OwnerProfile = {
    id: "usr_preview_owner",
    discordId: "1129636085207683092",
    name: "liria24",
    image: null,
};

function makeTimeBuckets(count: number, stepSec: number): TelemetryTimeBucket[] {
    const out: TelemetryTimeBucket[] = [];
    for (let i = 0; i < count; i++) {
        const wave = Math.sin((i / Math.max(1, count - 1)) * Math.PI * 2.2) * 0.45 + 0.55;
        const voicevox = Math.round(45 + wave * 120);
        const chibi = Math.round(12 + wave * 28);
        const ojt = Math.round(8 + wave * 16);
        const requests = voicevox + chibi + ojt;
        const cacheHits = Math.round(requests * (0.44 + (i % 4) * 0.03));
        const errors = i % 7 === 0 ? 1 : 0;
        out.push({
            window_start: BASE_TS - (count - 1 - i) * stepSec,
            window_seconds: stepSec,
            requests,
            cache_hits: cacheHits,
            cache_hit_rate: requests > 0 ? Math.round((cacheHits / requests) * 1000) / 1000 : 0,
            errors,
            rtf: Math.round((0.18 + wave * 0.09) * 1000) / 1000,
            p50_ms: Math.round(110 + wave * 65),
            p95_ms: Math.round(290 + wave * 170),
            peak_active_vcs: Math.max(1, Math.round(1 + wave * 5)),
            peak_parent_rss_mb: Math.round((68 + wave * 14) * 10) / 10,
            peak_voicevox_rss_mb: Math.round((210 + wave * 75) * 10) / 10,
            peak_ojt_rss_mb: Math.round((34 + wave * 8) * 10) / 10,
            voicevox_requests: voicevox,
            chibi_requests: chibi,
            openjtalk_requests: ojt,
        });
    }
    return out;
}

export const PREVIEW_OVERVIEW: OverviewEnvelope = {
    online: true,
    latency_ms: 28,
    checked_at: "2026-12-23T04:00:00Z",
    health: {
        status: "ok",
        modules: {
            voicett: true,
            http: true,
        },
    },
    overview: {
        timestamp: "2026-12-23T04:00:00Z",
        started_at: "2026-12-18T11:20:00Z",
        uptime_seconds: 405600,
        discord_connected: true,
        application_id: "1289012345678901234",
        total_guilds: 48,
        active_guilds_24h: 19,
        active_guilds_7d: 34,
        chibi_loaded: false,
        audio_cache_max_bytes: 256 * 1024 * 1024,
        telemetry: {
            timestamp: "2026-12-23T04:00:00Z",
            runtime: {
                residency: {
                    active_vcs: 3,
                    tier: "warm",
                    recent_vvms: 2,
                    single_engine_active: true,
                    child_budget_mb: 340,
                    policy: {
                        base_slots: 2,
                        max_slots: 3,
                        base_idle_ttl_seconds: 75,
                        burst_idle_ttl_seconds: 45,
                        min_dwell_ttl_seconds: 20,
                        max_rss_mb: 340,
                        purge_on_evict: true,
                        free_os_mem_on_idle: true,
                    },
                },
                parent_rss_mb: 74.2,
                voicevox_running: true,
                voicevox_rss_mb: 248.6,
                voicevox_loaded_slots: 2,
                ojt_running: true,
                ojt_rss_mb: 36.4,
            },
            current_window: {
                window_start: BASE_TS - 1800,
                window_seconds: 1800,
                requests: 142,
                cache_hits: 68,
                cache_hit_rate: 0.479,
                errors: 0,
                rtf: 0.214,
                p50_ms: 120,
                p95_ms: 340,
                vvm_loads: 2,
                vvm_evictions: 0,
                peak_active_vcs: 3,
                peak_parent_rss_mb: 76.1,
                peak_voicevox_rss_mb: 255.0,
                peak_ojt_rss_mb: 38.2,
            },
            last_24h: {
                requests: 3418,
                cache_hits: 1624,
                cache_hit_rate: 0.475,
                errors: 4,
                rtf: 0.228,
                p50_ms: 135,
                p95_ms: 410,
                vvm_loads: 19,
                vvm_evictions: 3,
                peak_active_vcs: 6,
                peak_parent_rss_mb: 82.4,
                peak_voicevox_rss_mb: 288.5,
                peak_ojt_rss_mb: 42.0,
            },
            last_7d: {
                requests: 21840,
                cache_hits: 10912,
                cache_hit_rate: 0.5,
                errors: 18,
                rtf: 0.221,
                p50_ms: 130,
                p95_ms: 420,
                vvm_loads: 96,
                vvm_evictions: 14,
                peak_active_vcs: 8,
                peak_parent_rss_mb: 86.0,
                peak_voicevox_rss_mb: 312.4,
                peak_ojt_rss_mb: 44.1,
            },
        },
        active_sessions: [
            {
                guild_id: "1129636085207683092",
                guild_name: "Liria Dev Lounge",
                voice_channel_id: "1129636085207683095",
                text_channel_id: "1129636085207683096",
                member_count: 5,
                queue_depth: 1,
                auto_read_vc_chat: true,
                joined_at: "2026-12-23T02:15:00Z",
                duration_seconds: 6300,
            },
            {
                guild_id: "1201112223334445556",
                guild_name: "VRChat 作業通話サーバー",
                voice_channel_id: "1201112223334445560",
                text_channel_id: "1201112223334445561",
                member_count: 8,
                queue_depth: 2,
                auto_read_vc_chat: true,
                joined_at: "2026-12-23T03:02:00Z",
                duration_seconds: 3480,
            },
            {
                guild_id: "1255556667778889990",
                guild_name: "ゲーム部ボイス部屋",
                voice_channel_id: "1255556667778889995",
                text_channel_id: "1255556667778889996",
                member_count: 3,
                queue_depth: 0,
                auto_read_vc_chat: false,
                joined_at: "2026-12-23T03:45:00Z",
                duration_seconds: 900,
            },
        ],
        store: {
            configured_guilds: 41,
            guild_default_providers: {
                voicevox: 31,
                chibi: 6,
                openjtalk: 4,
            },
            auto_assign_guilds: 18,
            read_vc_members_only_guilds: 14,
            allow_member_dict_guilds: 36,
            auto_read_tiv_guilds: 38,
            total_user_prefs: 286,
            manual_user_prefs: 194,
            auto_user_prefs: 92,
            user_pref_providers: {
                voicevox: 214,
                chibi: 44,
                openjtalk: 28,
            },
            total_dict_entries: 412,
            dict_guilds: 27,
            popular_voices: [
                { provider: "voicevox", style_id: 3, label: "ずんだもん（ノーマル）", user_count: 78, manual_count: 54, auto_count: 24 },
                { provider: "voicevox", style_id: 2, label: "四国めたん（ノーマル）", user_count: 46, manual_count: 32, auto_count: 14 },
                { provider: "chibi", voice_id: "chibi_default", label: "chibi_default", user_count: 44, manual_count: 36, auto_count: 8 },
                { provider: "voicevox", style_id: 8, label: "春日部つむぎ（ノーマル）", user_count: 34, manual_count: 22, auto_count: 12 },
                { provider: "openjtalk", voice_id: "mei_normal", label: "mei_normal", user_count: 21, manual_count: 15, auto_count: 6 },
                { provider: "voicevox", style_id: 14, label: "冥鳴ひまり（ノーマル）", user_count: 19, manual_count: 14, auto_count: 5 },
                { provider: "voicevox", style_id: 10, label: "雨晴はう（ノーマル）", user_count: 16, manual_count: 9, auto_count: 7 },
                { provider: "voicevox", style_id: 11, label: "玄野武宏（ノーマル）", user_count: 12, manual_count: 7, auto_count: 5 },
                { provider: "voicevox", style_id: 20, label: "もち子さん（ノーマル）", user_count: 9, manual_count: 6, auto_count: 3 },
                { provider: "openjtalk", voice_id: "takumi_normal", label: "takumi_normal", user_count: 7, manual_count: 4, auto_count: 3 },
            ],
            audio_cache: {
                total_bytes: 162 * 1024 * 1024,
                window_bytes: 31 * 1024 * 1024,
                main_bytes: 131 * 1024 * 1024,
                total_entries: 24610,
                window_entries: 4920,
                main_entries: 19690,
                max_entries: 65536,
            },
        },
    },
};

export const PREVIEW_SERIES_24H: AdminTimeSeriesResponse = {
    timestamp: "2026-12-23T04:00:00Z",
    range: "24h",
    buckets: makeTimeBuckets(24, 3600),
};

export const PREVIEW_SERIES_7D: AdminTimeSeriesResponse = {
    timestamp: "2026-12-23T04:00:00Z",
    range: "7d",
    buckets: makeTimeBuckets(28, 6 * 3600),
};

export const PREVIEW_GUILDS: AdminGuildsResponse = {
    timestamp: "2026-12-23T04:00:00Z",
    range: "7d",
    total_guilds: 48,
    guilds: [
        {
            guild_id: "1201112223334445556",
            name: "VRChat 作業通話サーバー",
            member_count: 142,
            active_vc: true,
            default_provider: "voicevox",
            auto_assign_voice: true,
            read_vc_members_only: false,
            allow_member_dict: true,
            auto_read_text_in_voice: true,
            dict_count: 64,
            user_pref_count: 42,
            requests: 6840,
            cache_hits: 3590,
            cache_hit_rate: 0.525,
            errors: 3,
            audio_ms_sum: 14_820_000,
            active_vc_seconds: 118_400,
            last_active_day: "2026-12-23",
        },
        {
            guild_id: "1129636085207683092",
            name: "Liria Dev Lounge",
            member_count: 28,
            active_vc: true,
            default_provider: "voicevox",
            auto_assign_voice: false,
            read_vc_members_only: true,
            allow_member_dict: true,
            auto_read_text_in_voice: true,
            dict_count: 48,
            user_pref_count: 19,
            requests: 4290,
            cache_hits: 2145,
            cache_hit_rate: 0.5,
            errors: 1,
            audio_ms_sum: 9_120_000,
            active_vc_seconds: 86_200,
            last_active_day: "2026-12-23",
        },
        {
            guild_id: "1255556667778889990",
            name: "ゲーム部ボイス部屋",
            member_count: 65,
            active_vc: true,
            default_provider: "chibi",
            auto_assign_voice: true,
            read_vc_members_only: false,
            allow_member_dict: true,
            auto_read_text_in_voice: false,
            dict_count: 29,
            user_pref_count: 24,
            requests: 3120,
            cache_hits: 1498,
            cache_hit_rate: 0.48,
            errors: 0,
            audio_ms_sum: 6_450_000,
            active_vc_seconds: 54_000,
            last_active_day: "2026-12-23",
        },
        {
            guild_id: "1309998887776665554",
            name: "深夜もくもく会",
            member_count: 88,
            active_vc: false,
            default_provider: "openjtalk",
            auto_assign_voice: false,
            read_vc_members_only: true,
            allow_member_dict: false,
            auto_read_text_in_voice: true,
            dict_count: 14,
            user_pref_count: 18,
            requests: 1980,
            cache_hits: 1120,
            cache_hit_rate: 0.566,
            errors: 0,
            audio_ms_sum: 4_110_000,
            active_vc_seconds: 39_600,
            last_active_day: "2026-12-22",
        },
    ],
};

export const PREVIEW_RAILWAY: RailwayCostSnapshot = {
    configured: true,
    available: true,
    fetched_at: "2026-12-23T04:00:00Z",
    cached: false,
    range: "24h",
    estimated_monthly_usd: 4.82,
    current_cycle_usd: 3.58,
    breakdown: [
        { measurement: "MEMORY_USAGE_GB", label: "メモリ", estimated_usd: 2.94, current_value: 9380, unit: "GB·分" },
        { measurement: "CPU_USAGE", label: "vCPU", estimated_usd: 1.56, current_value: 2480, unit: "vCPU·分" },
        { measurement: "DISK_USAGE_GB", label: "ボリューム", estimated_usd: 0.15, current_value: 31680, unit: "GB·分" },
        { measurement: "NETWORK_TX_GB", label: "ネットワーク送信", estimated_usd: 0.17, current_value: 2.45, unit: "GB" },
    ],
    metrics: [
        {
            measurement: "CPU_USAGE",
            points: Array.from({ length: 24 }, (_, i) => ({
                ts: BASE_TS - (23 - i) * 3600,
                value: Math.round((0.06 + Math.abs(Math.sin(i / 4)) * 0.28) * 1000) / 1000,
            })),
        },
        {
            measurement: "MEMORY_USAGE_GB",
            points: Array.from({ length: 24 }, (_, i) => ({
                ts: BASE_TS - (23 - i) * 3600,
                value: Math.round((0.18 + Math.abs(Math.cos(i / 5)) * 0.24) * 1000) / 1000,
            })),
        },
    ],
    volume: {
        id: "vol_voicett_data_sg1",
        current_size_mb: 312.4,
        size_mb: 1024,
        usage_ratio: 0.305,
    },
    latest_deployment: {
        id: "dep_20261223_01",
        status: "SUCCESS",
        created_at: "2026-12-22T15:12:00Z",
        region: "asia-southeast1-eqsg3a",
    },
};

export const PREVIEW_INVITE_SUCCESS: InviteCallbackProps = {
    status: "success",
    heading: "Liria Dev Lounge に voicett を追加しました！",
    message:
        "準備は完了です。Discord のボイスチャンネルへ参加した状態でコマンドを実行すると、すぐに読み上げを始められます。",
    guildName: "Liria Dev Lounge",
    guildId: "1129636085207683092",
    discordServerUrl: "https://discord.com/channels/1129636085207683092",
};

export const PREVIEW_INVITE_CANCELLED: InviteCallbackProps = {
    status: "cancelled",
    heading: "Bot の追加をキャンセルしました",
    message:
        "Discord 側で追加がキャンセルされました。いつでも下のボタンからやり直せます。",
};
