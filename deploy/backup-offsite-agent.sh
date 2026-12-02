#!/usr/bin/env bash
# Agent-node offsite worlds mirror. Canonical source for the copy that lives at
# /srv/mchost/offsite/backup-offsite-agent.sh on every agent node (na-2, na-3,
# eu-1..eu-4). Until 2026-08-21 this script existed ONLY as five box-local
# copies with no source of truth, and they drifted: the NA control script
# (deploy/backup-offsite.sh) had grown a Discord `notify` on skip while the
# agent copies had not — so an oversized world silently stopped being mirrored
# and nothing said so. Edit here, then push to the boxes.
#
# Mirrors the latest local snapshot of each server under /srv/mchost/backups to
# R2:<bucket>/worlds/ gpg-encrypted — same layout as deploy/backup-offsite.sh §5
# on the NA control box, so the restore story is one prefix for every region
# (server ids are globally unique). Each backup dir moved aside — by a create,
# or by the free-tier reaper at the reap (/srv/mchost/backups/.orphans/
# <id>-<stamp> and <id>-reaped-<stamp>, docs/ops/deploy.md §orphans) — goes
# ONCE to R2:<bucket>/orphans/<name>.tar.gz.gpg — see the block after the
# worlds loop. A reaped server's backup lives ONLY there, so this copy must be
# on every agent box before a control plane that sets reaped backups aside is
# promoted, or those backups never reach R2.
#
# No DB dump here: an agent box has no postgres — the recovery set (money DB,
# secrets) is NA's job. This script covers WORLDS only.
#
# ⚠️ ONE GENERATION OFF-BOX. Each run overwrites R2:<bucket>/worlds/<id>.tar.gz.gpg,
# so what is off-box is always "last night", never a history. A world that is
# corrupted and then mirrored overwrites the last good copy. Retention/versioning
# is a design decision, not a knob — see docs/ops/fleet.md.
#
# Env: /srv/mchost/offsite/offsite.env (chmod 600):
#   R2_ACCESS_KEY_ID / R2_SECRET_ACCESS_KEY / BACKUP_GPG_PASSPHRASE  (required)
#   R2_ENDPOINT / R2_BUCKET / OFFSITE_WORLDS_MAX_MB                  (optional)
# The GPG passphrase is the SAME as NA's BACKUP_GPG_PASSPHRASE — one off-box
# secret decrypts every backup.
#
# Cron: 30 4 * * * /srv/mchost/offsite/backup-offsite-agent.sh >> /srv/mchost/offsite/offsite.log 2>&1
set -uo pipefail
ENVF=/srv/mchost/offsite/offsite.env
getenv() { { grep -h "^$1=" "$ENVF" 2>/dev/null | tail -1 | cut -d= -f2-; } || true; }

R2_KEY=$(getenv R2_ACCESS_KEY_ID)
R2_SECRET=$(getenv R2_SECRET_ACCESS_KEY)
GPG_PASS=$(getenv BACKUP_GPG_PASSPHRASE)
R2_ENDPOINT=$(getenv R2_ENDPOINT)
R2_BUCKET=$(getenv R2_BUCKET)
MAX_MB=$(getenv OFFSITE_WORLDS_MAX_MB)
: "${R2_ENDPOINT:?set R2_ENDPOINT to https://<account-id>.r2.cloudflarestorage.com}"
: "${R2_BUCKET:=backup}"
# Default cap raised 2048 -> 25600 on 2026-08-21. At 2048 the cap was silently
# freezing exactly the worlds worth protecting: emberbay (eu-1) had not been
# mirrored since 2026-08-07, play and firsmp-truetick-gg (eu-2) since 08-13/08-14,
# and elmsmp (na-2, 18.6 GB) had never been mirrored at all. A cap that a
# growing world crosses on its own is a silent data-loss switch, so it now sits
# far above any live world AND a skip pages Discord (see notify below).
: "${MAX_MB:=25600}"

