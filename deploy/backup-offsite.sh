#!/usr/bin/env bash
# Off-site, encrypted backup of the DISASTER-RECOVERY set to Cloudflare R2:
#   - mchost DB dump (accounts/wallets/ledger = money; FATAL if it fails)
#   - umami DB dump (analytics; best-effort)
#   - .env.prod (all secrets) + config.prod.yaml
# These are everything needed to rebuild the ACCOUNTS/MONEY side from scratch.
#
# Customer WORLDS are opt-in (OFFSITE_INCLUDE_WORLDS=true): when enabled, the
# latest local snapshot of each server is encrypted and mirrored to a worlds/
# prefix (one file per server, refreshed daily, older revisions overwritten).
# Default OFF because worlds can blow past R2's 10 GB free tier — the operator
# turns it on after checking sizes / moving to R2 paid. A per-file cap
# (OFFSITE_WORLDS_MAX_MB, def 25600) skips oversized snapshots, logs the skip AND
# pages Discord, so coverage is never silently partial — the log line alone was
# not enough (2026-08-21: three paying customers' mirrors sat 1-2 weeks stale on
# the agent nodes because only the log knew). Without this, a dead data disk loses
# every world since the last (same-disk) local snapshot — unrecoverable.
#
# The bundle is gpg-symmetric-encrypted (AES256) BEFORE it leaves the box, so the
# money DB and secrets are never stored in plaintext off-site.
#
# !!! THE GPG PASSPHRASE LIVES ONLY IN .env.prod ON THIS BOX. If the box dies you
# !!! still need it to DECRYPT these backups. Keep BACKUP_GPG_PASSPHRASE in an
# !!! off-box password manager too — an unrecoverable backup is not a backup.
#
# Config-gated: inert (exit 0) until R2_* and BACKUP_GPG_PASSPHRASE are set in
# .env.prod, so it is safe to deploy before the operator finishes onboarding.
#
# Cron: 0 4 * * * /srv/mchost/repo/deploy/backup-offsite.sh   (after backup-db.sh)
# Check: /srv/mchost/repo/deploy/backup-offsite.sh --check    (validate, no upload)
set -uo pipefail
cd "$(dirname "$0")/.."

getenv() { { grep -h "^$1=" .env.prod 2>/dev/null | tail -1 | cut -d= -f2-; } || true; }

R2_KEY=$(getenv R2_ACCESS_KEY_ID)
R2_SECRET=$(getenv R2_SECRET_ACCESS_KEY)
GPG_PASS=$(getenv BACKUP_GPG_PASSPHRASE)
R2_ENDPOINT=$(getenv R2_ENDPOINT)
R2_BUCKET=$(getenv R2_BUCKET)
RETAIN_DAYS=$(getenv OFFSITE_RETAIN_DAYS)
: "${R2_ENDPOINT:?set R2_ENDPOINT to https://<account-id>.r2.cloudflarestorage.com}"
: "${R2_BUCKET:=backup}"
: "${RETAIN_DAYS:=30}"

if [ -z "$R2_KEY" ] || [ -z "$R2_SECRET" ] || [ -z "$GPG_PASS" ]; then
  echo "offsite backup: not configured (R2_ACCESS_KEY_ID/R2_SECRET_ACCESS_KEY/BACKUP_GPG_PASSPHRASE absent in .env.prod) — skipping"
  exit 0
fi
command -v rclone >/dev/null || { echo "offsite backup: rclone not installed" >&2; exit 1; }
command -v gpg    >/dev/null || { echo "offsite backup: gpg not installed" >&2; exit 1; }

# rclone S3 remote "R2" entirely from env — no config file, creds never on argv.
export RCLONE_CONFIG_R2_TYPE=s3
export RCLONE_CONFIG_R2_PROVIDER=Cloudflare
export RCLONE_CONFIG_R2_ACCESS_KEY_ID="$R2_KEY"
export RCLONE_CONFIG_R2_SECRET_ACCESS_KEY="$R2_SECRET"
export RCLONE_CONFIG_R2_ENDPOINT="$R2_ENDPOINT"
export RCLONE_CONFIG_R2_NO_CHECK_BUCKET=true
export RCLONE_CONFIG_R2_ACL=private

DEST="R2:${R2_BUCKET}/recovery"

# notify mirrors healthcheck.sh: Discord only (ADR-0058) — webhook URL from the
# box-local /srv/mchost/alert-webhook file if present, else ALERT_DISCORD_WEBHOOK
# in .env.prod. No email rail: the Resend free quota is customer mail's.
notify() {
  local msg="$1"
  echo "$(date -u +%FT%TZ) $msg" >&2
  local wh=/srv/mchost/alert-webhook
  local url=""
  [ -s "$wh" ] && url=$(cat "$wh")
  [ -n "$url" ] || url=$(getenv ALERT_DISCORD_WEBHOOK)
  if [ -n "$url" ]; then
    curl -s -m 10 -H 'Content-Type: application/json' -d "{\"content\":\"$msg\"}" "$url" >/dev/null || true
  fi
}

