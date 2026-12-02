#!/usr/bin/env bash
set -euo pipefail
here="$(cd "$(dirname "$0")/.." && pwd)"
cl="$here/changelog.sh"
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
cd "$tmp"; git init -q; git config user.email t@t; git config user.name t
git commit -q --allow-empty -m "init"
git commit -q --allow-empty -m "feat(api): add widget endpoint"
git commit -q --allow-empty -m "fix(billing): off-by-one in meter"
git commit -q --allow-empty -m "chore: bump dep"

out="$(bash "$cl" notes HEAD~3..HEAD)"
echo "$out" | grep -q "### Features" || { echo "FAIL: no Features header"; echo "$out"; exit 1; }
echo "$out" | grep -q "add widget endpoint" || { echo "FAIL: feat line missing"; exit 1; }
echo "$out" | grep -q "### Fixes" || { echo "FAIL: no Fixes header"; exit 1; }
echo "$out" | grep -q "off-by-one in meter" || { echo "FAIL: fix line missing"; exit 1; }
echo "PASS"
