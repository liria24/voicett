export interface Point2D {
    x: number;
    y: number;
}

export interface MonotoneChartPaths {
    linePath: string;
    areaPath: string;
}

/**
 * Builds an SVG path string using Fritsch-Carlson monotone cubic Hermite interpolation
 * (equivalent to D3's curveMonotoneX). Guarantees no overshoot across local extrema
 * or flat segments, so non-negative charts never dip below the baseline.
 */
export function buildMonotonePath(points: readonly Point2D[]): string {
    const n = points.length;
    if (n === 0) {
        return "";
    }
    const first = points[0];
    if (!first) {
        return "";
    }
    if (n === 1) {
        return `M${first.x.toFixed(1)},${first.y.toFixed(1)}`;
    }
    if (n === 2) {
        const second = points[1];
        if (!second) {
            return `M${first.x.toFixed(1)},${first.y.toFixed(1)}`;
        }
        return `M${first.x.toFixed(1)},${first.y.toFixed(1)} L${second.x.toFixed(1)},${second.y.toFixed(1)}`;
    }

    const h: number[] = Array.from({ length: n - 1 }, () => 0);
    const d: number[] = Array.from({ length: n - 1 }, () => 0);
    for (let i = 0; i < n - 1; i++) {
        const p0 = points[i]!;
        const p1 = points[i + 1]!;
        const dx = p1.x - p0.x;
        h[i] = dx;
        d[i] = dx !== 0 ? (p1.y - p0.y) / dx : 0;
    }

    const m: number[] = Array.from({ length: n }, () => 0);
    m[0] = d[0]!;
    m[n - 1] = d[n - 2]!;

    for (let i = 1; i < n - 1; i++) {
        const dPrev = d[i - 1]!;
        const dNext = d[i]!;
        if (dPrev === 0 || dNext === 0 || dPrev * dNext < 0) {
            m[i] = 0;
        } else {
            const hPrev = h[i - 1]!;
            const hNext = h[i]!;
            const w1 = 2 * hNext + hPrev;
            const w2 = hNext + 2 * hPrev;
            m[i] = (w1 + w2) / (w1 / dPrev + w2 / dNext);
        }
    }

    // Fritsch-Carlson tangent clamping ensures strict monotonicity on every interval.
    for (let i = 0; i < n - 1; i++) {
        const dk = d[i]!;
        if (dk === 0) {
            m[i] = 0;
            m[i + 1] = 0;
            continue;
        }
        const alpha = m[i]! / dk;
        const beta = m[i + 1]! / dk;
        const sq = alpha * alpha + beta * beta;
        if (sq > 9) {
            const tau = 3 / Math.sqrt(sq);
            m[i] = tau * alpha * dk;
            m[i + 1] = tau * beta * dk;
        }
    }

    const cmds: string[] = [`M${first.x.toFixed(1)},${first.y.toFixed(1)}`];
    for (let i = 0; i < n - 1; i++) {
        const p0 = points[i]!;
        const p1 = points[i + 1]!;
        const dx = h[i]! / 3;
        const cp1x = p0.x + dx;
        const cp1y = p0.y + dx * m[i]!;
        const cp2x = p1.x - dx;
        const cp2y = p1.y - dx * m[i + 1]!;
        cmds.push(
            `C${cp1x.toFixed(1)},${cp1y.toFixed(1)} ${cp2x.toFixed(1)},${cp2y.toFixed(1)} ${p1.x.toFixed(1)},${p1.y.toFixed(1)}`,
        );
    }
    return cmds.join(" ");
}

/**
 * Builds both the stroke path and closed area path in a single Fritsch-Carlson pass.
 */
export function buildMonotonePaths(
    points: readonly Point2D[],
    baselineY: number,
): MonotoneChartPaths {
    if (points.length === 0) {
        return { linePath: "", areaPath: "" };
    }
    const first = points[0];
    const last = points[points.length - 1];
    if (!first || !last) {
        return { linePath: "", areaPath: "" };
    }
    const linePath = buildMonotonePath(points);
    if (points.length === 1) {
        const half = 8;
        const areaPath = `M${(first.x - half).toFixed(1)},${first.y.toFixed(1)} L${(first.x + half).toFixed(1)},${first.y.toFixed(1)} L${(first.x + half).toFixed(1)},${baselineY.toFixed(1)} L${(first.x - half).toFixed(1)},${baselineY.toFixed(1)} Z`;
        return { linePath, areaPath };
    }
    return {
        linePath,
        areaPath: `${linePath} L${last.x.toFixed(1)},${baselineY.toFixed(1)} L${first.x.toFixed(1)},${baselineY.toFixed(1)} Z`,
    };
}

/**
 * Closes a monotone spline path down to baselineY to form a smooth area fill.
 */
export function buildMonotoneAreaPath(points: readonly Point2D[], baselineY: number): string {
    return buildMonotonePaths(points, baselineY).areaPath;
}
