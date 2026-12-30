import type { FeatureFlagItem } from "~~/shared/types/voicett";

/**
 * Returns true when a feature flag can currently evaluate to enabled for at
 * least one user or guild (host gate on, master switch on, and either non-zero
 * rollout or at least one allow override).
 */
export function isFeatureFlagLive(flag: FeatureFlagItem): boolean {
    const cfg = flag.config;
    if (!flag.runtime_gate_active || !cfg.enabled) {
        return false;
    }
    if (cfg.rollout_percent > 0) {
        return true;
    }
    return (
        Object.values(cfg.guild_overrides ?? {}).some(Boolean) ||
        Object.values(cfg.user_overrides ?? {}).some(Boolean)
    );
}

/**
 * Formats a concise human-readable status summary for a feature flag.
 * - `compact`: used in the flag rail sidebar (e.g. `25% guild · 2 ovr`)
 * - `detailed`: used in the flag inspector header (e.g. `25% guild · 2 overrides`, `0% rollout`)
 */
export function formatFeatureFlagSummary(
    flag: FeatureFlagItem,
    style: "compact" | "detailed" = "detailed",
): string {
    if (!flag.runtime_gate_active) {
        return "Host gate off";
    }
    const cfg = flag.config;
    if (!cfg.enabled) {
        return "Paused";
    }
    const overrideCount =
        Object.keys(cfg.guild_overrides ?? {}).length +
        Object.keys(cfg.user_overrides ?? {}).length;

    if (style === "compact") {
        return overrideCount > 0
            ? `${cfg.rollout_percent}% ${cfg.rollout_scope} · ${overrideCount} ovr`
            : `${cfg.rollout_percent}% ${cfg.rollout_scope}`;
    }

    if (cfg.rollout_percent === 0 && overrideCount === 0) {
        return "0% rollout";
    }
    const parts = [`${cfg.rollout_percent}% ${cfg.rollout_scope}`];
    if (overrideCount > 0) {
        parts.push(`${overrideCount} override${overrideCount === 1 ? "" : "s"}`);
    }
    return parts.join(" · ");
}
