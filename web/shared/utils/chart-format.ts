export interface NumericChartSeries {
    values: readonly (number | null | undefined)[];
}

export function computeNiceMax(seriesList: readonly NumericChartSeries[]): number {
    let max = 0;
    for (const s of seriesList) {
        for (const v of s.values) {
            if (typeof v === "number" && Number.isFinite(v) && v > max) {
                max = v;
            }
        }
    }
    if (max <= 0) {
        return 1;
    }
    const rawStep = (max * 1.1) / 4;
    const mag = 10 ** Math.floor(Math.log10(rawStep));
    const norm = rawStep / mag;
    const niceNorm = norm <= 1 ? 1 : norm <= 2 ? 2 : norm <= 2.5 ? 2.5 : norm <= 5 ? 5 : 10;
    return niceNorm * mag * 4;
}

export function computeYAxisTicks(maxVal: number): number[] {
    return [0, maxVal * 0.25, maxVal * 0.5, maxVal * 0.75, maxVal];
}

export function computeXTickValues(count: number, maxTicks = 5): number[] {
    if (count <= 0) {
        return [];
    }
    const target = Math.max(2, Math.floor(maxTicks));
    if (count <= target) {
        return Array.from({ length: count }, (_, i) => i);
    }
    const step = Math.ceil((count - 1) / (target - 1));
    const out: number[] = [];
    for (let i = 0; i < count; i += step) {
        out.push(i);
    }
    if (out.at(-1) !== count - 1) {
        out.push(count - 1);
    }
    return out;
}

export interface YAxisTickFormatOptions {
    prefix?: string;
    compact?: boolean;
}

export function formatYAxisTick(
    val: number,
    maxVal: number,
    options?: YAxisTickFormatOptions,
): string {
    const prefix = options?.prefix ?? "";
    if (!Number.isFinite(val) || val === 0) {
        return prefix ? `${prefix}0` : "0";
    }
    if (options?.compact && Math.abs(maxVal) >= 1000) {
        const abs = Math.abs(val);
        if (abs >= 1_000_000) {
            const scaled = val / 1_000_000;
            return `${prefix}${Number.isInteger(scaled) ? scaled : scaled.toFixed(1)}M`;
        }
        if (abs >= 1_000) {
            const scaled = val / 1_000;
            return `${prefix}${Number.isInteger(scaled) ? scaled : scaled.toFixed(1)}K`;
        }
    }
    if (maxVal >= 10) {
        return `${prefix}${Math.round(val)}`;
    }
    if (maxVal >= 1) {
        return `${prefix}${val.toFixed(1)}`;
    }
    if (maxVal >= 0.05) {
        return `${prefix}${val.toFixed(2)}`;
    }
    if (maxVal >= 0.005) {
        return `${prefix}${val.toFixed(3)}`;
    }
    return `${prefix}${val.toFixed(4)}`;
}

export function formatPointValue(v: number, unit?: string, prefix?: string): string {
    if (!Number.isFinite(v)) {
        return prefix ? `${prefix}0` : "0";
    }
    let formatted: string;
    if (prefix === "$") {
        formatted = v > 0 && v < 0.01 ? v.toFixed(4) : v.toFixed(2);
    } else if (Number.isInteger(v)) {
        formatted = v >= 1000 ? v.toLocaleString("en-US") : String(v);
    } else if (v >= 10) {
        formatted = v.toFixed(1);
    } else if (v >= 0.05) {
        formatted = v.toFixed(2);
    } else if (v >= 0.005) {
        formatted = v.toFixed(3);
    } else {
        formatted = v.toFixed(4);
    }
    const withPrefix = prefix ? `${prefix}${formatted}` : formatted;
    if (!unit) {
        return withPrefix;
    }
    return unit.startsWith("/") ? `${withPrefix}${unit}` : `${withPrefix} ${unit}`;
}

export function areaTopOpacity(seriesCount: number, index: number, dashed?: boolean): number {
    if (seriesCount === 1) {
        return 0.18;
    }
    if (dashed) {
        return 0.06;
    }
    return index === 0 ? 0.14 : 0.08;
}
