import { existsSync, mkdirSync, writeFileSync } from "node:fs";
import { extname, join, resolve } from "node:path";
import { chromium } from "playwright-core";

interface PreviewShot {
    filename: string;
    title: string;
    view: string;
    theme: "light" | "dark";
    width: number;
    height: number;
}

const SHOTS: PreviewShot[] = [
    {
        filename: "01-login.png",
        title: "ログイン (/login)",
        view: "login",
        theme: "light",
        width: 1280,
        height: 800,
    },
    {
        filename: "02-invite-callback-success.png",
        title: "Bot 招待完了 (/invite/callback)",
        view: "invite-success",
        theme: "light",
        width: 1280,
        height: 800,
    },
    {
        filename: "03-invite-callback-cancelled.png",
        title: "Bot 招待キャンセル (/invite/callback)",
        view: "invite-cancelled",
        theme: "light",
        width: 1280,
        height: 800,
    },
    {
        filename: "04-admin-overview-light.png",
        title: "管理画面: 稼働状況 Light (/admin)",
        view: "admin-overview",
        theme: "light",
        width: 1440,
        height: 960,
    },
    {
        filename: "05-admin-overview-dark.png",
        title: "管理画面: 稼働状況 Dark (/admin)",
        view: "admin-overview",
        theme: "dark",
        width: 1440,
        height: 960,
    },
    {
        filename: "06-admin-usage.png",
        title: "管理画面: ユーザー運用 (/admin/usage)",
        view: "admin-usage",
        theme: "light",
        width: 1440,
        height: 960,
    },
    {
        filename: "07-admin-cost.png",
        title: "管理画面: コスト & Railway (/admin/cost)",
        view: "admin-cost",
        theme: "light",
        width: 1440,
        height: 960,
    },
];

const MIME_BY_EXT: Record<string, string> = {
    ".html": "text/html; charset=utf-8",
    ".js": "application/javascript; charset=utf-8",
    ".css": "text/css; charset=utf-8",
    ".svg": "image/svg+xml",
    ".png": "image/png",
    ".json": "application/json; charset=utf-8",
    ".woff2": "font/woff2",
};

function findChromiumExecutable(): string | undefined {
    const envPath = process.env.CHROME_PATH?.trim();
    if (envPath && existsSync(envPath)) {
        return envPath;
    }
    const candidates = [
        "/usr/bin/google-chrome",
        "/usr/bin/google-chrome-stable",
        "/usr/bin/chromium",
        "/usr/bin/chromium-browser",
        "C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe",
        "C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe",
    ];
    for (const candidate of candidates) {
        if (existsSync(candidate)) {
            return candidate;
        }
    }
    return undefined;
}

function escapeHtml(text: string): string {
    return text
        .replaceAll("&", "&amp;")
        .replaceAll("<", "&lt;")
        .replaceAll(">", "&gt;")
        .replaceAll('"', "&quot;");
}

