# Network simulation suite (rootless)

Plan §16 "Network simulation": two "homes" behind NAT routers plus a "public"
network holding the rendezvous, built from Linux network namespaces and
nftables. It needs **no root and no VMs**; everything lives inside a private
user + network + mount namespace that disappears when the test ends.
(`test/vmlab` is the slower, more realistic VM version; this suite uses the same
addresses and the same nftables rulesets.)

## Run

```
go test -tags netsim -v -timeout 40m ./test/netsim/
go test -tags netsim -v -run 'TestRows/cgnat' ./test/netsim/     # one case
```

Plain `go test ./...` skips the package (build tag `netsim`). Without permission
to create user namespaces (`unshare -rnm true` fails), every test skips with the
reason.

Requirements: Linux with unprivileged user namespaces, and `unshare`, `ip`
(iproute2), `nft`, `mount`, `curl`, `ping` on the PATH; Go to build the binaries.
No `conntrack` tool is needed (the suite flushes conntrack itself over netlink).

Environment variables:

| variable | default | meaning |
|---|---|---|
| `BWF_NETSIM_DEADLINE` | `150s` | per-test budget to connect (or to show a diagnostic). With the daemon's `BWF_TEST_FAST_TIMERS=1` (set for every bwfd here) 30-60s is enough |
| `BWF_NETSIM_WINDOW` | `60s` | how long the "must not connect" case (CGNAT/CGNAT) watches |
| `BWF_NETSIM_RECOVER` | `180s` | budget for a new handshake after an address change (see below) |
| `BWF_NETSIM_LOGDIR` | (temp) | keep the daemon and rendezvous logs under this directory |
| `BWF_NETSIM_BIN` | (build) | directory with prebuilt `bwfd`, `bwf`, `bwf-rendezvous` |

## Design

`go test` builds `bwfd`, `bwf` and `bwf-rendezvous` into a temp dir, then
re-executes the test binary under `unshare -rnm` (uid mapped to root inside).
Inside, each test builds this topology (veth pairs, `ip netns`, tmpfs on `/run`
for the netns bind mounts):

```
   root namespace = "the internet": bridge wan 172.31.250.10 / fdbf:5000:250::10
   runs bwf-rendezvous (http :8080, echo UDP 41821/41822)
        |                                      |
   ns bwf-ra  wan .11 / ::11               ns bwf-rb  wan .12 / ::12      (eth0)
              lan 10.99.1.1 / fdbf:5000:a::1         10.99.2.1 / fdbf:5000:b::1  (eth1)
        |                                      |
   ns bwf-ba  10.99.1.10 / fdbf:5000:a::10  ns bwf-bb  10.99.2.10 / fdbf:5000:b::10
```

IPv6 is routed, not NATed (static routes between the /64s). Router NAT modes are
the vmlab ones (`cone`, `symmetric`, `symmetric-nov6`, `forward`, `cgnat`, plus
a `nov6` flag): masquerade vs `random,fully-random`, DNAT of public UDP 51820
to the box's 41820 for `forward`, a stateful forward chain, and the input-chain drop of new
unsolicited WAN UDP (see test/vmlab/README.md gotchas). `natRuleset` in
`topo_test.go` mirrors `test/vmlab/nat-mode.sh`; keep them in step.

Each box is `ip netns exec bwf-bX bwfd --data DIR --rendezvous http://rv.bwf.lab:8080`
with its own data dir, `BWF_TEST_FAST_TIMERS=1`, UDP port 41820. Everything the
test does to a box goes through the `bwf` CLI (`invite`, `accept` with the invite
string piped on stdin, `settings --manual-endpoint`, `status --json`,
`diagnose`). Logs are in per-test temp files (kept under `BWF_NETSIM_LOGDIR` if set).

The rendezvous is addressed by the name `rv.bwf.lab`, which a private
`/etc/hosts` (bind-mounted inside the test's own mount namespace; the host's
file is untouched) maps to both its IPv4 and IPv6 address. The daemon takes its
echo targets from the rendezvous host, so with an IPv4 literal it would never
probe, discover or publish IPv6. `test/vmlab/m3-matrix.sh` does the same.
Like the VM lab's rendezvous host, the internet namespace has a second IPv6
address (`fdbf:5000:250::99`, not in the hosts file) that its routes to the homes
prefer as source, so the IPv6 row also checks that the echo answers from the
address it was asked on.

