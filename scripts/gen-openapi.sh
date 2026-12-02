#!/usr/bin/env bash
# gen-openapi.sh — generate the public OpenAPI spec for the developer-docs portal.
#
# 1. buf generate produces the full grpc-gateway swagger (gen/openapi/controlplane.swagger.json).
# 2. gen-public-openapi filters to key-accessible paths only, injecting x-required-scope.
# 3. Output goes to docs-site/public/openapi.json (committed, served by the docs site).
#
# Run from repo root.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
cd "$ROOT"

echo "==> buf generate (full swagger)..."
buf generate --template buf.gen.openapi.yaml

FULL_SPEC="gen/openapi/controlplane.swagger.json"
if [[ ! -f "$FULL_SPEC" ]]; then
  echo "ERROR: $FULL_SPEC not produced by buf generate" >&2
  exit 1
fi

echo "==> filtering to public key-accessible paths..."
mkdir -p docs-site/public
go run ./cmd/gen-public-openapi "$FULL_SPEC" > docs-site/public/openapi.json

# Quick sanity: confirm CreateServer is present, AdminGetStats is absent.
PUBLIC="docs-site/public/openapi.json"
if ! grep -q '"ControlPlane_CreateServer"' "$PUBLIC"; then
  echo "ERROR: CreateServer not found in public spec — check filter logic" >&2
  exit 1
fi
if grep -q '"ControlPlane_AdminGetStats"' "$PUBLIC"; then
  echo "ERROR: AdminGetStats leaked into public spec!" >&2
  exit 1
fi

# The published docs state the size of the public API in prose ("79 operations
# across 72 paths"). Adding one RPC falsifies every one of those sentences at
# once, and nothing used to catch it — five committed files carried "78" for the
# whole life of a branch that shipped the 79th operation.
#
# Note the counting rule: operations = HTTP methods under `paths`, which is what
# the prose means and what a reader of the API Reference sees. This is NOT the
# same as counting `"x-required-scope"`, which this script used to print as if it
# were the public op count — a keyAnyScope operation (WhoAmI) has a security
# requirement but no scope annotation, so that number is one short.
echo "==> checking published counts against the spec..."
if ! command -v node >/dev/null 2>&1; then
  echo "ERROR: node is required to verify the published operation counts" >&2
  exit 1
fi
node scripts/check-openapi-counts.mjs "$PUBLIC" \
  docs-site/pages/api-reference.tsx \
  docs-site/pages/index.mdx \
  docs-site/pages/quickstart.mdx \
  mcp/README.md \
  docs/api/quickstart.md

FULL_OPS=$(grep -c '"operationId"' "$FULL_SPEC" || true)
echo "==> done: $FULL_OPS ops in full spec → docs-site/public/openapi.json"