if [ "${1:-}" = "--check" ]; then
  # Validate connectivity + decrypt round-trip without touching the live backup set.
  echo "offsite backup --check: listing $DEST ..."
  rclone lsd "R2:${R2_BUCKET}" >/dev/null || { echo "rclone cannot reach R2 bucket '$R2_BUCKET' — check keys/endpoint" >&2; exit 1; }
  probe=$(mktemp); echo "truetick-r2-probe $(date -u +%FT%TZ)" >"$probe"
  gpg --batch --yes --pinentry-mode loopback --passphrase-fd 3 -c --cipher-algo AES256 -o "$probe.gpg" "$probe" 3<<<"$GPG_PASS"
  rclone copyto "$probe.gpg" "$DEST/_probe.tar.gz.gpg"
  rclone cat "$DEST/_probe.tar.gz.gpg" | gpg --batch --yes --pinentry-mode loopback --passphrase-fd 3 -d 3<<<"$GPG_PASS" 2>/dev/null | grep -q truetick-r2-probe \
    && echo "offsite backup --check: OK (upload + encrypted round-trip verified)" \
    || { echo "offsite backup --check: round-trip FAILED" >&2; rm -f "$probe" "$probe.gpg"; exit 1; }
  rclone deletefile "$DEST/_probe.tar.gz.gpg" || true
  rm -f "$probe" "$probe.gpg"
  exit 0
fi

TS=$(date -u +%Y%m%d-%H%M%S)
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
BUNDLE="$WORK/recovery-$TS"
mkdir -p "$BUNDLE"

run() { # run a backup step; fatal on failure with an alert
  if ! "$@"; then notify "offsite backup FAILED: step '$*'"; exit 1; fi
}

# 1) DB dumps straight into the bundle (consistent point-in-time snapshot).
dump() { # dump <db> <fatal:1|0>
  local db=$1 fatal=$2
  local out="$BUNDLE/$db.sql.gz" # separate decl: `local` expands all RHS before assigning, so $db must already be set (set -u)
  if ! docker compose --env-file .env.prod -f compose.prod.yml exec -T postgres pg_dump -U mchost "$db" | gzip >"$out"; then
    [ "$fatal" = 1 ] && return 1 || { echo "warn: $db dump failed (non-fatal)"; rm -f "$out"; return 0; }
  fi
  if [ "$fatal" = 1 ] && [ "$(stat -c%s "$out")" -lt 1024 ]; then echo "$db dump suspiciously small" >&2; return 1; fi
}
run dump mchost 1
dump umami 0 || true

# 2) Secrets + config — the rest of the rebuild set.
cp -p .env.prod "$BUNDLE/" 2>/dev/null || { notify "offsite backup FAILED: .env.prod missing"; exit 1; }
[ -f config.prod.yaml ] && cp -p config.prod.yaml "$BUNDLE/"
docker compose --env-file .env.prod -f compose.prod.yml exec -T postgres \
  psql -U mchost -tAc 'select max(version_id) from goose_db_version' mchost >"$BUNDLE/db-schema-version.txt" 2>/dev/null || true

# 3) Pack, encrypt, upload.
ARCHIVE="$WORK/recovery-$TS.tar.gz"
run tar -czf "$ARCHIVE" -C "$WORK" "recovery-$TS"
ENC="$ARCHIVE.gpg"
run gpg --batch --yes --pinentry-mode loopback --passphrase-fd 3 -c --cipher-algo AES256 -o "$ENC" "$ARCHIVE" 3<<<"$GPG_PASS"
if [ "$(stat -c%s "$ENC")" -lt 1024 ]; then notify "offsite backup FAILED: encrypted bundle too small"; exit 1; fi
run rclone copyto "$ENC" "$DEST/recovery-$TS.tar.gz.gpg"

# 4) Retention: drop encrypted bundles older than RETAIN_DAYS.
rclone delete --min-age "${RETAIN_DAYS}d" "$DEST/" 2>/dev/null || true

echo "offsite backup: uploaded $DEST/recovery-$TS.tar.gz.gpg ($(stat -c%s "$ENC") bytes), retention ${RETAIN_DAYS}d"

