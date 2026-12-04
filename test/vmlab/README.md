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
./wan-addr.sh a change|revert    # simulate an ISP address change (see below)
./m3-matrix.sh                   # the plan 7.5 connectivity matrix + address changes (see below)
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
| `forward` | cone + DNAT of UDP 51820 on the router's wan IP to the box's 41820 | as cone |
| `cgnat` | as symmetric | all forwarded v6 dropped |
| any + `--no-ipv6` | unchanged | all forwarded v6 dropped |

Masquerade applies only to LAN-sourced traffic, so the router's own ssh is never rewritten.
Neither `cgnat` mode adds a second NAT layer; it models "symmetric NAT and no v6".

| §7.5 row (Alice / Bob) | a | b |
|---|---|---|
| ordinary NAT / ordinary NAT | `a cone` | `b cone` |
| port forward / anything | `a forward` (box listens on UDP 41820; publish `<router-a wan>:51820` as manual endpoint) | `b cone` |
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
- bwf-rv needs IPv6 routes back to the home LANs (fdbf:5000:a::/64 via router-a's wan ::11, b via
  ::12); `up.sh` converges them on every run (`/etc/local.d/10-bwf-routes.start`). Without them the
  boxes' IPv6 probes and requests to the rendezvous are never answered.
- bwf-rv has two IPv6 addresses (static ::10, which `rv.bwf.lab` names, and a SLAAC address). A UDP
  server on the wildcard address must answer from the address it was asked on, or the boxes'
  firewalls drop the answer; bwf-rendezvous does (internal/echo/reply.go), socat-style tests may not.
- Routers drop new inbound UDP on their own input chain (nat-mode.sh). Without it, a punch that
  arrives before the local box has a mapping creates a local conntrack entry for the same
  5-tuple; masquerade then cannot preserve port 41820 and picks a random port, breaking cone
  punching (an early-arriving packet is a property of Linux conntrack; the input drop avoids it).

## Hole-punch check

`./punch-test.sh [runs] [skew]` runs a box<->box IPv4 UDP punch on port 41820 (B starts first). Expect pass in cone, fail with router a in symmetric.

## Address change (wan-addr.sh)

`./wan-addr.sh <a|b|both> change|revert|show` simulates the ISP handing a router a new public
address: router-a 172.31.250.11 -> .21, router-b .12 -> .22. `change` adds the second address
to eth0, records it in `/etc/bwf-wan-snat`, re-applies the router's current NAT mode with
`snat to <new>` instead of `masquerade` (nat-mode.sh reads that file, so later mode switches keep
the new address), and flushes conntrack. The old address stays configured on eth0 only as the
management address (ssh and the boxes' ProxyJump use it); no NAT traffic uses it and unsolicited
UDP to it is dropped, so it is dead for the daemons. `revert` undoes it. IPv6 is routed, not NATed,
so it does not change; use `--no-ipv6` on the routers to exercise the IPv4 path.

## M3 matrix (m3-matrix.sh)

```
./m3-matrix.sh [--no-build] [--rows cone-cone,cgnat-cgnat,...] [--deadline 120] [--recover-deadline 180]
```

Builds bwfd/bwf/bwf-rendezvous (CGO_ENABLED=0), deploys, restarts bwf-rendezvous (http :8080), and for
each row wipes both boxes' bwfd data (`/home/alpine/bwf-data`), sets the router modes, pairs with
`bwf invite` / `bwf accept` (no manual endpoint, except box b in fwd-sym), and polls `bwf status --json` on both boxes until
both are `connected` or the deadline passes. Boxes reach the rendezvous as `rv.bwf.lab`, added to their
`/etc/hosts` with both the v4 and v6 address. bwfd runs with `BWF_TEST_FAST_TIMERS=1` (turn off with
`BWF_FAST_TIMERS=0`; ignored by builds that do not know it). Rows:

| row | routers a / b | expectation |
|---|---|---|
| cone-cone | cone --no-ipv6 / cone --no-ipv6 | connect (IPv4 hole punching) |
| fwd-sym | symmetric --no-ipv6 / forward --no-ipv6 | connect, with a reaching b at b's manual endpoint `172.31.250.12:51820` (b's router forwards 51820 to the box's 41820; the observed `<wan>:41820` is not forwarded, so only the manual endpoint works) |
| v6-only | symmetric / symmetric | connect, and both boxes must see an IPv6 endpoint (v4 mapping per destination, v6 open; "cgnat" mode would drop v6) |
| sym-cone-nov6 | symmetric --no-ipv6 / cone --no-ipv6 | connect, or a box gives up (`disconnected`) with an explanation matching `BWF_DIAG_RE_FORWARD` |
| cgnat-cgnat | cgnat / cgnat | must NOT connect, and both boxes give up with explanations matching `BWF_DIAG_RE_UNSUPPORTED` and `BWF_DIAG_RE_FORWARD` |
| addr-single | cone / cone --no-ipv6, a's address changes | both boxes complete a new handshake |
| addr-both | same, both addresses change | same |

IPv6 is off on the IPv4 rows: with it on, the boxes connect over IPv6 and the row would not test
what it names. Diagnostics are matched on the partner explanation in `bwf status` (`last_error`) of a
box that has given up, not on `bwf diagnose`, whose general advice for a restrictive NAT appears
whatever the connection does. Address changes recover in about 100 s (M5: 101 s one side, 106 s
both): the unchanged side's NAT drops packets from the new address, so the boxes re-exchange
addresses through the rendezvous once the in-tunnel liveness ping (25 s, 3 misses) declares the
tunnel down. Before M5 they waited for plan 7.3's 180 s handshake window, about 205 s in all (see
DECISIONS.md, M3 and M5).

Prints a summary table, exits 1 if any row deviates. Per-row diagnostics (status, partner
`last_error`, `bwf diagnose`) and both bwfd logs go to `results/<timestamp>/` (gitignored). On
exit routers are back in cone with their original addresses and bwfd is stopped; bwf-rendezvous is
left running. Gotcha: busybox `pkill -x` does not match a binary replaced on disk by deploy.sh
(`/proc/PID/exe ... (deleted)`), so the scripts use plain `pkill NAME`.