# notify mirrors deploy/backup-offsite.sh: Discord only (ADR-0058) — webhook URL
# from the box-local /srv/mchost/alert-webhook file if present, else
# ALERT_DISCORD_WEBHOOK in offsite.env.
notify() {
  msg="$1"
  echo "$(date -u +%FT%TZ) $msg" >&2
  wh=/srv/mchost/alert-webhook
  url=""
  [ -s "$wh" ] && url=$(cat "$wh")
  [ -n "$url" ] || url=$(getenv ALERT_DISCORD_WEBHOOK)
  if [ -n "$url" ]; then
    curl -s -m 10 -H 'Content-Type: application/json' -d "{\"content\":\"$msg\"}" "$url" >/dev/null || true
  fi
}

# Name the node the way we name it everywhere else. `hostname -s` on these boxes
# returns OVH's default (nsNNNNNN…), so an alert built from it cannot tell
# na-3 from eu-2 — the same defect class as an alert that does not name the
# server it is about. Fall back to the hostname only if the config is unreadable.
NODE=$(awk -F': *' '/^nodeId:/ {gsub(/"/,"",$2); print $2; exit}' /srv/mchost/repo/config.agent.yaml 2>/dev/null)
: "${NODE:=$(hostname -s)}"

if [ -z "$R2_KEY" ] || [ -z "$R2_SECRET" ] || [ -z "$GPG_PASS" ]; then
  echo "offsite: not configured ($ENVF missing keys) — skipping"; exit 0
fi
command -v rclone >/dev/null || { notify "⚠️ offsite [$NODE]: rclone not installed — worlds are NOT mirrored off-box"; exit 1; }
command -v gpg    >/dev/null || { notify "⚠️ offsite [$NODE]: gpg not installed — worlds are NOT mirrored off-box"; exit 1; }

export RCLONE_CONFIG_R2_TYPE=s3
export RCLONE_CONFIG_R2_PROVIDER=Cloudflare
export RCLONE_CONFIG_R2_ACCESS_KEY_ID="$R2_KEY"
export RCLONE_CONFIG_R2_SECRET_ACCESS_KEY="$R2_SECRET"
export RCLONE_CONFIG_R2_ENDPOINT="$R2_ENDPOINT"
export RCLONE_CONFIG_R2_NO_CHECK_BUCKET=true
export RCLONE_CONFIG_R2_ACL=private

WORLDS_DIR=/srv/mchost/backups
DEST="R2:${R2_BUCKET}/worlds"
WORK=$(mktemp -d); trap 'rm -rf "$WORK"' EXIT

