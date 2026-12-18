#!/usr/bin/env bash
# up.sh - build (or converge) the Backup With Friends VM lab.
#
# Usage: ./up.sh [--no-provision]
#   Creates libvirt networks bwf-wan / bwf-lan-a / bwf-lan-b, thin qcow2 overlays
#   (pool test-infra), cloud-init seed ISOs, and domains bwf-*; waits for ssh,
#   installs packages, and sets both routers to NAT mode "cone".
#   Idempotent: anything that already exists is left alone.
#   Only touches objects named bwf-*, via qemu:///system.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
PROVISION=1; [[ "${1:-}" == --no-provision ]] && PROVISION=0

exists_net() { virsh net-info "$1" >/dev/null 2>&1; }
exists_dom() { virsh domuuid "$1" >/dev/null 2>&1; }
exists_vol() { virsh vol-info --pool "$POOL" "$1" >/dev/null 2>&1; }

net_xml() { # name v4prefix v6prefix mode(nat|isolated)
  local name=$1 v4=$2 v6=$3 mode=$4
  echo "<network ipv6='yes'><name>$name</name>"
  [[ $mode == nat ]] && echo "<forward mode='nat'/>"
  echo "<bridge name='$name' stp='off' delay='0'/>"
  if [[ $mode == nat ]]; then
    echo "<ip address='$v4.1' netmask='255.255.255.0'/>"
    echo "<ip family='ipv6' address='$v6::1' prefix='64'/>"
  fi
  echo "</network>"
}

create_networks() {
  local n
  for n in "${NETS[@]}"; do
    need_bwf "$n"
    if ! exists_net "$n"; then
      log "creating network $n"
      case $n in
        bwf-wan)   net_xml $n $WAN_V4 $WAN_V6 nat ;;
        *)         net_xml $n x x isolated ;;
      esac > "$STAGE/$n.xml"
      virsh net-define "$STAGE/$n.xml" >/dev/null
    fi
    # nothing in the lab starts with the host: power.sh up brings it back
    virsh net-autostart --disable "$n" >/dev/null
    [[ $(virsh net-info "$n") =~ Active:\ +yes ]] || virsh net-start "$n" >/dev/null
  done
}

user_data() { # vm
  local vm=$1 key; key=$(cat "$SSH_PUBKEY_FILE")
  # NOTE: the image already ships user "alpine" (cloud-init skips it in a users: entry),
  # so keys must go in the top-level ssh_authorized_keys, and the account is
  # unlocked in runcmd because Alpine's sshd rejects "!*" shadow entries.
  cat <<UD
#cloud-config
hostname: $vm
manage_etc_hosts: true
ssh_pwauth: false
ssh_authorized_keys:
  - $key
write_files:
  - path: /etc/resolv.conf
    content: |
      nameserver 1.1.1.1
      nameserver 9.9.9.9
UD
  if [[ ${ROLE[$vm]} == router ]]; then
    cat <<UD
  - path: /etc/sysctl.d/90-bwf-router.conf
    content: |
      net.ipv4.ip_forward = 1
      net.ipv6.conf.all.forwarding = 1
      net.ipv6.conf.default.forwarding = 1
  - path: /etc/ssh/sshd_config.d/10-bwf-forwarding.conf
    content: |
      # boxes are reached with ssh ProxyJump through their router
      AllowTcpForwarding yes
  - path: /etc/local.d/10-bwf-routes.start
    permissions: '0755'
    content: |
      #!/bin/sh
      # IPv6 between homes is routed (no NAT) via the other router's wan address.
      ip -6 route replace ${PEER_LAN6[$vm]} via ${ADDR6[${PEER_OF[$vm]}]} dev eth0
UD
  fi
  echo "runcmd:"
  echo "  - passwd -u alpine || true"
  if [[ ${ROLE[$vm]} == router ]]; then
    echo "  - sysctl -p /etc/sysctl.d/90-bwf-router.conf"
    echo "  - rc-update add sysctl boot || true"
    echo "  - rc-service sshd reload"
    echo "  - rc-update add local default"
    echo "  - /etc/local.d/10-bwf-routes.start"
  fi
}

network_config() { # vm  (network config v2)
  local vm=$1
  echo "version: 2"
  echo "ethernets:"
  echo "  eth0:"
  echo "    match: {macaddress: \"$(mac $vm 00)\"}"
  echo "    set-name: eth0"
  echo "    dhcp4: false"
  echo "    dhcp6: false"
  echo "    accept-ra: false"
  echo "    addresses: [\"${ADDR4[$vm]}/24\", \"${ADDR6[$vm]}/64\"]"
  echo "    gateway4: ${GW4[$vm]}"
  echo "    gateway6: ${GW6[$vm]}"
  echo "    nameservers: {addresses: [1.1.1.1, 9.9.9.9]}"
  if [[ -n "${NET1[$vm]:-}" ]]; then
    echo "  eth1:"
    echo "    match: {macaddress: \"$(mac $vm 01)\"}"
    echo "    set-name: eth1"
    echo "    dhcp4: false"
    echo "    dhcp6: false"
    echo "    accept-ra: false"
    echo "    addresses: [\"${LANADDR4[$vm]}/24\", \"${LANADDR6[$vm]}/64\"]"
  fi
}

