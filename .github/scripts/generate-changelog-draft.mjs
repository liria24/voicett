#!/usr/bin/env node
import { execFileSync } from "node:child_process";
import { appendFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const PRIDE_VERSION_RE = /^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/;
const ALLOWED_CATEGORIES = new Set(["feature", "improvement", "fix", "announcement"]);
const DEFAULT_GEMINI_MODEL = "gemini-helium";
const DEFAULT_PUBLIC_BASE_URL = "https://voicett.liria.me";
const GEMINI_TIMEOUT_MS = 90_000;
const API_TIMEOUT_MS = 30_000;
const MAX_COMMITS = 80;
const MAX_PRS = 35;

export const DRAFT_RESPONSE_SCHEMA = {
    type: "OBJECT",
    properties: {
        title_ja: {
            type: "STRING",
            description:
                "Natural Japanese release headline (<= 80 characters, user-benefit focused, no internal jargon or PR numbers).",
        },
        body_ja: {
            type: "STRING",
            description:
                "Structured Japanese Markdown release notes. Must begin with a concise 1-2 sentence plain lead paragraph summarizing the release for Discord /join and Atom feeds, followed by ## headings and bullet lists for user-facing changes.",
        },
        title_en: {
            type: "STRING",
            description:
                "Natural English release headline (<= 80 characters, user-benefit focused, no internal jargon or PR numbers).",
        },
        body_en: {
            type: "STRING",
            description:
                "Structured English Markdown release notes. Must begin with a concise 1-2 sentence plain lead paragraph summarizing the release for Discord /join and Atom feeds, followed by ## headings and bullet lists for user-facing changes.",
        },
        categories: {
            type: "ARRAY",
            items: {
                type: "STRING",
                enum: ["feature", "improvement", "fix", "announcement"],
            },
            minItems: 1,
            maxItems: 4,
            description: "One or more release categories that match the user-facing changes.",
        },
        notify_on_join: {
            type: "BOOLEAN",
            description:
                "True if Discord server users should see this release in the /join collapsible notice; false only for minor web-only or administrative announcements.",
        },
    },
    required: ["title_ja", "body_ja", "title_en", "body_en", "categories", "notify_on_join"],
};

/**
 * Validates and normalizes Pride Versioning (`vX.Y.Z`).
 */
export function normalizeVersion(raw) {
    if (typeof raw !== "string") {
        return null;
    }
    let s = raw.trim();
    if (!s) {
        return null;
    }
    if (s.startsWith("V")) {
        s = `v${s.slice(1)}`;
    } else if (!s.startsWith("v") && /^[0-9]/.test(s)) {
        s = `v${s}`;
    }
    return PRIDE_VERSION_RE.test(s) ? s : null;
}

/**
 * Extracts the `## ユーザー向け変更点 / User-facing changes` section from a PR description
 * and detects whether the author checked the "internal only" box.
 */
export function extractPrUserFacingSection(body) {
    if (typeof body !== "string" || !body.trim()) {
        return { internalOnly: false, notes: "" };
    }
    const lines = body.replaceAll("\r\n", "\n").split("\n");
    let startIdx = -1;
    for (let i = 0; i < lines.length; i++) {
        if (/^##\s+(?:ユーザー向け変更点|User-facing changes)/i.test(lines[i].trim())) {
            startIdx = i + 1;
            break;
        }
    }
    if (startIdx < 0) {
        return { internalOnly: false, notes: "" };
    }
    const sectionLines = [];
    for (let i = startIdx; i < lines.length; i++) {
        if (/^##\s+/.test(lines[i])) {
            break;
        }
        sectionLines.push(lines[i]);
    }
    const rawSection = sectionLines
        .join("\n")
        .replaceAll(/<!--[\s\S]*?-->/g, "")
        .trim();
    const internalOnly = /-\s*\[[xX]\]\s*(?:内部変更のみ|Internal only)/i.test(rawSection);
    const cleanedLines = rawSection
        .split("\n")
        .map((line) => line.trim())
        .filter((line) => line.length > 0)
        .filter((line) => !/^-\s*\[[ xX]\]\s*(?:内部変更のみ|Internal only)/i.test(line))
        .filter((line) => line !== "-");
    return {
        internalOnly,
        notes: cleanedLines.join("\n").slice(0, 1200),
    };
}

/**
 * Builds the Gemini `generateContent` request body.
 * Deliberately omits `thinkingConfig` / `thinkingBudget`, `temperature`, `topP`, and `topK`.
 */
export function buildGeminiRequestBody({ version, fromRef, toSha, commits, pullRequests, notes }) {
    const systemInstruction = [
        "You are a release notes writer for voicett, a Discord text-to-speech (TTS) bot.",
        "Write clear, warm, concise bilingual (Japanese primary + natural English) release notes for END USERS.",
        "",
        "Strict rules:",
        "1. Focus exclusively on end-user-visible changes (Discord bot commands, voice quality, /join experience, public web pages like /changelog and /uptime).",
        "2. NEVER include internal implementation details, admin console internals, CI/CD, Docker, Railway, Cloudflare, SQLite, OIDC, DLP, MCP, Go/TypeScript symbols, file paths, PR numbers (#123), commit hashes, Discord permission constants (e.g. ManageGuild), or hosting costs ($0).",
        "3. Both body_ja and body_en MUST start with a single concise lead paragraph (1-2 plain sentences, no heading above it) summarizing the highlight. This opening paragraph is automatically extracted for the Discord /join collapsible card and Atom feed.",
        "4. Follow the lead paragraph with well-organized Markdown `##` sections and `- ` bullet points when there are multiple changes.",
        "5. Do not invent features not supported by the commits, PRs, or operator hints. If changes are small, keep the notes concise and honest.",
        "6. Choose 1 to 4 categories from: feature, improvement, fix, announcement.",
    ].join("\n");

    const contextSections = [
        `Target release version: ${version}`,
        `Git range: ${fromRef || "(initial release)"} -> ${toSha || "HEAD"}`,
    ];
    if (notes) {
        contextSections.push(`\nOperator hints:\n${notes}`);
    }
    if (pullRequests.length > 0) {
        const prLines = pullRequests.map((pr) => {
            const tag = pr.internalOnly ? " [marked internal-only]" : "";
            const details = pr.userNotes ? `\n  User-facing notes: ${pr.userNotes}` : "";
            return `- ${pr.title}${tag}${details}`;
        });
        contextSections.push(`\nMerged pull requests:\n${prLines.join("\n")}`);
    }
    if (commits.length > 0) {
        const commitLines = commits.map((c) => {
            const files = c.paths.length > 0 ? ` [paths: ${c.paths.slice(0, 6).join(", ")}]` : "";
            return `- ${c.subject}${files}`;
        });
        contextSections.push(`\nCommits in range:\n${commitLines.join("\n")}`);
    }

    return {
        systemInstruction: {
            parts: [{ text: systemInstruction }],
        },
        contents: [
            {
                role: "user",
                parts: [
                    {
                        text: `Draft bilingual user-facing release notes for voicett ${version} from the changes below.\n\n${contextSections.join("\n")}`,
                    },
                ],
            },
        ],
        generationConfig: {
            responseMimeType: "application/json",
            responseSchema: DRAFT_RESPONSE_SCHEMA,
        },
    };
}

/**
 * Validates and normalizes the structured JSON payload returned by Gemini.
 */
export function parseAndValidateGeminiDraft(rawText) {
    if (typeof rawText !== "string" || !rawText.trim()) {
        throw new Error("Gemini returned an empty response.");
    }
    let parsed;
    try {
        parsed = JSON.parse(rawText);
    } catch {
        throw new Error("Gemini response was not valid JSON.");
    }
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
        throw new Error("Gemini response must be a JSON object.");
    }

    const titleJa = typeof parsed.title_ja === "string" ? parsed.title_ja.trim() : "";
    const bodyJa = typeof parsed.body_ja === "string" ? parsed.body_ja.trim() : "";
    const titleEn = typeof parsed.title_en === "string" ? parsed.title_en.trim() : "";
    const bodyEn = typeof parsed.body_en === "string" ? parsed.body_en.trim() : "";

    if (!titleJa) {
        throw new Error("Gemini draft is missing title_ja.");
    }
    if (!bodyJa) {
        throw new Error("Gemini draft is missing body_ja.");
    }

    const rawCategories = Array.isArray(parsed.categories) ? parsed.categories : [];
    const categories = [];
    for (const item of rawCategories) {
        if (typeof item === "string") {
            const norm = item.trim().toLowerCase();
            if (ALLOWED_CATEGORIES.has(norm) && !categories.includes(norm)) {
                categories.push(norm);
            }
        }
    }
    if (categories.length === 0) {
        throw new Error("Gemini draft did not include any valid categories.");
    }

    const notifyOnJoin = typeof parsed.notify_on_join === "boolean" ? parsed.notify_on_join : true;

    return {
        title_ja: titleJa.slice(0, 100),
        body_ja: bodyJa.slice(0, 12000),
        title_en: titleEn.slice(0, 100),
        body_en: bodyEn.slice(0, 12000),
        categories,
        notify_on_join: notifyOnJoin,
    };
}

