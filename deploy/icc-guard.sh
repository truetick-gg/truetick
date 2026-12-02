#!/usr/bin/env bash
# R-N1 / ADR-0101: game containers on docker0 must not reach each other. A
# plugin on one server could otherwise dial a neighbour's container IP — its
# RCON, its JMX exporter, its game port, any port a plugin opens. What the
# platform itself uses never goes container-to-container: the control plane
# reaches RCON and JMX on 127.0.0.1, a Velocity proxy dials the edge on
# 172.17.0.1, MariaDB is a host process — all through the host, which this
# leaves alone.
#
# Three things make the block, and this script enforces all three,
# idempotently:
#   1. br_netfilter loaded — without it, frames bridged between two ports of
#      docker0 never reach iptables, and step 3 matches nothing (DEV,
#      2026-09-24: the rule alone did not stop a neighbour);
#   2. net.bridge.bridge-nf-call-iptables = 1 (ip6tables and arptables are
#      held at 0: docker0 has no IPv6, and nothing else needs the extra
#      filtering);
#   3. DOCKER-USER: -i docker0 -o docker0 -j DROP — Docker's hook for user
#      rules, evaluated before its own FORWARD rules and never modified by it.
# /etc/modules-load.d and /etc/sysctl.d carry 1 and 2 across a reboot (the
# runbook installs them); a reboot empties iptables, so 3 is re-added by the
# @reboot run.
#
# NEVER undo 1 with `modprobe -r br_netfilter`: it also unloads the bridge
# module when nothing else holds it, which deletes docker0 and every other
# bridge — every container on the box loses its network (DEV, 2026-09-24
# 22:45–22:47Z: status.truetick.gg went down with it). The rollback is in
# docs/ops/deploy.md §icc.
#
# Usage (as the box user; it uses sudo -n, and docker for --probe):
#   icc-guard.sh               enforce; page Discord when something was missing
#                              (drift) or when it cannot be restored
#   icc-guard.sh --boot        enforce after a reboot: wait for Docker's
#                              DOCKER-USER chain and add the rule without paging
#                              — unless more than the rule was missing, i.e.
#                              modules-load.d or sysctl.d did not apply
#   icc-guard.sh --check       change nothing; exit 1 when anything is missing
#   icc-guard.sh --probe mc_x  prove it live against running container mc_x (see
#                              deploy.md §icc); starts one throwaway busybox
# Cron: @reboot /srv/mchost/repo/deploy/icc-guard.sh --boot >> /srv/mchost/icc-guard.log 2>&1
#       */5 * * * * /srv/mchost/repo/deploy/icc-guard.sh >> /srv/mchost/icc-guard.log 2>&1
set -uo pipefail
RULE=(-i docker0 -o docker0 -j DROP)
STATE=/srv/mchost/.icc-guard-state
LOCK=/srv/mchost/.icc-guard.lock
mode=enforce
case "${1:-}" in
  "") ;;
  --boot) mode=boot ;;
  --check) mode=check ;;
  --probe) mode=probe ;;
  *) echo "usage: icc-guard.sh [--boot|--check|--probe <container>]" >&2; exit 2 ;;
esac

# Name the node the way the rest of the platform does (the offsite scripts'
# rule): hostname -s is OVH's default and cannot tell na-3 from eu-2. Agents
# carry config.agent.yaml, the control box config.prod.yaml; each file is read
# on its own (awk stops at a missing one) and a trailing comment cut. The
# hostname goes along: the DEV box's config names itself na-1.
NODE=""
for f in /srv/mchost/repo/config.agent.yaml /srv/mchost/repo/config.prod.yaml; do
  [ -r "$f" ] || continue
  NODE=$(awk -F': *' '/^nodeId:/ {sub(/[[:space:]]*#.*/, "", $2); gsub(/"/, "", $2); print $2; exit}' "$f")
  # A control config without nodeId is na-1: the control plane's own default
  # (cmd/controlplane/config.go).
  [ -z "$NODE" ] && [ "${f##*/}" = config.prod.yaml ] && NODE=na-1
  [ -n "$NODE" ] && break
done
NODE="${NODE:-?} ($(hostname -s))"

# Discord only (ADR-0058): /srv/mchost/alert-webhook if present, else
# ALERT_DISCORD_WEBHOOK — in .env.prod on the control box, .env on agents.
notify() {
  msg="$1"
  echo "$(date -u +%FT%TZ) $msg"
  url=""
  [ -s /srv/mchost/alert-webhook ] && url=$(cat /srv/mchost/alert-webhook)
  [ -n "$url" ] || url=$(grep -h '^ALERT_DISCORD_WEBHOOK=' /srv/mchost/repo/.env.prod /srv/mchost/repo/.env 2>/dev/null | tail -1 | cut -d= -f2-)
  if [ -n "$url" ]; then
    curl -s -m 10 -H 'Content-Type: application/json' -d "{\"content\":\"$msg\"}" "$url" >/dev/null || true
  else
    echo "$(date -u +%FT%TZ) icc-guard [$NODE]: no alert channel (no /srv/mchost/alert-webhook, no ALERT_DISCORD_WEBHOOK) — the line above paged nobody"
  fi
}