## Cases

| test | row of plan §7.5 | NAT (alice / bob) | must |
|---|---|---|---|
| `TestRows/cone_cone_v4` | ordinary / ordinary | cone, cone (no v6) | connect |
| `TestRows/forward_b_symmetric_a` | port forward / anything | symmetric (no v6), forward (public 51820 to the box's 41820) + manual endpoint `<wan>:51820` | connect, and Alice reaches Bob at exactly the manual endpoint (the observed `<wan>:41820` is not forwarded, so the row fails if the manual endpoint is not published or not used) |
| `TestRows/v6_v6_symmetric_v4` | IPv6 / IPv6 | symmetric v4 both sides, v6 stateful | connect (over v6) |
| `TestRows/symmetric_a_cone_b_nov6` | restrictive / ordinary | symmetric (no v6), cone (no v6) | connect, OR a box gives up (`disconnected`) with an explanation telling one side to forward a port |
| `TestRows/cgnat_cgnat` | CGNAT / CGNAT | cgnat, cgnat | never connect within the window, and both boxes give up with the "not supported ... carrier-grade NAT" explanation that also says to forward a port |
| `TestAddressChange/one_side` | | cone/cone no v6 | after alice's router changes WAN IPv4 (and conntrack is flushed), a new handshake occurs, and bob reaches alice at exactly her new address |
| `TestAddressChange/both_sides` | | cone/cone no v6 | same, both routers change at once, and each reaches the other at its new address |
| `TestSameNetwork/same_router` | | cone no v6, and a second box (carol, `bwf-bc`, 10.99.3.10 on router A's `eth2`, routed to alice's LAN without NAT) | connect, each box reaching the other at exactly its LAN address. The router does no hairpin NAT, so only the LAN candidates published between boxes behind the same public address (contracts §13.3.1) work |
| `TestSameNetwork/different_routers` | | cone/cone no v6 | connect at the routers' WAN addresses, and no box ever publishes a `10.99.` address (checked in the debug log) |
| `TestNATSanity` | | | harness self-check (cone keeps port 41820, symmetric does not, forward forwards, v6 firewall is stateful); a failure here is a harness bug |

On failure each test logs `bwf status` and `bwf diagnose` of both boxes, the
routers' addresses, nft rulesets and UDP conntrack entries, the last 100 lines of
each bwfd log (wireguard-go worker chatter filtered), and the rendezvous log.

## Notes

- Tests run one at a time (fixed names and ports); each builds a fresh topology.
- Diagnostics are matched on the partner's explanation in `bwf status`
  (`last_error`, shown once the connectivity check has given up), not on
  `bwf diagnose`: diagnose prints general "forward a port" advice for any
  restrictive NAT, even while a connection attempt is still running.
- Address changes take about 1.5 minutes to recover. The unchanged side's NAT
  (Linux conntrack, address and port dependent filtering) drops the changed
  side's packets, so WireGuard roaming cannot help, and the old path is dead
  without WireGuard noticing. Since M5 the in-tunnel liveness ping (a hello
  every 25 s, ±10 % jitter, 10 s timeout; contracts §18.2) declares the tunnel
  down after 3 unanswered pings in a row, about 55 to 92 s after the change,
  and the down-path (fetch, install, handshake) takes a few seconds more.
  Measured at M5: 84-88 s (one side) and 86-93 s (both sides); before M5 it
  waited for plan §7.3's 180 s handshake window, 192 s. The liveness values
  stay at production under `BWF_TEST_FAST_TIMERS=1`, so this is the real
  figure. The 180 s `BWF_NETSIM_RECOVER` default leaves a margin and still
  fails if recovery falls back to the handshake window.
- Timestamps come from the host clock; "reconnects" means a handshake later than
  the moment the address was changed and both boxes reporting `connected`.
- Not covered: UPnP/PCP, IPv6 address changes, real double-NAT (CGNAT is modelled
  as symmetric NAT without IPv6, as in the lab).
