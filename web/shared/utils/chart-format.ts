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

export function formatYAxisTick(val: number, maxVal: number): string {
    if (!Number.isFinite(val) || val === 0) {
        return "0";
    }
    if (maxVal >= 10) {
        return Math.round(val).toString();
    }
    if (maxVal >= 1) {
        return val.toFixed(1);
    }
    if (maxVal >= 0.05) {
        return val.toFixed(2);
    }
    if (maxVal >= 0.005) {
        return val.toFixed(3);
    }
    return val.toFixed(4);
}

export function formatPointValue(v: number, unit?: string): string {
    if (!Number.isFinite(v)) {
        return "0";
    }
    const formatted = Number.isInteger(v)
        ? String(v)
        : v >= 10
          ? v.toFixed(1)
          : v >= 0.05
            ? v.toFixed(2)
            : v >= 0.005
              ? v.toFixed(3)
              : v.toFixed(4);
    return unit ? `${formatted} ${unit}` : formatted;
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
