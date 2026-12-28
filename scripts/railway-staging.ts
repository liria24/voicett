#!/usr/bin/env bun

import { spawnSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";

export const STAGING_ENVIRONMENT = "staging";
export const DEV_SERVICE = "voicett";
export const BENCH_SERVICE = "voicett-bench";
export const DEFAULT_PROJECT = "voicett";
export const BENCH_RESULTS_DIR = ".bench-results";

export interface ExecResult {
    exitCode: number;
    stdout: string;
    stderr: string;
}

export interface CommandRunner {
    run(cmd: string[], opts?: { cwd?: string; inheritStdio?: boolean }): ExecResult;
}

export interface DeploymentRecord {
    id: string;
    status: string;
    createdAt?: string;
}

export interface ParsedCLI {
    group: "dev" | "bench" | "iac" | "help";
    action: string;
    project: string;
    environment: string;
    flags: Record<string, string | boolean>;
}

const ACTIVE_DEPLOYMENT_STATUSES = new Set([
    "SUCCESS",
    "DEPLOYING",
    "BUILDING",
    "QUEUED",
    "INITIALIZING",
    "WAITING",
    "SLEEPING",
]);

const TERMINAL_FAILED_STATUSES = new Set(["FAILED", "CRASHED", "REMOVED", "SKIPPED"]);

export function assertStagingEnvironment(env: string): void {
    const normalized = env.trim().toLowerCase();
    if (normalized !== STAGING_ENVIRONMENT) {
        throw new Error(
            `Refusing to target Railway environment "${env}". This helper strictly operates on "${STAGING_ENVIRONMENT}" to protect production.`,
        );
    }
}

export function parseCLI(argv: string[]): ParsedCLI {
    const flags: Record<string, string | boolean> = {};
    const positionals: string[] = [];

    for (let i = 0; i < argv.length; i++) {
        const arg = argv[i] ?? "";
        if (arg === "--") {
            continue;
        }
        if (arg.startsWith("--")) {
            const eqIdx = arg.indexOf("=");
            if (eqIdx >= 0) {
                const key = arg.slice(2, eqIdx);
                const val = arg.slice(eqIdx + 1);
                flags[key] = val;
            } else {
                const key = arg.slice(2);
                const next = argv[i + 1];
                if (next !== undefined && !next.startsWith("--")) {
                    flags[key] = next;
                    i++;
                } else {
                    flags[key] = true;
                }
            }
            continue;
        }
        positionals.push(arg);
    }

    const rawGroup = positionals[0] ?? "help";
    const action = positionals[1] ?? "";
    const project =
        typeof flags.project === "string" && flags.project.trim() !== ""
            ? flags.project.trim()
            : (process.env.RAILWAY_PROJECT?.trim() || DEFAULT_PROJECT);
    const environment =
        typeof flags.environment === "string" && flags.environment.trim() !== ""
            ? flags.environment.trim()
            : STAGING_ENVIRONMENT;

    if (rawGroup === "dev" || rawGroup === "bench" || rawGroup === "iac") {
        return { group: rawGroup, action, project, environment, flags };
    }
    return { group: "help", action: "", project, environment, flags };
}

export function buildRailwayScopedArgs(
    subcommand: string[],
    project: string,
    environment: string,
    service?: string,
): string[] {
    assertStagingEnvironment(environment);
    const args = ["railway", ...subcommand, "--project", project, "--environment", STAGING_ENVIRONMENT];
    if (service) {
        args.push("--service", service);
    }
    return args;
}

export function parseDeploymentList(stdout: string): DeploymentRecord[] {
    const trimmed = stdout.trim();
    if (!trimmed) {
        return [];
    }
    let parsed: unknown;
    try {
        parsed = JSON.parse(trimmed);
    } catch {
        return [];
    }

    const rawItems: unknown[] = Array.isArray(parsed)
        ? parsed
        : isRecord(parsed) && Array.isArray(parsed.deployments)
          ? parsed.deployments
          : [];

    const out: DeploymentRecord[] = [];
    for (const item of rawItems) {
        if (!isRecord(item)) {
            continue;
        }
        const id = typeof item.id === "string" ? item.id.trim() : "";
        const status = typeof item.status === "string" ? item.status.trim().toUpperCase() : "";
        const createdAt = typeof item.createdAt === "string" ? item.createdAt : undefined;
        if (id) {
            out.push({ id, status, createdAt });
        }
    }
    return out;
}

export function extractDeploymentIdFromUpOutput(stdout: string, stderr: string): string {
    const combined = `${stdout}\n${stderr}`;
    const trimmed = stdout.trim();
    if (trimmed.startsWith("{")) {
        try {
            const obj: unknown = JSON.parse(trimmed);
            if (isRecord(obj)) {
                const candidate = obj.deploymentId ?? obj.deployment_id ?? obj.id;
                if (typeof candidate === "string" && candidate.trim() !== "") {
                    return candidate.trim();
                }
            }
        } catch {
            // Fall through to regex extraction for non-JSON output.
        }
    }
    const urlMatch = combined.match(/\/deployments\/([0-9a-fA-F-]{8,})/);
    if (urlMatch?.[1]) {
        return urlMatch[1];
    }
    const idMatch = combined.match(/deployment[_\s-]*id["':=\s]+([0-9a-fA-F-]{8,})/i);
    return idMatch?.[1] ?? "";
}

export function extractLogMessages(rawOutput: string): string[] {
    const out: string[] = [];
    for (const line of rawOutput.split(/\r?\n/)) {
        const trimmed = line.trim();
        if (!trimmed) {
            continue;
        }
        if (trimmed.startsWith("{")) {
            try {
                const parsed: unknown = JSON.parse(trimmed);
                if (isRecord(parsed) && typeof parsed.message === "string") {
                    out.push(parsed.message);
                    continue;
                }
            } catch {
                // Keep raw line when not valid JSON.
            }
        }
        out.push(trimmed);
    }
    return out;
}

export function hasBenchDoneMarker(rawLogOutput: string): boolean {
    return extractLogMessages(rawLogOutput).some((msg) => msg.trim() === "BENCH_DONE");
}

function isRecord(v: unknown): v is Record<string, unknown> {
    return typeof v === "object" && v !== null && !Array.isArray(v);
}

class DefaultCommandRunner implements CommandRunner {
    run(cmd: string[], opts?: { cwd?: string; inheritStdio?: boolean }): ExecResult {
        const [bin, ...args] = cmd;
        if (!bin) {
            return { exitCode: 1, stdout: "", stderr: "empty command" };
        }
        const res = spawnSync(bin, args, {
            cwd: opts?.cwd,
            encoding: "utf8",
            stdio: opts?.inheritStdio ? "inherit" : "pipe",
        });
        return {
            exitCode: res.status ?? 1,
            stdout: typeof res.stdout === "string" ? res.stdout : "",
            stderr: typeof res.stderr === "string" ? res.stderr : res.error?.message ?? "",
        };
    }
}

function sleepMs(ms: number): void {
    Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, ms);
}

function sanitizeFilenameSegment(raw: string): string {
    const cleaned = raw.replace(/[^a-zA-Z0-9._-]+/g, "-").replace(/^-+|-+$/g, "");
    return cleaned || "run";
}

export function listActiveDeployments(
    runner: CommandRunner,
    project: string,
    service: string,
): DeploymentRecord[] {
    const cmd = buildRailwayScopedArgs(["deployment", "list", "--json"], project, STAGING_ENVIRONMENT, service);
    const res = runner.run(cmd);
    if (res.exitCode !== 0) {
        throw new Error(`Failed to list deployments for ${service}: ${res.stderr.trim() || res.stdout.trim()}`);
    }
    return parseDeploymentList(res.stdout).filter((d) => ACTIVE_DEPLOYMENT_STATUSES.has(d.status));
}

export function stopDeploymentById(runner: CommandRunner, deploymentId: string): boolean {
    const stopRes = runner.run([
        "railway",
        "api",
        "mutation deploymentStop($id: String!) { deploymentStop(id: $id) }",
        "--variables",
        JSON.stringify({ id: deploymentId }),
    ]);
    if (stopRes.exitCode === 0 && !stopRes.stderr.includes("errors")) {
        return true;
    }
    const rmRes = runner.run([
        "railway",
        "api",
        "mutation deploymentRemove($id: String!) { deploymentRemove(id: $id) }",
        "--variables",
        JSON.stringify({ id: deploymentId }),
    ]);
    return rmRes.exitCode === 0;
}

export function stopServiceDeployments(runner: CommandRunner, project: string, service: string): string[] {
    const active = listActiveDeployments(runner, project, service);
    const stopped: string[] = [];
    for (const dep of active) {
        if (stopDeploymentById(runner, dep.id)) {
            stopped.push(dep.id);
        }
    }
    return stopped;
}

function waitForDeploymentStatus(
    runner: CommandRunner,
    project: string,
    service: string,
    deploymentId: string,
    timeoutMs: number,
): DeploymentRecord {
    const deadline = Date.now() + timeoutMs;
    while (Date.now() < deadline) {
        const res = runner.run(
            buildRailwayScopedArgs(["deployment", "list", "--json"], project, STAGING_ENVIRONMENT, service),
        );
        if (res.exitCode === 0) {
            const list = parseDeploymentList(res.stdout);
            const match = deploymentId ? list.find((d) => d.id === deploymentId) : list[0];
            if (match) {
                if (match.status === "SUCCESS" || TERMINAL_FAILED_STATUSES.has(match.status)) {
                    return match;
                }
            }
        }
        sleepMs(3000);
    }
    throw new Error(`Timed out waiting for deployment ${deploymentId || "(latest)"} on ${service}`);
}

function fetchDeploymentLogs(
    runner: CommandRunner,
    project: string,
    service: string,
    deploymentId: string,
    lines = 1000,
): string {
    const args = ["logs", "--lines", String(lines), "--json"];
    if (deploymentId) {
        args.push("--deployment", deploymentId);
    }
    const res = runner.run(buildRailwayScopedArgs(args, project, STAGING_ENVIRONMENT, service));
    if (res.exitCode !== 0) {
        return "";
    }
    return res.stdout;
}

function waitForBenchCompletion(
    runner: CommandRunner,
    project: string,
    deploymentId: string,
    timeoutMs: number,
): string {
    const deadline = Date.now() + timeoutMs;
    while (Date.now() < deadline) {
        const logs = fetchDeploymentLogs(runner, project, BENCH_SERVICE, deploymentId, 2000);
        if (hasBenchDoneMarker(logs)) {
            return logs;
        }
        const listRes = runner.run(
            buildRailwayScopedArgs(["deployment", "list", "--json"], project, STAGING_ENVIRONMENT, BENCH_SERVICE),
        );
        if (listRes.exitCode === 0) {
            const list = parseDeploymentList(listRes.stdout);
            const match = deploymentId ? list.find((d) => d.id === deploymentId) : list[0];
            if (match && (match.status === "FAILED" || match.status === "CRASHED")) {
                const finalLogs = fetchDeploymentLogs(runner, project, BENCH_SERVICE, deploymentId, 2000);
                if (hasBenchDoneMarker(finalLogs)) {
                    return finalLogs;
                }
                throw new Error(
                    `voicett-bench deployment ${match.id} ended with status ${match.status}.\n${extractLogMessages(finalLogs).slice(-30).join("\n")}`,
                );
            }
        }
        sleepMs(4000);
    }
    throw new Error(`Timed out waiting for BENCH_DONE on staging/${BENCH_SERVICE} (${deploymentId})`);
}

function setBenchEnvOverrides(
    runner: CommandRunner,
    project: string,
    overrides: Record<string, string>,
): void {
    const pairs = Object.entries(overrides).map(([k, v]) => `${k}=${v}`);
    if (pairs.length === 0) {
        return;
    }
    const cmd = buildRailwayScopedArgs(
        ["variable", "set", ...pairs, "--skip-deploys"],
        project,
        STAGING_ENVIRONMENT,
        BENCH_SERVICE,
    );
    const res = runner.run(cmd);
    if (res.exitCode !== 0) {
        throw new Error(`Failed to set BENCH_* variables: ${res.stderr.trim() || res.stdout.trim()}`);
    }
}

interface BenchRunOptions {
    project: string;
    cwd: string;
    repoRoot: string;
    scenario?: string;
    duration?: string;
    mixedDuration?: string;
    label: string;
    outPath?: string;
    keepRunning: boolean;
    noDiff: boolean;
}

export function buildBenchEnvOverrides(opts: {
    label: string;
    scenario?: string;
    duration?: string;
    mixedDuration?: string;
}): Record<string, string> {
    return {
        BENCH_NDJSON: "true",
        BENCH_DATA_DIR: "/data/bench-tmp",
        BENCH_LABEL: opts.label,
        BENCH_SCENARIO: opts.scenario?.trim() || "all",
        BENCH_DURATION: opts.duration?.trim() || "default",
        BENCH_MIXED_DURATION: opts.mixedDuration?.trim() || "0s",
    };
}

function executeBenchRun(runner: CommandRunner, opts: BenchRunOptions): string {
    const resultsDir = join(opts.repoRoot, BENCH_RESULTS_DIR);
    mkdirSync(resultsDir, { recursive: true });
    const latestPath = join(resultsDir, "latest.json");
    const prevReportPath = !opts.noDiff && existsSync(latestPath) ? latestPath : "";
    let prevSnapshot = "";
    if (prevReportPath) {
        prevSnapshot = join(tmpdir(), `voicett-bench-prev-${Date.now()}.json`);
        writeFileSync(prevSnapshot, readFileSync(prevReportPath));
    }

    setBenchEnvOverrides(runner, opts.project, buildBenchEnvOverrides(opts));

    let deploymentId = "";
    let stopped = false;
    const cleanupStop = (): void => {
        if (stopped || opts.keepRunning) {
            return;
        }
        stopped = true;
        try {
            if (deploymentId) {
                stopDeploymentById(runner, deploymentId);
            } else {
                stopServiceDeployments(runner, opts.project, BENCH_SERVICE);
            }
        } catch {
            // Best-effort stop; Serverless sleep + restartPolicy NEVER remain as secondary backstop.
        }
    };

    const onSignal = (): void => {
        console.error("\nInterrupted; stopping staging/voicett-bench deployment...");
        cleanupStop();
        process.exit(130);
    };
    process.on("SIGINT", onSignal);
    process.on("SIGTERM", onSignal);

    try {
        console.log(`Deploying ${opts.cwd} to staging/${BENCH_SERVICE} (label=${opts.label})...`);
        const upRes = runner.run(
            buildRailwayScopedArgs(
                ["up", "--detach", "--json", "-m", `voicett-bench (${opts.label})`],
                opts.project,
                STAGING_ENVIRONMENT,
                BENCH_SERVICE,
            ),
            { cwd: opts.cwd },
        );
        if (upRes.exitCode !== 0) {
            throw new Error(`railway up failed: ${upRes.stderr.trim() || upRes.stdout.trim()}`);
        }
        deploymentId = extractDeploymentIdFromUpOutput(upRes.stdout, upRes.stderr);
        if (!deploymentId) {
            const latest = parseDeploymentList(
                runner.run(
                    buildRailwayScopedArgs(
                        ["deployment", "list", "--json"],
                        opts.project,
                        STAGING_ENVIRONMENT,
                        BENCH_SERVICE,
                    ),
                ).stdout,
            )[0];
            deploymentId = latest?.id ?? "";
        }
        console.log(`Tracking staging/${BENCH_SERVICE} deployment ${deploymentId || "(latest)"}...`);

        const rawLogs = waitForBenchCompletion(runner, opts.project, deploymentId, 20 * 60 * 1000);
        const rawLogFile = join(tmpdir(), `voicett-bench-raw-${Date.now()}.log`);
        writeFileSync(rawLogFile, rawLogs, "utf8");

        const ts = new Date().toISOString().replace(/[:.]/g, "-");
        const outPath =
            opts.outPath ?? join(resultsDir, `${ts}-${sanitizeFilenameSegment(opts.label)}.json`);

        const assembleRes = runner.run(
            [
                "go",
                "run",
                "./cmd/voicett-bench",
                "assemble",
                "--input",
                rawLogFile,
                "--out",
                outPath,
                "--label",
                opts.label,
            ],
            { cwd: opts.repoRoot },
        );
        rmSync(rawLogFile, { force: true });
        if (assembleRes.exitCode !== 0) {
            throw new Error(
                `voicett-bench assemble failed: ${assembleRes.stderr.trim() || assembleRes.stdout.trim()}`,
            );
        }

        writeFileSync(latestPath, readFileSync(outPath));
        console.log(`Saved benchmark report: ${outPath}`);

        const costLines = extractLogMessages(rawLogs).filter((l) => l.startsWith("run-cost:"));
        for (const line of costLines) {
            console.log(line);
        }

        if (prevSnapshot) {
            console.log("\nDiff against previous local run:");
            runner.run(
                ["go", "run", "./cmd/voicett-bench", "compare", "--base", prevSnapshot, "--head", outPath],
                { cwd: opts.repoRoot, inheritStdio: true },
            );
        }
        return outPath;
    } finally {
        process.off("SIGINT", onSignal);
        process.off("SIGTERM", onSignal);
        if (prevSnapshot) {
            rmSync(prevSnapshot, { force: true });
        }
        cleanupStop();
    }
}

function runBenchCompare(runner: CommandRunner, parsed: ParsedCLI, repoRoot: string): void {
    const baseRef = typeof parsed.flags.base === "string" && parsed.flags.base ? parsed.flags.base : "main";
    const scenario = typeof parsed.flags.scenario === "string" ? parsed.flags.scenario : undefined;
    const duration = typeof parsed.flags.duration === "string" ? parsed.flags.duration : undefined;
    const mixedDuration =
        typeof parsed.flags["mixed-duration"] === "string" ? parsed.flags["mixed-duration"] : undefined;

    const revRes = runner.run(["git", "rev-parse", "--verify", baseRef], { cwd: repoRoot });
    if (revRes.exitCode !== 0) {
        throw new Error(`Cannot resolve git ref "${baseRef}": ${revRes.stderr.trim()}`);
    }
    const baseSha = revRes.stdout.trim().slice(0, 8);
    const wtDir = mkdtempSync(join(tmpdir(), "voicett-bench-base-"));
    try {
        const wtAdd = runner.run(["git", "worktree", "add", "--detach", wtDir, baseRef], { cwd: repoRoot });
        if (wtAdd.exitCode !== 0) {
            throw new Error(`git worktree add failed: ${wtAdd.stderr.trim()}`);
        }
        const baseOut = executeBenchRun(runner, {
            project: parsed.project,
            cwd: wtDir,
            repoRoot,
            scenario,
            duration,
            mixedDuration,
            label: `${baseRef}@${baseSha}`,
            keepRunning: false,
            noDiff: true,
        });

        const headBranchRes = runner.run(["git", "rev-parse", "--abbrev-ref", "HEAD"], { cwd: repoRoot });
        const headLabel =
            typeof parsed.flags.label === "string" && parsed.flags.label
                ? parsed.flags.label
                : headBranchRes.stdout.trim() || "worktree";

        const headOut = executeBenchRun(runner, {
            project: parsed.project,
            cwd: repoRoot,
            repoRoot,
            scenario,
            duration,
            mixedDuration,
            label: headLabel,
            keepRunning: false,
            noDiff: true,
        });

        console.log("");
        const cmpRes = runner.run(
            ["go", "run", "./cmd/voicett-bench", "compare", "--base", baseOut, "--head", headOut],
            { cwd: repoRoot, inheritStdio: true },
        );
        if (cmpRes.exitCode !== 0) {
            throw new Error(`voicett-bench compare failed (exit ${cmpRes.exitCode})`);
        }
    } finally {
        runner.run(["git", "worktree", "remove", "--force", wtDir], { cwd: repoRoot });
        rmSync(wtDir, { recursive: true, force: true });
        try {
            stopServiceDeployments(runner, parsed.project, BENCH_SERVICE);
        } catch {
            // Secondary cleanup guard.
        }
    }
}

function printHelp(): void {
    console.log(`Usage: bun run scripts/railway-staging.ts <group> <action> [options]

Always targets Railway environment "${STAGING_ENVIRONMENT}" (production is blocked).

Dev Bot (staging/${DEV_SERVICE}):
  dev up | deploy              Deploy current working tree (run twice in VC to test Session Handoff)
  dev stop                     Stop active staging/${DEV_SERVICE} deployment(s) ($0 compute)
  dev status                   Show active deployments for staging/${DEV_SERVICE} and staging/${BENCH_SERVICE}
  dev logs [--lines 200]       Show recent logs for staging/${DEV_SERVICE}

Benchmark Runner (staging/${BENCH_SERVICE}):
  bench run [--scenario all] [--duration 10s] [--mixed-duration 30s] [--label name] [--out path] [--keep-running] [--no-diff]
  bench compare [--base main] [--scenario all] [--duration 10s] [--mixed-duration 30s]
  bench stop                   Stop active staging/${BENCH_SERVICE} deployment(s)

Railway IaC (staging only):
  iac plan                     Run railway config plan for staging
  iac apply                    Run railway config apply for staging
`);
}

export function main(argv: string[], runner: CommandRunner = new DefaultCommandRunner()): void {
    const parsed = parseCLI(argv);
    if (parsed.group === "help") {
        printHelp();
        return;
    }
    assertStagingEnvironment(parsed.environment);
    const repoRoot = resolve(process.cwd());

    if (parsed.group === "dev") {
        switch (parsed.action) {
            case "up":
            case "deploy": {
                console.log(`Deploying working tree to staging/${DEV_SERVICE}...`);
                const upRes = runner.run(
                    buildRailwayScopedArgs(
                        ["up", "--detach", "--json", "-m", "staging dev deploy"],
                        parsed.project,
                        STAGING_ENVIRONMENT,
                        DEV_SERVICE,
                    ),
                    { cwd: repoRoot },
                );
                if (upRes.exitCode !== 0) {
                    throw new Error(`railway up failed: ${upRes.stderr.trim() || upRes.stdout.trim()}`);
                }
                const depId = extractDeploymentIdFromUpOutput(upRes.stdout, upRes.stderr);
                const finalDep = waitForDeploymentStatus(runner, parsed.project, DEV_SERVICE, depId, 10 * 60 * 1000);
                if (finalDep.status !== "SUCCESS") {
                    throw new Error(`staging/${DEV_SERVICE} deployment ${finalDep.id} ended in ${finalDep.status}`);
                }
                console.log(
                    `staging/${DEV_SERVICE} is live (deployment ${finalDep.id}). Auto-stops after DEV_IDLE_SHUTDOWN=30m / DEV_MAX_UPTIME=2h, or run "bun run staging:stop".`,
                );
                return;
            }
            case "stop": {
                const stopped = stopServiceDeployments(runner, parsed.project, DEV_SERVICE);
                console.log(
                    stopped.length > 0
                        ? `Stopped staging/${DEV_SERVICE} deployments: ${stopped.join(", ")}`
                        : `No active deployments running on staging/${DEV_SERVICE}.`,
                );
                return;
            }
            case "status": {
                for (const svc of [DEV_SERVICE, BENCH_SERVICE]) {
                    const res = runner.run(
                        buildRailwayScopedArgs(["deployment", "list", "--json"], parsed.project, STAGING_ENVIRONMENT, svc),
                    );
                    const latest = res.exitCode === 0 ? parseDeploymentList(res.stdout)[0] : undefined;
                    console.log(
                        `staging/${svc}: ${latest ? `${latest.status} (${latest.id})` : "no deployments"}`,
                    );
                }
                return;
            }
            case "logs": {
                const lines = typeof parsed.flags.lines === "string" ? parsed.flags.lines : "200";
                const res = runner.run(
                    buildRailwayScopedArgs(["logs", "--lines", lines], parsed.project, STAGING_ENVIRONMENT, DEV_SERVICE),
                    { inheritStdio: true },
                );
                if (res.exitCode !== 0) {
                    process.exit(res.exitCode);
                }
                return;
            }
            default:
                throw new Error(`Unknown dev action "${parsed.action}". Expected: up, deploy, stop, status, logs`);
        }
    }

    if (parsed.group === "bench") {
        switch (parsed.action) {
            case "run": {
                const branchRes = runner.run(["git", "rev-parse", "--abbrev-ref", "HEAD"], { cwd: repoRoot });
                const defaultLabel = branchRes.stdout.trim() || "worktree";
                executeBenchRun(runner, {
                    project: parsed.project,
                    cwd: repoRoot,
                    repoRoot,
                    scenario: typeof parsed.flags.scenario === "string" ? parsed.flags.scenario : undefined,
                    duration: typeof parsed.flags.duration === "string" ? parsed.flags.duration : undefined,
                    mixedDuration:
                        typeof parsed.flags["mixed-duration"] === "string"
                            ? parsed.flags["mixed-duration"]
                            : undefined,
                    label: typeof parsed.flags.label === "string" && parsed.flags.label ? parsed.flags.label : defaultLabel,
                    outPath: typeof parsed.flags.out === "string" ? parsed.flags.out : undefined,
                    keepRunning: parsed.flags["keep-running"] === true,
                    noDiff: parsed.flags["no-diff"] === true,
                });
                return;
            }
            case "compare": {
                runBenchCompare(runner, parsed, repoRoot);
                return;
            }
            case "stop": {
                const stopped = stopServiceDeployments(runner, parsed.project, BENCH_SERVICE);
                console.log(
                    stopped.length > 0
                        ? `Stopped staging/${BENCH_SERVICE} deployments: ${stopped.join(", ")}`
                        : `No active deployments running on staging/${BENCH_SERVICE}.`,
                );
                return;
            }
            default:
                throw new Error(`Unknown bench action "${parsed.action}". Expected: run, compare, stop`);
        }
    }

    if (parsed.group === "iac") {
        if (parsed.action !== "plan" && parsed.action !== "apply") {
            throw new Error(`Unknown iac action "${parsed.action}". Expected: plan, apply`);
        }
        const res = runner.run(
            buildRailwayScopedArgs(["config", parsed.action], parsed.project, STAGING_ENVIRONMENT),
            { cwd: repoRoot, inheritStdio: true },
        );
        if (res.exitCode !== 0) {
            process.exit(res.exitCode);
        }
    }
}

if (import.meta.main) {
    try {
        main(process.argv.slice(2));
    } catch (err: unknown) {
        console.error(err instanceof Error ? err.message : String(err));
        process.exit(1);
    }
}