# 5) Customer worlds (opt-in). Mirror the latest local snapshot of each server,
# encrypted, to a worlds/ prefix — one file per server, overwritten daily so
# storage stays bounded to the current world set (not a growing history). Skips
# snapshots larger than the per-file cap, logs the skip AND pages Discord — a
# log line alone is not "no silent gaps", it is a gap nobody reads.
INCLUDE_WORLDS=$(getenv OFFSITE_INCLUDE_WORLDS)
if [ "${INCLUDE_WORLDS:-}" = "true" ] || [ "${INCLUDE_WORLDS:-}" = "1" ]; then
  WORLDS_DIR=$(getenv OFFSITE_WORLDS_DIR); : "${WORLDS_DIR:=/srv/mchost/backups}"
  # Raised 2048 -> 25600 on 2026-08-21: a cap a growing world crosses on its own
  # is a silent data-loss switch, and it had already fired across the fleet.
  MAX_MB=$(getenv OFFSITE_WORLDS_MAX_MB); : "${MAX_MB:=25600}"
  DEST_WORLDS="R2:${R2_BUCKET}/worlds"
  if [ ! -d "$WORLDS_DIR" ]; then
    echo "offsite worlds: OFFSITE_WORLDS_DIR '$WORLDS_DIR' not found — nothing to mirror" >&2
  else
    up=0 skip=0 bytes=0
    for sdir in "$WORLDS_DIR"/*/; do
      [ -d "$sdir" ] || continue
      sid=$(basename "$sdir")
      latest=$(ls -1t "$sdir"*.tar.gz 2>/dev/null | head -1)
      [ -n "$latest" ] || continue
      sz=$(stat -c%s "$latest")
      if [ "$sz" -gt $((MAX_MB * 1024 * 1024)) ]; then
        echo "offsite worlds: SKIP $sid — snapshot $((sz/1024/1024))MB > cap ${MAX_MB}MB (raise OFFSITE_WORLDS_MAX_MB to include)" >&2
        skip=$((skip + 1)); continue
      fi
      enc="$WORK/$sid.tar.gz.gpg"
      if ! gpg --batch --yes --pinentry-mode loopback --passphrase-fd 3 -c --cipher-algo AES256 -o "$enc" "$latest" 3<<<"$GPG_PASS"; then
        echo "offsite worlds: encrypt failed for $sid — skipping" >&2; skip=$((skip + 1)); continue
      fi
      if rclone copyto "$enc" "$DEST_WORLDS/$sid.tar.gz.gpg"; then
        up=$((up + 1)); bytes=$((bytes + sz))
      else
        echo "offsite worlds: upload failed for $sid" >&2; skip=$((skip + 1))
      fi
      rm -f "$enc"
    done
    # Orphaned backup dirs (docs/ops/deploy.md §orphans) — same as
    # deploy/backup-offsite-agent.sh: a create moves a leftover <backupRoot>/<id>
    # aside to <backupRoot>/.orphans/<id>-<UTC stamp>, the free-tier reaper sets
    # the backup it keeps aside to .orphans/<id>-reaped-<UTC stamp> at the reap,
    # and the glob above skips dot dirs, while the reap email promises an offsite
    # copy. Each orphan's latest archive goes ONCE to orphans/<name>.tar.gz.gpg —
    # not worlds/<id>, which belongs to whichever server holds the id now.
    # Nothing is deleted, on the box or in R2.
    DEST_ORPHANS="R2:${R2_BUCKET}/orphans"
    oup=0 oskip=0
    if [ -d "$WORLDS_DIR/.orphans" ]; then
      if [ ! -r "$WORLDS_DIR/.orphans" ] || [ ! -x "$WORLDS_DIR/.orphans" ]; then
        echo "offsite worlds: $WORLDS_DIR/.orphans is not readable — orphans NOT mirrored" >&2; oskip=1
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
            echo "offsite worlds: SKIP orphan $oname — $((osz/1024/1024))MB > cap ${MAX_MB}MB" >&2; oskip=$((oskip + 1)); continue
          fi
          oenc="$WORK/orphan-$oname.tar.gz.gpg"
          if gpg --batch --yes --pinentry-mode loopback --passphrase-fd 3 -c --cipher-algo AES256 -o "$oenc" "$olatest" 3<<<"$GPG_PASS" \
            && rclone copyto "$oenc" "$DEST_ORPHANS/$oname.tar.gz.gpg"; then
            oup=$((oup + 1))
          else
            echo "offsite worlds: mirror failed for orphan $oname" >&2; oskip=$((oskip + 1))
          fi
          rm -f "$oenc"
        done
      fi
    fi
    msg="offsite worlds: mirrored $up server(s) (~$((bytes/1024/1024))MB source), $skip skipped"
    [ $((oup + oskip)) -gt 0 ] && msg="$msg; orphans: $oup mirrored, $oskip not"
    echo "$msg"
    { [ "$skip" -gt 0 ] || [ "$oskip" -gt 0 ]; } && notify "$msg"
  fi
fi
