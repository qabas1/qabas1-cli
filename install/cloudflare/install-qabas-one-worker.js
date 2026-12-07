/**
 * Cloudflare Worker for https://install.qabas.one
 *
 * Routes:
 *   GET /              → install home page (HTML)
 *   GET /install.sh    → qabas bootstrap installer (Linux)
 *   GET /install.ps1   → qabas bootstrap installer (Windows)
 *   GET /qabasonectl   → 410 Gone (legacy; removed)
 *
 * Source: GitHub raw main, Contents API, or latest release asset install.sh.
 * Private repo: set Worker secret GITHUB_TOKEN (contents:read).
 *
 * Deploy: see install/cloudflare/README.md
 */

const DEFAULT_REPO = "qabas1/qabas1-cli";
const DEFAULT_REF = "main";
const SCRIPT_PATH = "install/install.sh";
const WINDOWS_SCRIPT_PATH = "install/install.ps1";
const RELEASE_ASSET = "install.sh";
const WINDOWS_RELEASE_ASSET = "install.ps1";

export default {
  async fetch(request, env) {
    const url = new URL(request.url);
    const path = url.pathname.replace(/\/+$/, "") || "/";

    if (request.method !== "GET" && request.method !== "HEAD") {
      return new Response("method not allowed\n", { status: 405 });
    }

    if (path === "/") {
      return new Response(HOME_PAGE, {
        status: 200,
        headers: {
          "Content-Type": "text/html; charset=utf-8",
          "Cache-Control": "public, max-age=60",
          "X-Content-Type-Options": "nosniff",
          "Content-Security-Policy": "default-src 'none'; style-src 'unsafe-inline'; img-src 'self'; base-uri 'none'; form-action 'none'",
        },
      });
    }

    if (path === "/qabasonectl" || path === "/qabasonectl/install.sh") {
      return text(
        [
          "gone — /qabasonectl was removed.",
          "",
          "The CLI moved to qabas1-cli and is installed as `qabas`:",
          "  curl -fsSL https://install.qabas.one/install.sh | sudo bash -s -- --cli-only",
          "",
          "Product manifests live in qabas1-deploy (not CLI releases).",
          "",
        ].join("\n"),
        410,
      );
    }

    if (path === "/install.sh") {
      return serveInstallScript(env, SCRIPT_PATH, RELEASE_ASSET);
    }

    if (path === "/install.ps1") {
      return serveInstallScript(env, WINDOWS_SCRIPT_PATH, WINDOWS_RELEASE_ASSET);
    }

    return text("not found\n", 404);
  },
};

const HOME_PAGE = `<!doctype html>
<html lang="en" dir="ltr">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <meta name="theme-color" content="#f5f6f2">
  <meta name="description" content="Install the Qabas CLI and QabasOne.">
  <title>Install QabasOne | Qabas</title>
  <style>
    :root { color-scheme: light; font-family: Inter, system-ui, sans-serif; line-height: 1.6; --ink: #0b0e0c; --muted: #4d5a51; --forest: #173524; --paper: #f5f6f2; --border: #d9e0d6; }
    *, *::before, *::after { box-sizing: border-box; }
    body { min-height: 100vh; min-height: 100svh; margin: 0; background: var(--paper); color: var(--ink); }
    h1, h2, p { margin: 0; }
    a { color: var(--forest); text-underline-offset: .2em; }
    :focus-visible { outline: 3px solid var(--forest); outline-offset: 3px; }
    .skip-link { position: fixed; top: .75rem; left: .75rem; padding: .6rem 1rem; border-radius: .5rem; background: var(--forest); color: white; clip-path: inset(50%); }
    .skip-link:focus { clip-path: none; }
    .shell { width: min(100% - 2.5rem, 72rem); min-height: 100vh; min-height: 100svh; margin: auto; padding-block: clamp(1.25rem, 3vw, 2rem); display: flex; flex-direction: column; }
    .brand { display: inline-flex; align-items: center; align-self: flex-start; gap: .5rem; color: var(--forest); font-size: 1.125rem; font-weight: 600; text-decoration: none; }
    .brand-mark { display: grid; place-items: center; width: 1.75rem; height: 1.75rem; border-radius: .4rem; background: var(--forest); color: white; font-size: 1rem; line-height: 1; }
    main { width: min(100%, 42rem); margin: auto; padding-block: 3rem; }
    .eyebrow { color: var(--muted); font-size: .875rem; font-weight: 600; }
    h1 { margin-top: .4rem; font-size: clamp(2rem, 5vw, 3rem); line-height: 1.2; }
    .intro { margin-top: 1rem; color: var(--muted); }
    .options { display: grid; gap: 1.25rem; margin-top: 2rem; }
    .option { padding: 1.25rem; border: 1px solid var(--border); border-radius: 1rem; background: white; }
    h2 { font-size: 1.125rem; line-height: 1.4; }
    .option p { margin-top: .25rem; color: var(--muted); font-size: .9375rem; }
    pre { overflow-x: auto; margin: 1rem 0 0; padding: .875rem 1rem; border-radius: .625rem; background: #edf0eb; color: var(--forest); font-size: .875rem; line-height: 1.5; }
    code { font-family: ui-monospace, SFMono-Regular, Consolas, monospace; }
    .note { margin-top: 1.5rem; color: var(--muted); font-size: .875rem; }
    footer { display: flex; flex-wrap: wrap; justify-content: space-between; gap: .5rem 1.5rem; margin-top: auto; padding-top: 2rem; color: var(--muted); font-size: .875rem; }
    @media (max-width: 40rem) { .shell { width: calc(100% - 2rem); } }
  </style>
</head>
<body>
  <a class="skip-link" href="#main">Skip to content</a>
  <div class="shell">
    <a class="brand" href="https://qabas.one" aria-label="Qabas home"><span class="brand-mark" aria-hidden="true">ق</span> Qabas</a>
    <main id="main" tabindex="-1">
      <p class="eyebrow">QABASONE INSTALL</p>
      <h1>Install QabasOne</h1>
      <p class="intro">Choose the installer for your system. The Linux installer can set up QabasOne and the <code>qabas</code> CLI together.</p>
      <div class="options">
        <section class="option" aria-labelledby="linux-full"><h2 id="linux-full">Linux · QabasOne and CLI</h2><p>Install the full stack on a Linux host.</p><pre><code>curl -fsSL https://install.qabas.one/install.sh | sudo bash</code></pre></section>
        <section class="option" aria-labelledby="linux-cli"><h2 id="linux-cli">Linux · CLI only</h2><p>Install the <code>qabas</code> command without the stack.</p><pre><code>curl -fsSL https://install.qabas.one/install.sh | sudo bash -s -- --cli-only</code></pre></section>
        <section class="option" aria-labelledby="windows-cli"><h2 id="windows-cli">Windows · CLI only</h2><p>Run these commands in PowerShell.</p><pre><code>iwr -useb https://install.qabas.one/install.ps1 -OutFile install.ps1
.\\install.ps1 -CliOnly</code></pre></section>
      </div>
      <p class="note">For private repositories, provide a GitHub token with access to the installer. <a href="https://github.com/qabas1/qabas1-cli">View documentation</a>.</p>
    </main>
    <footer><a href="https://wa.me/+12344445348">+1 234-444-5348</a><p>Made with <span aria-label="love" style="color: #ff6b6b">♥</span> by <a href="https://www.mahros.dev" rel="noreferrer">Mahros</a></p></footer>
  </div>
</body>
</html>`;

