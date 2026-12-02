#!/usr/bin/env bash
set -euo pipefail
here="$(cd "$(dirname "$0")/.." && pwd)"
smoke="$here/smoke.sh"
# Pick a free ephemeral port so re-runs don't collide with a stale server.
port=$(python -c "import socket; s=socket.socket(); s.bind(('',0)); p=s.getsockname()[1]; s.close(); print(p)")

# Create a temp dir with minimal files so python http.server returns 200 for both
# / and /dashboard (matching what smoke.sh expects from a live deployment).
tmpdir="$(mktemp -d)"
echo "ok" > "$tmpdir/index.html"
# Create 'dashboard' as a plain file so python serves it with 200 (not 301 dir-redirect)
echo "ok" > "$tmpdir/dashboard"

(cd "$tmpdir" && python -m http.server "$port" >/dev/null 2>&1) &
srv=$!; trap 'kill $srv 2>/dev/null || true; rm -rf "$tmpdir" 2>/dev/null || true' EXIT
sleep 1

bash "$smoke" "http://127.0.0.1:$port" || { echo "FAIL: smoke red on live server"; exit 1; }
if bash "$smoke" "http://127.0.0.1:9" 2>/dev/null; then echo "FAIL: smoke green on dead port"; exit 1; fi
echo "PASS"
