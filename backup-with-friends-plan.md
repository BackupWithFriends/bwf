# Backup With Friends (bwf): implementation plan

This document is the brief for building v1. Read all of it before writing code. It records what has been decided, why, and what is still open. Where it says "suggested", you may choose differently if you find a better way, but write the reason in `DECISIONS.md`. Where it says "decided", do not change it without asking.

---

## 1. What we are building

Two people who know each other each run an always-on box at home (a NAS, a Raspberry Pi, a home server). Each wants an offsite copy of their backups. Backup With Friends makes the two boxes find each other across the internet, connects them with an encrypted WireGuard tunnel, and gives each person a restic repository address that stores data on the other person's box.

The product is the matchmaking and the tunnel. The backup itself is done by restic, which the user runs themselves. We do not write a backup engine.

The whole user experience for pairing should be:

1. Alice clicks "Invite a friend", chooses how much space she offers, and gets an invite string.
2. Alice sends the string to Bob over any chat app.
3. Bob pastes it into his box and chooses how much space he offers back.
4. Both screens show "Connected" and a ready-to-paste restic command.

### Why it is shaped this way

- **Friends, not strangers.** Partners already trust each other socially. There is no reputation system, no proof of storage and no marketplace.
- **Client-side encryption.** restic encrypts before upload, so a friend's box holds only ciphertext. Friends do not have to trust each other with file contents, and a stolen box leaks nothing.
- **Always-on boxes.** Both ends are normally online, which keeps discovery and NAT traversal simple.
- **Open source and self-hostable.** People run this on the machine that holds their data, so they must be able to inspect it and run every part themselves, including the rendezvous service.

---

## 2. Scope

### In scope for v1

- Box daemon with embedded userspace WireGuard, a storage endpoint for partners, a local forwarder to each partner's storage, a web UI and a CLI.
- Rendezvous service: pairing mailbox, endpoint mailbox and a UDP address echo.
- Pairing by pasted invite string.
- UDP hole punching written by us, with a manual port-forward fallback.
- Multiple partners per box.
- Per-partner quota, append-only storage, and a manual "allow pruning" window.
- Health view and alerts (webhook, optional email).
- "Replace device" flow for disaster recovery and stolen boxes.
- Unpairing with a grace period.
- Docker image and static binaries for linux/amd64 and linux/arm64.

### Decided non-goals for v1

- **No relay.** If both households are behind carrier-grade NAT with no IPv6, pairing fails with a clear message. This is a deliberate product decision.
- **No backup engine.** bwf never runs restic for the user and never sees the restic password.
- **No rsync endpoint.** rsync has no encryption at rest and no snapshots. The tunnel design must not prevent adding other services later (section 14).
- **No accounts, user directory or stranger matching.**
- **No mobile app, no QR scanning.** Boxes have no camera.
- **No travelling-laptop support.** A laptop backs up when it is on the home LAN.
- **No kernel WireGuard.** Userspace only, so the daemon runs unprivileged in a container.

---

## 3. Architecture

```
   Alice's home                                         Bob's home
 +----------------+                                  +----------------+
 | laptop / NAS   |                                  |                |
 |   restic  -----+--> 127.0.0.1:8431                |                |
 +----------------+        |                         |                |
 | bwfd           |        v                         | bwfd           |
 |  local forwarder --> [WireGuard, userspace] ====> |  storage (rest-server,
 |                         UDP 41820   internet      |   append-only, quota)
 |  storage for Bob <==== [WireGuard, userspace] <-- |  local forwarder <-- restic
 +----------------+                                  +----------------+
          \                                               /
           \---- HTTPS + UDP probe ---> rendezvous <-----/
                 (pairing, endpoint lookup; never sees data)
```

### Components

| Component | Binary | Runs on | Purpose |
|---|---|---|---|
| Box daemon | `bwfd` | each user's box | tunnel, storage, forwarder, web UI, alerts |
| CLI | `bwf` | each user's box | same operations as the web UI, talks to `bwfd` |
| Rendezvous | `bwf-rendezvous` | one public server (self-hostable) | pairing mailbox, endpoint mailbox, UDP echo |

