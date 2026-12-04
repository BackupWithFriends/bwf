#!/usr/bin/env bash
# wan-addr.sh - simulate an ISP address change on a lab router's WAN side.
#
# Usage: ./wan-addr.sh <a|b|both> change    switch to the second public address
#        ./wan-addr.sh <a|b|both> revert    back to the original address
#        ./wan-addr.sh <a|b|both> show
#
# Addresses: router-a 172.31.250.11 <-> 172.31.250.21, router-b .12 <-> .22.
# "change" adds the new address to eth0, records it in /etc/bwf-wan-snat, re-applies the
# router's current NAT mode so LAN traffic is source-NATed to the new address, and flushes
# conntrack so every old mapping dies. From the outside the box now appears at a new address.
#
# The old address is kept on eth0 only as the management address (ssh to the router and the
# lab's ProxyJump to the boxes use it; removing it would cut the lab off). It is never used as
# a NAT source after "change", and unsolicited UDP to it is dropped (nat-mode.sh input chain),
# so for the daemons it is as dead as a released address. "revert" restores the original
# source address and removes the second one.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

usage() { sed -n '2,/^set -e/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'; exit "${1:-1}"; }
[[ $# -eq 2 ]] || usage
which_r=$1; action=$2
case $which_r in
  a|bwf-router-a) routers=(bwf-router-a) ;;
  b|bwf-router-b) routers=(bwf-router-b) ;;
  both|all) routers=(bwf-router-a bwf-router-b) ;;
  *) usage ;;
esac
declare -A NEWADDR=([bwf-router-a]=$WAN_V4.21 [bwf-router-b]=$WAN_V4.22)
SSHC=(ssh -F "$SSH_CONFIG" -o BatchMode=yes)

for r in "${routers[@]}"; do
  new=${NEWADDR[$r]}
  case $action in
    show)
      echo "== $r"
      "${SSHC[@]}" "$r" 'ip -4 -br addr show eth0; echo "snat: $(cat /etc/bwf-wan-snat 2>/dev/null || echo none)"' ;;
    change)
      "${SSHC[@]}" "$r" "ip -4 addr show dev eth0 | grep -q ' $new/' || doas ip addr add $new/24 dev eth0
        echo $new | doas tee /etc/bwf-wan-snat >/dev/null"
      # Re-apply the current mode (reads /etc/bwf-wan-snat, flushes conntrack).
      mode=$("${SSHC[@]}" "$r" 'cat /etc/bwf-nat-mode')
      # shellcheck disable=SC2086  # $mode is "<mode>" or "<mode> --no-ipv6"
      "$LAB_DIR/nat-mode.sh" "${r#bwf-router-}" $mode >/dev/null
      echo "$r: public address now $new (was ${ADDR4[$r]})" ;;
    revert)
      "${SSHC[@]}" "$r" "doas rm -f /etc/bwf-wan-snat"
      mode=$("${SSHC[@]}" "$r" 'cat /etc/bwf-nat-mode')
      # shellcheck disable=SC2086
      "$LAB_DIR/nat-mode.sh" "${r#bwf-router-}" $mode >/dev/null
      "${SSHC[@]}" "$r" "doas ip addr del $new/24 dev eth0 2>/dev/null || true"
      echo "$r: public address back to ${ADDR4[$r]}" ;;
    *) usage ;;
  esac
done
