#!/usr/bin/env bash
# One-shot repair of root-owned entries inside server data dirs.
#
# WHY: the control-plane and agent run as root inside their containers, so until
# the ownership fix (branch fix/upload-file-ownership) everything our file API
# created under <dataRoot>/<serverID> landed owned by root — while the game
# container writes as its own uid (1000 for itzg images, 2613 for Pumpkin).
# A root-owned FILE is merely unreplaceable; a root-owned DIRECTORY is fatal:
# the game container can no longer create anything inside it. Incident
# 2026-07-29 (titanevents): the first mod upload created /data/mods, so every
# later Modrinth install died with
#   java.nio.file.AccessDeniedException: /data/mods/<jar>.download
# The server would not boot, and the owner could not fix it from the panel
# either — the fix went through the same blocked path.
#
# itzg does NOT repair this: it chowns /data recursively only while the top level
# is still root, so on any server that has booted before, our leftovers stay
# root-owned forever. Hence this sweep, to be run ONCE per node after deploying
# the code fix (new writes are handed over at creation time from then on).
#
# WHAT IT DOES: per server dir, it reads the owner of the dir ITSELF (the game
# uid itzg stamped there) and chowns every entry inside that is owned by root to
# that same owner. It never invents a uid, never touches an entry owned by any
# other uid (a Pumpkin tree stays 2613), and never touches a server dir that is
# itself root-owned (a server that has never booted: itzg will chown it on first
# boot, which is the correct owner-of-record).
#
# USAGE (read-only by default — prints what it WOULD change):
#   bash deploy/fix-data-ownership.sh [dataRoot]
#   APPLY=1 bash deploy/fix-data-ownership.sh [dataRoot]
#
# dataRoot defaults to /srv/mchost/data. Safe to run while servers are running:
# chown does not disturb open file handles. Idempotent.
set -euo pipefail

DATA_ROOT="${1:-/srv/mchost/data}"
APPLY="${APPLY:-0}"

if [[ ! -d "$DATA_ROOT" ]]; then
  echo "fix-data-ownership: no such data root: $DATA_ROOT" >&2
  exit 1
fi

if [[ "$APPLY" == "1" ]]; then
  echo "fix-data-ownership: APPLY mode — root-owned entries WILL be chowned"
else
  echo "fix-data-ownership: dry run (set APPLY=1 to apply)"
fi
echo "fix-data-ownership: data root = $DATA_ROOT"

total_fixed=0
total_skipped_servers=0

for dir in "$DATA_ROOT"/*/; do
  [[ -d "$dir" ]] || continue
  server="$(basename "$dir")"

  owner="$(stat -c '%u:%g' "$dir")"
  if [[ "$owner" == "0:0" ]]; then
    echo "  $server: SKIP — data dir itself is root-owned (never booted; itzg will chown it on first boot)"
    total_skipped_servers=$((total_skipped_servers + 1))
    continue
  fi
  uid="${owner%%:*}"
  gid="${owner##*:}"

  # Count first so the dry run and the apply run report the same number.
  count="$(find "$dir" -uid 0 -printf '.' 2>/dev/null | wc -c)"
  if [[ "$count" == "0" ]]; then
    echo "  $server: clean (owner $owner)"
    continue
  fi

  # Directories are the fatal case — call them out separately.
  dircount="$(find "$dir" -uid 0 -type d -printf '.' 2>/dev/null | wc -c)"
  echo "  $server: $count root-owned entries ($dircount of them directories) -> $owner"
  find "$dir" -uid 0 -type d -printf '      dir: %p\n' 2>/dev/null | head -20

  if [[ "$APPLY" == "1" ]]; then
    find "$dir" -uid 0 -exec chown "$uid:$gid" {} +
    left="$(find "$dir" -uid 0 -printf '.' 2>/dev/null | wc -c)"
    if [[ "$left" != "0" ]]; then
      echo "  $server: FAILED — $left entries still root-owned" >&2
      exit 1
    fi
    echo "  $server: fixed $count entries"
  fi
  total_fixed=$((total_fixed + count))
done

echo "fix-data-ownership: $total_fixed root-owned entries $( [[ "$APPLY" == "1" ]] && echo 'fixed' || echo 'would be fixed'), $total_skipped_servers server dir(s) skipped"
