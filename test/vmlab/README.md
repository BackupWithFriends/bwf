# Backup With Friends VM lab

Five Alpine 3.22 VMs on three libvirt networks (`qemu:///system`) that model two
homes behind NAT routers plus a rendezvous host on "the internet". Everything is named
`bwf-*`; nothing else on the host is touched. All disks are thin qcow2 overlays on
`/data/images/nocloud_alpine-3.22.2-x86_64-bios-cloudinit-r0.qcow2` (8 GB virtual,
a few hundred MB real each).

## Topology

```
                     host (libvirt NAT, internet via host)
                       172.31.250.1 / fdbf:5000:250::1
                                   |
  bwf-wan  172.31.250.0/24  fdbf:5000:250::/64  (libvirt NAT network = "the internet")
     |                       |                         |
 bwf-rv                bwf-router-a              bwf-router-b
 .10 / ::10            .11 / ::11  (eth0)        .12 / ::12  (eth0)
 rendezvous            NAT + v6 firewall         NAT + v6 firewall
                       10.99.1.1 / fdbf:5000:a::1   10.99.2.1 / fdbf:5000:b::1  (eth1)
                             |                         |
  bwf-lan-a  10.99.1.0/24 fdbf:5000:a::/64     bwf-lan-b  10.99.2.0/24 fdbf:5000:b::/64
  (isolated, no host IP, no DHCP)               (isolated, no host IP, no DHCP)
                             |                         |
                         bwf-box-a                 bwf-box-b
                      10.99.1.10 / ::10         10.99.2.10 / ::10
```

IPv6 between homes is routed, not NATed: each router has a static route to the other
home's LAN /64 via the other router's wan v6 address. The router firewall decides what gets
through (see modes). Static addressing everywhere (cloud-init network-config v2, rendered by
Alpine's `eni` renderer); fixed MACs `52:54:00:bf:NN:0X`.

| VM | RAM/vCPU | Role |
|---|---|---|
| bwf-rv | 512M/1 | rendezvous, wan only |
| bwf-router-a / -b | 384M/1 | ip_forward v4+v6, nftables, conntrack-tools |
| bwf-box-a / -b | 1G/2 | docker (enabled), restic, default route via router |

All VMs: nftables, iproute2, tcpdump, socat, python3, curl, bash, rsync. User `alpine`
(doas without password) with `~/.ssh/id_rsa.pub` authorized.

## Use

```
./up.sh               # build / converge, wait for ssh, install packages, routers -> cone
./status.sh           # VMs, addresses, NAT modes
ssh -F ssh_config bwf-box-a      # boxes are reached via ProxyJump through their router
./nat-mode.sh a symmetric        # switch a router; see below
./deploy.sh path/to/bwf ...      # scp binaries to /usr/local/bin on every VM
./down.sh                        # destroy and delete every bwf-* domain, volume, network
```

`up.sh` is idempotent (re-run converges; existing objects are left alone). A fresh build
takes about 5 minutes (mostly apk downloads). `ssh_config`, `.known_hosts`, `.seed/` are
generated and gitignored. Packages come from the internet via the host's NAT, so the host
needs internet access for the first build.

## NAT modes and the plan §7.5 table

`./nat-mode.sh <a|b|both> <mode> [--no-ipv6]` pushes an nftables ruleset (`show` prints it).
It is stored in `/etc/nftables.nft` on the router and reloaded at boot, so a mode survives
reboots (the mode name is in `/etc/bwf-nat-mode`). `down.sh` + `up.sh` resets to cone.

| mode | IPv4 | IPv6 |
|---|---|---|
| `cone` | masquerade, endpoint-independent (port preserved) | forward: outbound allowed, inbound only established,related |
| `symmetric` | masquerade `random,fully-random` (new port per destination) | as cone |
| `symmetric-nov6` | as symmetric | all forwarded v6 dropped |
| `forward` | cone + DNAT UDP 41820 on router wan IP to the box | as cone |
| `cgnat` | as symmetric | all forwarded v6 dropped |
| any + `--no-ipv6` | unchanged | all forwarded v6 dropped |

Masquerade applies only to LAN-sourced traffic, so the router's own ssh is never rewritten.
Neither `cgnat` mode adds a second NAT layer; it models "symmetric NAT and no v6".

| §7.5 row (Alice / Bob) | a | b |
|---|---|---|
| ordinary NAT / ordinary NAT | `a cone` | `b cone` |
| port forward / anything | `a forward` (box listens on UDP 41820) | `b cone` |
| IPv6 / IPv6 | `a cone` | `b cone` (use v6 addresses; both must send simultaneously) |
| restrictive NAT, no v6, no forward / ordinary NAT | `a symmetric --no-ipv6` (or `symmetric-nov6`) | `b cone` |
| CGNAT no v6 / CGNAT no v6 (unsupported) | `a cgnat` | `b cgnat` |

(`./nat-mode.sh both cone` etc. sets both at once. For "no IPv6 on a side that is
otherwise cone", add `--no-ipv6`.)

## Quick checks

```
# source address seen by the rendezvous host (should be router-a's wan IP, 172.31.250.11)
ssh -F ssh_config bwf-rv 'python3 -c "import socket;s=socket.socket(socket.AF_INET,socket.SOCK_DGRAM);s.bind((\"0.0.0.0\",9999));print(s.recvfrom(99))"' &
ssh -F ssh_config bwf-box-a 'echo hi | socat - UDP4:172.31.250.10:9999'
```

## Gotchas

- Image ships user `alpine`, so cloud-init skips `users:` entries; keys go in top-level
  `ssh_authorized_keys` and the account is unlocked in runcmd (`passwd -u`), otherwise sshd
  rejects the `!*` shadow entry.
- Router sshd needs `AllowTcpForwarding yes` (set via cloud-init) for ProxyJump.
- The two 10.99.x.0/24, 172.31.250.0/24 and fdbf:5000::/32 ranges avoid the host's
  192.168.122/24, 10.77.0/24, 192.168.0/24, 100.64/10 and tailscale ULA.
- ICMP cannot hole-punch v6 simultaneously (echo request/reply conntrack); use UDP.
- Routers drop new inbound UDP on their own input chain (nat-mode.sh). Without it, a punch that
  arrives before the local box has a mapping creates a local conntrack entry for the same
  5-tuple; masquerade then cannot preserve port 41820 and picks a random port, breaking cone
  punching (an early-arriving packet is a property of Linux conntrack; the input drop avoids it).

## Hole-punch check

`./punch-test.sh [runs] [skew]` runs a box<->box IPv4 UDP punch on port 41820 (B starts first). Expect pass in cone, fail with router a in symmetric.