const SAFE_GIT_REF_RE = /^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$/;
const PR_FETCH_CONCURRENCY = 5;
const PR_FETCH_TIMEOUT_MS = 5_000;
const PR_FETCH_DEADLINE_MS = 60_000;

export function validateExplicitFromRef(raw) {
    const trimmed = typeof raw === "string" ? raw.trim() : "";
    if (!trimmed) {
        return "";
    }
    if (!SAFE_GIT_REF_RE.test(trimmed) || trimmed.includes("..")) {
        throw new Error(`Invalid from_ref "${trimmed}". Must be a valid Git tag, branch, or SHA.`);
    }
    return trimmed;
}

function runGit(args) {
    return execFileSync("git", args, { encoding: "utf8", maxBuffer: 8 * 1024 * 1024 }).trim();
}

function resolveGitRange(explicitFromRef) {
    const toSha = runGit(["rev-parse", "HEAD"]);
    let fromRef = validateExplicitFromRef(explicitFromRef);
    const hasExplicitFromRef = fromRef.length > 0;
    if (hasExplicitFromRef) {
        try {
            runGit(["rev-parse", "--verify", "--end-of-options", `${fromRef}^{commit}`]);
        } catch {
            throw new Error(`from_ref "${fromRef}" was not found in repository Git history.`);
        }
    } else {
        try {
            fromRef = runGit(["describe", "--tags", "--abbrev=0", "--match", "v*"]);
        } catch {
            fromRef = "";
        }
    }
    const logRange = fromRef ? `${fromRef}..HEAD` : "HEAD";
    let rawLog = "";
    try {
        rawLog = runGit([
            "log",
            `--max-count=${MAX_COMMITS}`,
            "--no-merges",
            "--pretty=format:%H%x1f%s",
            "--name-only",
            "--end-of-options",
            logRange,
        ]);
    } catch (err) {
        if (hasExplicitFromRef) {
            throw new Error(
                `Failed to inspect Git commits from "${fromRef}": ${err instanceof Error ? err.message : String(err)}`,
            );
        }
        rawLog = "";
    }

    const commits = [];
    const prNumbers = new Set();
    let current = null;
    for (const line of rawLog.split("\n")) {
        if (line.includes("\x1f")) {
            if (current) {
                commits.push(current);
            }
            const [sha, subject] = line.split("\x1f");
            current = { sha: sha || "", subject: subject || "", paths: [] };
            const prMatch = /\(#(\d+)\)\s*$/.exec(current.subject);
            if (prMatch?.[1]) {
                prNumbers.add(Number.parseInt(prMatch[1], 10));
            }
        } else if (line.trim() && current) {
            current.paths.push(line.trim());
        }
    }
    if (current) {
        commits.push(current);
    }
    return { fromRef, toSha, commits, prNumbers: [...prNumbers].slice(0, MAX_PRS) };
}

async function fetchPullRequestSummaries({ repository, githubToken, prNumbers, fetchImpl = fetch }) {
    if (!repository || !githubToken || prNumbers.length === 0) {
        return [];
    }
    const results = [];
    const deadlineMs = Date.now() + PR_FETCH_DEADLINE_MS;
    for (let i = 0; i < prNumbers.length; i += PR_FETCH_CONCURRENCY) {
        if (Date.now() >= deadlineMs) {
            break;
        }
        const batch = prNumbers.slice(i, i + PR_FETCH_CONCURRENCY);
        const batchResults = await Promise.all(
            batch.map(async (num) => {
                const remainingMs = deadlineMs - Date.now();
                if (remainingMs <= 500) {
                    return null;
                }
                try {
                    const res = await fetchImpl(
                        `https://api.github.com/repos/${repository}/pulls/${num}`,
                        {
                            headers: {
                                Accept: "application/vnd.github+json",
                                Authorization: `Bearer ${githubToken}`,
                                "User-Agent": "voicett-changelog-draft-action/1.0",
                                "X-GitHub-Api-Version": "2022-11-28",
                            },
                            signal: AbortSignal.timeout(Math.min(PR_FETCH_TIMEOUT_MS, remainingMs)),
                        },
                    );
                    if (!res.ok) {
                        return null;
                    }
                    const pr = await res.json();
                    const extracted = extractPrUserFacingSection(pr.body);
                    return {
                        number: num,
                        title: typeof pr.title === "string" ? pr.title.trim() : "",
                        internalOnly: extracted.internalOnly,
                        userNotes: extracted.notes,
                    };
                } catch {
                    // Non-fatal: continue with commit subjects if a single PR lookup fails.
                    return null;
                }
            }),
        );
        for (const item of batchResults) {
            if (item) {
                results.push(item);
            }
        }
    }
    return results;
}

export async function requestGitHubOidcToken({
    requestUrl,
    requestToken,
    audience,
    fetchImpl = fetch,
}) {
    if (!requestUrl || !requestToken) {
        throw new Error(
            "GitHub Actions OIDC environment variables (ACTIONS_ID_TOKEN_REQUEST_URL/TOKEN) are missing.",
        );
    }
    const separator = requestUrl.includes("?") ? "&" : "?";
    const targetUrl = `${requestUrl}${separator}audience=${encodeURIComponent(audience)}`;
    const res = await fetchImpl(targetUrl, {
        headers: {
            Accept: "application/json; api-version=2.0",
            Authorization: `Bearer ${requestToken}`,
        },
        signal: AbortSignal.timeout(API_TIMEOUT_MS),
    });
    if (!res.ok) {
        throw new Error(`Failed to mint GitHub Actions OIDC token (HTTP ${res.status}).`);
    }
    const data = await res.json();
    if (!data || typeof data.value !== "string" || !data.value.trim()) {
        throw new Error("GitHub Actions OIDC response did not contain a token value.");
    }
    return data.value.trim();
}

export async function callGeminiGenerateDraft({
    apiKey,
    model = DEFAULT_GEMINI_MODEL,
    requestBody,
    fetchImpl = fetch,
}) {
    if (!apiKey || !apiKey.trim()) {
        throw new Error("GEMINI_API_KEY secret is not configured.");
    }
    const url = `https://generativelanguage.googleapis.com/v1beta/models/${encodeURIComponent(model)}:generateContent`;
    const res = await fetchImpl(url, {
        method: "POST",
        headers: {
            "Content-Type": "application/json",
            "x-goog-api-key": apiKey.trim(),
        },
        body: JSON.stringify(requestBody),
        signal: AbortSignal.timeout(GEMINI_TIMEOUT_MS),
    });
    if (!res.ok) {
        let detail = "";
        try {
            const errJson = await res.json();
            detail = errJson?.error?.message ? `: ${String(errJson.error.message).slice(0, 240)}` : "";
        } catch {
            // Ignore non-JSON error body.
        }
        throw new Error(`Gemini API request failed (HTTP ${res.status})${detail}`);
    }
    const json = await res.json();
    const candidate = json?.candidates?.[0];
    const parts = candidate?.content?.parts;
    // Exclude Gemini thinking parts (`thought: true`) so structured JSON parsing stays clean.
    const text = Array.isArray(parts)
        ? parts
              .filter((p) => p?.thought !== true && typeof p?.text === "string")
              .map((p) => p.text)
              .join("")
              .trim()
        : "";
    if (!text) {
        const finishReason = candidate?.finishReason || json?.promptFeedback?.blockReason || "empty";
        throw new Error(`Gemini returned no text output (reason: ${finishReason}).`);
    }
    return parseAndValidateGeminiDraft(text);
}

/**
 * Orchestrates draft generation end-to-end.
 * Strict policy: NEVER creates a fallback draft on Gemini failure; instead notifies
 * `/api/internal/changelog/draft-failed` via OIDC and throws so the workflow fails cleanly.
 */
export async function runChangelogDraftPipeline({
    versionRaw,
    fromRefInput = "",
    operatorNotes = "",
    geminiApiKey = "",
    geminiModel = DEFAULT_GEMINI_MODEL,
    publicBaseUrl = DEFAULT_PUBLIC_BASE_URL,
    oidcRequestUrl = "",
    oidcRequestToken = "",
    workflowRunUrl = "",
    gitRangeProvider,
    prFetcher = fetchPullRequestSummaries,
    repository = "",
    githubToken = "",
    fetchImpl = fetch,
}) {
    const baseUrl = publicBaseUrl.replace(/\/+$/, "");
    const audience = `${baseUrl}/api/internal/changelog`;

    const version = normalizeVersion(versionRaw);
    if (!version) {
        throw new Error(
            `Invalid version "${String(versionRaw || "")}". Must follow Pride Versioning (e.g. v1.0.0).`,
        );
    }

    let oidcToken = "";
    const ensureOidcToken = async () => {
        if (!oidcToken) {
            oidcToken = await requestGitHubOidcToken({
                requestUrl: oidcRequestUrl,
                requestToken: oidcRequestToken,
                audience,
                fetchImpl,
            });
        }
        return oidcToken;
    };

    const reportFailure = async (reason) => {
        const sanitizedReason = String(reason || "Unknown error").slice(0, 600);
        try {
            const token = await ensureOidcToken();
            const res = await fetchImpl(`${baseUrl}/api/internal/changelog/draft-failed`, {
                method: "POST",
                headers: {
                    "Content-Type": "application/json",
                    Authorization: `Bearer ${token}`,
                },
                body: JSON.stringify({
                    version,
                    reason: sanitizedReason,
                    ...(workflowRunUrl ? { workflow_run_url: workflowRunUrl } : {}),
                }),
                signal: AbortSignal.timeout(API_TIMEOUT_MS),
            });
            if (!res.ok) {
                console.error(
                    `Failed to deliver draft failure alert to voicett-web (HTTP ${res.status}).`,
                );
            }
        } catch (notifyErr) {
            console.error(
                `Failed to notify review channel of draft failure: ${notifyErr instanceof Error ? notifyErr.message : String(notifyErr)}`,
            );
        }
    };

    try {
        const range = gitRangeProvider
            ? await gitRangeProvider(fromRefInput)
            : resolveGitRange(fromRefInput);
        const pullRequests = await prFetcher({
            repository,
            githubToken,
            prNumbers: range.prNumbers,
            fetchImpl,
        });

        const requestBody = buildGeminiRequestBody({
            version,
            fromRef: range.fromRef,
            toSha: range.toSha,
            commits: range.commits,
            pullRequests,
            notes: operatorNotes.trim().slice(0, 1000),
        });

        const draft = await callGeminiGenerateDraft({
            apiKey: geminiApiKey,
            model: geminiModel || DEFAULT_GEMINI_MODEL,
            requestBody,
            fetchImpl,
        });

        const token = await ensureOidcToken();
        const saveRes = await fetchImpl(`${baseUrl}/api/internal/changelog/draft`, {
            method: "POST",
            headers: {
                "Content-Type": "application/json",
                Authorization: `Bearer ${token}`,
            },
            body: JSON.stringify({
                version,
                categories: draft.categories,
                notify_on_join: draft.notify_on_join,
                title_ja: draft.title_ja,
                body_ja: draft.body_ja,
                title_en: draft.title_en,
                body_en: draft.body_en,
                ...(range.fromRef ? { git_from_ref: range.fromRef } : {}),
                ...(range.toSha ? { git_to_sha: range.toSha } : {}),
            }),
            signal: AbortSignal.timeout(API_TIMEOUT_MS),
        });

        if (!saveRes.ok) {
            let errDetail = `HTTP ${saveRes.status}`;
            try {
                const errJson = await saveRes.json();
                if (errJson?.message) {
                    errDetail = `${errDetail}: ${errJson.message}`;
                }
            } catch {
                // Ignore non-JSON body.
            }
            throw new Error(`Failed to save changelog draft (${errDetail}).`);
        }

        const saved = await saveRes.json();
        return { version, draft, saved, range };
    } catch (err) {
        const reason = err instanceof Error ? err.message : String(err);
        await reportFailure(reason);
        throw err;
    }
}

function writeStepSummary(markdown) {
    const summaryPath = process.env.GITHUB_STEP_SUMMARY;
    if (!summaryPath) {
        return;
    }
    try {
        appendFileSync(summaryPath, `${markdown}\n`, "utf8");
    } catch {
        // Ignore step summary write failures.
    }
}

async function main() {
    const versionRaw = process.env.VERSION || "";
    const fromRefInput = process.env.FROM_REF || "";
    const operatorNotes = process.env.OPERATOR_NOTES || "";
    const geminiApiKey = process.env.GEMINI_API_KEY || "";
    const geminiModel = process.env.GEMINI_MODEL || DEFAULT_GEMINI_MODEL;
    const publicBaseUrl = process.env.PUBLIC_BASE_URL || DEFAULT_PUBLIC_BASE_URL;
    const repository = process.env.GITHUB_REPOSITORY || "";
    const githubToken = process.env.GITHUB_TOKEN || "";
    const serverUrl = (process.env.GITHUB_SERVER_URL || "https://github.com").replace(/\/+$/, "");
    const runId = process.env.GITHUB_RUN_ID || "";
    const workflowRunUrl = repository && runId ? `${serverUrl}/${repository}/actions/runs/${runId}` : "";

    try {
        const result = await runChangelogDraftPipeline({
            versionRaw,
            fromRefInput,
            operatorNotes,
            geminiApiKey,
            geminiModel,
            publicBaseUrl,
            oidcRequestUrl: process.env.ACTIONS_ID_TOKEN_REQUEST_URL || "",
            oidcRequestToken: process.env.ACTIONS_ID_TOKEN_REQUEST_TOKEN || "",
            workflowRunUrl,
            repository,
            githubToken,
        });

        const adminUrl = `${publicBaseUrl.replace(/\/+$/, "")}/admin/changelog/${result.saved?.item?.id ?? ""}`;
        console.log(`Draft saved for ${result.version}: ${result.draft.title_ja}`);
        writeStepSummary(
            [
                `### Changelog draft created: \`${result.version}\``,
                "",
                `- **Title (JA)**: ${result.draft.title_ja}`,
                `- **Title (EN)**: ${result.draft.title_en || "(empty)"}`,
                `- **Categories**: ${result.draft.categories.join(", ")}`,
                `- **Git range**: \`${result.range.fromRef || "(initial)"}\` -> \`${result.range.toSha.slice(0, 7)}\``,
                `- **Admin editor**: ${adminUrl}`,
            ].join("\n"),
        );
    } catch (err) {
        const message = err instanceof Error ? err.message : String(err);
        console.error(`Changelog draft generation failed: ${message}`);
        writeStepSummary(
            [
                `### Changelog draft generation failed: \`${versionRaw || "(unknown)"}\``,
                "",
                `- **Reason**: ${message}`,
                "- **Fallback draft**: Not created (manual creation remains available in Web Admin).",
            ].join("\n"),
        );
        process.exit(1);
    }
}

const isDirectExecution =
    process.argv[1] && fileURLToPath(import.meta.url) === process.argv[1];
if (isDirectExecution) {
    await main();
}
