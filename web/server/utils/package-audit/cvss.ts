import type { SecuritySeverity } from "../../../shared/types/source-control";
import { isRecord } from "../env";

function roundupCvss3(input: number): number {
    const intInput = Math.round(input * 100_000);
    if (intInput % 10_000 === 0) {
        return intInput / 100_000;
    }
    return (Math.floor(intInput / 10_000) + 1) / 10;
}

function computeCvss3BaseScore(metrics: Map<string, string>): number | null {
    const avMap: Record<string, number> = { N: 0.85, A: 0.62, L: 0.55, P: 0.2 };
    const acMap: Record<string, number> = { L: 0.77, H: 0.44 };
    const uiMap: Record<string, number> = { N: 0.85, R: 0.62 };
    const ciaMap: Record<string, number> = { N: 0, L: 0.22, H: 0.56 };

    const scope = metrics.get("S");
    if (scope !== "U" && scope !== "C") {
        return null;
    }
    const prMap: Record<string, number> =
        scope === "C" ? { N: 0.85, L: 0.68, H: 0.5 } : { N: 0.85, L: 0.62, H: 0.27 };

    const av = avMap[metrics.get("AV") ?? ""];
    const ac = acMap[metrics.get("AC") ?? ""];
    const pr = prMap[metrics.get("PR") ?? ""];
    const ui = uiMap[metrics.get("UI") ?? ""];
    const c = ciaMap[metrics.get("C") ?? ""];
    const i = ciaMap[metrics.get("I") ?? ""];
    const a = ciaMap[metrics.get("A") ?? ""];

    if (
        av === undefined ||
        ac === undefined ||
        pr === undefined ||
        ui === undefined ||
        c === undefined ||
        i === undefined ||
        a === undefined
    ) {
        return null;
    }

    const iss = 1 - (1 - c) * (1 - i) * (1 - a);
    const impact =
        scope === "U"
            ? 6.42 * iss
            : 7.52 * (iss - 0.029) - 3.25 * Math.pow(iss - 0.02, 15);
    if (impact <= 0) {
        return 0;
    }

    const exploitability = 8.22 * av * ac * pr * ui;
    const raw =
        scope === "U"
            ? Math.min(impact + exploitability, 10)
            : Math.min(1.08 * (impact + exploitability), 10);
    return roundupCvss3(raw);
}

function computeCvss4ApproxBaseScore(metrics: Map<string, string>): number | null {
    const avMap: Record<string, number> = { N: 0.85, A: 0.62, L: 0.55, P: 0.2 };
    const acMap: Record<string, number> = { L: 0.77, H: 0.44 };
    const atMap: Record<string, number> = { N: 1.0, P: 0.72 };
    const prMap: Record<string, number> = { N: 0.85, L: 0.62, H: 0.27 };
    const uiMap: Record<string, number> = { N: 0.85, P: 0.72, A: 0.62 };
    const ciaMap: Record<string, number> = { N: 0, L: 0.22, H: 0.56 };

    const av = avMap[metrics.get("AV") ?? ""];
    const ac = acMap[metrics.get("AC") ?? ""];
    const at = atMap[metrics.get("AT") ?? ""];
    const pr = prMap[metrics.get("PR") ?? ""];
    const ui = uiMap[metrics.get("UI") ?? ""];
    const vc = ciaMap[metrics.get("VC") ?? ""];
    const vi = ciaMap[metrics.get("VI") ?? ""];
    const va = ciaMap[metrics.get("VA") ?? ""];
    const sc = ciaMap[metrics.get("SC") ?? ""];
    const si = ciaMap[metrics.get("SI") ?? ""];
    const sa = ciaMap[metrics.get("SA") ?? ""];

    if (
        av === undefined ||
        ac === undefined ||
        at === undefined ||
        pr === undefined ||
        ui === undefined ||
        vc === undefined ||
        vi === undefined ||
        va === undefined ||
        sc === undefined ||
        si === undefined ||
        sa === undefined
    ) {
        return null;
    }

    const vIss = 1 - (1 - vc) * (1 - vi) * (1 - va);
    const sIss = 1 - (1 - sc) * (1 - si) * (1 - sa);
    if (vIss <= 0 && sIss <= 0) {
        return 0;
    }

    const hasSubsequent = sIss > 0;
    const effectiveIss = Math.max(vIss, sIss);
    const impact = hasSubsequent
        ? 7.52 * (effectiveIss - 0.029) - 3.25 * Math.pow(effectiveIss - 0.02, 15)
        : 6.42 * effectiveIss;
    if (impact <= 0) {
        return 0;
    }

    const exploitability = 8.22 * av * ac * at * pr * ui;
    const raw = hasSubsequent
        ? Math.min(1.08 * (impact + exploitability), 10)
        : Math.min(impact + exploitability, 10);
    return roundupCvss3(raw);
}

