#!/usr/bin/env bash
# Nightly pg_dump of the control-plane DB (accounts/wallets/ledger = money) and
# the umami analytics DB. Separate from M3 world backups.
# Cron: 0 4 * * * /srv/mchost/repo/deploy/backup-db.sh
set -euo pipefail
cd "$(dirname "$0")/.."
DIR=/srv/mchost/db-backups
mkdir -p "$DIR"
TS=$(date +%Y%m%d-%H%M%S)
dump() { # dump <dbname>: gzip dump + refuse to keep an obviously-empty file
  local db=$1 out="$DIR/$1-$TS.sql.gz"
  docker compose --env-file .env.prod -f compose.prod.yml exec -T postgres \
    pg_dump -U mchost "$db" | gzip > "$out"
  if [ "$(stat -c%s "$out")" -lt 1024 ]; then
    echo "db backup FAILED: $out is suspiciously small" >&2
    rm -f "$out"
    return 1
  fi
  echo "db backup: $out"
}
dump mchost
dump umami || true # analytics loss is survivable; money DB failure above is fatal
# retention: keep newest 14 of each
for db in mchost umami; do
  ls -1t "$DIR/$db"-*.sql.gz 2>/dev/null | tail -n +15 | xargs -r rm -f
done
