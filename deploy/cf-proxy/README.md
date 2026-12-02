# cf-proxy — CurseForge API proxy (ADR-0021)

A Cloudflare Worker that reverse-proxies `api.curseforge.com`. CurseForge blocks
datacenter IPs (the OVH prod box gets `403`), but Cloudflare's egress is not
blocked — so the control-plane and the itzg containers reach the CF API through
this Worker. See [ADR-0021](../../docs/decisions/ADR-0021-curseforge-api-proxy.md).

Only the `/v1/*` API surface is proxied. Mod/modpack **files** come from
`forgecdn.net`, which the box reaches directly.

## Auth model

Callers present `x-api-key: <PROXY_SECRET>`. The Worker validates it (timing-safe)
and swaps it for the real `CF_API_KEY` before forwarding. The real key lives only
as a Worker secret — never on the box. itzg authenticates with the same header
(its `CF_API_KEY` env = `PROXY_SECRET`), so no custom-header support is needed.

## Deploy

```bash
cd deploy/cf-proxy
wrangler deploy                       # publishes to cf-proxy.<subdomain>.workers.dev
wrangler secret put CF_API_KEY        # paste the real CurseForge Eternal key
wrangler secret put PROXY_SECRET      # paste a fresh high-entropy token (no '$')
```

Verify (replace `<secret>` with PROXY_SECRET):

```bash
curl -s -o /dev/null -w "%{http_code}\n" \
  -H "x-api-key: <secret>" \
  https://cf-proxy.<subdomain>.workers.dev/v1/games          # 200
curl -s -o /dev/null -w "%{http_code}\n" \
  -H "x-api-key: wrong" \
  https://cf-proxy.<subdomain>.workers.dev/v1/games          # 403
```

## Wire the control-plane (prod `.env.prod`)

```
CF_API_KEY=<PROXY_SECRET>                                    # NOT the real key — the proxy token
CF_API_BASE_URL=https://cf-proxy.<subdomain>.workers.dev
```

The control-plane passes both into the itzg container env automatically
(`internal/provision`), and uses the base URL for catalog browsing
(`internal/catalog`). Empty `CF_API_BASE_URL` → direct `api.curseforge.com`
(dev / no-proxy behaviour, unchanged).
