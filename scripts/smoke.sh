#!/usr/bin/env bash
# smoke.sh <base_url> — read-only post-deploy health check. Exit non-zero on failure.
set -euo pipefail
base="${1:?usage: smoke.sh <base_url>}"
fail=0

check() {  # $1=path  $2=acceptable-codes-regex
  # Retry so we don't race a just-recreated container: after `docker compose up`
  # the panel needs a few seconds to accept connections, and Caddy 502s until then.
  # curl writes the http_code even on failure ("000" for no connection); || true
  # prevents set -e aborting, ${code:-000} guards curl versions that print nothing.
  local code tries=0
  while :; do
    code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 15 "$base$1" 2>/dev/null) || true
    code="${code:-000}"
    if echo "$code" | grep -qE "$2"; then
      echo "✓ $1 → $code"; return
    fi
    tries=$((tries + 1))
    if [ "$tries" -ge 10 ]; then
      echo "✗ $1 → $code (want $2) after $tries tries"; fail=1; return
    fi
    sleep 3
  done
}

check "/" '^200$'
check "/dashboard" '^(200|302|307)$'
# /healthz is loopback-only (Caddy proxies /webhooks/* to the control-plane and
# everything else to the panel), so it is NOT reachable from here on purpose —
# the deploy job curls it over ssh instead, inside the same shell that ran
# `compose up`. See the healthz gate in .github/workflows/deploy.yml.

[ "$fail" = 0 ] && echo "smoke OK" || { echo "smoke FAILED"; exit 1; }