### Language and key dependencies

- **Go, current stable release (decided).** restic, rest-server and wireguard-go are all Go, and Go cross-compiles to static binaries for ARM and x86.
- **wireguard-go with its netstack TUN (decided).** `golang.zx2c4.com/wireguard` and its `tun/netstack` package give an in-process network stack with no TUN device and no privileges.
- **restic rest-server (decided as the storage protocol).** Suggested: import it as a library and mount one handler per partner. If its library API is not suitable, run it as a subprocess per partner.
- **`golang.org/x/crypto`** for XChaCha20-Poly1305 and HKDF. Do not hand-roll any cryptographic primitive.
- **Pure Go only, no cgo**, so static cross-compiled builds stay simple.

Verify every library API against its current documentation before relying on what this plan says about it. Flag names and package layouts here are from memory.

---

## 4. Identity, keys and addressing

- **Box key:** each box generates one WireGuard (Curve25519) key pair on first run. The public key is the box's identity.
- **Tunnel address (decided):** each box has one IPv6 unique-local address derived from its public key: the byte `0xfd` followed by the first 15 bytes of `SHA-256("bwf-addr-v1" || wg_public_key)`. No coordination is needed and collisions are not a practical concern.
- **Peers:** each pairing is one WireGuard peer with `AllowedIPs` set to that partner's derived `/128` and nothing else.
- **Pair secret:** each pairing has a 32-byte `pair_secret` created during pairing (section 6). Derive from it with HKDF-SHA256 and distinct info strings:
  - `pair_id`: 32 bytes, hex-encoded; used as the lookup key at the rendezvous.
  - `endpoint_key_a_to_b` and `endpoint_key_b_to_a`: AEAD keys for endpoint blobs.
  - `wg_psk`: the WireGuard preshared key for this peer.
- **Slots:** the inviter is slot `a`, the acceptor is slot `b`.

### Isolation property (must hold)

The netstack is not connected to the host network. A partner can reach exactly two TCP ports on the box's tunnel address (storage and control, section 8) and nothing else: not the host, not the LAN, not other partners. Write a test that proves a partner cannot reach any other address or port.

---

## 5. Rendezvous service

The rendezvous is deliberately dumb. It stores small opaque blobs and echoes UDP source addresses. It never sees backup data, WireGuard keys in the clear, or anything it could use to impersonate a box.

### 5.1 UDP address echo

Purpose: let a box learn the public address and port that its WireGuard socket appears as.

- The service listens on **two UDP ports** (suggested defaults 41821 and 41822). Two ports let a box detect a NAT whose mapping depends on the destination (section 7.4).
- Request: `magic (4 bytes) | type=1 | nonce (16 bytes) | padding`. Pad the request so it is at least as long as the response, which prevents use as an amplifier.
- Response: `magic | type=2 | nonce | address family | IP | port`.
- The box sends the request **from the same UDP socket WireGuard uses**. Choose a magic value that cannot be confused with a WireGuard message type (WireGuard messages start with a type byte 1 to 4 followed by three zero bytes).
- Probe over both IPv4 and IPv6 when the box has both.

### 5.2 HTTPS API

All bodies are opaque bytes. All state can be held in memory with expiry; boxes republish endpoint blobs regularly, so a restart loses nothing important.

| Method and path | Purpose | Limits |
|---|---|---|
| `PUT /v1/mailbox/{mailbox_id}/{slot}` | post one pairing message | write-once, 4 KB, expires after 24 h |
| `GET /v1/mailbox/{mailbox_id}/{slot}` | read the other side's pairing message | support long-polling |
| `DELETE /v1/mailbox/{mailbox_id}` | clean up after pairing | |
| `PUT /v1/endpoints/{pair_id}/{slot}` | publish my encrypted endpoint blob | 1 KB, expires after 30 days |
| `GET /v1/endpoints/{pair_id}/{slot}` | fetch partner's encrypted endpoint blob | |
| `GET /v1/info` | service version, UDP ports, supported API versions | |