# What is missing, space-separated. The module is read from sysfs, not from
# `lsmod | grep -q`: under pipefail grep's early exit makes lsmod die of
# SIGPIPE once its output passes 4 KiB, and a loaded module reads as missing.
missing() {
  m=""
  [ -d /sys/module/br_netfilter ] || m="$m br_netfilter"
  [ "$(cat /proc/sys/net/bridge/bridge-nf-call-iptables 2>/dev/null)" = 1 ] || m="$m bridge-nf-call-iptables"
  sudo -n iptables -C DOCKER-USER "${RULE[@]}" 2>/dev/null || m="$m docker-user-rule"
  echo "$m"
}

if [ "$mode" = probe ]; then
  # Live proof against a running container. Positive control first: the
  # host reaches its port (host→container is not FORWARD, so the rule leaves
  # it alone) — without that, a neighbour's failure proves nothing. Then a
  # throwaway container must TIME OUT on the same port; a quick refusal is
  # not isolation, it is a port that does not answer.
  c="${2:?usage: icc-guard.sh --probe <running container>}"
  ip=$(docker inspect -f '{{.NetworkSettings.Networks.bridge.IPAddress}}' "$c" 2>/dev/null)
  [ -n "$ip" ] || { echo "probe: $c is not running on docker0 — pick a running server"; exit 2; }
  port=""
  for p in 25565 25577; do
    docker inspect -f '{{range $k, $v := .Config.ExposedPorts}}{{$k}} {{end}}' "$c" | grep -qw "$p/tcp" && { port=$p; break; }
  done
  [ -n "$port" ] || { echo "probe: $c exposes neither 25565 nor 25577"; exit 2; }
  timeout 3 bash -c "</dev/tcp/$ip/$port" 2>/dev/null \
    || { echo "probe: the host cannot reach $c ($ip:$port) either — still booting? pick another server"; exit 2; }
  s=$(date +%s)
  docker run --rm busybox nc -w 3 -z "$ip" "$port" >/dev/null 2>&1; rc=$?
  d=$(( $(date +%s) - s ))
  mdb="no MariaDB on this host"
  if sudo -n ss -ltn 2>/dev/null | grep -q ':3306 '; then
    docker run --rm busybox nc -w 3 -z 172.17.0.1 3306 >/dev/null 2>&1 && mdb="host MariaDB reachable" || mdb="host MariaDB NOT reachable"
  fi
  net=$(docker run --rm busybox sh -c 'wget -q -T 5 -O - http://1.1.1.1 >/dev/null 2>&1 && echo ok || echo FAIL')
  if [ "$rc" = 0 ]; then echo "probe [$NODE]: NOT ISOLATED — a neighbour reached $c $ip:$port; $mdb; internet $net"; exit 1; fi
  if [ "$d" -ge 3 ]; then echo "probe [$NODE]: isolated — the host reaches $c $ip:$port, a neighbour times out; $mdb; internet $net"; exit 0; fi
  echo "probe [$NODE]: inconclusive — a neighbour was refused in ${d}s, not timed out; $mdb; internet $net"; exit 2
fi

before=$(missing)
if [ "$mode" = check ]; then
  if [ -z "$before" ]; then echo "icc-guard [$NODE]: container isolation in place"; exit 0; fi
  echo "icc-guard [$NODE]: MISSING:$before"; exit 1
fi

# One run at a time: the @reboot run may wait minutes for Docker while */5
# fires — two runs would race the -C/-I pair into a duplicate rule and page a
# reboot as a failure. The boot run waits for the lock; a periodic run that
# finds it taken leaves the work to the one holding it.
exec 9>>"$LOCK"
if [ "$mode" = boot ]; then flock -w 330 9; else flock -n 9 || exit 0; fi
before=$(missing)
prev=$(cat "$STATE" 2>/dev/null || echo OK)
if [ -z "$before" ]; then
  [ "$prev" = OK ] || notify "✅ icc-guard [$NODE]: container isolation is in place again"
  echo OK > "$STATE"; exit 0
fi

if [ "$mode" = boot ]; then
  # Docker creates DOCKER-USER when it starts; give it up to five minutes.
  for _ in $(seq 1 60); do sudo -n iptables -S DOCKER-USER >/dev/null 2>&1 && break; sleep 5; done
fi
sudo -n modprobe br_netfilter
sudo -n sysctl -qw net.bridge.bridge-nf-call-iptables=1 net.bridge.bridge-nf-call-ip6tables=0 net.bridge.bridge-nf-call-arptables=0
sudo -n iptables -C DOCKER-USER "${RULE[@]}" 2>/dev/null || sudo -n iptables -I DOCKER-USER "${RULE[@]}"

after=$(missing)
if [ -n "$after" ]; then
  # Paged once per state, like healthcheck.sh: a Docker that stays down
  # would otherwise page every five minutes.
  [ "$prev" = "FAIL:$after" ] || notify "⚠️ icc-guard [$NODE]: game containers can reach each other — could not restore:$after (was missing:$before)"
  echo "FAIL:$after" > "$STATE"; exit 1
fi
echo OK > "$STATE"
if [ "$mode" = boot ] && [ "$before" = " docker-user-rule" ]; then
  echo "$(date -u +%FT%TZ) icc-guard [$NODE]: rule added after boot"
  exit 0
fi
notify "⚠️ icc-guard [$NODE]: container isolation was missing ($before) — restored"