function githubHeaders(env) {
  const headers = {
    "User-Agent": "install.qabas.one-worker",
    Accept: "application/vnd.github.raw",
  };
  const token = env.GITHUB_TOKEN;
  if (token) {
    headers.Authorization = `Bearer ${token}`;
  }
  return headers;
}

async function serveInstallScript(env, scriptPath, releaseAsset) {
  const repo = env.REPO || DEFAULT_REPO;
  const primaryRef = env.INSTALL_REF || DEFAULT_REF;
  const refs = uniqueRefs(primaryRef);

  for (const ref of refs) {
    const body = await fetchScriptFromRef(env, repo, ref, scriptPath);
    if (body) {
      return scriptResponse(body);
    }
  }

  for (const tag of uniqueReleaseTags(primaryRef)) {
    const releaseURL = `https://github.com/${repo}/releases/download/${tag}/${releaseAsset}`;
    const res = await fetch(releaseURL, { headers: githubHeaders(env) });
    if (res.ok) {
      return scriptResponse(await res.text());
    }
  }

  const hint = env.GITHUB_TOKEN
    ? ""
    : " (set Worker secret GITHUB_TOKEN if the repo is private)";
  return text(`failed to fetch install script (404)${hint}\n`, 502);
}

function uniqueRefs(primaryRef) {
  const refs = [primaryRef];
  for (const fallback of ["main", "dev"]) {
    if (!refs.includes(fallback)) {
      refs.push(fallback);
    }
  }
  return refs;
}

function uniqueReleaseTags(primaryRef) {
  const tags = ["latest"];
  for (const fallback of [primaryRef, "dev"]) {
    if (fallback && fallback !== "latest" && !tags.includes(fallback)) {
      tags.push(fallback);
    }
  }
  return tags;
}

async function fetchScriptFromRef(env, repo, ref, scriptPath) {
  const rawURL = `https://raw.githubusercontent.com/${repo}/${ref}/${scriptPath}`;
  const headers = githubHeaders(env);

  let res = await fetch(rawURL, {
    cf: { cacheTtl: 60, cacheEverything: true },
    headers,
  });
  if (res.ok) {
    return await res.text();
  }

  const apiURL = `https://api.github.com/repos/${repo}/contents/${scriptPath}?ref=${encodeURIComponent(ref)}`;
  res = await fetch(apiURL, {
    cf: { cacheTtl: 60, cacheEverything: true },
    headers,
  });
  if (res.ok) {
    return await res.text();
  }
  return null;
}

function scriptResponse(body) {
  return new Response(body, {
    status: 200,
    headers: {
      "Content-Type": "text/plain; charset=utf-8",
      "Cache-Control": "public, max-age=60",
      "X-Content-Type-Options": "nosniff",
    },
  });
}

function text(body, status) {
  return new Response(body, {
    status,
    headers: {
      "Content-Type": "text/plain; charset=utf-8",
      "Cache-Control": "public, max-age=60",
    },
  });
}