up=0 skip=0 none=0 bytes=0
skipped_ids="" none_ids=""
for sdir in "$WORLDS_DIR"/*/; do
  [ -d "$sdir" ] || continue
  sid=$(basename "$sdir")
  latest=$(ls -1t "$sdir"*.tar.gz 2>/dev/null | head -1)
  if [ -z "$latest" ]; then
    echo "offsite: NO SNAPSHOT for $sid — nothing to mirror (trigger a backup)" >&2
    none=$((none + 1)); none_ids="$none_ids $sid"; continue
  fi
  sz=$(stat -c%s "$latest")
  if [ "$sz" -gt $((MAX_MB * 1024 * 1024)) ]; then
    echo "offsite: SKIP $sid — snapshot $((sz/1024/1024))MB > cap ${MAX_MB}MB" >&2
    skip=$((skip + 1)); skipped_ids="$skipped_ids $sid($((sz/1024/1024))MB)"; continue
  fi
  enc="$WORK/$sid.tar.gz.gpg"
  if ! gpg --batch --yes --pinentry-mode loopback --passphrase-fd 3 -c --cipher-algo AES256 -o "$enc" "$latest" 3<<<"$GPG_PASS"; then
    echo "offsite: encrypt failed for $sid — skipping" >&2
    skip=$((skip + 1)); skipped_ids="$skipped_ids $sid(encrypt-failed)"; continue
  fi
  if rclone copyto "$enc" "$DEST/$sid.tar.gz.gpg"; then
    up=$((up + 1)); bytes=$((bytes + sz))
  else
    echo "offsite: upload failed for $sid" >&2
    skip=$((skip + 1)); skipped_ids="$skipped_ids $sid(upload-failed)"
  fi
  rm -f "$enc"
done

# Orphaned backup dirs (docs/ops/deploy.md §orphans). A create of a server id
# moves whatever it finds at <backupRoot>/<id> aside to
# <backupRoot>/.orphans/<id>-<UTC stamp>, and the free-tier reaper sets the
# backup it keeps aside to <backupRoot>/.orphans/<id>-reaped-<UTC stamp> at the
# reap; the "$WORLDS_DIR"/*/ glob above skips dot dirs. The reap email promises
# that kept copy is retained in our offsite backups. So each orphan's latest
# archive is mirrored ONCE, to orphans/<name>.tar.gz.gpg: its own prefix,
# because worlds/<id> belongs to whichever server holds the id now. Nothing
# writes into .orphans after the move, so an object already there is skipped.
# Nothing here deletes anything, on the box or in R2.
DEST_ORPHANS="R2:${R2_BUCKET}/orphans"
oup=0 oskip=0 oskipped_ids=""
if [ -d "$WORLDS_DIR/.orphans" ]; then
  if [ ! -r "$WORLDS_DIR/.orphans" ] || [ ! -x "$WORLDS_DIR/.orphans" ]; then
    oskip=1; oskipped_ids=" .orphans(unreadable)"
  else
    mirrored=$(rclone lsf --files-only "$DEST_ORPHANS/" 2>/dev/null || true)
    for odir in "$WORLDS_DIR"/.orphans/*/; do
      [ -d "$odir" ] || continue
      oname=$(basename "$odir")
      if printf '%s\n' "$mirrored" | grep -Fxq "$oname.tar.gz.gpg"; then continue; fi
      olatest=$(ls -1t "$odir"*.tar.gz 2>/dev/null | head -1)
      [ -n "$olatest" ] || continue
      osz=$(stat -c%s "$olatest")
      if [ "$osz" -gt $((MAX_MB * 1024 * 1024)) ]; then
        echo "offsite: SKIP orphan $oname — $((osz/1024/1024))MB > cap ${MAX_MB}MB" >&2
        oskip=$((oskip + 1)); oskipped_ids="$oskipped_ids $oname($((osz/1024/1024))MB)"; continue
      fi
      oenc="$WORK/orphan-$oname.tar.gz.gpg"
      if gpg --batch --yes --pinentry-mode loopback --passphrase-fd 3 -c --cipher-algo AES256 -o "$oenc" "$olatest" 3<<<"$GPG_PASS" \
        && rclone copyto "$oenc" "$DEST_ORPHANS/$oname.tar.gz.gpg"; then
        oup=$((oup + 1))
      else
        echo "offsite: mirror failed for orphan $oname" >&2
        oskip=$((oskip + 1)); oskipped_ids="$oskipped_ids $oname(mirror-failed)"
      fi
      rm -f "$oenc"
    done
  fi
fi

msg="offsite [$NODE]: mirrored $up server(s) (~$((bytes/1024/1024))MB source), $skip skipped, $none without snapshots"
if [ $((oup + oskip)) -gt 0 ]; then
  msg="$msg; orphans: $oup mirrored, $oskip not"
fi
echo "$(date -u +%FT%TZ) $msg"
# A skipped or snapshot-less server means a world with NO fresh copy off-box.
# Logging alone is what let three paying customers' mirrors go 1-2 weeks stale
# unnoticed, so this pages Discord instead of trusting anyone to read the log.
# An orphan that could not be mirrored pages too: it may be the only copy a
# reaped free server's owner was promised.
if [ "$skip" -gt 0 ] || [ "$none" -gt 0 ] || [ "$oskip" -gt 0 ]; then
  notify "⚠️ $msg — no fresh off-box copy for:${skipped_ids}${none_ids}${oskipped_ids}"
fi
