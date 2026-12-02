#!/usr/bin/env bash
# Box-local hardware/disk watch for EVERY node (control and agents). It pages
# what no other probe on the fleet sees:
#   - a degraded or inactive md RAID array, or a member marked (F). na-3 lost
#     nvme0 on 2026-09-06 and ran on one disk for 40 days unnoticed: mdmonitor
#     mails `root`, which reaches nobody, and nothing else read /proc/mdstat;
#   - an NVMe controller that is not `live`. Measured on na-3 2026-10-16, 40 days
#     after the failure: /sys/class/nvme/nvme0 is still there with state=dead —
#     a second signal next to md, not a replacement (a controller the kernel
#     removes outright vanishes from sysfs; md still pages that one);
#   - the data disk filling up on an AGENT node. eu-2 reached 100% (1.2 GB free,
#     below the 2048 MB minFreeDiskMb gate, so no server there could wake) with
#     no page: healthcheck.sh watches disk on the control box only. On the
#     control box this check is skipped — healthcheck.sh already pages it.
#
# Pages once per state change, then again every 24 h while a problem stays —
# a page nobody acted on must not go quiet for 40 days. Recovery pages once.
# A page Discord did not accept is retried on the next run, not recorded.
# Disk clears only 3 points below the threshold, so a box hovering at it does
# not flap.
#
# Usage (as the box user; reads only, no sudo):
#   node-health.sh           check and page Discord on change / daily while bad
#   node-health.sh --check   print the state, never page; exit 1 when bad
# Cron: */10 * * * * /srv/mchost/repo/deploy/node-health.sh >> /srv/mchost/node-health.log 2>&1
set -uo pipefail
STATE=${NODE_HEALTH_STATE:-/srv/mchost/.node-health-state}
REPAGE_SEC=86400
DISK_HYST=3
# Overridable only so the parsing can be exercised against captured inputs.
MDSTAT=${NODE_HEALTH_MDSTAT:-/proc/mdstat}
NVME_SYS=${NODE_HEALTH_NVME_SYS:-/sys/class/nvme}
DF_PATH=${NODE_HEALTH_DF_PATH:-/srv/mchost}
mode=watch
case "${1:-}" in
  "") ;;
  --check) mode=check ;;
  *) echo "usage: node-health.sh [--check]" >&2; exit 2 ;;
esac

# Node naming and the alert channel follow icc-guard.sh: hostname -s is OVH's
# default and cannot tell na-3 from eu-2.
NODE="" CONTROL=0
for f in /srv/mchost/repo/config.agent.yaml /srv/mchost/repo/config.prod.yaml; do
  [ -r "$f" ] || continue
  NODE=$(awk -F': *' '/^nodeId:/ {sub(/[[:space:]]*#.*/, "", $2); gsub(/"/, "", $2); print $2; exit}' "$f")
  if [ "${f##*/}" = config.prod.yaml ]; then CONTROL=1; [ -z "$NODE" ] && NODE=na-1; fi
  [ -n "$NODE" ] && break
done
NODE="${NODE:-?} ($(hostname -s))"

# Discord only (ADR-0058): /srv/mchost/alert-webhook if present, else
# ALERT_DISCORD_WEBHOOK — in .env.prod on the control box, .env on agents.
# Returns non-zero when the page did not land, so the caller keeps the old
# state and the next run tries again.
notify() {
  msg="$1"
  url=""
  [ -s /srv/mchost/alert-webhook ] && url=$(cat /srv/mchost/alert-webhook)
  [ -n "$url" ] || url=$(grep -h '^ALERT_DISCORD_WEBHOOK=' /srv/mchost/repo/.env.prod /srv/mchost/repo/.env 2>/dev/null | tail -1 | cut -d= -f2-)
  if [ -z "$url" ]; then
    echo "$(date -u +%FT%TZ) $msg"
    echo "$(date -u +%FT%TZ) node-health [$NODE]: no alert channel (no /srv/mchost/alert-webhook, no ALERT_DISCORD_WEBHOOK) — the line above paged nobody"
    return 0
  fi
  if curl -fsS -m 10 -o /dev/null -H 'Content-Type: application/json' -d "{\"content\":\"$msg\"}" "$url"; then
    echo "$(date -u +%FT%TZ) $msg"
  else
    echo "$(date -u +%FT%TZ) notify FAILED (will retry next run): $msg"
    return 1
  fi
}