- `slot` is `a` or `b`.
- `mailbox_id` and `pair_id` are 256-bit values that act as bearer tokens. They are unguessable, so no other authentication is needed.
- Rate-limit by source IP. Cap total memory.
- TLS: support running behind a reverse proxy, and optionally built-in automatic certificates.
- Log no request paths or IPs by default.

### 5.3 What the rendezvous can and cannot do

- **Can:** see the IP addresses of boxes that contact it, see that two slots of one `pair_id` are related, refuse service.
- **Cannot:** read endpoint blobs or pairing messages, learn WireGuard keys, insert itself into a pairing, read or alter backup data.

---

## 6. Pairing

### 6.1 Invite string (decided for v1)

Format:

```
bwf1:<base32 of 16 random bytes>@<rendezvous host[:port]>
```

- The 16 random bytes are the `invite_secret`. It never goes to the rendezvous.
- The rendezvous host is included so partners on different default servers still meet at the inviter's server.
- Invites are single-use and expire after 24 hours.
- A short spoken code using a password-authenticated key exchange is a possible later addition (section 14). Do not build it in v1.

### 6.2 Exchange

Derive from `invite_secret` with HKDF-SHA256:

- `mailbox_id` (32 bytes, hex) for the rendezvous path.
- `pairing_key` for XChaCha20-Poly1305.

Each side posts one message to its slot, encrypted with `pairing_key` and a random nonce. Bind the slot letter into the associated data so a message cannot be reflected back.

Message fields (suggested encoding: JSON before encryption):

```
kind:            "pair" | "replace"
wg_public_key:   base64
display_name:    string chosen by the user ("Alice's NAS")
offered_quota:   bytes this side will store for the other
proto_versions:  [1]
secret_share:    32 random bytes, base64
software:        version string
```

After both messages are read:

1. `pair_secret = HKDF(secret_share_a || secret_share_b, info="bwf-pair-v1")`.
2. Each side stores the pairing, adds the WireGuard peer, and starts endpoint publishing (section 7).
3. Each side deletes the mailbox.
4. Both UIs show the partner's display name and a short **verification phrase** derived from both public keys (for example four words). The users can compare it over the phone. It is informational, not a blocking step.

### 6.3 Connectivity check

Pairing is not "done" until a WireGuard handshake completes and the control API `hello` (section 8.2) succeeds. Try for up to 90 seconds. On failure, keep the pairing in a "not connected" state, keep retrying in the background, and show the diagnostic from section 7.4.

---

## 7. Connectivity and hole punching

This is the highest-risk part of the project. Build and test it early (milestones M0 and M3).

### 7.1 One socket

`bwfd` owns a single UDP socket per address family on a fixed port (suggested default **41820**, configurable). WireGuard traffic and rendezvous probes share it. Implement this as a custom `conn.Bind` for wireguard-go that:

- passes WireGuard packets to the device;
- intercepts packets carrying our probe magic and routes them to the probe code;
- lets our code send probe packets from the same socket.

### 7.2 Endpoint candidates

For each address family a box may know several ways it can be reached:

1. **Manual endpoint:** a host and port the user typed in (a port forward or a dynamic DNS name).
2. **Observed address:** from the UDP echo.
3. **Port-mapped address:** from UPnP, NAT-PMP or PCP. This is milestone M9, not needed for v1 acceptance.

### 7.3 Publishing and connecting

