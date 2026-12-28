import type { SecuritySeverity } from "../../../shared/types/source-control";
import { isRecord } from "../env";

const CVSS3_AV: Readonly<Record<string, number>> = { N: 0.85, A: 0.62, L: 0.55, P: 0.2 };
const CVSS3_AC: Readonly<Record<string, number>> = { L: 0.77, H: 0.44 };
const CVSS3_PR_UNCHANGED: Readonly<Record<string, number>> = { N: 0.85, L: 0.62, H: 0.27 };
const CVSS3_PR_CHANGED: Readonly<Record<string, number>> = { N: 0.85, L: 0.68, H: 0.5 };
const CVSS3_UI: Readonly<Record<string, number>> = { N: 0.85, R: 0.62 };
const CVSS3_CIA: Readonly<Record<string, number>> = { N: 0, L: 0.22, H: 0.56 };

const CVSS4_AT: Readonly<Record<string, number>> = { N: 1.0, P: 0.72 };
const CVSS4_UI: Readonly<Record<string, number>> = { N: 0.85, P: 0.72, A: 0.62 };

const CVSS2_AV: Readonly<Record<string, number>> = { L: 0.395, A: 0.646, N: 1.0 };
const CVSS2_AC: Readonly<Record<string, number>> = { H: 0.35, M: 0.61, L: 0.71 };
const CVSS2_AU: Readonly<Record<string, number>> = { M: 0.45, S: 0.56, N: 0.704 };
const CVSS2_CIA: Readonly<Record<string, number>> = { N: 0, P: 0.275, C: 0.66 };

const OSV_SEVERITY_LABELS: Readonly<Record<string, SecuritySeverity>> = {
    critical: "critical",
    high: "high",
    moderate: "medium",
    medium: "medium",
    low: "low",
};

function roundupCvss3(input: number): number {
    const intInput = Math.round(input * 100_000);
    if (intInput % 10_000 === 0) {
        return intInput / 100_000;
    }
    return (Math.floor(intInput / 10_000) + 1) / 10;
}

function lookupWeight(
    metrics: ReadonlyMap<string, string>,
    key: string,
    table: Readonly<Record<string, number>>,
): number | undefined {
    return table[metrics.get(key) ?? ""];
}

function computeCvss3ScaleScore(
    iss: number,
    exploitability: number,
    scopeChanged: boolean,
): number {
    const impact = scopeChanged
        ? 7.52 * (iss - 0.029) - 3.25 * Math.pow(iss - 0.02, 15)
        : 6.42 * iss;
    if (impact <= 0) {
        return 0;
    }
    const raw = scopeChanged
        ? Math.min(1.08 * (impact + exploitability), 10)
        : Math.min(impact + exploitability, 10);
    return roundupCvss3(raw);
}

function computeCvss3BaseScore(metrics: ReadonlyMap<string, string>): number | null {
    const scope = metrics.get("S");
    if (scope !== "U" && scope !== "C") {
        return null;
    }
    const av = lookupWeight(metrics, "AV", CVSS3_AV);
    const ac = lookupWeight(metrics, "AC", CVSS3_AC);
    const pr = lookupWeight(metrics, "PR", scope === "C" ? CVSS3_PR_CHANGED : CVSS3_PR_UNCHANGED);
    const ui = lookupWeight(metrics, "UI", CVSS3_UI);
    const c = lookupWeight(metrics, "C", CVSS3_CIA);
    const i = lookupWeight(metrics, "I", CVSS3_CIA);
    const a = lookupWeight(metrics, "A", CVSS3_CIA);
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
    return computeCvss3ScaleScore(iss, 8.22 * av * ac * pr * ui, scope === "C");
}

function computeCvss4ApproxBaseScore(metrics: ReadonlyMap<string, string>): number | null {
    const av = lookupWeight(metrics, "AV", CVSS3_AV);
    const ac = lookupWeight(metrics, "AC", CVSS3_AC);
    const at = lookupWeight(metrics, "AT", CVSS4_AT);
    const pr = lookupWeight(metrics, "PR", CVSS3_PR_UNCHANGED);
    const ui = lookupWeight(metrics, "UI", CVSS4_UI);
    const vc = lookupWeight(metrics, "VC", CVSS3_CIA);
    const vi = lookupWeight(metrics, "VI", CVSS3_CIA);
    const va = lookupWeight(metrics, "VA", CVSS3_CIA);
    const sc = lookupWeight(metrics, "SC", CVSS3_CIA);
    const si = lookupWeight(metrics, "SI", CVSS3_CIA);
    const sa = lookupWeight(metrics, "SA", CVSS3_CIA);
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
    return computeCvss3ScaleScore(Math.max(vIss, sIss), 8.22 * av * ac * at * pr * ui, sIss > 0);
}

function computeCvss2BaseScore(metrics: ReadonlyMap<string, string>): number | null {
    const av = lookupWeight(metrics, "AV", CVSS2_AV);
    const ac = lookupWeight(metrics, "AC", CVSS2_AC);
    const au = lookupWeight(metrics, "AU", CVSS2_AU);
    const c = lookupWeight(metrics, "C", CVSS2_CIA);
    const i = lookupWeight(metrics, "I", CVSS2_CIA);
    const a = lookupWeight(metrics, "A", CVSS2_CIA);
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
        const mapped = OSV_SEVERITY_LABELS[vuln.database_specific.severity.trim().toLowerCase()];
        if (mapped) {
            return mapped;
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