create_vm() {
  local vm=$1; need_bwf "$vm"
  local disk="$vm.qcow2" seed="$vm-seed.iso"
  if ! exists_vol "$disk"; then
    log "creating overlay volume $disk"
    virsh vol-create-as "$POOL" "$disk" "$DISK_SIZE" --format qcow2 \
      --backing-vol "$BASE_IMG" --backing-vol-format qcow2 >/dev/null
  fi
  if ! exists_vol "$seed"; then
    log "building seed ISO for $vm"
    local d="$STAGE/$vm"; mkdir -p "$d"
    user_data "$vm" > "$d/user-data"
    network_config "$vm" > "$d/network-config"
    printf 'instance-id: %s-1\nlocal-hostname: %s\n' "$vm" "$vm" > "$d/meta-data"
    cloud-localds --network-config="$d/network-config" "$d/seed.iso" "$d/user-data" "$d/meta-data"
    virsh vol-create-as "$POOL" "$seed" "$(stat -c %s "$d/seed.iso")" --format raw >/dev/null
    virsh vol-upload --pool "$POOL" "$seed" "$d/seed.iso"
  fi
  if ! exists_dom "$vm"; then
    log "defining and starting domain $vm"
    local nets=(--network "network=${NET0[$vm]},mac=$(mac $vm 00),model=virtio")
    [[ -n "${NET1[$vm]:-}" ]] && nets+=(--network "network=${NET1[$vm]},mac=$(mac $vm 01),model=virtio")
    virt-install --name "$vm" --memory "${MEM[$vm]}" --vcpus "${CPU[$vm]}" \
      --osinfo "$OSINFO" --import --noautoconsole --graphics none --console pty \
      --disk "vol=$POOL/$disk,bus=virtio" \
      --disk "vol=$POOL/$seed,device=cdrom" \
      "${nets[@]}" >/dev/null
  else
    [[ $(virsh domstate "$vm") == running ]] || virsh start "$vm" >/dev/null
  fi
}

write_ssh_config() {
  {
    echo "# generated by up.sh - do not edit"
    echo "Host bwf-*"
    echo "  User alpine"
    echo "  IdentityFile $SSH_KEY_FILE"
    echo "  IdentitiesOnly yes"
    echo "  StrictHostKeyChecking accept-new"
    echo "  UserKnownHostsFile $KNOWN_HOSTS"
    echo "  ConnectTimeout 5"
    echo "  LogLevel ERROR"
    local vm
    for vm in "${VMS[@]}"; do
      echo "Host $vm"
      echo "  HostName ${ADDR4[$vm]}"
      [[ -n "${JUMP[$vm]:-}" ]] && echo "  ProxyJump ${JUMP[$vm]}"
    done
  } > "$SSH_CONFIG"
}

wait_ssh() { # vm
  local vm=$1 i
  for i in $(seq 1 90); do
    ssh -F "$SSH_CONFIG" -o BatchMode=yes "$vm" true 2>/dev/null && return 0
    sleep 2
  done
  echo "timeout waiting for ssh on $vm" >&2; return 1
}

provision() { # vm : install packages (idempotent; marker file skips repeat work)
  local vm=$1 extra=""
  [[ ${ROLE[$vm]} == box ]] && extra="docker restic"
  [[ ${ROLE[$vm]} == router ]] && extra="conntrack-tools"
  ssh -F "$SSH_CONFIG" "$vm" "doas sh -s" <<PROV
set -eu
if [ -f /var/lib/bwf-provisioned ]; then exit 0; fi
apk update
apk add nftables iproute2 tcpdump socat python3 curl bash rsync $extra
rc-update add nftables default
if [ "${ROLE[$vm]}" = box ]; then
  rc-update add docker default
  addgroup alpine docker || true
  service docker start || true
fi
touch /var/lib/bwf-provisioned
PROV
  log "$vm provisioned"
}

mkdir -p "$STAGE"
[[ -r $SSH_PUBKEY_FILE ]] || { echo "missing $SSH_PUBKEY_FILE" >&2; exit 1; }
create_networks
for vm in "${VMS[@]}"; do create_vm "$vm"; virsh autostart --disable "$vm" >/dev/null; done
write_ssh_config
for vm in bwf-rv bwf-router-a bwf-router-b; do wait_ssh "$vm"; log "$vm ssh up"; done
[[ $PROVISION == 1 ]] || exit 0
# routers first: boxes reach the internet (apk) through them
for vm in bwf-rv bwf-router-a bwf-router-b; do provision "$vm"; done
for r in a b; do
  cur=$(ssh -F "$SSH_CONFIG" "bwf-router-$r" 'cat /etc/bwf-nat-mode 2>/dev/null' || true)
  [[ -n $cur ]] || "$LAB_DIR/nat-mode.sh" "$r" cone
done
# The rendezvous host needs a route back to each home's LAN /64 (IPv6 is routed, not NATed),
# or the boxes' IPv6 probes and HTTP requests get no reply. Converged on every run (not via
# cloud-init), so that labs built before this step get it too.
ssh -F "$SSH_CONFIG" bwf-rv "doas sh -s" <<RVROUTES
set -eu
cat > /etc/local.d/10-bwf-routes.start <<'EOS'
#!/bin/sh
# IPv6 to the homes' LANs is routed via each router's wan address (no NAT).
ip -6 route replace $LAN_A_V6::/64 via ${ADDR6[bwf-router-a]} dev eth0
ip -6 route replace $LAN_B_V6::/64 via ${ADDR6[bwf-router-b]} dev eth0
EOS
chmod 0755 /etc/local.d/10-bwf-routes.start
rc-update add local default >/dev/null 2>&1 || true
/etc/local.d/10-bwf-routes.start
RVROUTES
log "bwf-rv routes to the LAN /64s set"
for vm in bwf-box-a bwf-box-b; do wait_ssh "$vm"; log "$vm ssh up"; provision "$vm"; done
log "lab is up; try ./status.sh"