- **Publish:** each box encrypts `{candidates, timestamp, counter}` with its direction key and PUTs it to its slot. Republish every 10 minutes and whenever the candidate list changes. Reject partner blobs whose counter goes backwards.
- **While the tunnel is up** (a handshake within the last 3 minutes): do nothing else. WireGuard roaming handles a single-sided address change, and a 25-second persistent keepalive holds the NAT mapping.
- **While the tunnel is down:** probe the rendezvous every 25 seconds to keep the NAT mapping alive and detect changes, fetch the partner's blob every 30 seconds (back off to 5 minutes after an hour), and keep handshakes going to the partner's candidates.
- **Punching:** both boxes send handshake initiations to each other's observed address. Each outbound packet opens the sender's NAT for the reply. Because both boxes are always on and both retry continuously, no explicit "go now" signal is needed.
- **Multiple candidates (suggested):** wireguard-go holds one endpoint per peer. Make the custom `conn.Endpoint` represent the partner's whole candidate set: while no candidate is confirmed, send each handshake packet to every candidate; once an authenticated packet arrives from one address, use only that address. Fall back to rotating candidates if this proves awkward.
- **Prefer IPv6** when both sides have it. It still needs the same simultaneous-send behaviour to open stateful firewalls.

### 7.4 Diagnostics

At startup and during a failed pairing, classify the local network:

- **Mapping test:** probe both rendezvous UDP ports from the WireGuard socket. If the two observed ports differ, the NAT assigns a new mapping per destination and hole punching will not work from this side.
- **IPv6 available:** yes or no.
- **Manual endpoint configured:** yes or no.

Show the user a plain statement, for example:

> Could not connect to Bob. A connection needs at least one of you to have a public IPv4 address, or both of you to have IPv6. Your network: restrictive NAT, no IPv6. Fix: forward UDP port 41820 on your router to this box and enter your public address under Settings, or ask Bob to do the same.

### 7.5 Supported and unsupported cases

| Alice | Bob | Expected |
|---|---|---|
| ordinary home NAT | ordinary home NAT | works by hole punching |
| port forward or public IP | anything | works |
| IPv6 | IPv6 | works |
| restrictive NAT, no IPv6, no forward | ordinary home NAT | may fail; diagnostic tells one side to forward a port |
| carrier-grade NAT, no IPv6 | carrier-grade NAT, no IPv6 | **unsupported**; clear message |

---

## 8. Services inside the tunnel

Each box listens on its tunnel address, inside the netstack, on two TCP ports. The caller is identified by its source address, which WireGuard guarantees belongs to that partner's key. No passwords are used inside the tunnel.

### 8.1 Storage, port 8000

- Speaks the restic REST backend protocol.
- Routes each request to the calling partner's repository directory: `<data>/repos/<pairing_id>/`.
- **Append-only by default.** Deletes are rejected.
- **Quota** equals the space this box offered that partner. Writes beyond it fail with the error restic expects for a full repository.
- A partner can never read or write another partner's directory. Test this.

### 8.2 Control, port 8001

Small JSON-over-HTTP API between paired boxes.

| Endpoint | Purpose |
|---|---|
| `POST /v1/hello` | exchange protocol versions and software versions; agree on the highest common version |
| `GET /v1/status` | about the caller's repository: `used_bytes`, `quota_bytes`, `repo_initialized`, `last_snapshot_at`, `append_only`, `prune_window_until`, `grace_until` |
| `POST /v1/unpair` | tell the partner this side is ending the pairing |

- `last_snapshot_at` is the modification time of the newest file in the repository's `snapshots/` directory. No protocol parsing is needed.
- `repo_initialized` is whether the repository's `config` file exists.

### 8.3 Local forwarder

For each partner, `bwfd` listens on a local TCP port (suggested: starting at 8431, stored per pairing so it never changes) and forwards connections through the tunnel to that partner's storage port.

- Default bind is `127.0.0.1`.
- The user may switch it to a LAN address so laptops can back up through the box. Warn in the UI that anyone on the LAN can then write encrypted data into the partner's quota.
- The repository URL shown to the user is `rest:http://<bind address>:<port>/`.

---

## 9. Storage policy

### 9.1 Pruning

Append-only storage means `restic forget --prune` fails, so a repository only grows. v1 handles this socially:

- The storing side has a button: **"Allow pruning for 24 hours"** for a given partner. It lifts append-only for that repository until the window ends.
- The partner's UI shows that the window is open (from `prune_window_until`) and the command to run.
- The window closes automatically.

### 9.2 Unpairing

- Either side can unpair. The daemon sends `POST /v1/unpair` if the partner is reachable and unpairs locally either way.
- The side storing data keeps the repository read-only for a **30-day grace period** (configurable), keeps the tunnel up for reads during it, then deletes the data.
- The storing user can delete earlier, behind a confirmation.

### 9.3 Disk accounting

Track used bytes per repository without rescanning the whole tree on every request. A full rescan at startup and once a day corrects drift.

---

## 10. Health and alerts

Per partner, the dashboard shows:

- tunnel state and time of the last handshake;
- my data on their box: used, quota, time of last snapshot;
- their data on my box: used, quota, time of last snapshot;
- warnings: not initialised, quota above 90%, prune window open, grace period running.

Alerts go to a webhook (JSON POST) and optionally by SMTP email. Defaults:

- partner unreachable for 3 days;
- my last snapshot on a partner older than 7 days;
- quota above 90%;
- partner's repository on my box reports not initialised after it was previously initialised.

Send each alert once when the condition starts and once when it clears.

---

## 11. Disaster recovery: "Replace device"

Scenario: Alice's house burns down. Her laptop and her box are gone, including the box's WireGuard key. Her encrypted repository is on Bob's box. Alice has her restic password on a recovery sheet kept somewhere else.

1. Alice installs bwf on any machine. It generates a new key.
2. Alice calls Bob. Bob opens Alice's entry and clicks **"Replace device"**, which produces an invite string of `kind: "replace"` tied to the existing pairing.
3. Alice pastes it. The exchange is the same as pairing (section 6.2).
4. Bob's box swaps Alice's old public key for the new one, derives a new `pair_secret`, and keeps Alice's repository and quota unchanged. The old key can no longer connect.
5. Alice's UI recognises `kind: "replace"` and shows the **restore** command instead of the init command.

Consequences to handle:

- Bob's data that lived on Alice's destroyed box is gone. Bob's box will see `repo_initialized: false` on Alice's new box and must raise an alert telling Bob to initialise and re-upload.
- The same flow covers a stolen or failed box.
- Security rests on two things together: Bob recognising Alice, and the restic password. Someone who tricks Bob gets ciphertext only.

### Recovery sheet

The UI has a printable page containing: the rendezvous address, each partner's display name, the recovery steps above, and a blank line for the restic password. State prominently that the sheet must be kept outside the home and not with the partner who stores the data. bwf never stores or asks for the restic password.

### Recovery drill

Provide a documented drill: restore one small file from a partner into a temporary directory. A button that prints the exact commands is enough for v1.

---

## 12. User interfaces

### 12.1 Web UI

- Served by `bwfd` on a LAN port (suggested default 8420).
- First run shows a one-time setup token in the logs; the user sets an admin password with it. Sessions use secure cookies; protect all state-changing requests against cross-site request forgery.
- Server-rendered Go templates embedded in the binary. Minimal JavaScript, no Node build step.

Pages:

1. **Dashboard:** partners and health (section 10).
2. **Invite:** choose quota, show the invite string with a copy button and its expiry.
3. **Accept:** paste an invite string, choose quota, watch the connection check.
4. **Partner detail:** quotas, verification phrase, restic commands (init, backup, a cron example, restore), allow pruning, replace device, unpair.
5. **Settings:** display name, storage directory, rendezvous address, UDP port, manual public endpoint, forwarder bind address, alert destinations.
6. **Recovery sheet.**
7. **Diagnostics:** the network classification from section 7.4 and recent connection events.

### 12.2 CLI

`bwf` talks to the local daemon over a Unix socket and covers everything the UI does:

```
bwf status
bwf invite --quota 500G
bwf accept <invite-string> --quota 500G
bwf partner <name> allow-prune
bwf partner <name> replace
bwf partner <name> unpair
bwf diagnose
```