function renderGalleryHtml(shots: PreviewShot[]): string {
    const cards = shots
        .map(
            (shot) => `
      <section class="card">
        <header>
          <h2>${escapeHtml(shot.title)}</h2>
          <span class="meta">${escapeHtml(shot.filename)} (${shot.width}x${shot.height}, ${shot.theme})</span>
        </header>
        <a href="./${encodeURIComponent(shot.filename)}" target="_blank" rel="noopener noreferrer">
          <img src="./${encodeURIComponent(shot.filename)}" alt="${escapeHtml(shot.title)}" loading="lazy" />
        </a>
      </section>`,
        )
        .join("\n");

    return `<!doctype html>
<html lang="ja">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>voicett UI Preview Gallery</title>
  <style>
    :root { color-scheme: light dark; font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", "Noto Sans JP", sans-serif; }
    body { margin: 0; padding: 24px; background: #f8fafc; color: #0f172a; }
    @media (prefers-color-scheme: dark) { body { background: #020617; color: #f1f5f9; } }
    main { max-width: 1280px; margin: 0 auto; }
    h1 { margin: 0 0 8px; font-size: 24px; }
    .lead { margin: 0 0 24px; color: #64748b; font-size: 14px; }
    .grid { display: grid; gap: 24px; }
    .card { border: 1px solid rgba(148, 163, 184, 0.35); border-radius: 12px; overflow: hidden; background: rgba(255, 255, 255, 0.85); }
    @media (prefers-color-scheme: dark) { .card { background: rgba(15, 23, 42, 0.9); } }
    .card header { display: flex; justify-content: space-between; align-items: baseline; gap: 12px; padding: 12px 16px; border-bottom: 1px solid rgba(148, 163, 184, 0.25); }
    .card h2 { margin: 0; font-size: 15px; }
    .meta { font-size: 12px; color: #64748b; font-family: ui-monospace, SFMono-Regular, monospace; }
    .card img { display: block; width: 100%; height: auto; }
  </style>
</head>
<body>
  <main>
    <h1>voicett Web UI Preview</h1>
    <p class="lead">PR CI で自動撮影された Vue 3 + Nuxt UI v4 プレビュー一覧です。</p>
    <div class="grid">${cards}</div>
  </main>
</body>
</html>`;
}

async function main(): Promise<void> {
    const webDir = resolve(import.meta.dirname, "..");
    const distDir = join(webDir, "preview-dist");
    const outDir = join(webDir, "preview-artifacts");

    const buildProc = Bun.spawnSync(
        ["bunx", "vite", "build", "--config", "vite.preview.config.ts"],
        {
            cwd: webDir,
            stdout: "inherit",
            stderr: "inherit",
        },
    );
    if (buildProc.exitCode !== 0) {
        throw new Error(`preview vite build failed with code ${buildProc.exitCode}`);
    }

    mkdirSync(outDir, { recursive: true });

    const server = Bun.serve({
        port: 0,
        hostname: "127.0.0.1",
        fetch(req) {
            const url = new URL(req.url);
            const rel = url.pathname === "/" ? "/preview/index.html" : url.pathname;
            const candidate = join(distDir, rel);
            if (!candidate.startsWith(distDir) || !existsSync(candidate)) {
                return new Response("Not Found", { status: 404 });
            }
            const mime = MIME_BY_EXT[extname(candidate).toLowerCase()] ?? "application/octet-stream";
            return new Response(Bun.file(candidate), {
                headers: { "Content-Type": mime },
            });
        },
    });

    const executablePath = findChromiumExecutable();
    console.log(
        `Capturing ${SHOTS.length} UI previews via ${executablePath ?? "playwright bundled chromium"}...`,
    );

    const browser = await chromium.launch({
        executablePath,
        headless: true,
        args: ["--no-sandbox", "--disable-setuid-sandbox"],
    });

    try {
        for (const shot of SHOTS) {
            const context = await browser.newContext({
                viewport: { width: shot.width, height: shot.height },
                colorScheme: shot.theme,
                deviceScaleFactor: 1,
            });
            const page = await context.newPage();
            const targetUrl = `http://127.0.0.1:${server.port}/preview/index.html?view=${encodeURIComponent(shot.view)}&theme=${shot.theme}`;
            await page.goto(targetUrl, { waitUntil: "networkidle" });
            await page.evaluate(async () => {
                await document.fonts.ready;
            });
            await page.waitForTimeout(250);
            const dest = join(outDir, shot.filename);
            await page.screenshot({ path: dest, fullPage: true });
            console.log(`  saved ${shot.filename}`);
            await context.close();
        }
    } finally {
        await browser.close();
        server.stop(true);
    }

    writeFileSync(join(outDir, "index.html"), renderGalleryHtml(SHOTS), "utf-8");
    console.log(`Preview gallery written to ${join(outDir, "index.html")}`);
}

await main();
