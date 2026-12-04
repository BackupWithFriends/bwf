# Decisions

Every choice that departs from or adds to `backup-with-friends-plan.md`, with the reason.

## Project setup

- **Go module path `github.com/bwf/bwf`** — placeholder until the project name is decided (plan §20.3).
- **Go 1.27.4** (current stable on the build host).
- **Provisional defaults (plan §20):** tunnel UDP 41820, echo UDP 41821/41822, web UI 8420, forwarders from 8431, grace period 30 days, alert thresholds 3 days / 7 days. These are the plan's suggestions and remain open questions for the owner.
- **Licence: MIT** (owner decision, 2026-12-03; plan §20.1). Dependencies are MIT (wireguard-go), BSD-2-Clause (rest-server), BSD-3-Clause (golang.org/x/*) and Apache-2.0 (gVisor); all are compatible. Binary distributions must carry the dependencies' notices (Apache-2.0 NOTICE handling for gVisor) — handled in M8 packaging.
- **Default public rendezvous: `backupwithfriends.com`** (owner decision, 2026-12-03; plan §20.2). Invite strings carry the host explicitly, so self-hosted servers keep working.

## Dependencies

- `golang.zx2c4.com/wireguard` v0.0.0-20261024220952-b3bc704ef0ee — no tagged releases exist; this is the latest pseudo-version. Decided by the plan (§3).
- `gvisor.dev/gvisor` v0.0.0-20250503011706-39ed1f5ac29c — pinned to exactly what wireguard-go's go.mod requires, because `tun/netstack` is sensitive to gVisor API drift.
- `golang.org/x/crypto` — XChaCha20-Poly1305 and HKDF (plan §3).
- Verified: a program using `tun/netstack` builds with `CGO_ENABLED=0` for linux/amd64 and linux/arm64.
- `github.com/restic/rest-server` v0.15.0 (to be added in M4) — its `repo.New(path, repo.Options{AppendOnly, QuotaManager})` returns a per-repository `http.Handler`, so it can be imported as a library and mounted once per partner, as the plan suggests.

## Test environment

- Rootless network simulation works on the dev host: `unshare -rnm` allows veth pairs, nftables NAT rules and nested `ip netns`. The M3 netsim suite will use this, so it does not need real root.
- Real-VM lab for the §7.5 matrix lives in `test/vmlab` (libvirt `qemu:///system`, `bwf-*` objects only, Alpine 3.22 cloud image, thin overlays): `./up.sh`, `./nat-mode.sh <a|b|both> <cone|symmetric|forward|cgnat>`, `./down.sh`; see its README. Needs libvirt group membership, not root.

## Milestones

### M0 — tunnel spike

- **Bind design (plan §7.1).** `tunnel.SharedBind` is a custom `conn.Bind` with one UDP socket per address family (`udp4` and `udp6`, Go sets `IPV6_V6ONLY` so both share one port). If one family does not exist on the host it is skipped; a taken port is an error, never a silent fallback. Each socket's receive func checks `echo.IsProbe` on every datagram: probes are copied to the registered `ProbeHandler` and never returned to wireguard-go; everything else is. `SendProbe` writes from the same socket, so the rendezvous sees the port peers will see.
- **BatchSize is 1** (departure from wireguard-go's `StdNetBind`, which uses recvmmsg/GSO/GRO). It keeps the receive func easy to audit. Backup traffic over home links does not need the batching.
- **Socket buffers 7 MiB** (SO_RCVBUF/SO_SNDBUF via `SetReadBuffer`/`SetWriteBuffer`, best effort), the same size as `StdNetBind`. With the kernel default (about 208 KiB) an 8 MiB transfer at GOMAXPROCS=1 overflowed the receive queue, dropped probe responses and WireGuard data, and slowed TCP to about 13 s. Unlike `StdNetBind` we do not try `SO_RCVBUFFORCE` (needs CAP_NET_ADMIN and `x/sys/unix`), so Linux caps the request at `net.core.rmem_max`.
- **Endpoint.** `tunnel.Endpoint` is a pointer struct holding one `netip.AddrPort`, created fresh per received packet (wireguard-go may store it on the peer). IPv4-mapped addresses are unmapped everywhere. It does not track a source address ("sticky sockets"). M3 (§7.2) will extend this type to hold the candidate set and the selected address; the change stays inside `bind.go` because wireguard-go only sees `conn.Endpoint`.
- **Peer config (plan §4).** `AddPeer` sets `replace_allowed_ips=true` and exactly one `allowed_ip` = the peer's derived /128, and requires a non-zero preshared key (zero would mean "no PSK" to wireguard-go). Tests read the device's own `IpcGet` output to check both, and a mismatched-PSK test (with a positive control) proves the PSK takes part in the handshake.
- **Secret types.** `PrivateKey` and the new `PresharedKey` type print, log (slog `LogValue`), and text/JSON-marshal as a placeholder for every fmt verb. The encoded secret is only available through the explicitly named `Base64Secret()`. Plan §15.10.
- **Tests.** In-process pairs on loopback for HTTP, probes in both directions, port-in-use, bind close/reopen, IPv4 and IPv6 probe split. Two-process test: builds `cmd/bwf-spike` and runs a server and a client as separate OS processes. The spike reads keys from `BWF_SPIKE_KEY`/`BWF_SPIKE_PSK` (environment, not argv; test keys only). `TestM0ProbeSharesSocket` injects magic, garbage and WireGuard-looking junk first on a quiet socket (exact counts, using wireguard-go's "unknown type" / "invalid mac1" log lines as the observable), then again during an 8 MiB transfer together with echo probes (exact source-port check, upper bounds on counts, up to 10% probe loss tolerated because UDP may drop under load even on loopback).
- **Recommendation for CI** (no CI config exists yet): also run `go test -race -cpu=1 ./internal/...`. Go takes GOMAXPROCS from the cgroup CPU limit, so single-CPU containers are normal, and that is where the buffer problem above showed up.
- **echo server.** Reads into a 64 KiB buffer and keeps serving after a failed read (Windows returns WSAEMSGSIZE instead of truncating); it returns only on close or after 100 consecutive failures.
- **wireguard-go API notes that differ from common assumptions.** `ReceiveFunc` is batched (`func(packets [][]byte, sizes []int, eps []Endpoint) (int, error)`) and must not return 0 packets with a nil error; `Bind.Open` returns the receive funcs plus the actual port, and wireguard-go calls `Close` then `Open` again on every port change, so the bind must be reopenable. Returning `net.ErrClosed` stops the receive goroutine. netstack signals "interface up" as soon as it is created, so wireguard-go may open the bind concurrently with our `listen_port` UAPI call and silently fall back to a random port if that fails; `tunnel.New` therefore re-checks the actual port. Crossed handshake initiations (both sides start at once) recover only after the 5 s rekey timeout, so tests configure one side silent first. The preshared key is not checked until the initiator processes the response, so with a mismatched PSK neither side records a handshake.
- **Departures from / additions to the plan in M0.** (1) BatchSize 1 and no `SO_RCVBUFFORCE`, see above. (2) `AddPeer` refuses a zero preshared key; this enforces plan §15 item 3 ("every peer uses a WireGuard preshared key") in code rather than by convention. (3) `PrivateKey.String()` is redacted and the secret encoding moved to `Base64Secret()`; later milestones that persist keys must call it explicitly. (4) The spike takes secrets from environment variables, not flags. (5) The full §4 isolation test (a partner cannot reach another partner or spoof another source) is not written yet; M0 only asserts the installed AllowedIPs from `IpcGet`.