---

## 13. State, configuration and packaging

- **State:** one JSON file in the data directory, mode 0600, written atomically (write to a temp file, fsync, rename). It holds the box key, pairings, quotas and settings. Include a schema version and write migrations from the start.
- **Data directory layout:**

  ```
  <data>/state.json
  <data>/repos/<pairing_id>/...
  ```

- **Configuration:** flags and environment variables for data directory, UDP port, web UI address and rendezvous address. Everything else is set in the UI and stored in state.
- **Docker image:** small, non-root user, one volume at `/data`. Document two network setups and test both: host networking (recommended on Linux) and bridge networking with the UDP port published.
- **Binaries:** static builds for linux/amd64 and linux/arm64. The code should also build for macOS and Windows so a laptop can be used for recovery, though those are not release targets for v1.
- **Rendezvous:** its own small image and binary, with a one-page self-hosting guide.
- **Versioning:** the control API, pairing message and rendezvous API are each versioned. A box must refuse cleanly, with a message naming both versions, when no common version exists.

### Suggested repository layout

```
cmd/bwfd/            daemon entry point
cmd/bwf/             CLI entry point
cmd/bwf-rendezvous/  rendezvous entry point
internal/tunnel/     wireguard-go device, custom Bind, netstack, candidates
internal/rendezvous/ client and server for the rendezvous protocol
internal/pairing/    invite strings, mailbox exchange, replace flow
internal/storage/    per-partner repositories, quota, append-only, prune window
internal/control/    in-tunnel control API, client and server
internal/forward/    local forwarder
internal/health/     status aggregation and alerts
internal/state/      state file, schema, migrations
internal/web/        web UI handlers, templates, static assets
test/e2e/            end-to-end tests
test/netsim/         network-namespace NAT simulations
docs/                user guide, self-hosting guide, protocol description
DECISIONS.md         every choice that departs from or adds to this plan
```

---

## 14. Later, not now

Keep these possible; do not build them in v1.

- Automatic port mapping (UPnP, NAT-PMP, PCP). First candidate after v1.
- Short spoken pairing codes using a password-authenticated key exchange.
- Additional in-tunnel services such as SFTP for rsync users.
- An optional relay for double carrier-grade NAT.
- A wrapper that schedules restic for the user.
- A laptop agent that reaches the home box from outside.

---

## 15. Security requirements

Treat each of these as a requirement with a test where a test is possible.

1. The rendezvous never receives `invite_secret`, `pair_secret`, or any WireGuard private key.
2. Pairing messages and endpoint blobs are authenticated encryption; tampered or replayed blobs are rejected.
3. Every peer uses a WireGuard preshared key derived from `pair_secret`.
4. A partner can reach only the storage and control ports, and only its own repository.
5. Storage is append-only unless a prune window is open.
6. Quotas are enforced on the storing side.
7. Invite strings are single-use and expire.
8. Replacing a device revokes the old key immediately.
9. The web UI requires authentication, protects against cross-site request forgery, and binds only where configured.
10. The state file is readable only by the daemon's user. Secrets never appear in logs.
11. The UDP echo cannot be used for amplification.
12. No custom cryptographic primitives. Use the named, maintained libraries.

Write `docs/threat-model.md` covering: a curious partner, a compromised partner box, a compromised user machine (ransomware), a malicious rendezvous, and a network observer. For each, state what they can and cannot do.

---

## 16. Testing

- **Unit tests** for key derivation, invite parsing, blob encryption and replay rejection, quota arithmetic, state migrations and candidate selection.
- **End-to-end test on one host:** start a rendezvous and two daemons, pair them, run real `restic init`, `backup`, `snapshots` and `restore` through the forwarder, and compare restored files with the originals.
- **Network simulation:** use Linux network namespaces and nftables to build two "homes" behind NAT routers and a "public" namespace for the rendezvous. Cover every row of the table in section 7.5, plus a single-sided address change while connected and a both-sided change. These tests need root; run them in CI where that is available and make them skippable locally.
- **Isolation tests:** partner cannot reach other ports, other addresses, or another partner's repository.
- **Policy tests:** delete rejected when append-only; delete allowed in a prune window; write rejected over quota; grace-period deletion.
- **Replace-device test:** old key rejected, new key accepted, repository intact and restorable.
- **Version mismatch test:** two daemons with no common protocol version fail with the clear message.

