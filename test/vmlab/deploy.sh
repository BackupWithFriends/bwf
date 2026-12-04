#!/usr/bin/env bash
# deploy.sh - copy binaries into /usr/local/bin on every lab VM (mode 0755).
#
# Usage: ./deploy.sh <binary...>
#   e.g. ./deploy.sh ../../bin/bwf ../../bin/bwf-rendezvous
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
[[ $# -ge 1 ]] || { sed -n '2,6p' "$0"; exit 1; }
for f in "$@"; do [[ -f $f ]] || { echo "no such file: $f" >&2; exit 1; }; done
for vm in "${VMS[@]}"; do
  log "deploying to $vm"
  for f in "$@"; do
    b=$(basename "$f")
    scp -F "$SSH_CONFIG" -q "$f" "$vm:/tmp/$b.new"
    ssh -F "$SSH_CONFIG" "$vm" "doas install -m 0755 /tmp/$b.new /usr/local/bin/$b && rm -f /tmp/$b.new"
  done
done
