# Decisions

Every choice that departs from or adds to `backup-with-friends-plan.md`, with the reason.

## Project setup

- **Go module path `github.com/bwf/bwf`** — placeholder until the project name is decided (plan §20.3).
- **Go 1.27.4** (current stable on the build host).
- **Provisional defaults (plan §20):** tunnel UDP 41820, echo UDP 41821/41822, web UI 8420, forwarders from 8431, grace period 30 days, alert thresholds 3 days / 7 days. These are the plan's suggestions and remain open questions for the owner.
- **No LICENSE file yet** (plan §20.1 is open). Note: wireguard-go is MIT; rest-server is BSD-2-Clause; gVisor (pulled by netstack) is Apache-2.0. All are permissive and compatible with any common choice.

## Dependencies

- `golang.zx2c4.com/wireguard` v0.0.0-20261024220952-b3bc704ef0ee — no tagged releases exist; this is the latest pseudo-version. Decided by the plan (§3).
- `gvisor.dev/gvisor` v0.0.0-20250503011706-39ed1f5ac29c — pinned to exactly what wireguard-go's go.mod requires, because `tun/netstack` is sensitive to gVisor API drift.
- `golang.org/x/crypto` — XChaCha20-Poly1305 and HKDF (plan §3).
- Verified: a program using `tun/netstack` builds with `CGO_ENABLED=0` for linux/amd64 and linux/arm64.
- `github.com/restic/rest-server` v0.15.0 (to be added in M4) — its `repo.New(path, repo.Options{AppendOnly, QuotaManager})` returns a per-repository `http.Handler`, so it can be imported as a library and mounted once per partner, as the plan suggests.

## Test environment

- Rootless network simulation works on the dev host: `unshare -rnm` allows veth pairs, nftables NAT rules and nested `ip netns`. The M3 netsim suite will use this, so it does not need real root.

## Milestones