---

## 17. Milestones

Work in this order. Each milestone ends with passing tests and a short note in `DECISIONS.md`. Stop and report after M0 and after M3, because those two decide whether the design holds.

**M0. Tunnel spike.**
Two processes on one host, each with wireguard-go on netstack and the custom Bind, connected with hard-coded keys and endpoints. An HTTP request crosses the tunnel. A probe packet shares the socket without disturbing WireGuard.
*Done when:* the request succeeds and the shared-socket test passes.

**M1. Rendezvous.**
UDP echo on two ports, mailbox and endpoint APIs, expiry, rate limits.
*Done when:* API tests pass and the echo returns correct addresses over IPv4 and IPv6.

**M2. Pairing.**
Invite strings, mailbox exchange, key derivation, state file, CLI `invite` and `accept`. Endpoints may still be given manually.
*Done when:* two daemons pair through a local rendezvous and complete a handshake.

**M3. Discovery and hole punching.**
Endpoint publishing, candidate handling, reconnect logic, diagnostics, the network-namespace test suite.
*Done when:* every supported row in section 7.5 passes and the unsupported row produces the diagnostic.

**M4. Storage and forwarder.**
Per-partner rest-server handling, append-only, quota, local forwarder.
*Done when:* the restic end-to-end test and the isolation and policy tests pass.

**M5. Control API and health.**
`hello`, `status`, version negotiation, status aggregation, alerts.
*Done when:* the dashboard data is correct in the end-to-end test and alerts fire and clear once each.

**M6. Web UI.**
All pages in section 12.1, authentication, first-run setup.
*Done when:* a person can pair two boxes and run a backup using only the browser and the commands the UI shows.

**M7. Lifecycle.**
Prune window, unpair with grace period, replace device, recovery sheet.
*Done when:* the replace-device and grace-period tests pass.

**M8. Packaging and documentation.**
Docker images, static binaries, user guide, self-hosting guide, protocol description, threat model.
*Done when:* a fresh machine can go from `docker run` to a completed backup by following the guide alone.

**M9. Automatic port mapping** (after v1).

---

## 18. Definition of done for v1

Two people on ordinary home internet connections can each run one Docker command, exchange one invite string, and within a few minutes each run a restic backup that lands encrypted on the other's box. If either box's address changes, the connection recovers by itself. If one box is destroyed, its owner can restore everything onto a new machine with their friend's help and their restic password. If the two networks cannot connect, both users are told why and what to change.

---

## 19. Working agreements

- Verify library and tool behaviour against current documentation and source; do not rely on this plan's memory of flag names or APIs.
- Record every decision that adds to or departs from this plan in `DECISIONS.md`, with the reason.
- Ask before changing anything marked "decided" or anything in section 15.
- Prefer boring, readable code over clever code. Other people will audit this before trusting it with their backups.
- Keep commits small and each one passing tests.
- Do not add dependencies casually; each new one gets a line in `DECISIONS.md`.

## 20. Open questions for the project owner

Raise these; do not decide them silently.

1. **Licence.** Not yet chosen. Check compatibility with wireguard-go and rest-server.
2. **Default public rendezvous.** Who runs it, and under what hostname? Until this is answered, the default is unset and the user must supply an address.
3. **Project and binary names.** `bwf`, `bwfd` and `bwf-rendezvous` are placeholders.
4. **Default ports.** 41820 (tunnel), 41821 and 41822 (echo), 8420 (web UI), 8431 and up (forwarders) are suggestions.
5. **Grace period and alert thresholds.** 30 days, 3 days and 7 days are suggestions.
