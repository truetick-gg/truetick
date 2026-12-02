#!/usr/bin/env bash
# Box-local health probe (cron */2 min): catches what an external ping can't
# attribute — compose service crash-loops (like the 2026-06-13 controlplane
# config-parse loop), dead REST gateway behind a healthy-looking Caddy.
# Alerts ONCE per state change (down + recovery) to Discord — the only alert
# channel (ADR-0058): webhook URL from /srv/mchost/alert-webhook if that
# box-local file exists, else ALERT_DISCORD_WEBHOOK in .env.prod.
set -uo pipefail
cd "$(dirname "$0")/.."
STATE=/srv/mchost/.healthcheck-state
WEBHOOK_FILE=/srv/mchost/alert-webhook

fail=""
# 1) every compose service is Up. `edge` owns :25565 (all game traffic) and
# `mariadb` backs per-server MySQL (ADR-0032) — a silent crash of either is
# customer-facing but invisible to an external HTTP/site probe, so watch them
# here alongside the web-plane services.
for svc in postgres mariadb controlplane panel edge umami caddy; do
  st=$(docker ps --filter "name=repo-${svc}-1" --format '{{.Status}}')
  case "$st" in Up*) ;; *) fail="$fail $svc:${st:-down}" ;; esac
done
# 2) the public site answers end-to-end (Caddy -> panel -> REST)
code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 https://truetick.gg/status || echo 0)
[ "$code" = "200" ] || fail="$fail site:$code"
# 3) the REST gateway answers locally (any HTTP response = process alive)
curl -s -o /dev/null --max-time 5 http://127.0.0.1:8080/ || fail="$fail rest:dead"
# 4) the data disk isn't about to fill. Worlds/backups/DB all live under
# /srv/mchost; a full disk silently blocks create/bake/start (minFreeDiskMb gate)
# and can corrupt writes. Alert once when usage crosses DISK_ALERT_PCT (def 90).
DISK_PCT=$(grep '^DISK_ALERT_PCT=' .env.prod 2>/dev/null | cut -d= -f2-)
: "${DISK_PCT:=90}"
use=$(df -P /srv/mchost 2>/dev/null | awk 'NR==2{gsub(/%/,"",$5); print $5}')
[ -n "$use" ] && [ "$use" -ge "$DISK_PCT" ] && fail="$fail disk:${use}%"

now="HEALTHY"
[ -n "$fail" ] && now="DOWN:$fail"
prev=$(cat "$STATE" 2>/dev/null || echo "HEALTHY")
echo "$now" > "$STATE"
[ "$now" = "$prev" ] && exit 0 # no state change -> no alert

if [ "$now" = "HEALTHY" ]; then
  msg="recovered: truetick.gg is healthy again"
else
  msg="DOWN: truetick.gg —$fail"
fi
echo "$(date -u +%FT%TZ) $msg"

# Discord is the only alert channel (ADR-0058). The URL comes from the
# box-local $WEBHOOK_FILE if it exists, else from ALERT_DISCORD_WEBHOOK in
# .env.prod — the same variable the control-plane's own alerts use, so a box
# with alerts wired needs nothing extra here. That fallback is what actually
# makes this alert land: no box ever had $WEBHOOK_FILE, so until 2026-07-30
# every state change from this script went out as email only.
WEBHOOK=$(cat "$WEBHOOK_FILE" 2>/dev/null || true)
[ -n "$WEBHOOK" ] || WEBHOOK=$(grep '^ALERT_DISCORD_WEBHOOK=' .env.prod 2>/dev/null | cut -d= -f2-)
if [ -n "$WEBHOOK" ]; then
  curl -s -m 10 -H 'Content-Type: application/json' \
    -d "{\"content\":\"$msg\"}" "$WEBHOOK" >/dev/null || true
else
  echo "healthcheck: no alert channel (ALERT_DISCORD_WEBHOOK unset, $WEBHOOK_FILE absent) — log only" >&2
fi
