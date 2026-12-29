import { describe, expect, test } from "bun:test";
import {
    assertStagingEnvironment,
    BENCH_SERVICE,
    buildBenchEnvOverrides,
    buildRailwayScopedArgs,
    type CommandRunner,
    DEV_SERVICE,
    type ExecResult,
    extractDeploymentIdFromUpOutput,
    extractLogMessages,
    hasBenchDoneMarker,
    main,
    parseCLI,
    parseDeploymentList,
    stopDeploymentById,
    stopServiceDeployments,
} from "./railway-staging.ts";

class MockRunner implements CommandRunner {
    calls: string[][] = [];
    private responder: (cmd: string[]) => ExecResult;

    constructor(responder: (cmd: string[]) => ExecResult) {
        this.responder = responder;
    }

    run(cmd: string[]): ExecResult {
        this.calls.push(cmd);
        return this.responder(cmd);
    }
}

describe("railway-staging CLI guards and parsers", () => {
    test("refuses non-staging environments to protect production", () => {
        expect(() => assertStagingEnvironment("staging")).not.toThrow();
        expect(() => assertStagingEnvironment("production")).toThrow(/staging/);
        expect(() => assertStagingEnvironment("prod")).toThrow(/staging/);
        expect(() => buildRailwayScopedArgs(["up"], "voicett", "production", DEV_SERVICE)).toThrow(/staging/);
    });

    test("builds explicit project/environment/service railway CLI arguments", () => {
        expect(buildRailwayScopedArgs(["up", "--detach"], "voicett", "staging", BENCH_SERVICE)).toEqual([
            "railway",
            "up",
            "--detach",
            "--project",
            "voicett",
            "--environment",
            "staging",
            "--service",
            "voicett-bench",
        ]);
    });

    test("parses CLI flags and defaults to staging", () => {
        const parsed = parseCLI([
            "bench",
            "compare",
            "--base",
            "main",
            "--scenario=tts,playback",
            "--duration",
            "15s",
        ]);
        expect(parsed.group).toBe("bench");
        expect(parsed.action).toBe("compare");
        expect(parsed.environment).toBe("staging");
        expect(parsed.flags.base).toBe("main");
        expect(parsed.flags.scenario).toBe("tts,playback");
        expect(parsed.flags.duration).toBe("15s");
    });

    test("parses deployment lists and extracts deployment IDs", () => {
        const list = parseDeploymentList(
            JSON.stringify([
                { id: "dep-1", status: "success" },
                { id: "dep-2", status: "REMOVED" },
            ]),
        );
        expect(list).toEqual([
            { id: "dep-1", status: "SUCCESS", createdAt: undefined },
            { id: "dep-2", status: "REMOVED", createdAt: undefined },
        ]);

        expect(extractDeploymentIdFromUpOutput('{"deploymentId":"abc-12345678"}', "")).toBe("abc-12345678");
        expect(
            extractDeploymentIdFromUpOutput(
                "Build logs: https://railway.com/project/p1/service/s1/deployments/deadbeef-1234",
                "",
            ),
        ).toBe("deadbeef-1234");
    });

    test("detects BENCH_DONE marker across plain and Railway JSON log envelopes", () => {
        const raw = [
            '{"message":"BENCH_SCENARIO_JSON:{\\"name\\":\\"idle\\"}"}',
            '{"message":"BENCH_DONE"}',
        ].join("\n");
        expect(extractLogMessages(raw)).toHaveLength(2);
        expect(hasBenchDoneMarker(raw)).toBe(true);
        expect(hasBenchDoneMarker('{"message":"still running"}')).toBe(false);
    });

    test("stopServiceDeployments stops only active deployments and falls back to deploymentRemove", () => {
        const runner = new MockRunner((cmd) => {
            if (cmd[1] === "deployment" && cmd[2] === "list") {
                return {
                    exitCode: 0,
                    stdout: JSON.stringify([
                        { id: "dep-active", status: "SUCCESS" },
                        { id: "dep-old", status: "REMOVED" },
                    ]),
                    stderr: "",
                };
            }
            if (cmd[1] === "api" && cmd[2]?.includes("deploymentStop")) {
                return { exitCode: 1, stdout: "", stderr: "not supported" };
            }
            if (cmd[1] === "api" && cmd[2]?.includes("deploymentRemove")) {
                return { exitCode: 0, stdout: '{"data":{"deploymentRemove":true}}', stderr: "" };
            }
            return { exitCode: 0, stdout: "", stderr: "" };
        });

        const stopped = stopServiceDeployments(runner, "voicett", DEV_SERVICE);
        expect(stopped).toEqual(["dep-active"]);
        expect(runner.calls.some((c) => c[2]?.includes("deploymentRemove"))).toBe(true);
    });

    test("stopDeploymentById detects GraphQL errors in JSON stdout on both stop and remove", () => {
        const fallbackRunner = new MockRunner((cmd) => {
            if (cmd[1] === "api" && cmd[2]?.includes("deploymentStop")) {
                return {
                    exitCode: 0,
                    stdout: JSON.stringify({ data: null, errors: [{ message: "cannot stop" }] }),
                    stderr: "",
                };
            }
            if (cmd[1] === "api" && cmd[2]?.includes("deploymentRemove")) {
                return { exitCode: 0, stdout: JSON.stringify({ data: { deploymentRemove: true } }), stderr: "" };
            }
            return { exitCode: 0, stdout: "", stderr: "" };
        });
        expect(stopDeploymentById(fallbackRunner, "dep-gql")).toBe(true);
        expect(fallbackRunner.calls).toHaveLength(2);

        const bothFailRunner = new MockRunner(() => ({
            exitCode: 0,
            stdout: JSON.stringify({ data: null, errors: [{ message: "forbidden" }] }),
            stderr: "",
        }));
        expect(stopDeploymentById(bothFailRunner, "dep-fail")).toBe(false);
        expect(bothFailRunner.calls).toHaveLength(2);

        const falseResultRunner = new MockRunner((cmd) => {
            if (cmd[1] === "api" && cmd[2]?.includes("deploymentStop")) {
                return { exitCode: 0, stdout: JSON.stringify({ data: { deploymentStop: false } }), stderr: "" };
            }
            return { exitCode: 0, stdout: JSON.stringify({ data: { deploymentRemove: false } }), stderr: "" };
        });
        expect(stopDeploymentById(falseResultRunner, "dep-false")).toBe(false);
        expect(falseResultRunner.calls).toHaveLength(2);
    });

    test("main blocks --environment production before executing any railway command", () => {
        const runner = new MockRunner(() => ({ exitCode: 0, stdout: "", stderr: "" }));
        expect(() => main(["dev", "stop", "--environment", "production"], runner)).toThrow(/staging/);
        expect(runner.calls).toHaveLength(0);
    });

    test("buildBenchEnvOverrides always resets transient BENCH_* keys to defaults", () => {
        expect(buildBenchEnvOverrides({ label: "main" })).toEqual({
            BENCH_NDJSON: "true",
            BENCH_DATA_DIR: "/data/bench-tmp",
            BENCH_LABEL: "main",
            BENCH_SCENARIO: "all",
            BENCH_DURATION: "default",
            BENCH_MIXED_DURATION: "0s",
        });
        expect(
            buildBenchEnvOverrides({
                label: "feat",
                scenario: "tts,playback",
                duration: "15s",
                mixedDuration: "45s",
            }),
        ).toEqual({
            BENCH_NDJSON: "true",
            BENCH_DATA_DIR: "/data/bench-tmp",
            BENCH_LABEL: "feat",
            BENCH_SCENARIO: "tts,playback",
            BENCH_DURATION: "15s",
            BENCH_MIXED_DURATION: "45s",
        });
    });
});