function computeCvss2BaseScore(metrics: Map<string, string>): number | null {
    const avMap: Record<string, number> = { L: 0.395, A: 0.646, N: 1.0 };
    const acMap: Record<string, number> = { H: 0.35, M: 0.61, L: 0.71 };
    const auMap: Record<string, number> = { M: 0.45, S: 0.56, N: 0.704 };
    const ciaMap: Record<string, number> = { N: 0, P: 0.275, C: 0.66 };

    const av = avMap[metrics.get("AV") ?? ""];
    const ac = acMap[metrics.get("AC") ?? ""];
    const au = auMap[metrics.get("Au") ?? metrics.get("AU") ?? ""];
    const c = ciaMap[metrics.get("C") ?? ""];
    const i = ciaMap[metrics.get("I") ?? ""];
    const a = ciaMap[metrics.get("A") ?? ""];

    if (
        av === undefined ||
        ac === undefined ||
        au === undefined ||
        c === undefined ||
        i === undefined ||
        a === undefined
    ) {
        return null;
    }

    const impact = 10.41 * (1 - (1 - c) * (1 - i) * (1 - a));
    if (impact <= 0) {
        return 0;
    }
    const exploitability = 20 * av * ac * au;
    const raw = (0.6 * impact + 0.4 * exploitability - 1.5) * 1.176;
    return Math.round(Math.max(0, Math.min(10, raw)) * 10) / 10;
}

/**
 * Evaluates a CVSS v3.0 / v3.1 vector, CVSS v4.0 vector (approximate base score),
 * CVSS v2.0 vector, or plain numeric score string into a 0.0-10.0 base score.
 */
export function computeCvssBaseScore(scoreOrVector: string): number | null {
    const trimmed = scoreOrVector.trim();
    if (!trimmed) {
        return null;
    }

    if (/^\d+(?:\.\d+)?$/.test(trimmed)) {
        const numeric = Number.parseFloat(trimmed);
        if (Number.isFinite(numeric) && numeric >= 0 && numeric <= 10) {
            return Math.round(numeric * 10) / 10;
        }
        return null;
    }

    const parts = trimmed.split("/");
    const metrics = new Map<string, string>();
    let versionPrefix = "";
    for (let idx = 0; idx < parts.length; idx++) {
        const part = parts[idx]!;
        const colon = part.indexOf(":");
        if (colon <= 0) {
            continue;
        }
        const key = part.slice(0, colon).trim();
        const val = part.slice(colon + 1).trim();
        if (idx === 0 && key.toUpperCase() === "CVSS") {
            versionPrefix = val;
            continue;
        }
        metrics.set(key.toUpperCase(), val.toUpperCase());
    }

    if (versionPrefix === "3.1" || versionPrefix === "3.0") {
        return computeCvss3BaseScore(metrics);
    }
    if (versionPrefix === "4.0") {
        return computeCvss4ApproxBaseScore(metrics);
    }
    if (versionPrefix === "2.0" || (!versionPrefix && metrics.has("AU"))) {
        return computeCvss2BaseScore(metrics);
    }
    return null;
}

function severityFromCvssScore(score: number): SecuritySeverity {
    if (score >= 9.0) {
        return "critical";
    }
    if (score >= 7.0) {
        return "high";
    }
    if (score >= 4.0) {
        return "medium";
    }
    return "low";
}

export function mapOsvSeverity(vuln: Record<string, unknown>): SecuritySeverity {
    if (isRecord(vuln.database_specific) && typeof vuln.database_specific.severity === "string") {
        const raw = vuln.database_specific.severity.trim().toLowerCase();
        if (raw === "critical") {
            return "critical";
        }
        if (raw === "high") {
            return "high";
        }
        if (raw === "moderate" || raw === "medium") {
            return "medium";
        }
        if (raw === "low") {
            return "low";
        }
    }
    if (Array.isArray(vuln.severity)) {
        let highestScore: number | null = null;
        for (const entry of vuln.severity) {
            if (isRecord(entry) && typeof entry.score === "string") {
                const score = computeCvssBaseScore(entry.score);
                if (score !== null && (highestScore === null || score > highestScore)) {
                    highestScore = score;
                }
            }
        }
        if (highestScore !== null) {
            return severityFromCvssScore(highestScore);
        }
    }
    return "medium";
}
