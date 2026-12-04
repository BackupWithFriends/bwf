# Shared definitions for the bwf VM lab. Sourced by the other scripts.
# shellcheck shell=bash
LAB_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
export LIBVIRT_DEFAULT_URI=qemu:///system
POOL=test-infra
BASE_IMG=/data/images/nocloud_alpine-3.22.2-x86_64-bios-cloudinit-r0.qcow2
OSINFO=alpinelinux3.22
SSH_PUBKEY_FILE="${SSH_PUBKEY_FILE:-$HOME/.ssh/id_rsa.pub}"
SSH_KEY_FILE="${SSH_KEY_FILE:-${SSH_PUBKEY_FILE%.pub}}"
STAGE="$LAB_DIR/.seed"
SSH_CONFIG="$LAB_DIR/ssh_config"
KNOWN_HOSTS="$LAB_DIR/.known_hosts"
DISK_SIZE=8G

# Networks: name -> v4 /24 prefix, v6 /64 prefix (without trailing ::)
NETS=(bwf-wan bwf-lan-a bwf-lan-b)
WAN_V4=172.31.250 ; WAN_V6=fdbf:5000:250
LAN_A_V4=10.99.1 ; LAN_A_V6=fdbf:5000:a
LAN_B_V4=10.99.2 ; LAN_B_V6=fdbf:5000:b

VMS=(bwf-rv bwf-router-a bwf-router-b bwf-box-a bwf-box-b)
declare -A MEM=([bwf-rv]=512 [bwf-router-a]=384 [bwf-router-b]=384 [bwf-box-a]=1024 [bwf-box-b]=1024)
declare -A CPU=([bwf-rv]=1 [bwf-router-a]=1 [bwf-router-b]=1 [bwf-box-a]=2 [bwf-box-b]=2)
declare -A ROLE=([bwf-rv]=rv [bwf-router-a]=router [bwf-router-b]=router [bwf-box-a]=box [bwf-box-b]=box)
# Address on the VM's primary net (wan for rv/routers, lan for boxes), host part
declare -A ADDR4=([bwf-rv]=$WAN_V4.10 [bwf-router-a]=$WAN_V4.11 [bwf-router-b]=$WAN_V4.12
                  [bwf-box-a]=$LAN_A_V4.10 [bwf-box-b]=$LAN_B_V4.10)
declare -A ADDR6=([bwf-rv]=$WAN_V6::10 [bwf-router-a]=$WAN_V6::11 [bwf-router-b]=$WAN_V6::12
                  [bwf-box-a]=$LAN_A_V6::10 [bwf-box-b]=$LAN_B_V6::10)
# Second (LAN) address of routers
declare -A LANADDR4=([bwf-router-a]=$LAN_A_V4.1 [bwf-router-b]=$LAN_B_V4.1)
declare -A LANADDR6=([bwf-router-a]=$LAN_A_V6::1 [bwf-router-b]=$LAN_B_V6::1)
declare -A GW4=([bwf-rv]=$WAN_V4.1 [bwf-router-a]=$WAN_V4.1 [bwf-router-b]=$WAN_V4.1
                [bwf-box-a]=$LAN_A_V4.1 [bwf-box-b]=$LAN_B_V4.1)
declare -A GW6=([bwf-rv]=$WAN_V6::1 [bwf-router-a]=$WAN_V6::1 [bwf-router-b]=$WAN_V6::1
                [bwf-box-a]=$LAN_A_V6::1 [bwf-box-b]=$LAN_B_V6::1)
# Router -> its box / its peer router
declare -A BOX_OF=([bwf-router-a]=bwf-box-a [bwf-router-b]=bwf-box-b)
declare -A PEER_OF=([bwf-router-a]=bwf-router-b [bwf-router-b]=bwf-router-a)
declare -A JUMP=([bwf-box-a]=bwf-router-a [bwf-box-b]=bwf-router-b)
# Peer LAN v6 /64 (static route target)
declare -A PEER_LAN6=([bwf-router-a]=$LAN_B_V6::/64 [bwf-router-b]=$LAN_A_V6::/64)
# MACs: eth0 = 52:54:00:bf:NN:00, eth1 = ...:01
declare -A MACN=([bwf-rv]=10 [bwf-router-a]=11 [bwf-router-b]=12 [bwf-box-a]=21 [bwf-box-b]=22)
mac() { printf '52:54:00:bf:%s:%s' "${MACN[$1]}" "$2"; }
# Networks attached to eth0 / eth1
declare -A NET0=([bwf-rv]=bwf-wan [bwf-router-a]=bwf-wan [bwf-router-b]=bwf-wan [bwf-box-a]=bwf-lan-a [bwf-box-b]=bwf-lan-b)
declare -A NET1=([bwf-router-a]=bwf-lan-a [bwf-router-b]=bwf-lan-b)

# Safety: refuse anything not named bwf-*
need_bwf() { [[ "${1:-}" == bwf-* ]] || { echo "REFUSING: '$1' does not start with bwf-" >&2; exit 2; }; }
log() { printf '\033[1m[vmlab]\033[0m %s\n' "$*" >&2; }
