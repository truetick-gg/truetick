#!/usr/bin/env bash
# Copies the Help Center articles into the assistant's embedded corpus.
# go:embed cannot reach web/, so the assistant carries a copy; helpdocs_test.go
# fails when the copy drifts and prints this command.
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
dst="$root/internal/assistant/helpdocs/content"
rm -rf "$dst" && mkdir -p "$dst"
cp "$root"/web/content/help/*.md "$dst"/
echo "synced $(ls "$dst" | wc -l) articles"
