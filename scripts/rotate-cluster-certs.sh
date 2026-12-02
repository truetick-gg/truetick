#!/usr/bin/env bash
# rotate-cluster-certs.sh — regenerate the cluster mTLS CA + per-node leaf certs
# (M-11, ADR-0027/cluster authz). This is the cluster's REVOCATION mechanism: the
# cert chain has no CRL/OCSP, so a leaked leaf key is contained by rotating the CA
# (which invalidates every old leaf at once) and re-issuing short-lived leaves.
#
# Two modes:
#   --leaves-only   re-issue leaves under the EXISTING CA (routine renewal before
#                   short-lived leaves expire; does NOT revoke old leaves).
#   (default)       fresh CA + fresh leaves (leaked-key response: revokes ALL old
#                   leaves; you MUST then distribute the new ca.pem to every box).
#
# Usage:
#   scripts/rotate-cluster-certs.sh [--leaves-only] [--days N] [--out DIR]
#
# Env (node topology — defaults match the live NA+EU layout):
#   NA_NAME (na-control)  NA_SANS (na.truetick.gg)         [+ set NA_IP to add the IP SAN]
#   EU_NAME (eu-1)        EU_SANS (eu-1,eu.truetick.gg)    [+ set EU_IP to add the IP SAN]
#
# Leaves default to 90 days here — keep them short and re-run on a schedule so a
# leaked key's window is bounded (the 10-year clustercerts default exists only for
# back-compat with the original deployment).
set -euo pipefail

leaves_only=false
days=90
out="cluster-certs-$(date -u +%Y%m%dT%H%M%SZ)"
while [ $# -gt 0 ]; do
  case "$1" in
    --leaves-only) leaves_only=true; shift ;;
    --days) days="${2:?--days needs a value}"; shift 2 ;;
    --out) out="${2:?--out needs a value}"; shift 2 ;;
    *) echo "unknown arg: $1" >&2; exit 2 ;;
  esac
done

na_name="${NA_NAME:-na-control}"
eu_name="${EU_NAME:-eu-1}"
# Build the SAN flag list for a node from its comma-list + optional IP.
sans_flags() { # $1=comma-list  $2=optional-ip
  local f=() part
  IFS=',' read -ra parts <<<"$1"
  for part in "${parts[@]}"; do [ -n "$part" ] && f+=(-san "$part"); done
  [ -n "${2:-}" ] && f+=(-san "$2")
  printf '%s\n' "${f[@]}"
}
mapfile -t na_sans < <(sans_flags "${NA_SANS:-na.truetick.gg}" "${NA_IP:-}")
mapfile -t eu_sans < <(sans_flags "${EU_SANS:-eu-1,eu.truetick.gg}" "${EU_IP:-}")

mkdir -p "$out/$na_name" "$out/$eu_name"
echo "▶ rotating cluster certs into $out (days=$days, leaves-only=$leaves_only)"

if [ "$leaves_only" = true ]; then
  : "${CA_CERT:?--leaves-only needs CA_CERT=path/to/ca.pem}"
  : "${CA_KEY:?--leaves-only needs CA_KEY=path/to/ca-key.pem}"
  cp "$CA_CERT" "$out/ca.pem"
else
  go run ./cmd/clustercerts -dir "$out" -ca
  CA_CERT="$out/ca.pem"; CA_KEY="$out/ca-key.pem"
fi

go run ./cmd/clustercerts -dir "$out/$na_name" -ca-cert "$CA_CERT" -ca-key "$CA_KEY" -name "$na_name" -days "$days" "${na_sans[@]}"
go run ./cmd/clustercerts -dir "$out/$eu_name" -ca-cert "$CA_CERT" -ca-key "$CA_KEY" -name "$eu_name" -days "$days" "${eu_sans[@]}"

cat <<EOF

✓ wrote: $out/ca.pem + per-node cert.pem/key.pem under $out/{$na_name,$eu_name}

Distribute (per box, then restart the control-plane/agent so the new creds load):
  - $na_name (NA): ca.pem + $na_name/{cert.pem,key.pem}  → /etc/mchost/cluster/ (or the box's cluster dir)
  - $eu_name (EU): ca.pem + $eu_name/{cert.pem,key.pem}  → same
  - keep ca-key.pem OFFLINE (or in the gpg-encrypted R2 secret backup); boxes need only ca.pem.
$([ "$leaves_only" = false ] && echo "  - FULL rotation: every box needs the NEW ca.pem before any restarts, or mTLS will fail between mismatched-CA peers — roll both boxes together.")
EOF