# Previous state: "<problems>|<epoch of last page>".
prev=$(cat "$STATE" 2>/dev/null || echo "|0")
prev_p="${prev%|*}" prev_t="${prev##*|}"

problems() {
  p=""
  if [ -r "$MDSTAT" ]; then
    # Member map: the bracket of U/_ after "[n/m]"; any "_" is a missing or
    # failed member. Also an inactive array (no map line at all) and any
    # member marked (F) — a failed spare leaves the map at [UU].
    p="$p$(awk '
      /^md[0-9]+ :/ { md = $1; if ($3 == "inactive") printf " raid:%s=inactive", md; else if ($0 ~ /\(F\)/ ) failed[md] = 1 }
      /\[[0-9]+\/[0-9]+\] \[[U_]+\]/ { if ($NF ~ /_/) { printf " raid:%s%s", md, $NF; shown[md] = 1 } }
      END { for (m in failed) if (!(m in shown)) printf " raid:%s=failed-member", m }
    ' "$MDSTAT")"
  fi
  for c in "$NVME_SYS"/nvme*; do
    [ -r "$c/state" ] || continue
    st=$(cat "$c/state" 2>/dev/null)
    [ "$st" = live ] || p="$p nvme:${c##*/}=${st:-unknown}"
  done
  if [ "$CONTROL" = 0 ]; then
    pct=$(grep -h '^DISK_ALERT_PCT=' /srv/mchost/repo/.env 2>/dev/null | tail -1 | cut -d= -f2- | cut -d'#' -f1 | tr -dc '0-9')
    : "${pct:=90}"
    read -r use avail < <(df -P -BM "$DF_PATH" 2>/dev/null | awk 'NR==2 {gsub(/%/, "", $5); gsub(/M/, "", $4); print $5, $4}')
    if [ -n "${use:-}" ]; then
      # Hysteresis: once paged, disk stays a problem until it is DISK_HYST
      # points below the threshold.
      lim=$pct
      case "$prev_p" in *disk:*) lim=$((pct - DISK_HYST)) ;; esac
      [ "$use" -ge "$lim" ] && p="$p disk:${use}%(${avail}MB free)"
    fi
  fi
  echo "$p"
}

now=$(problems)
if [ "$mode" = check ]; then
  if [ -z "$now" ]; then echo "node-health [$NODE]: ok"; exit 0; fi
  echo "node-health [$NODE]: BAD:$now"; exit 1
fi

# Atomic: on a full disk a truncating `>` would leave an empty state, and an
# empty state pages on every run.
save() { printf '%s|%s\n' "$1" "$2" > "$STATE.tmp" && mv -f "$STATE.tmp" "$STATE"; }
# Disk "% / MB free" drifts every run, so the change test strips the numbers.
key() { echo "$1" | sed -E 's/disk:[^ ]*/disk/g'; }
t=$(date +%s)
if [ -z "$now" ]; then
  if [ -n "$prev_p" ]; then
    notify "✅ node-health [$NODE]: back to normal (was:$prev_p)" || exit 0
  fi
  save "" "$t"; exit 0
fi
if [ "$(key "$now")" != "$(key "$prev_p")" ]; then
  notify "⚠️ node-health [$NODE]:$now" && save "$now" "$t"
elif [ $((t - ${prev_t:-0})) -ge "$REPAGE_SEC" ]; then
  notify "⚠️ node-health [$NODE]: STILL$now" && save "$now" "$t"
else
  save "$now" "${prev_t:-0}"
fi
exit 1
