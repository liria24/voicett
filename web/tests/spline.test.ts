import { describe, expect, test } from "bun:test";
import { buildMonotoneAreaPath, buildMonotonePath, buildMonotonePaths } from "../shared/utils/spline";

describe("Monotone cubic spline path builder", () => {
    test("handles 0, 1, and 2 points cleanly", () => {
        expect(buildMonotonePath([])).toBe("");
        expect(buildMonotonePath([{ x: 10, y: 20 }])).toBe("M10.0,20.0");
        expect(
            buildMonotonePath([
                { x: 10, y: 20 },
                { x: 50, y: 40 },
            ]),
        ).toBe("M10.0,20.0 L50.0,40.0");

        // Single-point datasets still produce a visible closed area strip.
        const single = buildMonotonePaths([{ x: 10, y: 20 }], 172);
        expect(single.linePath).toBe("M10.0,20.0");
        expect(single.areaPath).toBe("M2.0,20.0 L18.0,20.0 L18.0,172.0 L2.0,172.0 Z");
    });

    test("generates cubic Bezier curves without overshooting baseline on zero plateaus", () => {
        const baselineY = 172;
        const points = [
            { x: 42, y: baselineY },
            { x: 142, y: baselineY },
            { x: 242, y: 40 },
            { x: 342, y: baselineY },
            { x: 442, y: baselineY },
        ];
        const d = buildMonotonePath(points);
        expect(d.startsWith("M42.0,172.0 C")).toBe(true);

        // Extract every Y coordinate from M/C tokens and assert none overshoot below baseline or above peak.
        const coords = [...d.matchAll(/(\d+(?:\.\d+)?),(\d+(?:\.\d+)?)/g)].map((m) => Number(m[2]));
        expect(coords.length).toBeGreaterThan(5);
        for (const y of coords) {
            expect(y).toBeGreaterThanOrEqual(40);
            expect(y).toBeLessThanOrEqual(baselineY);
        }
    });

    test("closes monotone area path down to baselineY", () => {
        const area = buildMonotoneAreaPath(
            [
                { x: 42, y: 120 },
                { x: 142, y: 80 },
                { x: 242, y: 100 },
            ],
            172,
        );
        expect(area.endsWith("L242.0,172.0 L42.0,172.0 Z")).toBe(true);
    });
});
