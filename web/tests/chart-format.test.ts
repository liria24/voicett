import { describe, expect, test } from "vitest";

import {
    areaTopOpacity,
    computeNiceMax,
    computeXTickValues,
    computeYAxisTicks,
    formatPointValue,
    formatYAxisTick,
} from "../shared/utils/chart-format";

describe("chart-format helpers (WR-M06)", () => {
    test("computeNiceMax picks clean axis upper bounds", () => {
        expect(computeNiceMax([{ values: [] }])).toBe(1);
        expect(computeNiceMax([{ values: [0, null, undefined, Number.NaN] }])).toBe(1);
        expect(computeNiceMax([{ values: [12, null, 34, 88] }])).toBe(100);
        expect(computeNiceMax([{ values: [0.12, 0.45] }])).toBeCloseTo(0.8, 6);
        expect(computeNiceMax([{ values: [180] }, { values: [350] }])).toBe(400);
    });

    test("computeYAxisTicks returns 5 evenly spaced ticks", () => {
        expect(computeYAxisTicks(100)).toEqual([0, 25, 50, 75, 100]);
    });

    test("computeXTickValues handles empty, small, and large label sets", () => {
        expect(computeXTickValues(0)).toEqual([]);
        expect(computeXTickValues(1)).toEqual([0]);
        expect(computeXTickValues(4)).toEqual([0, 1, 2, 3]);
        expect(computeXTickValues(24)).toEqual([0, 6, 12, 18, 23]);
        expect(computeXTickValues(56, 3)).toEqual([0, 28, 55]);
        expect(computeXTickValues(24, 3)).toEqual([0, 12, 23]);
    });

    test("formatYAxisTick scales precision, prefix, and compact K/M labels", () => {
        expect(formatYAxisTick(0, 100)).toBe("0");
        expect(formatYAxisTick(Number.NaN, 100)).toBe("0");
        expect(formatYAxisTick(42.4, 100)).toBe("42");
        expect(formatYAxisTick(2.5, 4)).toBe("2.5");
        expect(formatYAxisTick(0.125, 0.5)).toBe("0.13");
        expect(formatYAxisTick(0.0125, 0.04)).toBe("0.013");
        expect(formatYAxisTick(0.0012, 0.004)).toBe("0.0012");
        expect(formatYAxisTick(0, 5, { prefix: "$" })).toBe("$0");
        expect(formatYAxisTick(2.5, 5, { prefix: "$" })).toBe("$2.5");
        expect(formatYAxisTick(1500, 2000, { compact: true })).toBe("1.5K");
        expect(formatYAxisTick(2000, 4000, { compact: true })).toBe("2K");
    });

    test("formatPointValue formats integers, decimals, optional units, and currency prefixes", () => {
        expect(formatPointValue(Number.NaN, "ms")).toBe("0");
        expect(formatPointValue(120, "ms")).toBe("120 ms");
        expect(formatPointValue(1250, "reqs")).toBe("1,250 reqs");
        expect(formatPointValue(12.34, "MB")).toBe("12.3 MB");
        expect(formatPointValue(0.456, "GB")).toBe("0.46 GB");
        expect(formatPointValue(0.0123, "vCPU")).toBe("0.012 vCPU");
        expect(formatPointValue(0.0012, "vCPU")).toBe("0.0012 vCPU");
        expect(formatPointValue(2.42, "/mo", "$")).toBe("$2.42/mo");
        expect(formatPointValue(0.0042, "/mo", "$")).toBe("$0.0042/mo");
        expect(formatPointValue(7)).toBe("7");
    });

    test("areaTopOpacity differentiates single, primary, secondary, and dashed series", () => {
        expect(areaTopOpacity(1, 0, false)).toBe(0.18);
        expect(areaTopOpacity(2, 0, true)).toBe(0.06);
        expect(areaTopOpacity(2, 0, false)).toBe(0.14);
        expect(areaTopOpacity(2, 1, false)).toBe(0.08);
    });
});
