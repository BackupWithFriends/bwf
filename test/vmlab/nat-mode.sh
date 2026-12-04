#!/usr/bin/env bash
# nat-mode.sh - switch a lab router's NAT/firewall behaviour (pushes an nftables ruleset over ssh).
#
# Usage: ./nat-mode.sh <a|b|both> <mode> [--no-ipv6]
#        ./nat-mode.sh <a|b|both> show
#
# Modes:
#   cone          v4: plain masquerade (endpoint-independent mapping, port preserved when free)
#                 v6: stateful firewall, outbound allowed, inbound only established,related
#   symmetric     v4: masquerade "random,fully-random" (mapping depends on destination)
#                 v6: same stateful firewall as cone
#   symmetric-nov6  symmetric + all forwarded IPv6 dropped
#   forward       cone + DNAT of UDP 51820 on the router's wan IP to the box's 41820 (v4). The
#                 public port differs from the box's on purpose: the box's outbound traffic keeps
#                 41820, so the echo sees <wan>:41820, which is not forwarded; only a manual
#                 endpoint <wan>:51820 reaches the box unsolicited.
#   cgnat         symmetric + forwarded IPv6 dropped (the plan's "unsupported" row)
# If /etc/bwf-wan-snat exists on the router (see wan-addr.sh) the NAT rule uses "snat to <addr>".
# Flag --no-ipv6 additionally drops all forwarded IPv6 for any mode.
#
# The ruleset is written to /etc/nftables.nft on the router (loaded by the OpenRC
# "nftables" service at boot), and the mode to /etc/bwf-nat-mode. So the mode survives
# a reboot; the conntrack table is flushed on every switch so old mappings do not linger; ./up.sh resets both routers to "cone" only on a fresh build.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

usage() { sed -n '2,/^set -e/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'; exit "${1:-1}"; }
[[ $# -ge 2 ]] || usage
which_r=$1; mode=$2; shift 2
nov6=0
for a in "$@"; do case $a in --no-ipv6) nov6=1 ;; *) usage ;; esac; done

routers=()
case $which_r in
  a|bwf-router-a) routers=(bwf-router-a) ;;
  b|bwf-router-b) routers=(bwf-router-b) ;;
  both|all) routers=(bwf-router-a bwf-router-b) ;;
  *) usage ;;
esac

SSHC=(ssh -F "$SSH_CONFIG" -o BatchMode=yes)
BOX_PORT=41820   # the box's UDP port
FWD_PORT=51820   # the public port forwarded to it in "forward" mode

# ruleset router mode nov6 [snat_addr]
# If snat_addr is given (set by wan-addr.sh to simulate an ISP address change), LAN traffic is
# source-NATed to that address instead of masqueraded to the interface's primary one.
ruleset() {
  local r=$1 m=$2 n6=$3 snat=${4:-} box=${ADDR4[${BOX_OF[$1]}]} lan=${LANADDR4[$1]%.*}.0/24
  local nat="masquerade" dnat="" drop6="" fwdrule="" masq
  [[ -n $snat ]] && nat="snat to $snat"
  masq=$nat
  case $m in
    symmetric|symmetric-nov6|cgnat) masq="$nat random,fully-random" ;;
    forward)
      dnat="iifname \"eth0\" udp dport $FWD_PORT dnat to $box:$BOX_PORT"
      fwdrule="iifname \"eth0\" ip daddr $box udp dport $BOX_PORT ct status dnat accept" ;;
  esac
  if [[ $m == cgnat || $m == symmetric-nov6 || $n6 == 1 ]]; then
    drop6="meta nfproto ipv6 counter drop"
  fi
  cat <<NFT
flush ruleset
# bwf lab router $r, mode=$m nov6=$n6
table inet bwf_fw {
  # Drop unsolicited NEW UDP arriving on the WAN before conntrack confirms it. Otherwise an
  # early peer punch (arriving before the box has a mapping) creates a local conntrack entry
  # for the 5-tuple, and masquerade then cannot preserve the box's source port. Do not remove.
  chain input {
    type filter hook input priority filter; policy accept;
    iifname "eth0" meta l4proto udp ct state new drop
  }
  chain forward {
    type filter hook forward priority filter; policy drop;
    $drop6
    ct state established,related accept
    ct state invalid drop
    iifname "eth1" oifname "eth0" accept
    $fwdrule
  }
}
table ip bwf_nat {
  chain prerouting {
    type nat hook prerouting priority dstnat; policy accept;
    $dnat
  }
  chain postrouting {
    type nat hook postrouting priority srcnat; policy accept;
    oifname "eth0" ip saddr $lan $masq   # only LAN traffic; never the router's own
  }
}
NFT
}

for r in "${routers[@]}"; do
  if [[ $mode == show ]]; then
    "${SSHC[@]}" "$r" 'cat /etc/bwf-nat-mode 2>/dev/null || echo unknown; doas nft list ruleset'
    continue
  fi
  case $mode in cone|symmetric|symmetric-nov6|forward|cgnat) ;; *) echo "unknown mode '$mode'" >&2; usage ;; esac
  label=$mode; if [[ $nov6 == 1 ]]; then label+=' --no-ipv6'; fi
  # An address change in effect (wan-addr.sh) survives a mode switch: read it from the router.
  snat=$("${SSHC[@]}" "$r" 'cat /etc/bwf-wan-snat 2>/dev/null || true')
  ruleset "$r" "$mode" "$nov6" "$snat" | "${SSHC[@]}" "$r" \
    'cat > /tmp/bwf.nft && doas nft -c -f /tmp/bwf.nft && doas cp /tmp/bwf.nft /etc/nftables.nft && doas nft -f /etc/nftables.nft; if command -v conntrack >/dev/null; then doas conntrack -F >/dev/null 2>&1 || true; fi'
  echo "$label" | "${SSHC[@]}" "$r" 'doas tee /etc/bwf-nat-mode >/dev/null'
  echo "$r: mode set to $label${snat:+ (source NAT to $snat)}"
done
