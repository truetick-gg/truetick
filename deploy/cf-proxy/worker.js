// cf-proxy: reverse proxy for api.curseforge.com that bypasses CurseForge's
// datacenter-IP block (ADR-0021). Cloudflare egress (AS13335) is not blocked by
// CF, so routing the control-plane's and itzg's CF API calls through this Worker
// makes them succeed from the OVH prod box (whose IP gets a 403 directly).
//
// Auth model: callers present x-api-key == PROXY_SECRET. The Worker swaps it for
// the real CF_API_KEY (held only here, as a Worker secret) before forwarding.
// This lets the itzg container — which can only set x-api-key via its CF_API_KEY
// env, with no way to add custom headers — authenticate without ever holding the
// real key. The real key never lives on the box.
//
// Only the /v1/* CF Eternal API surface is proxied. Mod/modpack *files* are
// served from forgecdn.net, which the box reaches directly (not proxied here).
//
// downloadUrl reconstruction: for mods with allowModDistribution=false CF returns
// an empty downloadUrl. itzg/mc-image-helper normally reconstructs the forgecdn
// CDN URL from the file id and downloads it directly — but it DISABLES that
// fallback when CF_API_BASE_URL is overridden (our proxy), so those mods would
// fail through the proxy yet succeed direct. We restore itzg's native behaviour
// by filling empty downloadUrl with the reconstructed CDN URL (ADR-0021).
//
// Secrets (set via `wrangler secret put`, never commit):
//   CF_API_KEY    — the real CurseForge Eternal API key
//   PROXY_SECRET  — shared token the control-plane / itzg present as x-api-key

const UPSTREAM = "https://api.curseforge.com";

// timingSafeEqual avoids leaking the secret via response-time differences.
function timingSafeEqual(a, b) {
  if (a.length !== b.length) return false;
  let diff = 0;
  for (let i = 0; i < a.length; i++) diff |= a.charCodeAt(i) ^ b.charCodeAt(i);
  return diff === 0;
}

// cdnUrl rebuilds the public forgecdn URL from a file id, the same scheme itzg
// uses. forgecdn encodes spaces as %20 and leaves other path chars (e.g. '+') raw.
function cdnUrl(fileId, fileName) {
  return `https://edge.forgecdn.net/files/${Math.floor(fileId / 1000)}/${fileId % 1000}/${fileName.replace(/ /g, "%20")}`;
}

// fillDownloadUrls walks a parsed CF JSON response and fills empty downloadUrl on
// any file object (numeric id + string fileName) with the reconstructed CDN URL.
function fillDownloadUrls(node) {
  if (Array.isArray(node)) {
    for (const x of node) fillDownloadUrls(x);
    return;
  }
  if (node && typeof node === "object") {
    if (
      typeof node.id === "number" &&
      typeof node.fileName === "string" &&
      (node.downloadUrl === null || node.downloadUrl === "" || node.downloadUrl === undefined)
    ) {
      node.downloadUrl = cdnUrl(node.id, node.fileName);
    }
    for (const k in node) fillDownloadUrls(node[k]);
  }
}

export default {
  async fetch(req, env) {
    if (!env.CF_API_KEY || !env.PROXY_SECRET) {
      return new Response("proxy not configured", { status: 503 });
    }
    const provided = req.headers.get("x-api-key") || "";
    if (!timingSafeEqual(provided, env.PROXY_SECRET)) {
      return new Response("forbidden", { status: 403 });
    }
    const url = new URL(req.url);
    if (!url.pathname.startsWith("/v1/")) {
      return new Response("not found", { status: 404 });
    }
    const headers = new Headers(req.headers);
    headers.set("x-api-key", env.CF_API_KEY);
    headers.delete("host");
    const upstream = await fetch(UPSTREAM + url.pathname + url.search, {
      method: req.method,
      headers,
      body: req.method === "GET" || req.method === "HEAD" ? undefined : req.body,
    });
    const ct = upstream.headers.get("content-type") || "";
    if (ct.includes("application/json")) {
      const data = await upstream.json();
      fillDownloadUrls(data);
      return new Response(JSON.stringify(data), {
        status: upstream.status,
        headers: { "content-type": "application/json" },
      });
    }
    const respHeaders = new Headers();
    if (ct) respHeaders.set("content-type", ct);
    return new Response(upstream.body, { status: upstream.status, headers: respHeaders });
  },
};
