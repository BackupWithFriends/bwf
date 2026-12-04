#!/usr/bin/env bash
# down.sh - tear the lab down completely.
#
# Usage: ./down.sh [--keep-known-hosts]
#   Destroys+undefines every libvirt domain named bwf-*, deletes every bwf-*
#   volume in pool test-infra, destroys+undefines every network named bwf-*,
#   and removes generated files. Anything not named bwf-* is never touched
#   (each name is checked again right before acting).
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

for dom in $(virsh list --all --name | grep '^bwf-' || true); do
  need_bwf "$dom"; log "removing domain $dom"
  virsh destroy "$dom" >/dev/null 2>&1 || true
  virsh undefine "$dom" --nvram >/dev/null 2>&1 || virsh undefine "$dom" >/dev/null
done
for vol in $(virsh vol-list "$POOL" | awk 'NR>2 && $1 ~ /^bwf-/ {print $1}'); do
  need_bwf "$vol"; log "deleting volume $vol"
  virsh vol-delete --pool "$POOL" "$vol" >/dev/null
done
for net in $(virsh net-list --all --name | grep '^bwf-' || true); do
  need_bwf "$net"; log "removing network $net"
  virsh net-destroy "$net" >/dev/null 2>&1 || true
  virsh net-undefine "$net" >/dev/null
done
rm -rf "$STAGE" "$SSH_CONFIG"
[[ "${1:-}" == --keep-known-hosts ]] || rm -f "$KNOWN_HOSTS"
log "lab removed"
