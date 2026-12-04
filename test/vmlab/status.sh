#!/usr/bin/env bash
# status.sh - show lab VMs, their addresses, power state and router NAT modes.
#
# Usage: ./status.sh
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
printf '%-14s %-9s %-16s %-26s %s\n' VM STATE IPV4 IPV6 NOTES
for vm in "${VMS[@]}"; do
  st=$(virsh domstate "$vm" 2>/dev/null || echo absent)
  note=""
  if [[ ${ROLE[$vm]} == router && $st == running ]]; then
    m=$(ssh -F "$SSH_CONFIG" -o BatchMode=yes -o ConnectTimeout=3 "$vm" 'cat /etc/bwf-nat-mode' 2>/dev/null || echo "?")
    note="nat-mode: $m; lan ${LANADDR4[$vm]} ${LANADDR6[$vm]}"
  fi
  printf '%-14s %-9s %-16s %-26s %s\n' "$vm" "$st" "${ADDR4[$vm]}" "${ADDR6[$vm]}" "$note"
done
virsh net-list --all | grep -E 'Name|bwf-' || true
