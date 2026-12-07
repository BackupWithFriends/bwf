# Implementation contracts for M1, M2 and the M3 hooks

This file is the single source of truth for the engineers who build M1
(rendezvous), M2 (pairing) and the parts of M3 (discovery and hole punching)
that M2 must leave room for. Several people implement it at the same time, so
it fixes names, signatures, byte layouts and constants exactly. If you must
depart from it, stop and say so in your handback. Do not quietly do something
different, because another engineer is coding against this text.

Reference documents: `backup-with-friends-plan.md` (cited as "plan §N"),
`DECISIONS.md`, and the code in `internal/tunnel` and `internal/echo` (M0).
The user- and auditor-facing description is `docs/protocol.md`. It is derived
from this file, and this file wins where the two differ.

**Status (owner follow-ups after laptop app slice 1):** §25 adds the
owner's 2026-12-07 decisions: a device's web UI over plain HTTP on
loopback (`bwf_session` cookie; HTTPS only for a device forced onto the
network with `--web-allow-remote`), a box default storage limit for new
devices with clear "box full" errors on the laptop, device sets home
only until friends are picked, no device cap beyond 1024 device sets
(rendezvous requests paced), a configurable backup window on the device
(up to 12 hours), and hold changes at once until the storing box has
the pairing's first data (`first_data_at`, persisted, never reset,
reported to the owner); state schema v9.

**Status (laptop app, slice 1):** §24 adds device mode: a stored role
per data directory (`bwfd --mode device`), enrolment of a laptop with
its home box by a short code and six words confirmed on both sides, the
device as a WireGuard peer of its box found through the rendezvous (and
directly on the home LAN) with quick reconnects after sleep and network
changes, one append-only device set per laptop on the box with
session-gated access and box-planned retention, the local API and CLI
for both roles, the web pages of both roles (§24.13), and state schema
v8. The review of slice 1 corrected retention bucketing (arrival times,
§24.10 step 5), recovery's recognition of device sets (§24.8.6), the
maintenance of device sets without a device (§24.8.4), the device's
network events (§24.5.5), snapshot paths on Windows (§24.9) and the
files-changed count (§24.9.2); see §24.22 "Review of slice 1".

**Status (after M7):** §23 adds the owner follow-ups: the storing box's
owner can always remove a friend's data from their own box (also over a
freeze, reported to the friend), a fixed-amount and a 7-day burst alert,
the first learned hold value applied at once, a configurable set limit
per friend (default 64), configurable forwarder base port and alert
thresholds, and state schema v7.

**Status (M7):** §22 adds the lifecycle: unpair with a grace period
(read-only partner areas, deletion held to the delete hold's rules,
undo), replace device with a recovery identity proof and the friend's
confirmation, block, bringing an adopted set's copy home (fetch), and
state schema v6.

**Status (M6):** §20 adds the web UI (HTTPS with a self-signed
certificate, admin password, sessions and CSRF, the first-run wizard, the
pages) and state schema v4. M7 now uses schema v5 (*S3:* superseded by
§21.9: S3 takes v5, **M7 uses v6**).

**Status (M5b):** §19 adds backup sets, the household key and recovery
sheet, multi-set storage (state schema v3), and the slice 2 contracts for
the restic runner, mirroring, scrub and restore. Slice 1 is specified
precisely; delayed deletion is reserved (§19.13).

**Status (M5):** §18 adds the control status API, the liveness ping,
health status and alerts (state schema v2).

**Status (M4):** §17 adds storage and the local forwarder.

**Status (M3):** M1 and M2 are built, together with the §13.2 tunnel
hooks. M3's connection logic is built: `internal/discovery` (§13.4), the
daemon's discovery loop, reconnect schedule and diagnostics (§11, §12.5,
§13.3). The M3 network-simulation suite (`test/netsim`) is separate work.
Paragraphs marked "As built" record where the code settled a detail this
text left open or departed from it; they are the contract now.

Conventions used here:

- "MUST" means the contract. "Suggested" means you choose, but write down why.
- Hex is always lowercase. Base64 is always standard base64 with padding
  (`encoding/base64.StdEncoding`), as WireGuard uses for keys.
- `||` means byte concatenation.
- Sizes are in bytes unless stated otherwise.

---

## 0. Ownership, dependencies and shared rules

### 0.1 Who owns what

Each engineer edits only their own paths. Files owned by "orchestrator" are
changed only by the person who merges the work.

| Owner | Paths | Milestone |
|---|---|---|
| E1 rendezvous | `internal/rendezvous/**`, `cmd/bwf-rendezvous/**`, `internal/echo/server.go` (rate-limit hook only, §7.3), `internal/version/**` | M1 |
| E2 pairing | `internal/pairing/**`, including `internal/pairing/wordlist.txt` | M2 |
| E3 state | `internal/state/**` | M2 |
| E4 control | `internal/control/**` | M2 |
| E5 daemon and CLI | `internal/daemon/**`, `internal/localapi/**`, `cmd/bwfd/**`, `cmd/bwf/**`, `test/e2e/**` | M2 (starts after E1 to E4 have compiled APIs) |
| E6 tunnel and discovery | `internal/tunnel/**` (bind.go, tunnel.go and tests), `internal/discovery/**` | M3 (the §13 hooks may be done in parallel with M2) |
| orchestrator | `go.mod`, `go.sum`, `deps.go`, `DECISIONS.md`, `docs/**` | all |

`internal/version` is tiny, and E1 creates it with exactly this content:

```go
// Package version holds the software version, set at build time with
//   -ldflags "-X github.com/bwf/bwf/internal/version.Version=1.2.3"
package version

// Version is the release version, or "0.0.0-dev" for development builds.
var Version = "0.0.0-dev"

// Software returns the software string sent to partners and the rendezvous,
// for example "bwf/1.2.3".
func Software() string { return "bwf/" + Version }
```

(As built: gofmt turns the `-ldflags` line of the doc comment into an
indented code line after a blank `//` line. The content is otherwise as
above.)

Library packages (`internal/rendezvous`, `internal/control`) do not import
`internal/version`. They take version strings in their config structs, so
that tests can set them. Only `cmd/*` and `internal/daemon` import it.

### 0.2 Import rules (so that parallel work compiles)

The M2 packages written in parallel MUST NOT import each other. Each may
import only the standard library, the allowed modules, and the packages that
already exist (`internal/tunnel`, `internal/echo`).

| Package | May import (internal) |
|---|---|
| `internal/pairing` | `internal/tunnel` |
| `internal/rendezvous` | `internal/echo` |
| `internal/state` | `internal/tunnel` |
| `internal/control` | none |
| `internal/discovery` | `internal/tunnel`, `internal/echo` |
| `internal/localapi` | none |
| `internal/daemon` | all of the above, plus `internal/version` |
| `cmd/bwfd` | `internal/daemon`, `internal/localapi` (default data directory), `internal/version` |
| `cmd/bwf` | `internal/localapi`, `internal/version` |

Test files (`_test.go`) may also import `internal/tunnel` and
`internal/echo`, for example to run hello across a real tunnel.
`test/e2e` imports everything.

For this reason some small types appear in more than one package. Each has
the same underlying type and the same values, and the daemon converts between
them:

- `pairing.Slot`, `rendezvous.Slot`: `byte`, with values `'a'` and `'b'`.
- `pairing.PairSecret` and `state.PairSecret`: `[32]byte`.
- `pairing.SecretShare` and `state.SecretShare`: `[32]byte`.
- `pairing.InviteSecret` and `state.InviteSecret`: `[16]byte`.
- `pairing.MailboxID` and `pairing.PairID`: `[32]byte`. The rendezvous client
  takes a plain `[32]byte`, which a named array type is assignable to without
  a conversion.

Allowed modules: the standard library, `golang.org/x/crypto`,
`golang.org/x/net` and `golang.zx2c4.com/wireguard`. `golang.org/x/time` is
only an indirect dependency, so do not use it. Write the token bucket in §6.7
yourself. Use the standard library's `crypto/hkdf` for HKDF, which is what
`x/crypto/hkdf` now wraps anyway. Use `golang.org/x/crypto/chacha20poly1305`
(`NewX`) for XChaCha20-Poly1305. No cgo. Everything must build for
linux, darwin and windows.

As built (M2): `deps.go` is deleted, because every module it pinned is now
imported by real code, except `x/crypto/hkdf`, which this section replaces
with `crypto/hkdf` (the module stays required through `chacha20poly1305`).
`x/crypto/acme/autocert` needs `golang.org/x/text`, which is not in
`go.mod`; see §7.4.

### 0.3 Secret types

Plan §15.10 says secrets never reach logs or error strings. Every new secret
type follows the pattern of `tunnel.PrivateKey` (`internal/tunnel/keys.go`):

- `String()` returns a fixed placeholder such as `"(pair secret)"`.
- `Format(fmt.State, rune)` writes the placeholder for every verb.
- `LogValue() slog.Value` returns the placeholder.
- `MarshalText()` returns the placeholder. As a result, embedding a secret
  type in a struct that goes through `encoding/json` writes the placeholder,
  not the secret. Persisting a secret therefore needs an explicit encoding.
- There is NO `UnmarshalText`.
- `Base64Secret() string` returns the real encoding (`Hex()` for the two IDs
  below). Its doc comment carries the same WARNING as in `keys.go`.
- A `Parse...` function never includes its input in an error.
- `IsZero() bool`.

The following are secrets and MUST use this pattern:

| Type | What it is |
|---|---|
| `tunnel.PrivateKey`, `tunnel.PresharedKey` | already exist |
| `pairing.InviteSecret` (16 bytes) | root secret of an invite |
| `pairing.PairingKey` (32) | AEAD key for pairing messages |
| `pairing.SecretShare` (32) | each side's ephemeral X25519 private key for one exchange (§2.1). Its public half, `pairing.KeyShare`, is not secret and prints as base64 |
| `pairing.PairSecret` (32) | per-pairing root secret |
| `pairing.EndpointKey` (32) | AEAD key for one direction of endpoint blobs |
| `pairing.MailboxID`, `pairing.PairID` (32) | bearer tokens at the rendezvous. Placeholders are `"(mailbox id)"` and `"(pair id)"`. The explicit accessor is `Hex() string`, not `Base64Secret` |
| `pairing.Invite` | the whole invite contains the secret. `SecretString()` is the explicit accessor (§3) |
| `state.InviteSecret`, `state.SecretShare`, `state.PairSecret` | the mirrors in §0.2 |

The rendezvous server never decodes IDs into these types. It keeps them as
`[32]byte` map keys and MUST NOT log them.

### 0.4 Errors that cross the network

- Go's `*url.Error` embeds the full request URL, and our URLs contain
  `mailbox_id` and `pair_id`. The rendezvous client MUST unwrap
  `*url.Error` and report only `op`, `host` and the inner error, for example
  `rendezvous backupwithfriends.com: get mailbox: context deadline exceeded`.
  Add a test that the error string of a failed request contains no 64-hex-
  character run.
- Error messages from the server and from our own packages never contain IDs,
  keys, invite strings or blob contents.

### 0.5 Logging

Use `log/slog` everywhere and pass a `*slog.Logger` in config; nil means
discard. Never log: invite strings, `invite_secret`, `mailbox_id`,
`pair_id`, any key, secret share or pair secret, blob or message bytes, or
rendezvous request paths. The daemon may log partner display names, partner
public keys, tunnel addresses and UDP endpoint addresses, because these are
the user's own logs about their own pairings. The rendezvous server logs no
client IPs and no paths at all (§6.8).

---

## 1. Constants

Put each constant in the package listed. Other packages copy the value and
add a comment naming the source, so that no extra imports are needed.

| Name | Value | Package |
|---|---|---|
| `pairing.InvitePrefix` | `"bwf1:"` | pairing |
| `pairing.InviteSecretSize` | 16 | pairing |
| `pairing.InviteTTL` | 24 h | pairing |
| `pairing.DefaultRendezvousPort` | 443 | pairing |
| `pairing.DefaultRendezvousHost` | `"rv.backupwithfriends.com"` | pairing |
| `pairing.ProtoVersions` | `[]int{1}` | pairing |
| `pairing.MaxMessageSize` | 4096 (sealed size) | pairing |
| `pairing.MaxBlobSize` | 1024 (sealed size) | pairing |
| `pairing.MaxCandidates` | 8 | pairing |
| `pairing.VerificationWords` | 6 | pairing |
| `rendezvous.APIVersions` | `[]int{1}` | rendezvous |
| `rendezvous.DefaultEchoPorts` | 41821, 41822 | rendezvous |
| `rendezvous.MaxMailboxBody` | 4096 | rendezvous |
| `rendezvous.MaxEndpointBody` | 1024 | rendezvous |
| `rendezvous.MailboxTTL` | 24 h | rendezvous |
| `rendezvous.EndpointTTL` | 30 days (720 h) | rendezvous |
| `rendezvous.MaxWait` | 60 s | rendezvous |
| `control.Port` | 8001 | control |
| `control.Versions` | `[]int{1}` | control |
| storage port (M4) | 8000 | storage |
| `state.SchemaVersion` | 1 | state |
| `state.DefaultUDPPort` | 41820 | state |
| `state.DefaultForwarderBind` | `"127.0.0.1"` | state |
| `state.FirstForwarderPort` | 8431 | state (§23.6.2: the default of `settings.forwarder_first_port`, `state.DefaultForwarderFirstPort`) |
| `state.DefaultRendezvous` | `"rv.backupwithfriends.com"` | state |
| `daemon.ConnectCheckTimeout` | 90 s | daemon |
| `daemon.TunnelUpWindow` | 180 s (a handshake within this means "up") | daemon |
| `daemon.PublishInterval` | 10 min | daemon |
| fetch interval while the tunnel is up (`upFetchInterval`, unexported) | 10 min (= `PublishInterval`, §12.5) | daemon |
| unconfirmed acceptor pairing removed after (`unconfirmedGiveUp`, unexported) | 48 h (§12.3) | daemon |
| cancel's final read of slot b (`cancelReadTimeout`, unexported) | 10 s (§12.2) | daemon |
| rendezvous defaults: `MaxBytesPerClient`, `MaxWaitersPerNet`, `MaxConnsPerClient`, `MaxConns` | 4 MiB, 64, 64, 20000 (§6.5, §7.4) | rendezvous (`Config`) |
| rendezvous memory charges (unexported) | 512 + `cap(body)` per item, 256 per tombstone, 24 KiB per long poll (§6.5) | rendezvous |
| rendezvous `IdleTimeout` | 30 s (§7.4) | rendezvous (`HTTPServer`) |
| web UI port (M6) | 8420 | web |

---

## 2. Key schedule

### 2.1 HKDF

Every derivation is a single call:

```go
k, err := hkdf.Key(sha256.New, ikm, nil /* salt */, info, 32)   // crypto/hkdf
```

- **Salt: none** (nil). RFC 5869 then uses a string of zero bytes as long as
  the hash output. The input keying material is uniformly random or an
  X25519 output in every case (invite secret, the DH of the key shares,
  pair secret), so a salt adds nothing.
  Separation between outputs comes from the distinct `info` strings.
- Each output is its own `hkdf.Key` call with its own `info`. Outputs are
  NOT slices of one long expansion.
- The `info` strings are ASCII and are written here exactly. The `-v1` is
  part of the string.
- The only possible error from `hkdf.Key` is for an over-long output, which
  cannot happen with these lengths. Wrap it in a panic with a fixed message,
  as `tunnel.PrivateKey.PublicKey` does.

| Output | IKM | info | Length | Encoding where it leaves the box |
|---|---|---|---|---|
| `mailbox_id` | `invite_secret` (16) | `bwf-mailbox-id-v1` | 32 | hex, in rendezvous URL paths |
| `pairing_key` | `invite_secret` | `bwf-pairing-key-v1` | 32 | never leaves the box |
| `pair_secret` | `X25519(own secret_share, partner key_share) \|\| key_share_a \|\| key_share_b` (96) | `bwf-pair-v1` | 32 | never leaves the box |
| `pair_id` | `pair_secret` | `bwf-pair-id-v1` | 32 | hex, in rendezvous URL paths |
| `endpoint_key_a_to_b` | `pair_secret` | `bwf-endpoint-key-a-to-b-v1` | 32 | never |
| `endpoint_key_b_to_a` | `pair_secret` | `bwf-endpoint-key-b-to-a-v1` | 32 | never |
| `wg_psk` | `pair_secret` | `bwf-wg-psk-v1` | 32 | handed to wireguard-go as the peer's preshared key |
| verification bytes | `lo \|\| hi` (64), see §2.2 | `bwf-verify-v1` | 6 | words, shown to users |

**Key shares.** Each box makes a fresh `secret_share` (32 random bytes, used
as an X25519 private key, RFC 7748) for each invite or accept, and sends
only its public half, `key_share = X25519(secret_share, 9)`, in its pairing
message (§4.2). The X25519 output is the same on both sides, and
`key_share_a` is always slot a's key share, whichever side computes it, so
both sides get the same `pair_secret`. An X25519 output of all zeros (the
partner sent a low-order point) is rejected (`crypto/ecdh` does this) and
fails the pairing with `ErrInvalidMessage`. Use `crypto/ecdh`'s `X25519()`;
there is no hand-written curve code.

Why a Diffie-Hellman step: the pairing messages are sealed with
`pairing_key`, which anyone holding the invite string can derive, and the
mailbox can be read by anyone who knows `mailbox_id`. If the pair secret
were made from values carried in those messages, someone who only *reads*
the invite string (and long-polls the mailbox next to the inviter) would
learn `pair_id`, both endpoint keys and `wg_psk`, could forge endpoint
blobs, and would be invisible to both users. With the DH step, such a
passive invite holder learns only the two public key shares. To learn the
pair secret it must substitute its own key share, that is, run an active
man-in-the-middle, which the verification phrase shows (§2.2).

"a to b" means that slot a seals the blob and slot b opens it.

`pair_id` is a bearer token at the rendezvous. It is not the local pairing
ID used in `<data>/repos/<id>/` (see §9.2). A replace (plan §11) derives a
new `pair_secret` and therefore a new `pair_id`, while the local ID and the
repository stay the same.

### 2.2 Verification phrase

Plan §6.2 step 4.

1. Let `pk1` and `pk2` be the two WireGuard public keys (32 bytes each).
   If they are equal, return an error ("cannot pair a box with itself").
2. `lo, hi` = the two keys ordered by `bytes.Compare` (lexicographic,
   unsigned). This makes the phrase independent of order, so both sides get
   the same words without knowing slots.
3. `v = hkdf.Key(sha256.New, lo || hi, nil, "bwf-verify-v1", 6)`.
4. The phrase is `words[v[0]] + " " + words[v[1]] + ... + " " + words[v[5]]`:
   six words, lowercase, separated by single ASCII spaces.

**Why six words, and what they do not stop.** The phrase only helps against
someone who can read *and replace* the invite string, and who then runs a
man-in-the-middle pairing with both sides. The acceptor reads slot a before
writing slot b (§12), so the attacker must fix the key it shows the acceptor
before it learns the acceptor's key. Toward the inviter, though, the
attacker plays the acceptor and moves last: it has seen the inviter's key,
its own key toward the acceptor, and the acceptor's key before it picks the
key it shows the inviter. Matching the two phrases is therefore a
second-preimage search over the phrase bits, which the attacker must finish
within the invite's 24 hours and before the acceptor gives up waiting.

The cost is one X25519 key generation per guess: about 2^32 guesses for
four words and 2^48 for six. 2^48 full scalar multiplications are tens of
thousands of CPU-days, so six words rule out a casual or single-machine
attacker. They do **not** rule out a well-funded one: renting that many
cores for a day is possible, and incremental key generation (adding a fixed
point to the previous key, as vanity-key tools do) or GPUs are much faster
than full scalar multiplications. We have not measured those. So the
phrase raises the cost of the attack from nothing to "large and
deliberate", but it is not a guarantee, and contracts and docs must not call
it one. Closing the gap needs a commit-then-reveal step (the acceptor first
posts a hash of its key, so no party picks its key after seeing all the
others), which costs another mailbox round and a protocol change; it is
recorded as a possible later improvement (DECISIONS.md). The phrase stays
informational, not blocking (plan §6.2).

### 2.3 Word list

The list is `internal/pairing/wordlist.txt`, embedded with `//go:embed`.
Licence concerns rule out copying an existing list, so E2 writes it. The rules:

- Exactly 256 lines. Each line is one word followed by `\n`, including the
  last. No blank lines, no comments, no carriage returns.
- Each word is 3 to 7 ASCII lowercase letters `a`-`z`.
- Common, concrete, easy-to-spell English words. No homophone pairs (for
  example not both "sea" and "see"), no offensive words, no word that is a
  prefix of another word in the list, and no two words that share their
  first four letters. The four-letter rule keeps the words apart when read
  aloud.
- Sorted alphabetically, so that review is easy.
- Line `i` (0-based) is the word for byte value `i`.

The list is part of the protocol: both users compare words computed on two
boxes. A test MUST pin the SHA-256 of the file, so that any edit fails the
test and is a deliberate protocol change. A test MUST also check every rule
above. `docs/protocol.md` will publish the final list's SHA-256.

---

## 3. Invite string

### 3.1 Grammar

```
invite      = "bwf1:" secret "@" host [ ":" port ]
secret      = 26 * b32char          ; base32 of the 16-byte invite_secret
b32char     = ALPHA / "2"-"7"       ; RFC 4648 §6 alphabet, no padding
host        = dns-name / ipv4 / "[" ipv6 "]"
port        = 1*5DIGIT              ; 1..65535, default 443
```

- Base32 uses the standard alphabet (`A-Z2-7`) from RFC 4648 §6 with no
  padding: `base32.StdEncoding.WithPadding(base32.NoPadding)`. 16 bytes give
  26 characters, and the last character holds 3 data bits and 2 zero bits.
- **Output form:** the whole string is lowercase. `:443` is omitted. IPv6
  hosts are always bracketed. Example (test vector §16):
  `bwf1:aaaqeayeaudaocajbifqydiob4@backupwithfriends.com`.
- `dns-name`: 1 to 253 characters after the trailing dot is removed. It is
  made of dot-separated labels of 1 to 63 characters from `[a-z0-9-]`, and a
  label does not start or end with `-`. Single labels such as `localhost`
  are allowed. Non-ASCII names must be given in punycode. A name that parses
  as an IPv4 address is treated as IPv4.
- An IPv6 literal MUST be bracketed, with or without a port. Zones
  (`%eth0`) are rejected.

### 3.2 Parsing (`pairing.ParseInvite`)

Be lenient about what chat apps do to text, strict about everything else:

1. Remove every rune for which `unicode.IsSpace` is true, plus U+200B, U+200C,
   U+200D, U+2060 and U+FEFF, anywhere in the string. Chat apps wrap long
   lines and insert zero-width characters.
2. Match the prefix case-insensitively. Then:
   - `bwf1:` continues.
   - `bwf<digits>:` with other digits returns `*InviteVersionError{Got: n}`,
     whose message is: `this invite uses invite format N, but this version of
     bwf understands format 1; update bwf on this box` (or "...the box that
     made the invite..." when N < 1, which cannot happen today).
   - Anything else returns `ErrNotInvite` ("this is not a bwf invite; it
     should start with bwf1:").
3. Split at the first `@`. A missing `@` or an empty host returns
   `ErrInvalidInvite`.
4. Secret: uppercase it. It must be exactly 26 characters and decode with the
   no-padding encoding. It must also be **canonical**: re-encoding the 16
   bytes gives the same 26 characters. Go's base32 has no strict mode, so
   without this check four different strings would decode to the same
   secret. A failure returns `ErrInvalidInvite`. No error ever includes the
   secret part. The digits 0, 1 and 8 are not in the alphabet; the error for
   them is the same, and no mapping is attempted.
5. Host: lowercase it, strip one trailing `.`, and parse as in §3.1. As
   built, errors do **not** name the host: every `ParseInvite` error wraps
   `ErrInvalidInvite` with a fixed reason, so no odd input can leak the
   secret into an error.
6. Port: a decimal number from 1 to 65535 with no sign and no leading zero.
   The default is 443.

`ParseInvite(inv.SecretString())` MUST return `inv`, and `SecretString` of a
parsed invite MUST be the canonical lowercase form (round-trip tests).

Edge cases settled while building (M2):

- `bwf:`, `bwf01:` (leading zero) and format numbers longer than 9 digits
  are `ErrNotInvite`. Only `bwf<1-9 digits, no leading zero>:` gives
  `InviteVersionError`.
- After the prefix only ASCII is accepted, and case folding is ASCII-only
  (so U+017F and the Kelvin sign cannot pass as letters).
- Hosts (`ParseInvite` and `NewInvite`): the unspecified and multicast
  addresses are rejected; a DNS name whose last label is all digits
  (`1.2.3`) is rejected, because resolvers may read it as IPv4; IPv6 hosts
  are stored in `netip` canonical form.
- `NewInvite` errors are plain `pairing: cannot make an invite ...` errors
  (they may name the configured host) and do not wrap `ErrInvalidInvite`.

### 3.3 Scheme: https, with one exception

An invite never carries a URL scheme. The rendezvous is reached over
`https://host:port`, except in this case, which exists only for tests and
self-hosting on a trusted LAN:

> A box uses plain `http://host:port` for an invite host only if its own
> configured rendezvous (the `--rendezvous` flag, the `BWF_RENDEZVOUS`
> variable or the `rendezvous` setting) is exactly `http://<same host>:<same
> port>`.

When a box is configured with `http://host:port`, its invites say
`@host:port`. The decision is made when the invite is accepted. The result is
stored in the pairing (`state.Pairing.Rendezvous`, §9.2) as either
`host[:port]` or `http://host:port`. `rendezvous.ParseAddress` (§7.2) parses
that stored form.

### 3.4 Pair and replace invites

Pair and replace invites have the same format. The kind is inside the
encrypted slot a message (`kind: "pair"` or `"replace"`, §4.2), so the string
does not tell an attacker which it is. This matches plan §11, step 2:
"produces an invite string of `kind: "replace"`".

The inviter links a replace invite to an existing pairing locally: its
`state.PendingInvite` has `Kind: "replace"` and `ReplacesPairingID: <local
pairing id>` (§9.2). Nothing on the wire names the old pairing. When slot b
arrives, the inviter checks that the acceptor also sent `kind: "replace"`
and then rewrites that pairing (§12.4). *(M7: the pairing is rewritten
only when the friend confirms, §22.5.5; slot b only makes a candidate.)*

---

## 4. Pairing message

### 4.1 Envelope

The rendezvous stores the sealed message as the body of
`PUT /v1/mailbox/{mailbox_id}/{slot}`:

```
body = format (1 byte, 0x01) || nonce (24 bytes) || ciphertext-with-tag (len(plaintext) + 16)
```

- AEAD: XChaCha20-Poly1305 (`chacha20poly1305.NewX(pairing_key)`).
- The nonce comes from `crypto/rand`, fresh for every seal.
- Associated data is 50 bytes in this fixed layout. It is not a formatted
  string:

  ```
  ad = "bwf-pairing-msg"   (15 ASCII bytes)
    || 0x00
    || format              (1 byte, 0x01, the same as body[0])
    || slot                (1 byte, 'a' = 0x61 or 'b' = 0x62: the slot this message is written to)
    || mailbox_id          (32 raw bytes)
  ```

  The slot binding means a message cannot be reflected into the other slot.
  The mailbox binding means a message cannot be replayed into another
  mailbox. The label separates pairing messages from endpoint blobs.
- `len(body)` MUST be at most 4096 (`MaxMessageSize`), so the plaintext is
  at most 4055 bytes. `SealMessage` returns `ErrTooLarge` beyond that.
- Opening: if `len(body) < 41` the result is `ErrMalformed`. If
  `body[0] != 0x01` the result is `ErrUnsupportedFormat`, whose message is
  "pairing message format N is not supported by this version of bwf
  (supports 1)". If authentication fails the result is `ErrDecrypt`, with the
  message "could not decrypt the partner's pairing message (the invite is
  wrong, or the message was altered)". A body over 4096 bytes is
  `ErrTooLarge`. Format errors wrap `ErrUnsupportedFormat` and validation
  errors wrap `ErrInvalidMessage` ("invalid pairing message: invalid
  <field>", never a value), so callers test with `errors.Is`.
- Decoding uses `json.Unmarshal`: unknown fields are ignored, trailing
  bytes are rejected, numbers must be plain non-negative integers, and a
  missing or `null` required field is rejected. An all-zero
  `key_share` is rejected. Display names are trimmed with
  `strings.TrimSpace` on seal and open, and invalid UTF-8 is rejected.
- There is no padding. The rendezvous therefore sees the message length,
  which depends mainly on the display name. This is acceptable.

### 4.2 Plaintext

UTF-8 JSON object. The sender writes the fields in this order. The receiver
ignores unknown fields, which is how later versions add fields.

| Field | JSON type | Rules |
|---|---|---|
| `kind` | string | `"pair"` or `"replace"` |
| `wg_public_key` | string | base64 of 32 bytes; not all zeros |
| `display_name` | string | see below |
| `offered_quota` | number | bytes this side will store for the other; integer from 0 to 2^53-1 |
| `proto_versions` | array of numbers | 1 to 16 integers, each from 1 to 65535 |
| `key_share` | string | base64 of the sender's 32-byte X25519 public key share (§2.1); not all zeros. The private `secret_share` it comes from is never sent |
| `software` | string | 1 to 64 bytes of printable ASCII (0x20 to 0x7E), for example `bwf/0.1.0` |

Display name rules apply both when sending (reject) and when receiving
(reject the message with `ErrInvalidMessage`):

- Measured after `strings.TrimSpace`, it is 1 to 64 Unicode code points.
- It contains no rune for which `unicode.IsControl` is true, and none of
  U+061C, U+200E, U+200F, U+2028, U+2029, U+202A to U+202E, or U+2066 to
  U+2069 (bidirectional controls and line separators). This protects
  terminals and the web UI from a hostile partner name.

A zero `offered_quota` is valid: the side stores nothing and gets backup
space only. `ErrInvalidMessage` errors name the field ("invalid
display_name") but never echo a value.

### 4.3 Version negotiation (`proto_versions`)

`proto_versions` lists the **pair protocol** versions a box supports. A pair
protocol version fixes the key schedule after pairing (§2.1, pair_secret and
below) and the endpoint blob format (§5). The control API has its own
negotiation in `hello` (§10). This box supports `pairing.ProtoVersions =
[1]`.

```go
// NegotiateVersion returns the highest version present in both lists.
func NegotiateVersion(ours, theirs []int) (int, error)   // error is *VersionError
```

```go
type VersionError struct {
    Protocol string // "pair protocol", "control API", "rendezvous API"
    Ours     []int
    Theirs   []int
}
// Error, for example:
// "no common pair protocol version: this box supports [1], the partner's box supports [2]; update the older box"
```

The same type is used by `control` and `rendezvous`. Each package defines its
own copy with this exact message format, because of §0.2. Both sides check
versions in the flow:

- The acceptor reads slot a first. If there is no common version, it still
  posts its slot b message, so that the inviter learns the versions and can
  show the same error. It then fails without storing anything, showing the
  `VersionError`.
- The inviter, on reading slot b, computes the negotiation and, if it fails,
  shows the error, deletes the mailbox and drops the pending invite.

The agreed version is stored per pairing (`ProtoVersion`).

---

## 5. Endpoint blob

### 5.1 Plaintext

```json
{"candidates":[{"addr":"198.51.100.7:41820","source":"observed"}],"timestamp":1764790000,"counter":1764790000123}
```

| Field | Type | Rules |
|---|---|---|
| `candidates` | array | 0 to 8 (`MaxCandidates`) entries |
| `candidates[].addr` | string | `host:port` (IPv6 hosts bracketed). For `observed` and `portmap` the host MUST be an IP literal (`netip.ParseAddrPort`; not unspecified, not multicast, port not 0, no zone). IPv4-mapped IPv6 is **rejected** for every source, so the writer MUST `Unmap()` addresses from dual-stack sockets. For `manual` it may be a DNS name (plan §7.2, dynamic DNS), in any letter case with one optional trailing dot; it is returned as written, and the receiver lowercases it before resolving |
| `candidates[].source` | string | `"manual"`, `"observed"` or `"portmap"` |
| `timestamp` | number | Unix seconds when sealed; informational only, but **required**: `Validate` rejects values before 1970 or above 2^53-1, including a zero `time.Time`, so the writer always sets it |
| `counter` | number | integer from 1 to 2^53-1; see §5.3 |

Unknown fields are ignored. An empty `candidates` list is valid: it says "I
am alive but know no address".

**Resolving manual names:** the receiving side resolves a DNS name (A and
AAAA, `net.DefaultResolver.LookupNetIP`) each time it builds a candidate set
(§13.3). The sender does not resolve its own name, because the partner may
see different DNS than the sender does.

### 5.2 Envelope

```
body = format (1 byte, 0x01) || nonce (24) || ciphertext-with-tag
key  = endpoint_key_a_to_b when slot a writes, endpoint_key_b_to_a when slot b writes
ad   = "bwf-endpoint-blob"   (17 ASCII bytes)
    || 0x00
    || format                (0x01)
    || writer slot           ('a' or 'b')
    || pair_id               (32 raw bytes)
```

`ad` is 52 bytes. The sealed `len(body)` is at most 1024 (`MaxBlobSize`), so
the plaintext is at most 983 bytes. Eight bracketed IPv6 candidates fit with
room to spare. The opening errors are the same as in §4.1.

### 5.3 Counter and replay rule

- **Writer:** `counter = max(our_last_counter + 1, now_unix_milliseconds)`.
  Persist the new value in state (`OurBlobCounter`) **before** the PUT.
  Using the clock as a floor means that restoring an old state file does not
  make the partner reject our blobs for ever.
- **Reader**, with `last = PartnerBlobCounter` from state:
  - `counter > last`: accept, use the candidates, and persist `counter`.
  - `counter == last`: the blob is the one we already accepted. This is not
    an error, and nothing is persisted. If the pairing manager has **no
    candidate set installed in memory** (for example right after a daemon
    restart), it still uses these candidates. Otherwise it ignores the
    blob.
  - `counter < last`: a replay or a rollback. Reject it with
    `ErrReplay`, log once per distinct counter value, and keep the current
    candidates.

What this does and does not stop. The rule rejects any blob **older than
the last one this box accepted**. It cannot reject a blob that is older
than the partner's latest but newer than our last accepted one: the
rendezvous could keep such a blob and serve it later instead of the latest
(an address list that is out of date). To keep that window short, the
pairing manager fetches the partner's blob every 10 minutes even while the
tunnel is up (installing nothing), so the stored counter stays close to the
partner's latest. Like withholding or delaying blobs, which the rendezvous
can always do, this affects only availability: WireGuard still
authenticates every packet. The receiver does not check the `timestamp` for
freshness (the two clocks may differ), and does not reject counters far in
the future: a single blob with a huge counter would lock out every later
genuine blob, but only the partner can seal a blob (the endpoint keys come
from the pair secret, §2.1), and a partner can stop answering anyway.

`pairing.CheckCounter(last, got uint64) error` returns nil, `ErrUnchanged` or
`ErrReplay`. `NextCounter` treats a clock before 1970 as 0 and does not cap
its result (a value above 2^53-1 fails `Validate` at seal time). Blob
decrypt failures wrap `ErrDecrypt` with the text "could not decrypt the
partner's endpoint blob (the keys are wrong, or the endpoint blob was
altered)"; a body over 1024 bytes is `ErrTooLarge`. The caller handles `ErrUnchanged` as described above. A replace resets both counters to 0, because the keys change.

---

## 6. Rendezvous HTTP API (version 1)

The base URL is `https://host[:port]` (or `http://` under §3.3). Every path
starts with `/v1/`. IDs in paths are exactly 64 lowercase hex characters.
Anything else (uppercase too) gets `400 bad_request`. A slot is exactly `a`
or `b`.

### 6.1 Common rules

- Request bodies for PUT are raw bytes (`Content-Type:
  application/octet-stream`; the server does not check this header). The
  server reads at most limit+1 bytes (`http.MaxBytesReader`) and answers 413
  when the body is bigger than the limit. An empty body gets 400.
- Every response carries `Cache-Control: no-store` and
  `X-Content-Type-Options: nosniff`.
- A successful GET of a blob returns `200`, `Content-Type:
  application/octet-stream`, and the exact bytes stored.
- Every error response is JSON, `Content-Type: application/json`:
  `{"error":"<code>","message":"<human text>"}`. Messages never repeat IDs.
- A 429 or 503 answer carries `Connection: close`, so that a refused client
  does not keep an idle connection open.
- Codes and statuses:

| Status | `error` | When |
|---|---|---|
| 400 | `bad_request` | malformed ID, slot, `wait`, or empty body |
| 404 | `not_found` | the blob is not there (now, or when the long poll ends) |
| 404 | `unknown_api` | path or version not served |
| 405 | `method_not_allowed` | wrong method (sets `Allow`) |
| 409 | `conflict` | the mailbox slot was already written with different bytes |
| 410 | `gone` | the mailbox was deleted (tombstone, §6.2) |
| 413 | `too_large` | the body is over the limit |
| 429 | `rate_limited` | rate, concurrency or per-client storage limit hit; `Retry-After: <seconds>` |
| 500 | `internal` | a recovered handler panic (§6.8) |
| 503 | `unavailable` | memory cap reached, or any request after `Close`; `Retry-After: 60` |

### 6.2 Mailbox

`PUT /v1/mailbox/{mailbox_id}/{slot}`, with a body of 1 to 4096 bytes:

- If the slot is empty: store the body and answer `201 Created`. The first
  write to a mailbox creates it, with `expires = now + 24h`. Later writes do
  not extend that.
- If the slot already holds **identical** bytes: `200 OK`. This makes a
  retried PUT idempotent, which the crash recovery in §12 relies on.
- If the slot holds different bytes: `409 conflict`. Slots are write-once.
- If the mailbox is tombstoned: `410 gone`.

`GET /v1/mailbox/{mailbox_id}/{slot}?wait=N`:

- `wait` is an optional decimal integer number of seconds. It defaults to 0
  and values above 60 are clamped to 60. A negative or non-integer value
  gets 400.
- If the slot is present, return 200 with the body at once.
- If the mailbox is tombstoned, return 410 at once.
- Otherwise wait up to N seconds. If the slot is written, return 200 at once
  with the body. If the mailbox is deleted, return 410. On timeout return
  404. On server shutdown return 503. The server may end a wait early, and
  clients loop.
- On a mailbox that does not exist, the server answers 404 at once, even
  with `wait`: a long poll is held only on a mailbox that exists. The
  inviter writes slot a before it waits for slot b, so nobody needs to wait
  on a missing mailbox, and refusing it keeps idle clients from occupying
  the waiter caps (§6.5) for free. (Before this rule, 625 addresses could
  hold all 10000 waiter slots with 16 waits each, at no storage cost.)

`DELETE /v1/mailbox/{mailbox_id}`:

- Always answers `204 No Content`, whether or not the mailbox existed, so it
  is idempotent.
- If the mailbox exists, removes both slots and leaves a **tombstone**
  until the mailbox's original expiry. If it does not exist, nothing is
  created. Otherwise random-ID DELETEs, which are always served, could grow
  memory past the cap. While the tombstone
  exists, GET and PUT return 410. This gives an acceptor who pastes a used
  invite a clear "already used" error, instead of a wait that never ends. It
  also enforces single use at the server. Waiters on that mailbox wake with
  410.

### 6.3 Endpoints

`PUT /v1/endpoints/{pair_id}/{slot}`, with a body of 1 to 1024 bytes:
overwrite allowed. It answers `204 No Content` and sets `expires = now + 30
days`. An entry counts against the storage quota of its last writer (§6.5);
it may be refused with 429 (quota) or 503 (the endpoint share of the memory
cap is full).

`GET /v1/endpoints/{pair_id}/{slot}`: `200` with the body, or `404`. There is
no long poll, and `wait` is ignored.

There is no DELETE for endpoints in v1. Entries expire. *(M7 did not add
one: an ended pairing publishes a retired blob instead, §22.7.3.)*

### 6.4 Info

`GET /v1/info` returns `200`, `Content-Type: application/json`:

```json
{
  "software": "bwf-rendezvous",
  "version": "0.1.0",
  "api_versions": [1],
  "echo_ports": [41821, 41822],
  "limits": {
    "mailbox_bytes": 4096,
    "endpoint_bytes": 1024,
    "max_wait_seconds": 60,
    "mailbox_ttl_seconds": 86400,
    "endpoint_ttl_seconds": 2592000
  }
}
```

`echo_ports` are the ports clients should probe: `Config.AdvertiseEchoPorts`
if set (for Docker or NAT port mapping), otherwise the ports actually bound.
`/v1/info` is the permanent discovery endpoint. Later API versions MUST keep
serving it at this path, with `api_versions` listing what they support.
Clients check that `1` is in `api_versions` and otherwise fail with the
`VersionError` message ("no common rendezvous API version: this box supports
[1], the rendezvous at HOST supports [2]").

### 6.5 Expiry, memory cap, concurrency

- A sweeper runs every minute and removes expired mailboxes, tombstones and
  endpoint entries.
- **Memory accounting:** the server keeps a running total of
  - `cap(body) + 512` per stored mailbox slot or endpoint entry,
  - `256` per tombstone,
  - `24 KiB` per parked long poll (two goroutines and the connection's
    buffers).

  These are upper bounds on the real heap cost (map entry, struct, slice
  header and allocator rounding): `TestMemoryChargesCoverHeap` measures
  them (about 175 bytes for a 1-byte endpoint entry, 210 for a mailbox slot,
  207 for a tombstone); a review measured about 22 KB for a parked long poll
  over real TCP. A stored body is copied to exactly its own length first,
  because `io.ReadAll` returns a slice backed by at least 512 bytes. If a
  write or a new long poll would push the total past
  `Config.MaxMemoryBytes` (default 256 MiB), refuse it with `503
  unavailable` and `Retry-After: 60`. Reads that are not long polls, and
  DELETEs, are always served. The rate-limiter tables (about 84 bytes per
  tracked client, at most `MaxTrackedClients` per limiter, so about 8 MiB
  each) and open connections (bounded by `LimitListener`, §7.4) are outside
  this total.
- **Endpoint share:** endpoint entries may use at most 3/4 of
  `MaxMemoryBytes`. Endpoint entries live for 30 days, so without this
  someone who filled the store with them would block every new pairing for
  a month; the remaining quarter is kept for mailboxes and long polls.
- **Per-client storage quota:** the bytes charged for stored mailbox slots
  and endpoint entries are also counted per writer, keyed by the IPv4
  address or the IPv6 /48 (a site is often given a whole /48, so /64s alone
  would be easy to multiply). A write that would take one key past
  `MaxBytesPerClient` (default 4 MiB, about 2700 full endpoint entries) gets
  `429 rate_limited` with `Retry-After: 600`. An endpoint entry belongs to
  whoever wrote it last (boxes change addresses), so an overwrite moves it
  between quotas; overwriting one's own entry is not counted twice.
  Tombstones and long polls are not counted per client.
- **Long polls:** at most `MaxWaitersPerIP` (default 16) per IPv4 address or
  IPv6 /64, `MaxWaitersPerNet` (default 64) per IPv6 /48 (for IPv4 the same
  key as the per-IP cap), and `MaxWaitersTotal` (default 10000) parked at
  once. Beyond that answer `429` with `Retry-After: 5`.

### 6.6 Clients behind a proxy

`Config.TrustedProxies []netip.Prefix`. If the connection's remote address is
inside one of these prefixes, the client IP is the right-most address in
`X-Forwarded-For` that is not itself trusted. Otherwise the client IP is the
TCP remote address, and the header is ignored. The default is empty, which
trusts nobody.

### 6.7 Rate limiting

A token bucket per client key. The key is the IPv4 address (/32), or for
IPv6 the /64 prefix. The bucket uses `float64` tokens and is refilled lazily
from `time.Since(last)` on each request, so no timers are needed.

- HTTP: `RatePerSecond` (default 5) and `RateBurst` (default 60). Every
  request costs 1 token. A request that finds less than 1 token gets `429`
  with `Retry-After` equal to the seconds until 1 token is available,
  rounded up and at least 1.
- UDP echo: a separate limiter with `EchoRatePerSecond` (default 10) and
  `EchoRateBurst` (default 20). Over the limit the request is dropped
  silently.
- The bucket map is bounded (`MaxTrackedClients`, default 100000 per
  limiter). A sweeper removes buckets that have refilled completely (it
  runs every minute; such a bucket behaves exactly like a new one). When
  the map is full, a request from a new key first evicts every refilled
  bucket (a scan at most once a second); if the map is still full, the key
  shares one **overflow bucket** 100 times the size and rate of a normal
  one (500 requests/s, burst 6000 for HTTP; 1000 packets/s, burst 2000 for
  the echo). This fails open, but bounded. It used to fail closed, which
  let anyone who filled the table lock new clients out: UDP source
  addresses can be spoofed, so filling the echo table took about 100000
  packets a minute, and every new box's probes were then dropped. Failing
  closed bought nothing against amplification, because an echo answer is
  never larger than its request and each key keeps its own limit.
- `RatePerSecond < 0` (or `EchoRatePerSecond < 0`) disables that limiter.
  Tests use this, because two daemons on 127.0.0.1 share one key.

### 6.8 Logging policy (server)

- **Logged:** startup (version, listen addresses, echo ports, TLS mode, and
  the limits), shutdown, and one aggregate line per hour: counts of
  mailboxes, tombstones, endpoint entries, parked waiters, bytes accounted,
  and HTTP and UDP requests refused by rate limit, by concurrency limit, by
  memory cap and by the per-client storage quota, and connections closed by
  `LimitListener`.
- **Never logged:** request paths, IDs, client IPs, user agents, bodies.
- `http.Server.ErrorLog` MUST be set to a logger that discards, or one that
  keeps only a fixed category string. The standard library's default prints
  lines such as "http: TLS handshake error from 203.0.113.9:51234", which
  contain client IPs.
- A panic in a handler is recovered, answered with 500 `internal`, and
  logged as "panic in HTTP handler" with the panic's type and the
  function/file:line of each frame only. Neither the panic value nor a
  full traceback is logged, because tracebacks print argument values and
  an ID passed by value could appear.
- As built, `Server.HTTPServer()` sets an `ErrorLog` that reduces every
  standard-library line to a fixed category (`tls_handshake`, `accept`,
  `panic`, `other`), logged at debug level.
- There is no opt-in for path logging: paths are bearer tokens.

---

## 7. Rendezvous Go API (`internal/rendezvous`, E1)

### 7.1 Server

```go
package rendezvous

// Config configures a Server. The zero value of every field means its default.
type Config struct {
    Version            string          // reported by /v1/info; "" means "unknown"
    EchoAddrs          []string        // exactly 0 or 2 UDP listen addresses, default [":41821", ":41822"]; ":0" picks a port (tests)
    AdvertiseEchoPorts []uint16        // override for /v1/info echo_ports (0 or 2 entries)
    MaxMemoryBytes     int64           // default 256 << 20
    MaxBytesPerClient  int64           // stored bytes per IPv4 address or IPv6 /48; default 4 << 20 (§6.5)
    MaxWaitersPerIP    int             // per IPv4 address or IPv6 /64; default 16
    MaxWaitersPerNet   int             // per IPv6 /48; default 64
    MaxWaitersTotal    int             // default 10000
    MaxConnsPerClient  int             // LimitListener, per IPv4 address or IPv6 /64; default 64 (§7.4)
    MaxConns           int             // LimitListener, in total; default 20000
    RatePerSecond      float64         // HTTP; default 5; < 0 disables
    RateBurst          int             // default 60
    EchoRatePerSecond  float64         // UDP; default 10; < 0 disables
    EchoRateBurst      int             // default 20
    MaxTrackedClients  int             // per limiter; default 100000
    TrustedProxies     []netip.Prefix  // §6.6
    Now                func() time.Time // default time.Now; tests use a fake clock
    Logger             *slog.Logger    // nil discards
}

type Server struct{ /* unexported */ }

// NewServer opens the echo sockets (for each EchoAddr: a udp4 and a udp6
// socket on the same port, like tunnel.SharedBind; a family missing on the
// host is skipped; a taken port is an error), starts the echo goroutines and
// the sweeper, and returns a Server ready to serve HTTP.
// If EchoAddrs is non-nil and empty, no echo is started (HTTP-only tests).
func NewServer(cfg Config) (*Server, error)

// ServeHTTP implements http.Handler for the whole /v1 API.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request)

// EchoPorts returns the UDP ports actually bound, in EchoAddrs order.
func (s *Server) EchoPorts() []uint16

// Close closes the echo sockets, stops the sweeper and wakes every parked
// long poll with 503. It does not stop an http.Server that uses s; call
// http.Server.Shutdown first, then Close. Safe to call more than once.
func (s *Server) Close() error
```

Additions (M1): `func (s *Server) HTTPServer() *http.Server` returns an
`http.Server` with the §7.4 timeouts and the §6.8 `ErrorLog`, and
`func (s *Server) LimitListener(ln net.Listener) net.Listener` wraps a
listener with the §7.4 connection limits; the command
and its tests use them (the daemon and e2e tests wrap the handler in
`httptest.NewServer`). After `Close`, every request (not only long
polls) gets 503. An `EchoAddr` with an explicit host (`127.0.0.1:0`) opens
one socket; one with an empty host opens a udp4 and a udp6 socket on the
same port. The two echo ports must differ. `X-Forwarded-For` headers are
joined in order and read right to left; an unparseable entry where the
client should be, or a list of only trusted addresses, falls back to the
TCP peer.

Storage is in memory: maps keyed by `[32]byte`, guarded by one
`sync.Mutex`. Wake long polls with a per-mailbox-slot channel that is closed
on write or delete. Nothing is persisted. Plan §5.2: a restart loses only
data that boxes publish again.

### 7.2 Client

```go
// Slot is 'a' (inviter) or 'b' (acceptor). Same values as pairing.Slot.
type Slot byte
const (
    SlotA Slot = 'a'
    SlotB Slot = 'b'
)

// Address is where a rendezvous is reached.
type Address struct {
    Host      string // DNS name, IPv4 or IPv6 literal (no brackets)
    Port      uint16 // never 0 after ParseAddress
    PlainHTTP bool   // http:// instead of https:// (tests and self-hosting only, §3.3)
}

// ParseAddress accepts "host", "host:port", "[v6]:port", "https://host[:port]"
// and "http://host[:port]" (a trailing "/" is allowed; any other path is an
// error). Default port: 443 for https, 80 for http. Host rules as in §3.1.
func ParseAddress(s string) (Address, error)

// String returns the canonical stored form: "host" or "host:port" for https
// (port omitted when 443), "http://host:port" for plain HTTP. IPv6 bracketed.
func (a Address) String() string

// HostPort returns "host[:port]" as written in invites (port omitted when 443).
func (a Address) HostPort() string

// BaseURL returns "https://host:port" or "http://host:port".
func (a Address) BaseURL() string

type ClientOptions struct {
    HTTPClient *http.Client // nil: a client cloned from http.DefaultTransport (proxy from environment, TLS 1.2 minimum)
    UserAgent  string       // e.g. version.Software(); "" means "bwf"
}

func NewClient(addr Address, opts ClientOptions) *Client

func (c *Client) Info(ctx context.Context) (Info, error)
func (c *Client) PutMailbox(ctx context.Context, mailboxID [32]byte, slot Slot, body []byte) error
// GetMailbox long-polls for up to wait (rounded down to whole seconds and
// clamped to 60 s; 0 means do not wait). The HTTP request gets its own
// timeout of wait + 15 s on top of ctx.
func (c *Client) GetMailbox(ctx context.Context, mailboxID [32]byte, slot Slot, wait time.Duration) ([]byte, error)
func (c *Client) DeleteMailbox(ctx context.Context, mailboxID [32]byte) error
func (c *Client) PutEndpoint(ctx context.Context, pairID [32]byte, slot Slot, body []byte) error
func (c *Client) GetEndpoint(ctx context.Context, pairID [32]byte, slot Slot) ([]byte, error)

type Info struct {
    Software    string `json:"software"`
    Version     string `json:"version"`
    APIVersions []int  `json:"api_versions"`
    EchoPorts   []uint16 `json:"echo_ports"`
    Limits      struct {
        MailboxBytes       int `json:"mailbox_bytes"`
        EndpointBytes      int `json:"endpoint_bytes"`
        MaxWaitSeconds     int `json:"max_wait_seconds"`
        MailboxTTLSeconds  int `json:"mailbox_ttl_seconds"`
        EndpointTTLSeconds int `json:"endpoint_ttl_seconds"`
    } `json:"limits"`
}

// CheckVersion returns a *VersionError if APIVersions does not contain 1.
func (i Info) CheckVersion(host string) error

// VersionError is this package's copy of the §4.3 type. Protocol is
// "rendezvous API". Host names the server in the message.
type VersionError struct{ Protocol, Host string; Ours, Theirs []int }

// Errors. Every non-2xx status maps to one of these; test with errors.Is.
var (
    ErrBadRequest  = errors.New("rendezvous: bad request")
    ErrNotFound    = errors.New("rendezvous: not found")
    ErrConflict    = errors.New("rendezvous: already written with different content")
    ErrGone        = errors.New("rendezvous: mailbox deleted")
    ErrTooLarge    = errors.New("rendezvous: body too large")
    ErrRateLimited = errors.New("rendezvous: rate limited")
    ErrUnavailable = errors.New("rendezvous: temporarily unavailable")
    ErrUnknownAPI  = errors.New("rendezvous: API not supported by server")
)

// RetryAfter returns the server's Retry-After for a 429 or 503 error.
func RetryAfter(err error) (time.Duration, bool)
```

The client never logs. Its errors follow §0.4. The error for a 200 response
to `PutMailbox` (an identical re-PUT) is nil, the same as for 201.

As built (M1):

- Every non-2xx response returns `*StatusError{Host, Op, Status, Code,
  RetryAfter}`, which unwraps to the matching sentinel. Its text is
  `rendezvous HOST: OP: <sentinel> (HTTP n)`. The server's `message` is
  never copied into client errors.
- 405 and any 3xx map to `ErrUnknownAPI`; other 5xx to `ErrUnavailable`;
  other 4xx to `ErrBadRequest`. **Redirects are never followed**, even with
  a caller-supplied `HTTPClient` (it is shallow-copied to set
  `CheckRedirect`), because following one would send the ID-bearing URL
  elsewhere.
- Network errors read `rendezvous HOST: OP: <inner error>` with the URL
  stripped from `*url.Error`, wrapped with `%w` so `errors.Is(err,
  context.DeadlineExceeded)` still works.
- Calls that are not long polls time out after 30 s. Response bodies are
  capped at 4096 (mailbox), 1024 (endpoint) and 64 KiB (info and error
  JSON); a larger blob is `ErrTooLarge`.
- `ParseAddress`: the scheme is case-insensitive and one trailing `/` is
  allowed; paths, queries, `@` and whitespace are rejected. `http://host`
  defaults to port 80, and `String()` then gives `http://host:80`.
- `VersionError` reads "no common rendezvous API version: this box
  supports [1], the rendezvous at HOST supports [2 3]" (Go `%v` lists).
- `Slot` has a `String()` method.

### 7.3 Echo rate-limit hook (edit to `internal/echo/server.go`)

Add one field and keep everything else as it is:

```go
type Server struct {
    // Allow, if non-nil, is called for every valid request before it is
    // answered. Returning false drops the request silently (rate limiting,
    // plan §5.2). It must be fast and safe for concurrent use.
    Allow func(src netip.Addr) bool
}
```

Remove the `TODO(M1)` comment. The rendezvous server sets `Allow` to its UDP
limiter. The existing echo tests must still pass.

### 7.4 `cmd/bwf-rendezvous`

Flags, each with an environment variable. A flag wins over its variable.

| Flag | Env | Default | Meaning |
|---|---|---|---|
| `--http` | `BWF_RV_HTTP` | `""` | plain-HTTP listen address, for use behind a reverse proxy (for example `127.0.0.1:8080`) |
| `--acme-domain` | `BWF_RV_ACME_DOMAIN` | `""` | serve HTTPS on `--https` with automatic certificates (`x/crypto/acme/autocert`, TLS-ALPN-01) for this domain. built into every binary (below) |
| `--https` | `BWF_RV_HTTPS` | `:443` | HTTPS listen address when `--acme-domain` is set |
| `--acme-cache` | `BWF_RV_ACME_CACHE` | `./acme-cache` | `autocert.DirCache` directory, mode 0700 |
| `--acme-email` | `BWF_RV_ACME_EMAIL` | `""` | contact address given to the CA |
| `--echo-ports` | `BWF_RV_ECHO_PORTS` | `41821,41822` | the two UDP echo ports |
| `--advertise-echo-ports` | `BWF_RV_ADVERTISE_ECHO_PORTS` | `""` | override for `/v1/info` |
| `--trusted-proxies` | `BWF_RV_TRUSTED_PROXIES` | `""` | comma-separated CIDRs |
| `--max-memory` | `BWF_RV_MAX_MEMORY` | `256MiB` | memory cap |
| `--rate` / `--burst` | `BWF_RV_RATE` / `BWF_RV_BURST` | 5 / 60 | HTTP limiter |

At least one of `--http` and `--acme-domain` is required. The HTTP server
uses `ReadHeaderTimeout` 10 s, `ReadTimeout` 30 s, `WriteTimeout` 75 s
(longer than the 60 s long poll), `IdleTimeout` 30 s, `MaxHeaderBytes` 8
KiB, and the discarding `ErrorLog` from §6.8.

**Connection limits.** The rate limiter sees requests only after their
headers have arrived, so on its own it does not bound connections: one
client could hold tens of thousands of idle or half-sent connections (about
17 KB of memory each, measured, plus a file descriptor). Every listener is
therefore wrapped with `Server.LimitListener`: at most `MaxConns` (default
20000) open connections in total and `MaxConnsPerClient` (default 64) per
IPv4 address or IPv6 /64, keyed by the TCP peer. A connection over either
limit is closed as soon as it is accepted. A peer inside `TrustedProxies`
counts towards the total only, because a reverse proxy carries many clients.
Behind a proxy, the proxy's own connection limits are what protect the
deployment from slow or idle clients (docs/self-hosting.md). On SIGINT or SIGTERM it calls
`Shutdown` with a 5 s timeout, then `Server.Close`. Logs go to stderr as text
with slog.

As built (M1):

- **Automatic certificates are built in.** `autocert` imports `x/net/idna`,
  which needs `golang.org/x/text`; that module was added to `go.mod` after
  M1 (owner-side decision recorded in DECISIONS.md). The code has been vetted
  but has never run against a real CA.

---

## 8. `internal/pairing` (E2): pure functions, no I/O

Nothing in this package opens sockets or files, or reads the clock, except
through arguments. Randomness comes from `crypto/rand`. The envelope is
built from these unexported helpers, which work on raw plaintext bytes so
that the §16 vectors (whose message plaintext is deliberately not a valid
`Message`) can be checked directly:

```go
func messageAD(mailbox MailboxID, slot Slot) []byte // the 50-byte AD of §4.1
func blobAD(pairID PairID, writer Slot) []byte      // the 52-byte AD of §5.2
// sealWithNonce returns 0x01 || nonce || XChaCha20-Poly1305.Seal(plaintext, ad).
func sealWithNonce(key [32]byte, nonce [24]byte, ad, plaintext []byte) []byte
// openEnvelope checks the length and format byte and returns the plaintext.
func openEnvelope(key [32]byte, ad, body []byte) ([]byte, error)
```

`SealMessage` and `SealEndpointBlob` validate, marshal, draw a random nonce
and call `sealWithNonce`. `OpenMessage` and `OpenEndpointBlob` call
`openEnvelope`, then unmarshal and validate.

```go
package pairing

// ---- Slots
type Slot byte
const (
    SlotA Slot = 'a' // inviter
    SlotB Slot = 'b' // acceptor
)
func (s Slot) Valid() bool
func (s Slot) Other() Slot      // a<->b; panics on an invalid slot
func (s Slot) String() string   // "a" or "b"
func ParseSlot(s string) (Slot, error)

// ---- Secrets and IDs (each with the §0.3 redaction methods)
type InviteSecret [16]byte
type PairingKey   [32]byte
type SecretShare  [32]byte // an X25519 private key; KeyShare() gives its public half
type PairSecret   [32]byte
type EndpointKey  [32]byte
type MailboxID    [32]byte // Hex() string; String() "(mailbox id)"
type PairID       [32]byte // Hex() string; String() "(pair id)"
type KeyShare     [32]byte // public; String() is its base64

func NewInviteSecret() (InviteSecret, error)
func NewSecretShare() (SecretShare, error)
func ParseSecretShare(b64 string) (SecretShare, error)
func (s SecretShare) KeyShare() KeyShare
func ParseKeyShare(b64 string) (KeyShare, error)

// ---- Invites (§3)
type Invite struct {
    Secret InviteSecret
    Host   string // lowercase, no brackets, no trailing dot
    Port   uint16 // 443 when the string had no port
}
// NewInvite makes an invite with a fresh random secret. host and port are
// validated as in §3.1.
func NewInvite(host string, port uint16) (Invite, error)
func ParseInvite(s string) (Invite, error)
// SecretString returns the canonical invite string. WARNING: it contains the
// secret; show it to the user, never log it.
func (inv Invite) SecretString() string
// String, Format, LogValue, MarshalText: "bwf1:(secret)@host[:port]".
func (inv Invite) HostPort() string // "host[:port]", port omitted when 443, IPv6 bracketed
var ErrNotInvite, ErrInvalidInvite error
type InviteVersionError struct{ Got int }

// ---- Key schedule (§2)
func DeriveInviteKeys(s InviteSecret) (MailboxID, PairingKey)
// DerivePairSecret: X25519 of our share and the partner's key share, then
// HKDF over it and both key shares in slot order (§2.1). ownSlot is the
// slot this box writes. Error: ErrInvalidMessage for a low-order key share.
func DerivePairSecret(own SecretShare, ownSlot Slot, partner KeyShare) (PairSecret, error)
type PairKeys struct {
    PairID          PairID
    EndpointKeyAToB EndpointKey
    EndpointKeyBToA EndpointKey
    WireGuardPSK    tunnel.PresharedKey
}
// PairKeys has its own Format/LogValue/String: "(pair keys)".
func DerivePairKeys(ps PairSecret) PairKeys
func (k PairKeys) SealKey(writer Slot) EndpointKey // a -> AToB, b -> BToA
func VerificationPhrase(pk1, pk2 tunnel.PublicKey) (string, error)

// ---- Pairing message (§4)
type Kind string
const (
    KindPair    Kind = "pair"
    KindReplace Kind = "replace"
)
type Message struct {
    Kind          Kind
    PublicKey     tunnel.PublicKey
    DisplayName   string
    OfferedQuota  uint64
    ProtoVersions []int
    KeyShare      KeyShare // the sender's public key share; nothing in Message is secret
    Software      string
}
func (m Message) Validate() error // §4.2 rules; used by Seal and Open
func SealMessage(key PairingKey, mailbox MailboxID, slot Slot, m Message) ([]byte, error)
func OpenMessage(key PairingKey, mailbox MailboxID, slot Slot, body []byte) (Message, error)
func NegotiateVersion(ours, theirs []int) (int, error)
type VersionError struct{ Protocol string; Ours, Theirs []int }

// ---- Endpoint blob (§5)
type CandidateSource string
const (
    SourceManual   CandidateSource = "manual"
    SourceObserved CandidateSource = "observed"
    SourcePortmap  CandidateSource = "portmap"
)
type Candidate struct {
    Addr   string // "ip:port", "[ipv6]:port", or "name:port" for manual
    Source CandidateSource
}
type EndpointBlob struct {
    Candidates []Candidate
    Timestamp  time.Time // encoded as Unix seconds; decoded as time.Unix(n, 0).UTC()
    Counter    uint64
}
func (b EndpointBlob) Validate() error
func SealEndpointBlob(key EndpointKey, pairID PairID, writer Slot, b EndpointBlob) ([]byte, error)
func OpenEndpointBlob(key EndpointKey, pairID PairID, writer Slot, body []byte) (EndpointBlob, error)
func NextCounter(last uint64, now time.Time) uint64 // max(last+1, now.UnixMilli())
func CheckCounter(last, got uint64) error          // nil, ErrUnchanged or ErrReplay

// ---- Errors
var (
    ErrMalformed, ErrUnsupportedFormat, ErrDecrypt, ErrInvalidMessage, ErrTooLarge error
    ErrReplay, ErrUnchanged error
)
```

The JSON for the message and the blob uses unexported wire structs, with
explicit string fields filled from `Base64Secret()` and `PublicKey.String()`.
The exported types are never marshalled directly. Decoding uses
`json.Unmarshal` (as built; trailing bytes are rejected), which ignores
unknown fields because they are allowed. Duplicate keys follow
`encoding/json` (the last one wins). That is acceptable, because the content
is authenticated.

As built (M2), beyond the list above:

- `func ValidDisplayName(s string) bool` applies the §4.2 display-name
  rules, so the daemon can check a name before pairing and in
  `PUT /v1/settings`.
- `Invite.IsZero()` and `PairKeys.MarshalText()` (prints a placeholder).
- Secret types have `String`, `Format`, `LogValue`, `MarshalText` (all
  print a placeholder) and `IsZero`, and no `UnmarshalText`. The real
  value comes only from `Base64Secret()` (or `Hex()` for the two IDs).
- `Slot.Other()` panics on an invalid slot. An invalid slot passed to a
  Seal or Open function returns a plain error, not a sentinel.
- Stricter values: a counter of 0 is rejected; zones in candidate
  addresses are rejected; `ParseSecretShare` uses strict base64.

---

## 9. `internal/state` (E3)

### 9.1 Files and permissions

- The data directory is created with mode 0700 if missing. The state file
  is `<data>/state.json`, mode 0600.
- On load, on Unix, if the file mode has any group or other bits set, the
  store chmods it to 0600 and logs a warning. If the directory has group or
  other bits, it logs a warning and leaves it alone, because the user may
  have a reason. On Windows these checks are skipped.
- **Atomic write:**
  1. Create `<data>/.state.json.tmp-<8 random hex>` with `O_CREATE|O_EXCL`
     and mode 0600.
  2. Write the file, `Sync()` it, close it.
  3. `os.Rename` it onto `state.json`.
  4. Open the directory, `Sync()` it, close it. On Windows skip this step,
     because a directory sync fails there.

  On any error, remove the temp file. On startup, delete leftover
  `.state.json.tmp-*` files.
- JSON is written with two-space indentation and a trailing newline, so it
  is readable when someone has to repair it by hand.

### 9.2 Schema v1 (on disk)

```json
{
  "schema_version": 1,
  "private_key": "<base64, tunnel.PrivateKey.Base64Secret()>",
  "display_name": "Alice's NAS",
  "settings": {
    "rendezvous": "backupwithfriends.com",
    "udp_port": 41820,
    "manual_endpoint": "",
    "forwarder_bind": "127.0.0.1"
  },
  "pairings": [
    {
      "id": "9f2c4e6a8b0d1f3e5a7c9e1b3d5f7a9c",
      "kind": "pair",
      "slot": "a",
      "rendezvous": "backupwithfriends.com",
      "partner_public_key": "<base64>",
      "partner_display_name": "Bob's Pi",
      "partner_software": "bwf/0.1.0",
      "alias": "",
      "pair_secret": "<base64, secret>",
      "proto_version": 1,
      "quota_offered_bytes": 500000000000,
      "quota_received_bytes": 250000000000,
      "forwarder_port": 8431,
      "status": "active",
      "created_at": "2026-12-03T18:00:00Z",
      "first_connected_at": "2026-12-03T18:00:20Z",
      "partner_blob_counter": 0,
      "our_blob_counter": 0,
      "setup": null
    }
  ],
  "pending_invites": [
    {
      "id": "1a2b3c4d5e6f70819a2b3c4d5e6f7081",
      "invite_secret": "<base64 of 16 bytes, secret>",
      "rendezvous": "backupwithfriends.com",
      "kind": "pair",
      "replaces_pairing_id": "",
      "offered_quota_bytes": 500000000000,
      "secret_share": "<base64, secret: the X25519 private key share for this invite>",
      "message_a": "<base64 of the sealed slot a body>",
      "created_at": "2026-12-03T17:59:00Z",
      "expires_at": "2026-12-04T17:59:00Z"
    }
  ]
}
```

Field rules:

- `display_name`: §4.2 rules. The default on first run is `"bwf on
  <hostname>"`, cut to 64 code points; if the hostname is unknown, `"bwf
  box"`.
- `settings.rendezvous`: the `rendezvous.Address` string form (§7.2). The
  default is `rv.backupwithfriends.com`. `udp_port` defaults to 41820, and 0 is
  allowed only in tests (a random port). `manual_endpoint` is empty or
  `host:port`. `forwarder_bind` is an IP literal.
- `pairings[].id`: 16 random bytes as 32 hex characters, made locally and
  never sent anywhere. This is the `<pairing_id>` of plan §8.1. It is stable
  across a replace.
- `kind`: `"pair"`, or `"replace"` when this box joined through a replace
  invite (the UI then shows the restore command, plan §11 step 5).
  `slot`: `"a"` or `"b"` in the current pair_secret.
  `rendezvous`: where this pairing's endpoint blobs live. It is the invite's
  host, in `Address` string form.
- `alias`: an optional local nickname. Unique among pairings when non-empty.
- `quota_offered_bytes` is what this box stores for the partner. Storage
  (M4) enforces it. `quota_received_bytes` is what the partner said it
  stores for us.
- `forwarder_port`: allocated when the pairing is created. It is the
  smallest port ≥ 8431 not used by another pairing, and it never changes.
- `status`: `"active"` or, since M7 (schema v6), `"unpaired"` with the
  `unpair` record (§22.10). A future status string is a schema change.
- `first_connected_at`: omitted (`omitzero`) until the first successful
  `hello`.
- `setup`: null, or, on the acceptor only, until its slot b PUT succeeds
  (§12.3):
  `{"invite_secret":"<b64>","rendezvous":"<addr>","message_b":"<b64>"}`.
  A pairing with non-null `setup` has not been confirmed to the inviter yet.
- `pending_invites[].id`: random 16 bytes in hex, used by `bwf invite
  --cancel` and the local API. `message_a` is kept so that a re-PUT after a
  restart is byte-identical and therefore idempotent (§6.2).
  `replaces_pairing_id` is non-empty only for `kind: "replace"`.

**Validation** (`(*State).Validate() error`) runs before every write and
after every load. It checks:

- the private key is non-zero;
- pairing IDs are unique, valid hex, and 32 characters long;
- partner public keys are unique, non-zero, and not our own key;
- slots are valid;
- forwarder ports are unique and from 1 to 65535;
- aliases are unique;
- each `replaces_pairing_id` refers to an existing pairing;
- secrets are non-zero.

### 9.3 Go types

```go
package state

const (
    SchemaVersion        = 1
    FileName             = "state.json"
    DefaultRendezvous    = "rv.backupwithfriends.com"
    DefaultUDPPort       = 41820
    DefaultForwarderBind = "127.0.0.1"
    FirstForwarderPort   = 8431
)

// Secret mirrors of the pairing types (§0.2); each has the §0.3 methods.
type InviteSecret [16]byte
type SecretShare  [32]byte
type PairSecret   [32]byte

type State struct {
    PrivateKey     tunnel.PrivateKey
    DisplayName    string
    Settings       Settings
    Pairings       []Pairing
    PendingInvites []PendingInvite
}
type Settings struct {
    Rendezvous     string
    UDPPort        uint16
    ManualEndpoint string
    ForwarderBind  string
}
type Pairing struct {
    ID                 string
    Kind               string // "pair" | "replace"
    Slot               string // "a" | "b"
    Rendezvous         string
    PartnerPublicKey   tunnel.PublicKey
    PartnerDisplayName string
    PartnerSoftware    string
    Alias              string
    PairSecret         PairSecret
    ProtoVersion       int
    QuotaOfferedBytes  uint64
    QuotaReceivedBytes uint64
    ForwarderPort      uint16
    Status             string
    CreatedAt          time.Time
    FirstConnectedAt   time.Time // zero until first hello
    PartnerBlobCounter uint64
    OurBlobCounter     uint64
    Setup              *PairingSetup // acceptor only, until slot b is posted
}
type PairingSetup struct {
    InviteSecret InviteSecret
    Rendezvous   string
    MessageB     []byte
}
type PendingInvite struct {
    ID                string
    InviteSecret      InviteSecret
    Rendezvous        string
    Kind              string
    ReplacesPairingID string
    OfferedQuotaBytes uint64
    SecretShare       SecretShare
    MessageA          []byte
    CreatedAt         time.Time
    ExpiresAt         time.Time
}

func (s *State) Clone() *State                      // deep copy (slices, Setup, byte slices)
func (s *State) Validate() error
func (s *State) Pairing(id string) (*Pairing, bool) // pointer into s
func (s *State) NextForwarderPort() uint16
func NewID() (string, error)                        // 16 random bytes, hex

type Options struct {
    Logger *slog.Logger
    Now    func() time.Time // used for first-run timestamps; default time.Now
}

// Open creates the data directory if needed, removes stale temp files, and
// loads state.json, migrating it if it is older. If there is no state file,
// it generates a private key and default settings and writes the file. It
// refuses a file with a newer schema_version:
// "state.json was written by a newer bwf (schema 3); this bwf supports up to schema 1".
func Open(dataDir string, opts Options) (*Store, error)

type Store struct{ /* mu sync.Mutex; cur *State; path string */ }

// Get returns a deep copy of the current state.
func (s *Store) Get() *State
// Update calls fn with a deep copy, under the store mutex. If fn returns an
// error, nothing changes. Otherwise the copy is validated and written
// atomically, and only then does it become the current state. If writing
// fails, the in-memory state is unchanged too. fn must not block on the
// network: do I/O before or after Update, not inside it.
func (s *Store) Update(fn func(*State) error) error
func (s *Store) Path() string
```

Persisting uses unexported `diskState` structs with string fields filled
from `Base64Secret()` and `base64` of byte slices, and is parsed back with
`tunnel.ParsePrivateKey` and similar functions. Decoding uses
`DisallowUnknownFields`, because every field addition bumps
`schema_version`. Times are RFC 3339 in UTC.

### 9.4 Migrations

```go
// migrations[i] upgrades a document from schema i+1 to schema i+2.
// v1 has none; the slice exists so the framework is tested from day one.
var migrations []func(doc map[string]json.RawMessage) error
```

When loading:

1. Decode into `map[string]json.RawMessage` and read `schema_version`. If
   it is missing or not a positive integer, fail with "state.json is
   damaged: no schema_version".
2. If it is newer than `SchemaVersion`, refuse (see `Open`).
3. If it is older:
   1. Copy the file to `state.json.v<old>.bak` (mode 0600, not overwriting
      an existing backup). *(M5b:)* the copy is written to a temporary
      file, synced and renamed into place, so a crash never leaves a
      truncated backup under that name. An existing backup with the same
      bytes is kept and nothing is written; one with other bytes (damaged,
      or of another file) is kept and the new copy is written as
      `.bak.1`, `.bak.2`, ... (at most 99). In both cases a warning says
      that this schema is being migrated again, which is what a rollback
      looks like (§19.3.3).
   2. Apply the migrations in order, setting `schema_version` after each
      step.
   3. Decode the result and validate it.
   4. Write it atomically.

Tests inject a fake migration list through an unexported variable, to prove
that the chain, the backup and the refusal all work.

As built (M2):

- Because `schema_version` must be positive and `migrations[i]` runs from
  schema i+1 to i+2, a "v0 fixture" cannot exist. The unexported variable
  `currentSchema` (= `SchemaVersion`) lets tests pretend the current
  schema is 2; the fixture is a valid v1 file with a renamed field.
- `Options.Now` is accepted but unused (the v1 first-run state has no
  timestamps).
- Extra constants: `KindPair`, `KindReplace`, `SlotA`, `SlotB`,
  `StatusActive`.
- Extra `Validate` rules: `display_name` and `rendezvous` are non-empty;
  `manual_endpoint` is empty or `host:port`; `forwarder_bind` is an IP
  literal; `kind` is `pair` or `replace`; `status` is `active` (so M7's
  `unpaired` needs a schema bump); a `pair` invite has no
  `replaces_pairing_id` and a `replace` invite's one exists; IDs are 32
  lowercase hex characters; a setup has a non-zero invite secret and a
  rendezvous; pending invite IDs are unique.
- The default display name is `bwf on <hostname>` cut to 64 code points,
  or `bwf box`.
- Loading: a state file with group or other permission bits is chmod'd to
  0600 with a warning; a loose directory only gets a warning; a state file
  that is not a regular file is refused (all skipped on Windows).
- On disk: times are RFC 3339 (nanoseconds) in UTC; `first_connected_at`
  is omitted while zero; `setup` is `null` when absent; empty lists are
  `[]`. Decoding rejects unknown fields and trailing data, and decode errors
  never echo values from the document.
- If the directory fsync fails after the rename, `Update` returns an error
  and the in-memory state is unchanged, although the new file is already on
  disk.
- `NextForwarderPort` returns 0 when every port is taken.

---

## 10. `internal/control` (E4): minimal control API for M2

Plan §8.2. It is served inside the netstack, on `[own tunnel address]:8001`
only. The caller is identified by its tunnel source address, which
WireGuard's AllowedIPs (/128) guarantees belongs to that partner's key.

### 10.1 Wire

`POST /v1/hello`. This path never changes, in any version, because it is how
versions are negotiated. The request is `Content-Type: application/json`,
with a body of at most 4096 bytes:

```json
{"control_versions":[1],"software":"bwf/0.1.0"}
```

`200 OK` response:

```json
{"control_version":1,"control_versions":[1],"software":"bwf/0.1.0"}
```

`control_version` is the highest common version. After hello, the other
endpoints are used at `/v{control_version}/...`.

Errors are JSON `{"error":"<code>","message":"..."}`, the same as in §6.1:

| Status | Code | When |
|---|---|---|
| 400 | `bad_request` | malformed JSON, `control_versions` empty, longer than 16 entries or not positive, or `software` not 1 to 64 printable ASCII bytes |
| 403 | `unknown_peer` | the source address is not a current partner. This cannot happen while AllowedIPs is correct; it is defence in depth |
| 405 | `method_not_allowed` | |
| 409 | `no_common_version` | no common version. The body also carries `"control_versions":[...]` (the server's list), so the client can build the two-sided message |
| 404 | `unknown_api` | any other path |
| 413 | `too_large` | body over 4096 bytes |
| 501 | `not_implemented` | `GET /v1/status` until M5 (the message names the milestone). `POST /v1/unpair` is served since M7 (§22.7.4); an older box still answers `501` |

`Identify` runs before anything else, so an unknown caller gets 403 for
every path. The client checks that the agreed version is in both lists and
that `software` is valid. A 409 becomes a `*VersionError`, whose message
is "no common control API version: this box supports [1], the partner's
box supports [2]; update the older box". Other failures read "control
hello to ADDR: HTTP n (code)". Redirects are never followed.

### 10.2 Go API

```go
package control

const Port = 8001
var Versions = []int{1}

type HelloRequest struct {
    ControlVersions []int  `json:"control_versions"`
    Software        string `json:"software"`
}
type HelloResponse struct {
    ControlVersion  int    `json:"control_version"`
    ControlVersions []int  `json:"control_versions"`
    Software        string `json:"software"`
}

type ServerConfig struct {
    Software string
    Versions []int // default Versions; tests override for the mismatch test
    // Identify maps a caller's tunnel address to the local pairing ID.
    Identify func(remote netip.Addr) (pairingID string, ok bool)
    // OnHello, if non-nil, is called after a successful hello (the daemon
    // records the partner's software and the agreed version).
    OnHello func(pairingID string, req HelloRequest, agreed int)
    Logger *slog.Logger
}
// NewServer returns the handler. The daemon serves it with an http.Server
// (ReadHeaderTimeout 10 s, ReadTimeout and WriteTimeout 30 s) on
// tunnel.Net().ListenTCPAddrPort(netip.AddrPortFrom(tunnelAddr, Port)).
func NewServer(cfg ServerConfig) http.Handler

type ClientConfig struct {
    Software string
    Versions []int
    // Dial opens a TCP connection inside the tunnel, normally
    // func(ctx, ap) { return tnet.DialContextTCPAddrPort(ctx, ap) }.
    Dial func(ctx context.Context, addr netip.AddrPort) (net.Conn, error)
}
type Client struct{ /* *http.Client with a custom DialContext */ }
func NewClient(cfg ClientConfig) *Client
// Hello calls POST http://[partner]:8001/v1/hello. ctx bounds the whole
// call; the daemon uses 10 s per attempt.
func (c *Client) Hello(ctx context.Context, partner netip.Addr) (HelloResponse, error)

type VersionError struct{ Protocol string; Ours, Theirs []int } // Protocol "control API"
```

The `http.Client` used by `Client` disables keep-alives (one request per
connection) and HTTP/2, and ignores proxy environment variables, so that
`HTTPS_PROXY` cannot redirect traffic meant for the tunnel. Its
`Transport.DialContext` parses the `host:port` it receives with
`netip.ParseAddrPort` and calls `Dial`.

---

## 11. Daemon, local API and CLI (E5)

### 11.1 Configuration (`cmd/bwfd`)

*(§23.6.3 adds `--forwarder-port`, `--alert-unreachable`, `--alert-snapshot-age` and `--alert-grace-lead` with `BWF_FORWARDER_PORT`, `BWF_ALERT_UNREACHABLE`, `BWF_ALERT_SNAPSHOT_AGE` and `BWF_ALERT_GRACE_LEAD`: flag over variable over setting over default; flags never write `state.json`)*

| Flag | Env | Default | Notes |
|---|---|---|---|
| `--data` | `BWF_DATA` | Linux: `$XDG_DATA_HOME/bwf` or `~/.local/share/bwf`. macOS: `~/Library/Application Support/bwf`. Windows: `%LocalAppData%\bwf`. The Docker image sets `/data` | data directory |
| `--udp-port` | `BWF_UDP_PORT` | the state setting (41820) | tunnel and probe port. 0 means random (tests) |
| `--web` | `BWF_WEB` | `""` (unused until M6) | web UI listen address. **M6: superseded by §20.3** (default the state setting, `:8420`; `off`) |
| `--rendezvous` | `BWF_RENDEZVOUS` | the state setting (`rv.backupwithfriends.com`) | `host[:port]`, `https://...` or `http://...` (§3.3) |
| `--socket` | `BWF_SOCKET` | `<data>/bwfd.sock` | local API socket |
| `--log-level` | `BWF_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |

As built (M3), one more variable, for tests only and without a flag (so
that it stays out of `--help`): `BWF_TEST_FAST_TIMERS=1` runs the daemon
with `daemon.FastTiming()` (§12.5); `0` or empty means production; any
other value is a configuration error (exit 2). bwfd logs a warning when it
is on.

Precedence is flag, then environment variable, then state setting, then
built-in default. Flags and variables do not write to state. They override
for this run, and `GET /v1/status` reports `"rendezvous_source":
"flag"|"env"|"config"|"state"` (`config` when a program embedding the
daemon set `Config.Rendezvous` without a source, as the tests do). Logs go
to stderr as slog text. `bwfd --version` prints `version.Software()`.
`bwfd` exits 2 for a bad flag or variable (naming which one), and 1 if the
daemon fails.

### 11.2 Package `internal/daemon`

```go
type Config struct {
    DataDir    string
    SocketPath string        // "" means <DataDir>/bwfd.sock
    UDPPort    *uint16       // nil means the state setting
    Rendezvous string        // "" means the state setting
    RendezvousSource string  // "flag" or "env" from cmd/bwfd; "" reports "config" (as built)
    WebAddr    string        // unused in M2
    Logger     *slog.Logger
    Software   string        // version.Software()
    // Test hooks. Zero values mean production behaviour.
    ProtoVersions   []int         // overrides pairing.ProtoVersions (version-mismatch test)
    ControlVersions []int         // overrides control.Versions
    ConnectCheck    time.Duration // overrides ConnectCheckTimeout (as built: overrides Timing.ConnectCheck)
    HTTPClient      *http.Client  // for the rendezvous client
    Now             func() time.Time // default time.Now; invite expiry tests
    // As built (M3): the connection schedule; nil means DefaultTiming(),
    // zero fields take their DefaultTiming value (§12.5).
    Timing *Timing
    // As built (M3 review): admit loopback partner addresses (§13.3) for
    // tests with several boxes on one host. No flag or env var sets it.
    AcceptLoopbackPeers bool
}
// Crash-injection hooks (for example "stop after §12.3 step 8") are
// unexported fields set only by tests in package daemon itself.

func New(cfg Config) (*Daemon, error) // checks the socket, locks the data directory, opens the state store; starts nothing
func (d *Daemon) Run(ctx context.Context) error // blocks until ctx is done or a fatal error
```

**Components and goroutines**, each stopped by the cancellation of `Run`'s
context:

1. `state.Store`.
2. `tunnel.Tunnel` (wireguard-go's own goroutines).
3. The control server: one `http.Server` on a netstack listener.
4. The local API server: one `http.Server` on the unix socket.
5. One rendezvous client per distinct `Address`, cached by `String()`.
6. One **inviter worker** per pending invite (§12.2).
7. One **pairing manager** per pairing: endpoint publishing, partner blob
   fetching, peer endpoint updates, connectivity check and hello (§12.5).
8. From M3, `discovery.Prober` and a network classifier that runs at
   startup and every 30 minutes.

   As built: one **discovery loop** per daemon (`netwatch.go`) owns the
   prober (created right after the tunnel, closed before it). It replaces
   step 7's separate rendezvous check: each round fetches `/v1/info` when
   it has no echo addresses (or they are older than `ProbeUp`), resolves
   the rendezvous host (`discovery.ResolveEchoServers`) and runs
   `discovery.Classify`. Rounds run at startup, every `ProbeDown` (25 s)
   while any pairing's tunnel is down or being checked (plan §7.3; this
   also keeps the socket's NAT mapping alive), every `ProbeUp` (30 min)
   otherwise (but at most `ProbeFailed`, 5 min, after a round in which the
   rendezvous could not be used or no echo answered), and at once when a
   manager starts or a tunnel goes down.
   When the usable observed addresses change, every pairing republishes
   (`republishAll`). A round in which no echo port answered keeps the
   addresses published before. A failed round forgets the echo
   addresses, so the next one asks `/v1/info` again.

   Each round uses the **effective rendezvous at that moment**
   (`Daemon.rendezvous()`: the flag or environment override, else the
   state setting), like status, diagnose and new invites, so a
   `bwf settings --rendezvous` change applies to discovery at once; the
   settings handler also wakes the loop. The echo-address cache is keyed
   by the rendezvous it came from (`serversFor`) and never used for
   another one, and the first result for a new rendezvous is always
   logged and recorded. Existing pairings keep publishing at the
   rendezvous stored with them (§12.5).
9. Later milestones add storage (M4), forwarders (M4), health (M5) and web
   (M6).

**Startup sequence (`Run`):**

1. Resolve the configuration (§11.1) and open the store (migrating it).
2. Socket: if the socket path exists and a connect succeeds, fail with
   "another bwfd is already running with this data directory". If it exists
   but is dead, remove it. If the path is 100 bytes or longer, fail with a
   message saying so and suggesting `--socket`. (The limit is 108 on Linux
   and 104 on macOS.)

   As built, `New` also takes an exclusive lock on `<data>/bwfd.lock`
   (`state.LockDir`: `flock(LOCK_EX|LOCK_NB)` on Unix, a handle opened with
   share mode 0 on Windows) and fails with the same message if it is held.
   The socket check alone misses a second daemon started with another
   `--socket`; two daemons on one `state.json` would each keep their own copy
   in memory and overwrite each other's changes. The operating system
   releases the lock when the process exits, so a crash never leaves it
   stale. `Run` releases it when it returns.
3. Create the tunnel with the state private key and the UDP port. A port in
   use is fatal, with a clear message.
4. For every pairing with `Status == "active"`, `AddPeer` with the
   pairing's `wg_psk`, no endpoint and **keepalives off** (as built; the
   manager fills in the candidates and turns keepalives on, §12.5). Do
   this for pairings whose `setup` is not null too: their keys are final.
5. Start the control server.
6. Listen on the unix socket and `chmod` it to 0600 (on Windows `chmod` is
   a no-op; the directory ACL protects it). Start the local API.
7. Fetch rendezvous `Info` for the configured rendezvous. Failure is not
   fatal; log it and retry every 5 minutes.
8. Resume work:
   - Each pending invite: if it has expired, remove it and best-effort
     DELETE its mailbox. Otherwise start an inviter worker.
   - Each pairing with `setup`: retry the slot b PUT (§12.3).
9. Start a pairing manager for each pairing.

**Shutdown:** cancel the context, shut down the local API (2 s), stop the
workers and managers, close the tunnel, remove the socket file. State writes
are synchronous, so nothing needs flushing.

### 11.3 Local API (`internal/localapi`, served by `internal/daemon`)

JSON over HTTP/1.1 on the unix socket. The socket mode (0600) is the
authentication. Clients use any `Host`; the server ignores it. Every path
starts with `/v1/`. Errors use `{"error":"<code>","message":"<human
text>"}`, with these statuses:

- 400 `bad_request`
- 404 `not_found`
- 409 `conflict` (for example "already paired with that box")
- 422 `pairing_failed`. `message` is the user-facing reason, for example a
  `VersionError`, an invite already used, or a decryption failure.
- 501 `not_implemented`
- 502 `rendezvous_error`. `message` names the host, never the path.
- As built: 404 `unknown_api` for a path, or a method on a path, that the
  daemon does not serve (the CLI reads this as "different versions"; there
  is no 405, because a catch-all route answers every unmatched request),
  and 500 `internal`.

`localapi` holds the request and response structs, the `Client` (used by
`cmd/bwf` and by the e2e test), and the quota helpers. It has no daemon
logic.

| Method and path | Sync or async | Request | Response |
|---|---|---|---|
| `GET /v1/status` | sync | none | `Status` |
| `POST /v1/invites` | sync: creates the invite and PUTs slot a before returning | `{"quota_bytes":N}` | `InviteInfo` |
| `GET /v1/invites/{id}` | sync | none | `InviteInfo`, including the outcome |
| `DELETE /v1/invites/{id}` | sync: reads slot b once, then cancels and DELETEs the mailbox (§12.2) | none | 204; 409 `conflict` "this invite has already been used: <name> accepted it and is now paired with this box" when a reply was already there (the pairing is then complete) |
| `POST /v1/accept` | sync for the exchange (GET a, persist, PUT b). The connectivity check continues in the background | `{"invite":"bwf1:...","quota_bytes":N}` | `Partner` |
| `GET /v1/partners/{ref}` | sync | none | `Partner` |
| `POST /v1/partners/{ref}/replace` | sync (since M7, §22.11; was 501) | `{"without_proof": false}` | `InviteInfo` with `kind: "replace"` |
| `POST /v1/partners/{ref}/allow-prune` | replaced (§21.10.2): 400 | `{"hours":24}` | |
| `POST /v1/partners/{ref}/unpair` | sync (since M7, §22.11; was 501) | `{}` | `Partner` |
| `GET /v1/settings` | sync | none | `Settings` |
| `PUT /v1/settings` | sync. Fields present are set; absent fields are unchanged | `Settings` (partial) | `Settings` |
| `GET /v1/diagnose` | sync, may take up to 10 s (as built: up to about 15 s, a fresh rendezvous check plus echo probes) | none | `Diagnosis` |
| `GET /v1/events` (as built, M3) | sync | none | `EventList` |

`{ref}` is a pairing ID, a unique ID prefix of at least 4 hex characters, an
alias, or a partner display name (case-insensitive, exact). If it is
ambiguous, the response is `409` and the message lists the matches.

```go
type Status struct {
    Box struct {
        PublicKey        string `json:"public_key"`
        TunnelAddress    string `json:"tunnel_address"`
        DisplayName      string `json:"display_name"`
        UDPPort          uint16 `json:"udp_port"`   // actual port
        Rendezvous       string `json:"rendezvous"`
        RendezvousSource string `json:"rendezvous_source"`
        Software         string `json:"software"`
    } `json:"box"`
    Partners       []Partner    `json:"partners"`
    PendingInvites []InviteInfo `json:"pending_invites"`
}
type InviteInfo struct {
    ID         string    `json:"id"`
    Invite     string    `json:"invite,omitempty"` // only in the POST response; never in GET or status
    Kind       string    `json:"kind"`
    QuotaBytes uint64    `json:"quota_bytes"`
    ExpiresAt  time.Time `json:"expires_at"`
    State      string    `json:"state"`               // "waiting" | "paired" | "failed" | "expired" | "cancelled"
    PartnerID  string    `json:"partner_id,omitempty"` // when paired
    Error      string    `json:"error,omitempty"`      // when failed
}
type Partner struct {
    ID                 string    `json:"id"`
    Slot               string    `json:"slot"` // "a" or "b" (as built; the e2e test checks it)
    Name               string    `json:"name"` // alias if set, else the display name
    DisplayName        string    `json:"display_name"`
    Kind               string    `json:"kind"`
    PublicKey          string    `json:"public_key"`
    TunnelAddress      string    `json:"tunnel_address"`
    VerificationPhrase string    `json:"verification_phrase"`
    QuotaOfferedBytes  uint64    `json:"quota_offered_bytes"`
    QuotaReceivedBytes uint64    `json:"quota_received_bytes"`
    Forwarder          string    `json:"forwarder"` // "127.0.0.1:8431" (M4: superseded by §17.5, which adds fields)
    RepoURL            string    `json:"repo_url"`  // "rest:http://127.0.0.1:8431/" (M4: see §17.5 for wildcard binds)
    Connection         string    `json:"connection"` // "connecting" | "connected" | "disconnected"
    LastHandshakeAt    time.Time `json:"last_handshake_at,omitzero"`
    Endpoint           string    `json:"endpoint,omitempty"`
    FirstConnectedAt   time.Time `json:"first_connected_at,omitzero"`
    PartnerSoftware    string    `json:"partner_software,omitempty"`
    ProtoVersion       int       `json:"proto_version"`
    LastError          string    `json:"last_error,omitempty"`
    CreatedAt          time.Time `json:"created_at"`
}
type Settings struct {
    DisplayName    *string `json:"display_name,omitempty"`
    Rendezvous     *string `json:"rendezvous,omitempty"`
    UDPPort        *uint16 `json:"udp_port,omitempty"` // takes effect at the next start
    ManualEndpoint *string `json:"manual_endpoint,omitempty"`
    ForwarderBind  *string `json:"forwarder_bind,omitempty"`
}
type Diagnosis struct {
    Rendezvous struct {
        Address     string   `json:"address"`
        Reachable   bool     `json:"reachable"`
        APIVersions []int    `json:"api_versions,omitempty"`
        EchoPorts   []uint16 `json:"echo_ports,omitempty"`
        Error       string   `json:"error,omitempty"`
    } `json:"rendezvous"`
    UDPPort        uint16          `json:"udp_port"`
    ManualEndpoint string          `json:"manual_endpoint,omitempty"`
    IPv4           FamilyDiagnosis `json:"ipv4"` // M3 fills Observed and Mapping
    IPv6           FamilyDiagnosis `json:"ipv6"`
    Summary        string          `json:"summary"` // plain sentences, plan §7.4
}
type FamilyDiagnosis struct {
    Available bool     `json:"available"`
    Observed  []string `json:"observed,omitempty"`
    Mapping   string   `json:"mapping"` // "unknown" | "stable" | "varies"
}

// Client talks to bwfd over the unix socket.
func NewClient(socketPath string) *Client
func (c *Client) Status(ctx) (Status, error)
func (c *Client) CreateInvite(ctx, quotaBytes uint64) (InviteInfo, error)
func (c *Client) Invite(ctx, id string) (InviteInfo, error)
func (c *Client) CancelInvite(ctx, id string) error
func (c *Client) Accept(ctx, invite string, quotaBytes uint64) (Partner, error)
func (c *Client) Partner(ctx, ref string) (Partner, error)
func (c *Client) PartnerAction(ctx, ref, action string, body any) (json.RawMessage, error)
func (c *Client) Settings(ctx) (Settings, error)
func (c *Client) UpdateSettings(ctx, s Settings) (Settings, error)
func (c *Client) Diagnose(ctx) (Diagnosis, error)
// Errors from the daemon come back as *APIError{Status int; Code, Message string}.

// Quotas
func ParseQuota(s string) (uint64, error)
func FormatQuota(n uint64) string
```

`Connection` (as built) is `"connected"` if the last handshake was within
180 s **and** a hello has succeeded since the tunnel last came up. A
handshake alone is not enough: it does not prove that the partner's
control server answers, or that the versions agree. It is `"connecting"`
while a connectivity check is running (which covers a new pairing for its
first `ConnectCheckTimeout`), and `"disconnected"` otherwise.
`Endpoint` is the confirmed address, or the comma-joined candidate list
while nothing has authenticated yet.

`PUT /v1/settings` validates every field before changing anything:
the display name with `pairing.ValidDisplayName`, the rendezvous with
`rendezvous.ParseAddress` (stored in canonical form), the manual endpoint as
a §5.1 `manual` candidate (`host:port`, IPv6 bracketed, a DNS name allowed,
port not 0, not unspecified), and the forwarder bind as an IP literal. A
changed manual endpoint republishes every pairing's blob at once.

`GET /v1/diagnose` in M2 was a stub. **As built (M3)** it runs a
discovery round with a fresh `/v1/info` (§11.2 item 8) and answers:

```go
type Diagnosis struct {
    Rendezvous     RendezvousDiagnosis `json:"rendezvous"` // as above; Reachable/Error from this round's /v1/info
    UDPPort        uint16              `json:"udp_port"`
    ManualEndpoint string              `json:"manual_endpoint,omitempty"`
    IPv4, IPv6     FamilyDiagnosis     // "ipv4", "ipv6"
    Network        string              `json:"network"`    // discovery.Report.Describe(), e.g. "restrictive NAT, no IPv6"
    CheckedAt      time.Time           `json:"checked_at,omitzero"`
    Summary        string              `json:"summary"`    // rendezvous sentence + discovery.Summary
    Partners       []PartnerDiagnosis  `json:"partners"`   // one per pairing
    Events         []Event             `json:"events"`     // the 20 most recent, oldest first
}
type FamilyDiagnosis struct {
    Available bool     `json:"available"`
    Observed  []string `json:"observed,omitempty"` // distinct answers
    Mapping   string   `json:"mapping"`            // "unknown" | "stable" | "varies"
    Direct    bool     `json:"direct,omitempty"`   // the observed address is the host's own: no NAT
}
type PartnerDiagnosis struct {
    ID, Name, Connection string  // "id", "name", "connection" as in Partner
    Endpoint string `json:"endpoint,omitempty"`
    Message  string `json:"message,omitempty"`  // "" when connected; discovery.NotConnected otherwise
}
type Event struct {
    At        time.Time `json:"at"`
    Kind      string    `json:"kind"`
    PartnerID string    `json:"partner_id,omitempty"` // the local pairing ID, never pair_id
    Partner   string    `json:"partner,omitempty"`    // display name
    Message   string    `json:"message"`              // one plain sentence
}
type EventList struct{ Events []Event `json:"events"` } // oldest first, at most 200
```

`Client.Events(ctx) (EventList, error)` calls `GET /v1/events`. The daemon
keeps the last 200 connection events in memory (lost on restart), for
`bwf diagnose` and the M6 diagnostics page (plan §12.1). Kinds:
`started`, `rendezvous` (became usable or unusable), `network` (the
classification changed), `address` (our observed addresses changed),
`publish_failed` (first failure of a run), `installed` (partner addresses
given to WireGuard), `connected`, `disconnected` (no handshake for 180 s),
`not_connected` (the check gave up; the message is the explanation),
`blob_rejected`, and from M4 `forwarder` (a forwarder cannot listen) and
`storage` (a partner's repository on this box cannot be served). Events hold names, local pairing IDs and UDP addresses,
the same as Info-level logs (§0.5).

`Partner.LastError` (as built, M3) is `discovery.NotConnected` once the
connectivity check has given up, refreshed on every later retry, or the
"not confirmed yet" text for an unconfirmed acceptor pairing (§12.3).

Invite outcomes (`paired`, `failed`, `expired`, `cancelled`) are kept in
memory for 24 h after the pending invite is removed from state. After a
daemon restart, `GET /v1/invites/{id}` for a finished invite returns 404,
whose message is "unknown invite (finished, or bwfd restarted)".

**Quota syntax (`ParseQuota`):** the input is case-insensitive, may have
surrounding spaces, and may have one space between number and unit. The
number is a decimal, optionally with a fraction (`1.5T`). The unit is one of:

- none, or `B`: bytes;
- `K`, `KB`, `M`, `MB`, `G`, `GB`, `T`, `TB`, `P`, `PB`: powers of 1000;
- `KiB`, `MiB`, `GiB`, `TiB`, `PiB`: powers of 1024.

The result is rounded down to whole bytes. It must be from 0 to 2^53-1, so
it is exact in JSON. A negative number, an unknown unit or an overflow is an
error. `500G` is 500 000 000 000 bytes. **Decision:** single-letter units are
decimal (SI), because that is how disks are sold and labelled, and
`500G` should match the label on a 500 GB disk. `FormatQuota` prints the
largest decimal unit that gives a value of at least 1, with at most one
decimal place and trailing `.0` removed: `500 GB`, `1.5 TB`, `0 B`.
As built, parsing is exact (`math/big`, so `0.1T` is exactly 10^11) and
`FormatQuota` rounds down, so it never shows more than was offered.

### 11.4 CLI (`cmd/bwf`)

Global flags: `--data` / `BWF_DATA` (only used to find the socket), and
`--socket` / `BWF_SOCKET`. Flags may appear before or after positional
arguments. Go's `flag` package stops at the first positional argument, so
parse in a loop that collects positional arguments and parses again.

| Command | Behaviour |
|---|---|
| `bwf status [--json]` | (M4: columns changed, see §17.5) box line, partners (name, connection, quotas, forwarder), pending invites. As built (M3): after the table, `<name>: <last_error>` for each partner that is not connected and has one |
| `bwf invite --quota 500G [--wait]` | prints the invite string on its own line and its expiry. With `--wait`, polls `GET /v1/invites/{id}` every 2 s and then prints the partner, the verification phrase and the connection result |
| `bwf invite --cancel <id>` | cancels a pending invite |
| `bwf accept [<invite>\|-] --quota 500G [--no-wait]` | if `<invite>` is missing or `-`, reads it from stdin, which keeps it out of `ps`. Prints partner name, phrase and quotas, then polls the partner every 2 s for up to 95 s and prints "Connected" or the diagnosis summary |
| `bwf partner <ref>` | partner detail, phrase, and the repo URL with a `restic -r <url> init` example (or `restore` for kind `replace`) |
| `bwf partner <ref> allow-prune\|replace\|unpair` | calls the action (since M7 `replace` and `unpair` are aliases of `bwf replace` and `bwf unpair`, §22.12). A 501 (an older daemon) prints "not available in this version yet" |
| `bwf settings [--display-name S] [--manual-endpoint H:P] [--forwarder-bind IP] [--rendezvous A] [--udp-port N]` | with no flags, prints the settings |
| `bwf diagnose [--json]` | prints `Summary` and the details (as built, M3: then each partner's `Message`, the per-family lines with the observed addresses, the partners' connection lines and the recent events) |
| `bwf version` | prints `version.Software()` |

As built: after `accept` (or `invite --wait`), when the partner is not
connected within 95 s the CLI prints the partner's `last_error` (the
connectivity check's plain-language reason, §12.5) instead of calling
`/v1/diagnose`. `partner <ref> <action>` validates the action name locally
(usage error, exit 2) and prints the JSON answer. A 501 is printed as the
daemon's message (which names the milestone) followed by "(not available
in this version yet)". `--help`/`-h` and `bwf help` print the usage on
stdout and exit 0.

Exit codes: 0 for success, 1 for an error (the message goes to stderr), 2
for usage. If the socket is missing, print "bwfd is not running (no socket
at PATH)". A 404 `unknown_api` from the daemon means the CLI and the daemon
are different versions; say so.

---

## 12. Pairing flow in the daemon

### 12.1 Overview

```
Inviter (slot a)                        Rendezvous                        Acceptor (slot b)
----------------                        ----------                        -----------------
NewInvite, secret share a, seal A (key share a)
persist PendingInvite (with sealed A)
PUT mailbox/a  ───────────────────────▶ store a (201)
show invite string ─ ─ ─ ─ ─ ─ ─ ─ (chat app) ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─▶ paste invite
GET mailbox/b?wait=60 (loop) ─────────▶ parked                     ◀───── GET mailbox/a (wait=0)
                                                                           open A, check kind/key/version
                                                                           secret share b, seal B (key share b),
                                                                           derive pair_secret (X25519)
                                                                           persist Pairing{setup: sealed B}
                                        store b (201)              ◀───── PUT mailbox/b
                       ◀─────────────── 200 body b                         clear setup; AddPeer
open B, check, derive pair_secret
persist Pairing, drop PendingInvite
AddPeer
DELETE mailbox ───────────────────────▶ tombstone
both: publish endpoint blob, fetch partner blob, set endpoint, hello (connectivity check, 90 s)
```

**Order is load-bearing.** The acceptor reads slot a **before** it writes
slot b, and only the inviter deletes the mailbox. The reasons:

- The acceptor can check kind, keys and version before it uses up the
  invite.
- The inviter can never delete a mailbox whose slot a the acceptor has not
  read yet.
- The verification phrase gets the commit order assumed in §2.2.

### 12.2 Inviter

`POST /v1/invites {quota_bytes}`:

1. Validate the quota. Refuse if 10 invites are already pending (409).
2. `addr` = the effective rendezvous (§11.1). `inv = NewInvite(addr.Host,
   addr.Port)`, then `mailbox, pk = DeriveInviteKeys(inv.Secret)`, `share_a
   = NewSecretShare()`, and seal `msgA{Kind: "pair", KeyShare:
   share_a.KeyShare(), ...}` for `SlotA`. `share_a` is stored with the
   pending invite; it is needed when the reply arrives.
3. `store.Update`: append a `PendingInvite` with `expires_at = now + 24h`
   and the sealed `message_a`.
4. `PUT mailbox/a`. On failure, remove the pending invite and answer 502.
5. Start the inviter worker. Answer with `InviteInfo` including `invite`.

Inviter worker, until its context ends, the invite expires, or it is
cancelled:

1. `PUT mailbox/a` with the stored bytes. This is idempotent (200 or 201)
   and recreates slot a if the rendezvous restarted. A 409 or 410 means
   someone else tampered with the mailbox: fail the invite with "the invite
   was cancelled or tampered with at the rendezvous".
2. `GET mailbox/b?wait=60`. A 404 goes back to step 1. Network errors and
   429 or 503 back off (1 s doubling to 60 s, honouring `Retry-After`) and
   go back to step 1.
3. On 200, `OpenMessage(pk, mailbox, SlotB, body)`, then check:
   - decryption fails: fail with "the reply to this invite could not be
     decrypted" (someone who knows the mailbox ID wrote junk);
   - `kind` differs from the pending invite's kind: fail;
   - the public key is our own: fail;
   - `NegotiateVersion` fails: fail with the `VersionError`;
   - kind `pair` and we already have a pairing with that key: fail with
     "already paired with <name>", unless §12.7 (crossed invites) says to
     replace that pairing;
   - kind `replace`: the pairing `ReplacesPairingID` must exist, and the new
     key must differ from its current key and from every other partner's
     key.
4. Derive `pair_secret = DerivePairSecret(share_a, SlotA, msgB.KeyShare)`
   and the `PairKeys`. An error (a low-order key share) fails the invite.
5. In one `store.Update`, remove the pending invite and:
   - for `pair`, append a new `Pairing`: new local ID, slot a, the
     rendezvous from the invite, quotas (offered = the invite's quota,
     received = `msgB.OfferedQuota`), the next forwarder port, status
     active;
   - for `replace`, see §12.4 (M7: the proof is checked and a candidate
     is stored instead; the pairing changes at the friend's confirmation,
     §22.5.4–§22.5.5).
6. Configure the tunnel: `AddPeer`. For a replace, `RemovePeer(old key)`
   first (M7: at confirmation, §22.5.5).
7. `DELETE mailbox`, best effort, up to 3 tries. If it fails, the mailbox
   expires within 24 h anyway.
8. Record the outcome `paired` and start (or restart) the pairing manager.

On any failure in step 3: best-effort `DELETE mailbox`, remove the pending
invite, and record the outcome `failed` with the message.

As built: before step 2, `POST /v1/invites` also calls the rendezvous
`Info` and `CheckVersion` (502 `rendezvous_error` if unreachable, 422
`pairing_failed` with the `VersionError`), and checks that this box's
display name is valid. In step 5 the outcome `paired` is recorded under the
same lock as the `store.Update`, before `AddPeer` and the DELETE, so a poll
sees the result at once.

**Expiry** is strict: a reply that this box reads after `expires_at` is not
used, however it got there (the worker's long poll never runs past
`expires_at`; the check in step 3 covers a clock that jumps). On expiry:
remove the pending invite, record the outcome `expired`, and `DELETE
mailbox`. When a local API request (status, invite poll, new invite)
notices the expiry, the state change and outcome are recorded before it
answers, and the DELETE runs in the background under the daemon's run
context (3 tries of at most 10 s; stopped at shutdown), so the request never
waits on the rendezvous. An acceptor whose reply was posted but never read
is handled on its side (§12.3, "unconfirmed").

**Cancelling** (`DELETE /v1/invites/{id}`): stop the worker, then read slot b
once (`wait=0`, at most 10 s). If a reply is there, the acceptor has already
stored the pairing, so deleting the mailbox unread would strand it: process
the reply as in steps 3 to 8 and answer `409` "this invite has already been
used: <name> accepted it and is now paired with this box". Otherwise remove
the pending invite, record the outcome `cancelled`, and `DELETE mailbox`
before answering, so an accept that starts after the cancel answered gets
410. A reply posted in the moment between that read and the DELETE is the
one remaining gap; the acceptor's unconfirmed-pairing rule (§12.3) cleans
it up.

### 12.3 Acceptor

`POST /v1/accept {invite, quota_bytes}` returns 422 with the quoted message
for each failure:

1. `ParseInvite`. Errors: §3.2 messages.
2. Choose the address: https, unless §3.3 applies. `GET /v1/info` and
   `CheckVersion`.
3. Derive `mailbox, pk`. `GET mailbox/a` with `wait=0`.
   - 404: "invite not found: it may have expired (invites last 24 hours),
     been cancelled, or the rendezvous may have restarted; ask for a new
     invite".
   - 410: "this invite has already been used or cancelled, or it has
     expired" (as built: an inviter that sees its invite expire DELETEs the
     mailbox, so 410 also covers expiry).
4. `OpenMessage(pk, mailbox, SlotA, body)`. If decryption fails: "could not
   read the invite's message; check that the whole invite string was
   copied".
5. Check:
   - the inviter's key is our own: "this invite was made by this box";
   - we already have a pairing with that key: 409 "already paired with
     <name>". For `replace` add "replace is for setting up a new box".
6. Make `share_b` and seal `msgB` for `SlotB`, with `kind = msgA.kind`,
   `key_share = share_b.KeyShare()` and offered quota = the request quota.
7. `NegotiateVersion(ours, msgA.ProtoVersions)`. If it fails, `PUT
   mailbox/b` best effort (so the inviter can show the same error), then
   answer 422 with the `VersionError`. Store nothing.
8. `pair_secret = DerivePairSecret(share_b, SlotB, msgA.KeyShare)` (an
   error fails the accept: "the invite's message is invalid"). Then
   `store.Update`: check again that no pairing with the inviter's key exists
   (our own inviter worker may have paired with the same box since step 5;
   answer 409 "already paired with <name>"), and append a `Pairing` with
   slot b, `kind = msgA.kind`, the rendezvous, the quotas, and `setup =
   {invite_secret, rendezvous, message_b}`. The pairing is persisted
   **before** the PUT, so a crash cannot lose the pair secret that the
   inviter is about to derive. `share_b` itself is not stored.
9. `PUT mailbox/b`:
   - 200 or 201: `store.Update` sets `setup = null`.
   - 409 (someone else answered first) or 410: remove the pairing and answer
     422 "this invite has already been used by another box".
   - Network error, or 429 or 503: keep the pairing with its `setup`. The
     daemon retries in the background (below). Answer 502 "pairing saved,
     but the rendezvous could not be reached; bwfd will keep trying".
10. `AddPeer`, start the pairing manager, and return `Partner` (with
    `connection: "connecting"`).

**Background retry and restart** for a pairing with `setup`: PUT the stored
`message_b` every 30 s with backoff.

- 200 or 201: clear `setup`.
- 409: remove the pairing and log "invite was used by another box".
- 410: this is ambiguous. The likeliest cause is that the inviter got our
  reply and deleted the mailbox before our PUT response arrived. Keep the
  pairing, clear `setup`, and log it. If it never connects, the user removes
  it.
- After 24 h since `created_at` with no success: remove the pairing.

**Unconfirmed pairings.** A posted reply does not prove that the inviter
read it: the inviter may cancel, or its invite may expire, before its box
reads slot b (for example while that box is switched off). The acceptor
treats an acceptor pairing as *unconfirmed* while `setup` is null, no
partner endpoint blob has ever been accepted (`partner_blob_counter` is 0)
and it has never connected. The inviter publishes its blob seconds after it
stores the pairing, so this normally lasts seconds. While unconfirmed, the
connectivity check's "not connected" message says that the partner's box
has not confirmed the pairing yet, and why. When the pairing manager finds
no partner blob and the pairing is still unconfirmed 48 hours after
`created_at`, it removes the pairing and logs a warning: the inviter's
invite ended at most 24 hours after our accept, so it will never read the
reply.

As built, the background retry waits 30 s doubling to 5 min and honours
`Retry-After`. `POST /v1/accept` is serialized (one accept at a time), and
the daemon allows it 2 minutes. On the inviter side, removing a pending
invite and recording its outcome happen under one lock, so `GET
/v1/invites/{id}` never sees an invite that is neither pending nor
finished.

### 12.4 Replace (M7; superseded in parts by §22.5)

*(M7: the changes below happen at the friend's confirmation, §22.5.5,
not when slot b arrives; §22.5 extends the field list. §22 wins.)*

Bob has a pairing P with Alice. Alice's box is gone.

- Bob calls `POST /v1/partners/{P}/replace`. This works like §12.2, with
  `kind: "replace"`, `ReplacesPairingID = P.ID`, and offered quota =
  `P.QuotaOfferedBytes` (it does not change).
- Alice accepts on her new box. Her flow is §12.3 with `kind: "replace"`.
  She stores a new pairing with `kind: "replace"`, so her UI shows the
  restore command.
- Bob, on slot b, does in one `store.Update`:
  - set `PartnerPublicKey` to Alice's new key and `PairSecret` to the new
    secret;
  - set `Slot = "a"`, `Rendezvous` = the invite's rendezvous, and the
    partner's display name and software;
  - set `ProtoVersion` to the agreed version and `QuotaReceivedBytes =
    msgB.OfferedQuota`;
  - reset `PartnerBlobCounter = 0`, `OurBlobCounter = 0` and
    `FirstConnectedAt = zero`;
  - keep `ID`, `QuotaOfferedBytes`, `ForwarderPort`, `Alias`, `CreatedAt`
    and the repository.

  Then he calls `RemovePeer(old key)` followed by `AddPeer(new key, new
  psk)`. The old key can no longer complete a handshake (plan §15.8).

### 12.5 Pairing manager (per pairing)

M2 builds this whole loop. M3 changes only the parts marked.

- **Keys:** `PairKeys = DerivePairKeys(p.PairSecret)`. Seal our blob with
  `SealKey(mySlot)` and writer `mySlot`. Open the partner's blob with
  `SealKey(mySlot.Other())` and writer `mySlot.Other()`.
- **Publish** at start, every `PublishInterval` (10 min), and whenever our
  candidate list changes (for example a settings update):
  1. Build the candidates: the manual endpoint if set (source `manual`).
     M3 adds the observed addresses; M9 adds port mappings.
  2. `counter = NextCounter(p.OurBlobCounter, now)`.
  3. Persist the counter.
  4. Seal the blob.
  5. `PUT endpoints/{pair_id}/{mySlot}`. On error, retry after 30 s.
- **Fetch** `GET endpoints/{pair_id}/{other}`:
  - during the connectivity check, every 2 s;
  - while the tunnel is down, every 30 s, backing off to 5 min after one
    hour down (plan §7.3);
  - while it is up (a handshake within 180 s), every 10 minutes, only to
    keep `PartnerBlobCounter` current (§5.3); nothing is installed while
    the tunnel is up.

  A 404 means "nothing yet" (and, for an unconfirmed acceptor pairing,
  triggers the 48-hour check of §12.3). Then `OpenEndpointBlob`, then `CheckCounter`.
  If the counter is accepted, persist `PartnerBlobCounter` and apply the
  candidates. On `ErrUnchanged`, apply the candidates only if nothing is
  installed yet in this process (§5.3). This is what lets a restarted
  daemon reach its partner without waiting up to 10 minutes for a
  republish.
- **Apply.** Only while the tunnel is down, and when the set changed.
  As built, M2 already installs the whole §13.3 candidate set (unmapped,
  filtered, deduplicated; as built in M3: IPv6 first, at most 8, local
  and reserved targets refused), because the §13.2 hooks were ready:
  - **Silent until an address is known.** Peers are added at startup with
    keepalives off (§11.2). A wireguard-go initiation sent with no endpoint
    fails, but still blocks the next one for `RekeyTimeout` (5 s), so any
    packet towards a partner with no address only adds delay.
  - **First install:** `AddPeer` with `Candidates` and the default
    keepalive. Switching the keepalive on makes wireguard-go send a
    keepalive at once, which starts the handshake to every candidate.
  - **Later installs:** `SetPeerCandidates`, which does the same kick
    itself.
  - **First-install yield:** on the first install, the box with the
    larger public key (bytewise) waits `firstInstallYield` (1 s) and then
    installs only if the tunnel is still down. Right after pairing both
    boxes fetch on the same 2 s rhythm and would otherwise send crossed
    initiations, which cost 5 s (DECISIONS.md).
  - If the partner reaches us first, the first successful hello turns our
    keepalive on (`AddPeer` without an address) and remembers the
    confirmed address.
- **Connectivity check** (plan §6.3): it runs whenever the manager starts
  (daemon start, new pairing, replace) and whenever the tunnel goes from up
  to down. While it runs, the manager is the side that sends traffic, so a
  restarted box re-establishes the tunnel itself instead of waiting for the
  partner.
  1. Every 5 s, call `control.Client.Hello` (10 s timeout per attempt). The
     TCP connection attempt is what makes wireguard-go start a handshake.
     As built, hello is skipped (polling every 250 ms) while WireGuard knows
     no address for the partner, for the `RekeyTimeout` reason above.
  2. On success, `store.Update` sets `FirstConnectedAt` (if zero) and
     `PartnerSoftware`, the manager clears its last error, and the check
     ends.
  3. If there is no success within `ConnectCheckTimeout` (90 s), set the
     last error to a plain-language reason and keep trying every 30 s in
     the background until a hello succeeds. As built (M2), the reason
     named the partner and either the manual endpoint and UDP port to
     check, or the missing public address. **As built (M3)** it is
     `discovery.NotConnected` (§13.4), refreshed on every retry.

  A hello `VersionError` is recorded as the last error and shown, and is not
  retried quickly (once an hour).

  **As built (M3):**

  - **Schedule.** Every interval above is a field of `daemon.Timing`
    (`timing.go`), set per daemon through `Config.Timing`:
    `DefaultTiming()` is the production schedule (90 s check, 5 s hello,
    30 s hello retry, 10 min publish, 30 s publish retry, 2 s/30 s/5 min
    fetch with the 5 min step after one hour, 10 min fetch while up, 25 s
    and 30 min echo probes, 1 s yield) and `FastTiming()` the test
    schedule. `TunnelUpWindow` (180 s) is not part of it: a live tunnel's
    last handshake is up to about 145 s old, so a shorter window would
    report working tunnels as down. FastTiming also keeps the waits tied
    to wireguard-go's 5 s `RekeyTimeout` (hello interval and attempt
    timeout) and the 2 s check fetch with its 1 s yield (their 2:1 ratio
    keeps the boxes' installs apart; with 1 s and 1 s, half of the
    loopback pairings crossed). FastTiming: check 15 s, hello retry 5 s,
    publish 1 min, publish retry 3 s, fetch down 3 s, long-down 30 s after
    6 min, fetch up 1 min, up poll 1 s, probes 2.5 s down, 3 min up and
    30 s after a failed round.
  - **Candidates published** (`localCandidates`): the manual endpoint,
    then the observed addresses from the discovery loop (§11.2 item 8),
    IPv6 first, at most 8 in all. Never LAN or interface addresses. See
    §13.3.
  - **First publish** waits for the daemon's first discovery round, at
    most `FirstPublishWait` (6 s), so the first blob carries the observed
    addresses. If no echo has answered yet in this run (the echo is
    unreachable, or the round is slow), a pairing that has published
    before reads its own previous blob back from its slot (it holds that
    slot's seal key) and republishes its observed candidates with the
    current manual endpoint, so that a restart never replaces the
    partner-visible addresses with none. A pairing's first blob ever is
    published in any case (the acceptor's §12.3 confirmation needs it).
  - **Republish requests that change nothing are skipped:** a wake-up
    from `republishAll` publishes only if the candidates differ from the
    last successful publish (the first discovery round of a run always
    requests one). The periodic publish always goes out.
  - **Overload and jitter:** when the rendezvous answers 429 or 503, the
    next publish or fetch of that manager waits at least its Retry-After
    (capped at 10 min; 30 s if absent), and the slow timers (publish,
    publish retry, fetch while down and long down) get ±10 % random
    jitter so that many pairings spread out. The 2 s check fetch has no
    jitter (its 2:1 ratio to the install yield matters).
  - **Rejected blobs are reported once per run:** a partner slot that
    keeps serving a blob that does not open, or a replay, is logged at
    Warn and recorded as a `blob_rejected` event the first time only,
    then at Debug, until a blob is accepted again. Garbage at the slot
    cannot flood the logs or push real events out of the 200-event ring.
  - **Up or down is measured on the monotonic clock.** wireguard-go
    reports the last handshake as a wall-clock time (no monotonic
    reading), so comparing it with `time.Now()` breaks when the system
    clock is stepped (a box without a real-time clock, when NTP first
    syncs): a forward step made a working tunnel look down and the check
    loop spun (reinstalling, refetching, reprobing) until the next rekey.
    The manager's `handshakeClock` uses the reported value only as a
    change key and notes on the monotonic clock when it changed (trusting
    the reported age only when it is younger than the previous look, so
    the age is exact in the normal case). Status and diagnose use the
    same judgement. After a check succeeds, the next up/down look comes
    only after `UpPoll`, so the check loop cannot go round faster than
    that whatever the test says.
  - **The yield applies to every install**, not only the first: after an
    address change on both sides, both tunnels go down at the same
    handshake's 180 s mark and both checks fetch in step again.
  - **Re-resolving names:** on `ErrUnchanged` the candidates are applied
    again (while down; `apply` skips an unchanged set) when they contain
    a DNS name, so a changed dynamic-DNS address is picked up without a
    republish.
  - **Up to down:** the manager records a `disconnected` event and wakes
    the discovery loop, which probes at once and republishes if our own
    address changed (plan §7.3, both-sided changes).
  - **Partner hints:** every opened blob updates
    `discovery.PartnerHints` (§13.4) for the explanation.
  - **Keeping handshakes going** needs nothing extra: once an address is
    installed the peer's persistent keepalive is on, and wireguard-go
    re-arms that timer whenever it sends an initiation
    (`SendHandshakeInitiation` calls `timersAnyAuthenticatedPacketTraversal`),
    so a keepalive, and with it a new initiation, goes out at least every
    25 s even after its own 90 s of retries; the hello retry adds one
    every 30 s.

  The "last error" is in-memory manager state, not part of the state file.
  The local API shows it as `Partner.LastError`. It is lost on restart,
  which is fine, because the check runs again.

  The two boxes may start handshakes at the same moment. As M0 found
  (`DECISIONS.md`), crossed initiations recover only after wireguard-go's 5
  s rekey timeout. With the silent peers and the first-install yield
  above, the e2e test measures about 2 s from accept to connected (the
  2 s fetch interval dominates) and 0.4 to 1 s for a restart. A check
  may still take up to about 10 s on real networks; tests allow for this.

### 12.6 Restarts in the middle of pairing

| When the daemon stopped | State on disk | What happens at start |
|---|---|---|
| Inviter, before the slot a PUT returned | pending invite | the worker re-PUTs a (201 or 200) and carries on |
| Inviter, waiting for b | pending invite | the worker resumes the long poll |
| Inviter, after the Update in step 5 | pairing, no pending invite | the mailbox may still exist; it expires in 24 h. The pairing manager starts. (The DELETE is not retried; acceptable.) |
| Acceptor, before the Update in step 8 | nothing | nothing; the user runs accept again with the same invite (still unused) |
| Acceptor, after step 8 and before the PUT returned | pairing with `setup` | background retry as in §12.3 |
| Acceptor, after `setup` was cleared | pairing | the pairing manager starts |
| Either side, during the connectivity check | pairing, `first_connected_at` zero | the check starts again |
| Either side, while paired and connected | pairing | the manager installs the partner's candidates (equal counter is fine, §5.3) and runs the check, so the tunnel comes back without the partner doing anything |

---

### 12.7 Crossed invites

Two people may invite each other and each accept the other's invite. If
both accepts store their acceptor (slot b) pairing before either inviter
has read its reply, each box holds a pairing made from the *other's*
invite: different pair secrets, different `wg_psk`, a tunnel that never
comes up, and the same verification phrase on both screens (it depends only
on the public keys). The duplicate checks in §12.2 and §12.3 cannot prevent
this, because both pairings are stored before either reply is read. Both
boxes therefore settle it by the same rule: **the pairing from the invite of
the box with the smaller public key wins** (`bytes.Compare` on the keys).

- The inviter worker of the box with the smaller key gets the other box's
  reply and finds an existing pairing with that key. If that pairing is an
  acceptor pairing (slot b) that has **never connected**, it replaces it in
  the same `store.Update` that stores the new slot a pairing (new local ID),
  stops its manager and any setup retry, and removes the old WireGuard peer
  before adding the new one. It logs a warning naming the partner.
- The box with the larger key keeps its acceptor pairing (it came from the
  smaller key's invite), and its own invite fails with "already paired with
  <name>" when the reply arrives.

The "never connected" condition matters: the key in a reply is vouched for
only by the invite secret, so without it anyone holding one of our invites
could pose as an existing partner and replace a working pairing. Crossed
pairings can never connect (their pre-shared keys differ), so the condition
always holds for them.

## 13. M3 hooks: candidate sets, probing and discovery

### 13.1 What wireguard-go does (verified in the source)

In wireguard-go `v0.0.0-20261024220952-b3bc704ef0ee`, `device/receive.go`
calls `peer.SetEndpointFromPacket(elem.endpoint)` on:

- every valid handshake initiation (line 374), after
  `ConsumeMessageInitiation`, which checks mac1, the static key and the
  timestamp;
- every valid handshake response (line 401);
- every authenticated transport-data packet (lines 459 and 515).

`SetEndpointFromPacket` (`device/peer.go:279`) replaces the peer's endpoint
with the `conn.Endpoint` that our receive function made for that packet,
unless `disableRoaming` is set. That flag is set only by the mobile-quirks
API, which we never call. The UAPI `endpoint=` key (`device/uapi.go:340`)
passes its value through `Bind.ParseEndpoint` and stores the result. The
key `update_only=true` (uapi.go:306) refuses to create an unknown peer.

**Consequence:** "stick to the candidate that authenticated" needs no
bookkeeping in the bind. Our receive function already creates a fresh
single-address `*Endpoint` for each packet, and wireguard-go installs it on
the first authenticated packet. That is ordinary WireGuard roaming. We only
need a way to install a multi-address endpoint, and a `Send` that sends to
all of its addresses.

### 13.2 Changes to `internal/tunnel` (E6)

```go
// Endpoint gains a candidate list. The zero-length list is the M0 single-address form.
type Endpoint struct {
    AddrPort   netip.AddrPort   // single address; for a candidate set, equals Candidates[0]
    Candidates []netip.AddrPort // nil, or 2..MaxCandidates unmapped, deduplicated addresses; immutable once made
}
const MaxCandidates = 16
```

- **`ParseEndpoint(s)`** accepts a comma-separated list
  (`"198.51.100.7:41820,[2001:db8::7]:41820"`). It parses each element with
  `netip.ParseAddrPort`, unmaps it, removes duplicates and keeps the order.
  One element gives today's single `Endpoint`. 0 elements, or more than
  `MaxCandidates`, is an error.
- **`Send(bufs, ep)`:** for a candidate set, write every buffer to every
  candidate in order, skipping candidates whose address family has no open
  socket. Return nil if at least one write succeeded, otherwise
  `errors.Join` of the failures. Single endpoints behave as now.
- **`DstToString()`:** the comma-joined list for a set. This is what UAPI
  `get` prints. **`DstToBytes()`/`DstIP()`:** those of `Candidates[0]`
  (wireguard-go uses `DstToBytes` only for received endpoints, which are
  always single).
- **`PeerConfig.Candidates []netip.AddrPort`:** an alternative to `Endpoint`.
  Setting both is an error. `AddPeer` writes `endpoint=<joined list>`.
- **`func (t *Tunnel) SetPeerCandidates(pub PublicKey, cands []netip.AddrPort) error`**
  sends UAPI `public_key=…`, `update_only=true`, `endpoint=<joined>`. If
  the peer is unknown it returns `ErrUnknownPeer`: check with
  `allPeers` (as built; formerly `allPeerStats`) first, because
  `update_only` is silently a no-op. An empty `cands` is an error; there is
  no UAPI way to clear an endpoint. **As built**, if the peer has
  persistent keepalives on, the same UAPI call sets
  `persistent_keepalive_interval=0` and then the old value: wireguard-go
  sends a keepalive when the interval goes from 0 to non-zero (`pkaOn`),
  which starts a handshake to every candidate, so a peer whose attempts
  gave up does not stay silent. Peers with keepalives off are not kicked.
  wireguard-go sends at most one initiation per `RekeyTimeout`, so if one
  went out in the last 5 s the new candidates get the next retry (up to
  about 5.3 s later). A new peer should get its candidates in `AddPeer`.
- **`PeerStats`** gains `Candidates []netip.AddrPort`. When UAPI reports a
  comma list, `Endpoint` stays zero and `Candidates` is filled. When it
  reports one address, `Endpoint` is set as today. A zero `Endpoint` with
  non-empty `Candidates` therefore means "probing, nothing authenticated
  yet".
- **As built (M3 review):** `PeerStats` also reports
  `PersistentKeepalive` (0 when off), so tests can check that the daemon
  turned the keepalive on. `LastHandshake` has no monotonic reading;
  measure ages from when it changes (daemon `handshakeClock`, §12.5).

As built (M2), also:

- **`func NormalizeCandidates(cands []netip.AddrPort) ([]netip.AddrPort,
  error)`** is exported. It unmaps, deduplicates (keeping order) and
  rejects the whole list on any bad entry: more than `MaxCandidates`,
  port 0, or an unspecified address. The same rule now applies to
  `ParseEndpoint` and to a single `PeerConfig.Endpoint`, and `AddPeer`
  checks addresses before any UAPI call, so a bad address cannot leave a
  half-configured peer. `Send` skips a candidate whose family has no
  socket or whose write fails, returns nil if one write succeeded,
  `net.ErrClosed` if the bind is closed, and the joined failures otherwise.
- **Handshake notifications** (`watch.go`):
  `func (t *Tunnel) NotifyHandshake(pub PublicKey) (ch <-chan struct{}, stop func())`
  and `func (t *Tunnel) WaitHandshake(ctx context.Context, pub PublicKey,
  after time.Time) (PeerStats, error)`. wireguard-go has no handshake
  callback, so the tunnel polls UAPI every 500 ms while someone is
  subscribed. Notifications are coalesced and mean "read `PeerStats`
  again"; a rekey (about every 2 minutes) also fires one. A removed peer is
  forgotten, `Close` closes every channel, and `WaitHandshake` returns
  `ErrUnknownPeer`, `ctx.Err()` or `net.ErrClosed`.
- **Fallback** is the caller's job: `SetPeerCandidates` on a peer with a
  confirmed address makes WireGuard send to every candidate again.
- **Crossed handshakes are not mitigated in the tunnel.** The 5 s stall
  cannot be shortened through UAPI, and dropping incoming initiations in
  the bind would need WireGuard message parsing and would turn a lost
  initiation into the same stall. The daemon avoids most crossings instead
  (§12.5).

Tests for E6:

- a candidate set with one dead address and one live address handshakes,
  and afterwards `PeerStats.Endpoint` is the live one;
- `Send` reaches all candidates (count datagrams at two listeners);
- `SetPeerCandidates` on an unknown peer returns `ErrUnknownPeer`;
- a single-address endpoint behaves exactly as in M0, so the M0 tests stay
  green;
- `ParseEndpoint` handles edge cases (whitespace is not allowed, duplicates
  are removed, 17 elements are rejected).

### 13.3 Candidate policy (daemon, M3)

- Install candidates only while the tunnel is **down** (no handshake within
  180 s). While it is up, WireGuard roaming handles a change on one side
  (plan §7.3), and overwriting a working endpoint would make it send to
  every candidate until the next authenticated packet.
  Since M5 "down" here is `pathWorks()` (§18.2): after the liveness ping
  declared the tunnel down, `tunnelUp()` stays false until the next
  successful hello, but a handshake newer than that declaration (within
  180 s) already counts as up for installing, in `apply` and in the larger
  key's `FirstInstallYield` re-check.
- The set, in order:
  1. the last endpoint that was confirmed (remembered from `PeerStats`
     while up);
  2. the partner's IPv6 candidates;
  3. its IPv4 candidates.

  Manual names are resolved each time. Duplicates are removed and the list
  is cut to 16. IPv6 is first so that it gets the first packet. This is
  best effort towards plan §7.3 "prefer IPv6"; whichever candidate
  authenticates first wins.

  **As built (M3), changed after review:**

  - **Order:** IPv6 before IPv4, and the confirmed endpoint at the head
    of *its own family*. It goes first overall only if it is IPv6 or the
    partner offers no IPv6. WireGuard sends one initiation to every
    candidate and keeps the first copy that arrives (later ones are
    replays, `noise-protocol.go` timestamp check), so the first working
    address usually wins; with an IPv4 confirmed endpoint always first,
    a pair that had once used IPv4 would stay on IPv4 for good.
  - **Refused targets:** every address (also each address a manual name
    resolves to) must pass `discovery.Usable` (unicast; not loopback,
    link-local, unspecified, multicast, `255.255.255.255`, `0.0.0.0/8`,
    `240.0.0.0/4`, zoned). A partner's blob cannot point this box's
    handshakes at its own services or its link-local neighbours.
    Private, shared and unique-local addresses stay allowed (labs,
    manual LAN endpoints). `Config.AcceptLoopbackPeers` (exported, set by
    no flag or environment variable) admits loopback for tests that run
    several boxes on one host; `test/e2e` and the daemon tests set it.
  - **Caps:** a manual name contributes at most 2 addresses per family,
    and at most 8 addresses (`pairing.MaxCandidates`) are installed,
    the confirmed endpoint included. While a set is unconfirmed,
    wireguard-go sends each initiation (one per 5 s `RekeyTimeout`) to
    every address, so a partner's blob can make this box send at most
    about 8 × 148 bytes every 5 s to addresses it chooses, for as long
    as the tunnel is down (see protocol.md §12.1).
- Reinstall when the set changes and each time the tunnel goes from up to
  down.
- While down, probe the rendezvous echo every 25 s from the shared socket
  (this keeps our NAT mapping alive and detects changes). Republish if the
  observed address changed.

As built (M3), **what a box publishes** (`daemon.localCandidates`):

1. its manual endpoint, as typed (a DNS name is resolved by the partner);
2. the observed addresses that `discovery.Usable` accepts, IPv6 first.

Observed addresses are published as the rendezvous saw them, except
loopback, link-local, unspecified, multicast, broadcast and reserved
ones (`Usable`: `IsGlobalUnicast`, no zone, not `0.0.0.0/8` or
`240.0.0.0/4`). Private (RFC 1918), shared (RFC 6598) and unique-local
IPv6 addresses are **kept**: when the rendezvous sees them, a partner on
the same side of the rendezvous sees them too, and the netsim and VM labs
use exactly such addresses as their "internet". A box **never publishes
its LAN or interface addresses**: they would describe the inside of the
user's network to the partner, and they help only when both boxes share a
LAN, where the router's hairpin NAT or a manual endpoint with the LAN
address does the job. Behind a NAT whose mapping varies, both echo
answers are published (two IPv4 addresses): useless for punching from
this side, but harmless, they still help with NATs that filter by address
only, and they tell the partner that this side is restrictive (§13.4
`PartnerHints`). Tests in package daemon can publish loopback addresses
through an unexported hook; they must also set `Config.AcceptLoopbackPeers`
for the partner to install them (receiver filter, above).

**Address changes.** A change on one side is followed by WireGuard
roaming when the other side accepts packets from the new address (a
public address, a port forward, or a NAT that filters by endpoint only).
Behind ordinary conntrack NAT on both sides the unchanged side's router
drops packets from the new address, so such a change recovers like a
change on both sides: the tunnel is "down" at the last handshake's 180 s
mark, both boxes probe (and republish), and the 2 s check fetches install
the new addresses. Expect a reconnection 3 to 3.5 minutes after the last
handshake before the change, whatever the timing schedule.

### 13.4 `internal/discovery` (E6)

```go
package discovery

// Prober sends rendezvous echo requests from the WireGuard socket and
// matches responses by nonce. It must be the only user of
// SharedBind.SetProbeHandler.
type Prober struct{ /* bind; mu; waiters map[[echo.NonceSize]byte]*waiter */ }
// waiter{ server netip.AddrPort; ch chan netip.AddrPort /* cap 1 */ }

func NewProber(bind *tunnel.SharedBind, logger *slog.Logger) *Prober // calls bind.SetProbeHandler(p.handle)

// Probe asks the echo server at server (an IP:port; resolve names first)
// what address our shared socket appears as. It sends a request with a
// fresh nonce at 0, 250 ms, 750 ms, 1.75 s and 3.75 s (same nonce each
// time), and returns the first matching response or ctx's error. Callers
// use a timeout of about 5 s. At most 64 probes may be outstanding
// (ErrTooManyProbes).
func (p *Prober) Probe(ctx context.Context, server netip.AddrPort) (netip.AddrPort, error)

// Close detaches the handler (SetProbeHandler(nil)) and fails waiting probes with net.ErrClosed.
func (p *Prober) Close() error
```

`handle(src, payload)` runs on wireguard-go's receive goroutine and MUST NOT
block or allocate much. It:

1. runs `echo.ParseResponse`, dropping errors and requests (a box never
   answers echo requests, so it cannot be used as a reflector);
2. looks up the nonce under the mutex;
3. requires `src == waiter.server`, after unmapping both;
4. does a non-blocking send on `ch`.

Unknown nonces are dropped. `Probe` removes its waiter on return.

```go
// EchoServers resolves host (A and AAAA) and returns, per family, the two
// echo addresses in port order. Ports come from rendezvous Info.EchoPorts.
type EchoServers struct{ V4, V6 []netip.AddrPort }
func ResolveEchoServers(ctx context.Context, host string, ports []uint16) (EchoServers, error)

type Mapping string
const (
    MappingUnknown Mapping = "unknown" // fewer than two answers
    MappingStable  Mapping = "stable"  // both echo ports saw the same observed address
    MappingVaries  Mapping = "varies"  // the NAT maps per destination: punching from this side will not work (plan §7.4)
)
type FamilyReport struct {
    Available bool             // our socket for this family is open and at least one echo answered
    Observed  []netip.AddrPort // index i is the answer from echo port i; zero if none
    Mapping   Mapping
}
type Report struct{ IPv4, IPv6 FamilyReport; At time.Time }

// Classify probes both echo ports on each family concurrently.
func Classify(ctx context.Context, p *Prober, servers EchoServers) Report
// ObservedCandidates returns the deduplicated observed addresses, for the endpoint blob.
func (r Report) ObservedCandidates() []netip.AddrPort
// Explain builds the plain-language summary from plan §7.4.
func Explain(local Report, manualEndpoint string, partnerName string) string
```

`Classify` probes from the box's configured rendezvous, not from each
pairing's rendezvous. The observed address does not depend on which echo
server is asked, except behind a NAT whose mapping varies, where it is not
useful anyway.

**As built (M3)**, with these details and additions:

- `NewProber` also works with a stand-in for the bind in tests (an
  unexported constructor). `Probe` fails at once when the first send fails
  (no socket for the family), returns `ErrTooManyProbes` past
  `MaxOutstanding` (64) and `net.ErrClosed` after `Close`. `handle` also
  drops an answer whose observed family differs from the server's (NAT64)
  or whose port is 0.
- `ResolveEchoServers` uses at most two non-zero ports, the first address
  of each family (skipping zoned, link-local, unspecified and multicast
  ones), and returns `ErrNoEchoPorts` when the rendezvous advertises none.
- `FamilyReport` has two more fields: `Probed` (an echo server of this
  family was asked) and `Direct` (an answer equals one of the host's own
  addresses and our port: no NAT). `Classify` gives each probe 5 s and
  never fails.
- `Usable(netip.Addr) bool` (see §13.3), `Report.AllObserved()` (also
  loopback, for diagnostics and tests), `Report.HasIPv6()` (an IPv6 answer
  with a usable address), `Report.IPv4Kind()` (`not checked`, `no answer`,
  `public`, `ordinary NAT`, `restrictive NAT`, `unknown NAT`) and
  `Report.Describe()` ("restrictive NAT, no IPv6"; "..., IPv6 not
  checked" when the rendezvous has no IPv6 address, so nothing was asked).
- **IPv6 discovery needs a rendezvous name with an AAAA record** (or an
  IPv6 literal). The echo addresses come from the rendezvous host: with an
  IPv4 literal such as `http://172.31.250.10:8080`, no IPv6 echo is
  probed, no IPv6 candidate is published, and IPv6-only connectivity
  cannot be found. A `/v1/info` field listing echo addresses per family
  would lift this; it is a rendezvous change (E1), not done.
- **`Explain` is replaced** by two functions over one input, because the
  explanation needs the partner and the rendezvous state too:

  ```go
  type PartnerHints struct {
      Name       string
      Published  bool // a blob from the partner was read in this process
      IPv6       bool // it publishes a usable IPv6 address (observed, or a manual literal)
      Manual     bool // it publishes a manual address
      IPv4Varies bool // it publishes two different observed IPv4 addresses: its NAT is restrictive
  }
  func NewPartnerHints(name string, observed []netip.AddrPort, manual []string) PartnerHints
  type Situation struct {
      Local          Report
      RendezvousErr  string // why the rendezvous could not be used for discovery; "" if it could
      ManualEndpoint string
      UDPPort        uint16
      Partner        PartnerHints
  }
  func NotConnected(s Situation) string // per partner, plan §7.4
  func Summary(s Situation) string      // for bwf diagnose
  ```

  `NotConnected` always starts "Could not connect to <name>." and ends
  "bwf keeps trying in the background." The first matching case decides
  the middle: the rendezvous unusable and no partner blob yet; no partner
  blob yet; our manual endpoint; the partner's manual endpoint; both have
  IPv6; both restrictive (the unsupported row of plan §7.5: "not
  supported", "carrier-grade NAT"); we are restrictive (the plan's
  example); the partner is restrictive; we have a public IPv4 address; no
  UDP answer; ordinary NAT; nothing known. Each names our network
  ("Your network: ..."), the partner's when known, and a fix, which is
  usually the plan's "forward UDP port N on your router to this box and
  enter your public address under Settings (bwf settings
  --manual-endpoint ADDRESS:N), or ask <name> to do the same."
- **No NAT class in the endpoint blob.** The partner's class is inferred
  from its candidates (`PartnerHints`), so the blob format is unchanged.
  Adding an explicit field (for example `"net":{"v4":"varies","v6":true}`,
  about 30 bytes, well within the 983-byte plaintext limit) would need a
  change in `internal/pairing` and is left for its owner to decide.

---

## 14. Test plan

Every package runs with `go test -race ./internal/<pkg>/...`. CI should also
run `-cpu=1` (`DECISIONS.md`, M0). Tests make no external network calls.
They use loopback only, and IPv6 loopback tests skip when `::1` is
unavailable.

### 14.1 `internal/pairing`

- **Known answers (§16):**
  - `DeriveInviteKeys`, `DerivePairSecret` and `DerivePairKeys` match the
    vectors;
  - `sealWithNonce` with `messageAD` and `blobAD` gives the exact bodies in
    §16, and `openEnvelope` returns the plaintexts;
  - the verification bytes match. After the word list exists, also pin the
    resulting phrase string.
- **Invite:**
  - round-trip;
  - the canonical lowercase form;
  - uppercase input, and input with embedded spaces, newlines and
    zero-width characters;
  - `bwf2:` gives `InviteVersionError`;
  - non-canonical trailing bits are rejected (for example the last
    character `5` instead of `4` for all-0xff bytes);
  - lengths 25 and 27 are rejected;
  - the characters `0`, `1` and `8`;
  - IPv6 with and without a port, an unbracketed IPv6 address rejected;
  - ports 0 and 65536 and a leading zero;
  - a trailing dot on the host;
  - `:443` omitted on output;
  - **no error string contains the secret part** (check every error case);
  - `fmt.Sprintf("%v %+v %#v %s", inv)`, slog JSON output and `json.Marshal`
    never contain the secret.
- **Redaction:** the same `%v`, slog and JSON check for every secret type
  in §0.3.
- **Message:**
  - seal/open round-trip;
  - wrong key, wrong slot (reflection), wrong mailbox, a flipped bit in each
    region (version byte, nonce, ciphertext, tag), and truncation each fail
    with the right error;
  - the format byte set to 2 gives `ErrUnsupportedFormat`;
  - size limits: the sealed body is 4096 at the edge, and 4097 is rejected;
  - display names with control characters, bidi overrides, empty, 65 code
    points;
  - unknown JSON fields are ignored;
  - a missing required field is rejected.
- **Blob:** the same as for the message. Also:
  - IP-literal rules per source;
  - 8 candidates fit and 9 are rejected;
  - the largest blob (8 bracketed full-length IPv6 candidates) stays at or
    under 1024;
  - the a-to-b key does not open a b-written blob;
  - `NextCounter` and `CheckCounter` table tests.
- **`NegotiateVersion`:** the highest common version is chosen; there is no
  overlap; inputs are empty; the error message names both lists.
- **Verification phrase:** swapping the arguments gives the same phrase;
  equal keys give an error.
- **Word list:** 256 lines, unique, 3 to 7 letters `a`-`z`, sorted, no
  prefixes, no shared first four letters, and the SHA-256 is pinned.

### 14.2 `internal/rendezvous`

Use `httptest.NewServer(srv)` with a fake clock through `Config.Now`.

- Mailbox:
  - PUT gives 201; the identical PUT gives 200; a different PUT gives 409;
  - 4096 bytes is accepted, 4097 gives 413, and an empty body gives 400;
  - an invalid ID (63 characters, uppercase, non-hex) gives 400, and slot
    `c` gives 400.
- Long poll:
  - on a mailbox that does not exist, `wait=30` returns 404 at once;
  - `wait=2` on an existing mailbox with no write returns 404 after about
    2 s;
  - a write during the wait returns 200 at once;
  - a DELETE during the wait returns 410;
  - `wait=600` is clamped;
  - `wait=-1` and `wait=x` give 400;
  - `Server.Close` wakes waiters with 503.
- DELETE gives 204 twice. After it, GET and PUT give 410, until the fake
  clock passes the expiry, when they give 404 and PUT creates.
- A DELETE of a mailbox that never existed gives 204 and creates no
  tombstone: a following PUT gives 201, and the memory total is unchanged.
- Expiry: a mailbox is gone after 24 h; an endpoint entry after 30 days; a
  re-PUT of an endpoint extends it.
- Endpoints: overwrite is allowed; 1024 bytes is accepted and 1025 is
  rejected.
- Info: the JSON shape and the actual echo ports, or the advertised
  override.
- Limits:
  - the HTTP rate limit gives 429 with `Retry-After`;
  - limits are per key, and a /64 is aggregated (use the `TrustedProxies`
    path with `X-Forwarded-For` to simulate several IPs);
  - the waiter caps give 429, per IP, per IPv6 /48 and in total;
  - the memory cap gives 503, and reads still work;
  - a full tracker map serves new keys from the overflow bucket, evicts
    refilled buckets, and gives 429 once the overflow bucket is empty; the
    same for the echo limiter with spoofed sources;
  - the per-client storage quota (IPv4 and IPv6 /48; moves with the last
    writer) and the endpoint share of the cap;
  - stored bodies have capacity equal to their length, and the measured
    heap cost per item is within its charge (skipped under `-race`);
  - `LimitListener` closes connections over the per-client and total caps,
    counts trusted proxies in the total only, and releases a slot on
    close; 429 and 503 answers carry `Connection: close`.
- Proxy: a trusted proxy's `X-Forwarded-For` is used; an untrusted one is
  ignored.
- Echo: real UDP on 127.0.0.1 and `::1`:
  - a request gets the right observed address and port for both ports;
  - the UDP rate limit drops excess requests;
  - a response is never larger than its request.
- Logging: capture the slog output and the `http.Server.ErrorLog` across
  the whole suite. Assert that it contains no 64-hex-character run and no
  `127.0.0.1:<port>` client address.
- Client:
  - every status maps to its sentinel error;
  - `RetryAfter` works;
  - an error string from a refused connection contains no ID (§0.4);
  - `ParseAddress` table;
  - the http-versus-https base URL.
- `cmd/bwf-rendezvous`: a smoke test builds it, starts it with `--http
  127.0.0.1:0` (print the bound address on stdout, or use a fixed free
  port), and calls `/v1/info`.

### 14.3 `internal/state`

- First run creates the key, the defaults and mode 0600, and the directory
  with mode 0700.
- Load(write(x)) == x for a fully populated state, including `setup` and
  pending invites. This is the test that catches secrets written as
  placeholders, because the round-trip would fail.
- `state.json` contains the base64 secrets and no `"(private key)"`
  placeholder.
- Atomic write:
  - inject a failure after the temp write (unexported hook): the old file is
    intact and the temp file is removed;
  - a leftover temp file is cleaned up at `Open`.
- `Update`:
  - an error from `fn` changes nothing in memory or on disk;
  - a `Validate` failure changes nothing;
  - concurrent `Update`s (100 goroutines, `-race`) all apply;
  - `Get` returns a deep copy (mutating it does not affect the store).
- Migrations: with an injected v1→v2 step, the backup file is written, the
  result is migrated and saved, a newer schema is refused with the exact
  message, and a missing `schema_version` is refused.
- Unknown fields are rejected.
- Permissions are repaired on Unix (skipped on Windows).
- `NextForwarderPort` and the `Validate` table.

### 14.4 `internal/control`

- Hello over an in-memory `net.Pipe` dialer or httptest: an agreed version;
  no common version gives 409 and a client `VersionError` naming both lists;
  an unknown peer gives 403; malformed JSON gives 400; a body over 4 KiB is
  rejected; status and unpair give 501 (M2; since M7 unpair is served,
  §22.7.4).
- Over a real tunnel pair (copy the M0 test helpers): hello across
  WireGuard, `Identify` gets the partner's tunnel address, and `OnHello` is
  called.
- The client ignores `HTTPS_PROXY` (set it in the test and still succeed).

### 14.5 `internal/localapi`

- `ParseQuota` and `FormatQuota` tables: `500G`, `500 GB`, `1.5T`, `2TiB`,
  `0`, `1b`, `-1`, `5X`, `1e3`, overflow, and 2^53 rejected.
- Client against an `httptest` unix-socket server: every method, and
  `APIError` decoding.

### 14.6 `internal/daemon` and `test/e2e` (the M2 acceptance test)

`test/e2e/pairing_test.go` runs everything in one test process:

1. Start `rendezvous.NewServer` (echo on `127.0.0.1:0`, rate limits
   disabled) behind `httptest.NewServer`. The address is
   `http://127.0.0.1:<port>`.
2. Start daemons A and B with `daemon.New(Config{DataDir: t.TempDir(),
   SocketPath: <short path from os.MkdirTemp("", "bwf")>/a.sock, UDPPort:
   &zero, Rendezvous: "http://127.0.0.1:<port>"})`, each `Run` in a
   goroutine.
3. With `localapi.Client`, read each `Status().Box.UDPPort` and `PUT
   /v1/settings manual_endpoint=127.0.0.1:<that port>`.
4. A: `CreateInvite(1 GB)`. Assert the invite matches
   `^bwf1:[a-z2-7]{26}@127\.0\.0\.1:\d+$`.
5. B: `Accept(invite, 2 GB)`. Assert the partner name is A's display name.
6. Poll A's `Invite(id)` until `paired` (10 s). Check:
   - the phrases are equal on both sides;
   - A's partner has offered 1 GB and received 2 GB, and B's is the
     opposite;
   - the slots are a and b.
7. Poll both partners until `connection == "connected"` and
   `first_connected_at` is set (60 s budget; expect under 15 s).
8. The rendezvous `GET mailbox/a` now gives 410 (the mailbox was deleted).
   Both endpoint slots exist.
9. A third daemon C accepting the same invite gets 422 with "already been
   used".
10. Restart A: cancel its context, then `New` and `Run` with the same data
    directory and `UDPPort` set to **the port read in step 3** (a random
    port would invalidate the manual endpoint and B's current endpoint).
    Within 60 s, A's partner is `connected` again with a handshake newer
    than the restart, and the partner list is unchanged.
11. Scan both state files: the secrets are base64, the mode is 0600, and
    the files do not contain the invite string.

Other daemon and e2e tests:

- **Version mismatch:** B with `ProtoVersions: []int{2}`. Both A's invite
  outcome and B's accept error contain "this box supports [1]" and "[2]",
  phrased from each side's point of view. Nothing is stored on either side.
- **Crash on the acceptor side** (in `internal/daemon`, using the unexported hook): B stops after step 8 of
  §12.3. Restarting B completes the PUT and pairing succeeds.
- **Expiry** (`Config.Now`): an invite created with a fake clock and moved past 24 h is
  removed, and its mailbox is deleted.
- **Cancel:** `CancelInvite`, after which accepting it gives "already been
  used or cancelled".
- **Tampered reply:** write junk to slot b directly. A's invite fails with
  "could not be decrypted".
- **Socket:** mode 0600, and a second daemon on the same data directory
  refuses to start.
- **Logs:** capture both daemons' slog output during the e2e run. Assert
  that it contains no invite string, no 64-hex-character run, and no base64
  of any secret.

As built: `test/e2e/pairing_test.go` has `TestPairing` (steps 1 to 11 plus
a second accept by B of a new invite from A giving 409 "already paired",
and the log scan),
`TestInviteExpired`, `TestVersionMismatch`, `TestCancelInvite`,
`TestTamperedReply`, `TestBadInvites` (not an invite, a newer format, a
non-canonical secret, an unreachable rendezvous; no error echoes the
secret), `TestSocket`, and `TestOneSidedEndpoint` (only the inviter, or
only the acceptor, has a manual endpoint; both still connect, because the
box with the address learns the other's from its handshake). Setting `BWF_E2E_LOGS=1` prints
the daemons' logs. `internal/daemon/daemon_test.go` has
`TestAcceptCrashRecovery` (the unexported `stopAfterAcceptPersist` hook),
`TestCandidateSet`, `TestFindPartner`, `TestSettings`,
`TestPartnerActionsNotImplemented` and `TestSocketPathTooLong`.

Added after the M1/M2 review, in `test/e2e/protocol_test.go`, each checked
by hand against a mutant of the code it guards: `TestScriptedAcceptor` (a
scripted acceptor built only from `internal/pairing` and the rendezvous
client: the daemon's pair secret equals the contract derivation, a WireGuard
handshake succeeds with the contract `wg_psk`, the daemon's blobs open with
the a-to-b key, a replayed older blob is rejected and logged once, and the
stored counters keep rising after the clock steps back),
`TestInviterWrongKind`, `TestLateReply` (expiry is strict),
`TestAcceptorConflict` (409 and 410 on the slot b PUT remove the pairing),
`TestCrossedInvites` (§12.7), `TestCancelAfterReply` (§12.2),
`TestUnconfirmedAcceptorRemoved` (§12.3), `TestExpiryDoesNotWaitForRendezvous`
and `TestSecondDaemonSameDataDir` (another `--socket`, same data
directory). `TestPairing`'s log scan now also looks for the base64 and hex
of the pair secret, `wg_psk`, both endpoint keys, the pairing key and the
inviter's secret share. `cmd/bwfd`
tests flag/env precedence; `cmd/bwf` tests the commands against a fake
daemon on a unix socket.

### 14.7 `internal/tunnel` and `internal/discovery` (M3 hooks)

- Tunnel: see §13.2.
- Discovery:
  - `Probe` against a real `rendezvous` echo through a real tunnel bind
    returns the right address over IPv4 and IPv6;
  - the right nonce from the wrong source is ignored;
  - the wrong nonce is ignored;
  - a dropped first request is retransmitted (use an echo server wrapped to
    drop the first datagram);
  - 64 outstanding probes are accepted and the 65th is refused;
  - `Close` fails waiters;
  - `Classify` gives `stable` on loopback.
- `MappingVaries` is covered by the netsim and vmlab suites (M3), not unit
  tests.

  As built, the unit tests also cover it with a stand-in bind that
  answers in-process (`TestClassifyMapping`: stable, varies, one answer,
  no answer, direct, IPv6 first), plus spoofed sources (another port of
  the same host, another host, a mapped form of the right server, which
  is accepted), the other-family answer, requests arriving at the
  handler, `Usable`, `ResolveEchoServers`, the message table
  (`TestNotConnected`, `TestSummary`, `TestNewPartnerHints`). Package
  daemon tests the fetch backoff schedule, the timings, the event ring,
  keeping addresses after a silent round, the published candidate order,
  a pairing that connects through observed addresses alone, and the
  not-connected explanation in status and diagnose.

  Added after the M3 review (`internal/daemon/reconnect_test.go`), each
  checked to fail against a mutant of the code it guards:
  `TestHandshakeClock` (clock steps both ways), `TestRendezvousBackoff`,
  `TestCandidateSet` / `TestCandidateSetRefusesLocalTargets` (order and
  receiver filter), `TestKeepaliveOnAfterConnect` (the peer's keepalive
  is 25 s on both boxes; mutant: keepalive never on),
  `TestReconnectFetchesWhileDown` (a short test-only up window; the
  partner is replaced by a listener at a new address published in its
  slot, so only the survivor's own down-fetch can find it; mutant: no
  fetch while down), `TestDiscoveryFollowsRendezvousSetting`,
  `TestRestartKeepsObservedAddresses` (discovery pointed at a rendezvous
  without echo), `TestRestartPublishesOnce` and
  `TestBlobRejectionLoggedOnce`. The netsim "port forward" row forwards
  public port 51820 to the box's 41820, so only the manual endpoint
  reaches the box, and asserts that the partner is connected to exactly
  that address (mutant: manual endpoint never published, now fails); the
  address-change cases assert the exact new address.

---

## 15. Departures from and additions to the plan

These should go into `DECISIONS.md`.

1. **Message order.** The acceptor reads slot a before writing slot b, and
   only the inviter deletes the mailbox. Plan §6.2 says "each side deletes".
   An acceptor cannot know when the inviter has read slot b, so its DELETE
   could destroy the reply. The mailbox expires within 24 h anyway (§12.1).
2. **Mailbox tombstones and idempotent PUT.** These are added to plan
   §5.2: a deleted mailbox answers 410 until it expires, and an identical
   re-PUT answers 200. They give a clear "invite already used" error,
   single use enforced at the server, and safe retries after a crash.
3. **Verification phrase of six words, not four.** The reason is in §2.2.
4. **HKDF salt is empty, and every output has its own info string.**
   Exact strings are in §2.1. `pair_secret` uses the plan's
   `info="bwf-pair-v1"`, but its input is an X25519 exchange of ephemeral
   key shares, not the plan's two random shares (item 22).
5. **The local pairing ID is not `pair_id`.** The repository directory and
   every local reference use a random local ID, so that a replace (which
   changes `pair_id`) keeps the repository, and so that the bearer token
   `pair_id` never appears in paths or logs.
6. **The pairing message and endpoint blob carry a leading format byte**,
   which the associated data also binds. **The AD has a fixed binary
   layout** (§4.1, §5.2).
7. **Endpoint blob counter = max(last + 1, Unix ms)**, persisted before
   publishing, with a cap of 8 candidates. Manual candidates may be DNS
   names, resolved by the receiver.
8. **`proto_versions` means the pair protocol version** (key schedule and
   blob format). The control API negotiates separately in `hello` with
   `control_versions`.
9. **`http://` rendezvous only when configured locally with the same
   host:port** (§3.3). The invite format is unchanged.
10. **Quota units are SI** (500G = 500 × 10^9 bytes). `KiB`-style units
    are binary.
11. **Rendezvous rate limiting** uses a stdlib token bucket per IPv4
    address or IPv6 /64, fails open into one bounded overflow bucket when
    the tracker is full (§6.7), and trusts `X-Forwarded-For` only from
    configured proxies. The memory cap counts parked long polls.
12. **Candidate sets ride on wireguard-go roaming** (§13.1). There is no
    rotation fallback, because it is not needed.
13. **`bwf accept` reads the invite from stdin** when it is omitted or `-`,
    to keep it out of `ps`.
14. **Rendezvous API additions:** `/v1/info` also reports limits, and
    `410 gone` and `unknown_api` are added as error codes.
15. **`internal/localapi`** is a new package (request and response types,
    the CLI client, quota parsing). The plan's layout has no home for
    these. **`internal/discovery`** is new for the prober and the
    classifier, which the plan puts under "tunnel". **`internal/version`**
    holds the version string.

Added while building M1 and M2:

16. **Automatic certificates** pulled in `golang.org/x/text` (transitive
    dependency of `x/net/idna`), added after M1 (§7.4).
17. **The rendezvous client never follows redirects**, and the server's
    error `message` never reaches client errors (§7.2).
18. **Logging redaction on the server:** the HTTP `ErrorLog` keeps only a
    fixed category, and panic logs carry frame locations only (§6.8).
19. **Peers stay silent until an address is known**, and on the first
    install the box with the larger public key yields for 1 s, to avoid
    wireguard-go's 5 s crossed-handshake stall (§12.5).
20. **"Connected" means handshake and hello** (§11.3), not handshake
    alone.
21. **Invite parsing errors never name the host** (§3.2), and
    IPv4-mapped candidates are rejected rather than unmapped (§5.1).

Added after the M1/M2 review:

22. **The pair secret comes from an X25519 exchange** (§2.1). Plan §6.1
    has each side send a random `secret_share` and derives the pair secret
    from the two. Both shares travel in messages sealed with a key derived
    from the invite, so anyone who merely *read* the invite string could
    compute the pair secret, forge endpoint blobs, and stay invisible. The
    message now carries `key_share` (an ephemeral X25519 public key) in
    place of `secret_share`. This redefines pair protocol version 1 in
    place; nothing had been released.
23. **Rendezvous resource limits** (§6.2, §6.5, §7.4): long polls only on
    existing mailboxes; a per-/48 waiter cap; a per-client storage quota
    (IPv4 address or IPv6 /48); endpoint entries limited to 3/4 of the
    memory cap; charges raised to measured heap costs and bodies stored at
    exact size; connection limits per client and in total; `IdleTimeout`
    30 s; `Connection: close` on 429 and 503.
24. **Crossed invites** are settled by a fixed rule (§12.7).
25. **Cancel reads the reply first** and completes a pairing whose reply
    is already posted (§12.2); acceptor pairings that the inviter never
    confirms are removed after 48 h (§12.3).
26. **One bwfd per data directory** is enforced with a lock file
    (`bwfd.lock`: `flock` on Unix, an unshared handle on Windows), not only
    by the socket check (§11.2).

Added in M3:

27. **Observed addresses only, never LAN addresses**, and private or
    unique-local observed addresses are kept (§13.3).
28. **The crossed-handshake yield applies to every install** (§12.5), and
    the fast test schedule keeps the 2 s check fetch for it.
29. **No NAT class in the blob**; the partner's class is inferred from its
    published addresses (§13.4).
30. **Probing schedule** combines plan §7.3 (25 s while down) and §11.2
    (30 min otherwise) in one loop per daemon, and a silent round keeps
    the published addresses (§11.2 item 8).
31. **A connection-event list** (`GET /v1/events`, 200 in memory) and
    per-partner explanations in `bwf status` and `bwf diagnose` (§11.3).
32. **`BWF_TEST_FAST_TIMERS=1`** for test daemons (§11.1, §12.5).

Added after the M3 review:

33. **Tunnel up/down on the monotonic clock** (§12.5): the reported
    handshake time is a change key only, so clock steps cannot make a
    working tunnel look down or a dead one look up.
34. **Discovery follows the rendezvous setting live** (§11.2 item 8).
35. **IPv6 before an IPv4 confirmed endpoint** in the install order
    (§13.3), a change to this contract's earlier "confirmed first", to
    keep plan §7.3 "prefer IPv6" after an IPv4 session.
36. **Receiver-side filtering and caps** on a partner's addresses
    (§13.3): no loopback, link-local, broadcast or reserved targets, at
    most 2 addresses per family per manual name, at most 8 installed.
37. **Restarts keep the published observed addresses** until an echo
    answers, by reading back the pairing's own previous blob; republish
    requests that change nothing are skipped (§12.5).
38. **Retry-After and jitter** for per-pairing rendezvous traffic;
    rejected partner blobs are reported once per run (§12.5).

---

## 16. Test vectors

These were generated with Go 1.27.4 `crypto/hkdf`, `crypto/ecdh` and
`golang.org/x/crypto/chacha20poly1305` v0.59.0, and the pair-key and blob
values were recomputed by a separate program that does not use
`internal/pairing`. Every value is hex unless
noted. The inputs are counting sequences that start at the given byte.

```
invite_secret        000102030405060708090a0b0c0d0e0f
invite string        bwf1:aaaqeayeaudaocajbifqydiob4@backupwithfriends.com
mailbox_id           2d2f6c3b75a5398ea13d4bb63d3db7c0baa17fa012f834eb4f75f990f9699cbe
pairing_key          ee8978c1dd505f137012de0805381362ee96375fd912f160a92ce6c522c00115

secret_share_a       77076d0a7318a57d3c16c17251b26645df4c2f87ebc0992ab177fba51db92c2a   (RFC 7748 §6.1, Alice)
secret_share_b       5dab087e624a8a4b79e17f8b83800ee66f3bb1292618b6fd1c2f8b27ff88e0eb   (RFC 7748 §6.1, Bob)
key_share_a          8520f0098930a754748b7ddcb43ef75a0dbf3a0d26381af4eba4a98eaa9b4e6a
key_share_b          de9edb7d7b7dc1b4d35b61c2ece435373f8343c85b78674dadfc7e146f882b4f
X25519 output        4a5d9d5ba4ce2de1728e3bf480350f25e07e21c947d19e3376f09b3c1e161742   (= RFC 7748's shared secret)
pair_secret          cf7c438c4da5bff0dad39f649dc0c5008592ae7f58e16319280b6c0454874bc5
                     = HKDF(X25519 output || key_share_a || key_share_b, "bwf-pair-v1")
pair_id              d316dca045ecc880d756db71db9282e5dacd5f164c027d15cb1c671f69507204
endpoint_key_a_to_b  748f5d82681d3efcd6a67c01909d75f84bc75ad4903a9ae212dfd0fae1289fb2
endpoint_key_b_to_a  6cd2bba64a1519f91186a4eebeb6c2309ad777885930ce6b5391818dc3e7d416
wg_psk               b514ac4df9dd4348f5bae0de4f80b20e0099a21758a9d64eb5759cfdbe8a6889

verification: pk1 =  a0a1a2a3a4a5a6a7a8a9aaabacadaeafb0b1b2b3b4b5b6b7b8b9babbbcbdbebf
              pk2 =  808182838485868788898a8b8c8d8e8f909192939495969798999a9b9c9d9e9f
              (lo = pk2, hi = pk1)
verify bytes         e896eee43df4   -> word indices 232 150 238 228 61 244

pairing message: key = pairing_key, mailbox = mailbox_id above, slot 'a',
  nonce = 606162636465666768696a6b6c6d6e6f7071727374757677,
  plaintext = {"kind":"pair"}  (ASCII, 15 bytes; a KAT for the envelope only,
              not a valid message)
ad                   6277662d70616972696e672d6d73670001612d2f6c3b75a5398ea13d4bb63d3db7c0baa17fa012f834eb4f75f990f9699cbe
body                 01606162636465666768696a6b6c6d6e6f707172737475767785003d394c51ea76fc8e9665dcf8d2a19289e446b9163ce0abd248a6c44319

endpoint blob: key = endpoint_key_a_to_b, pair_id above, writer 'a',
  nonce = 909192939495969798999a9b9c9d9e9fa0a1a2a3a4a5a6a7,
  plaintext = {"candidates":[{"addr":"198.51.100.7:41820","source":"observed"}],"timestamp":1764790000,"counter":1764790000123}
ad                   6277662d656e64706f696e742d626c6f62000161d316dca045ecc880d756db71db9282e5dacd5f164c027d15cb1c671f69507204
body                 01909192939495969798999a9b9c9d9e9fa0a1a2a3a4a5a6a714f6c1fc720d15a0962ea1272c994ac90ac53e10cecc712058393fd8856573133b2284676ef9af41961f50f8afdbc0fa53d3154a0643725dfba6b06d168c21bbb089a5f6f94df5a91fbcd04d11b0b63e591bb016b543aca6ad504df82afa5ad36df1bb7cbf8206933ecc5710d9e578ec0571c467d34071c5d2a1a0947c9a23d188

base32 edge: 16 bytes of 0xff encode to 77777777777777777777777774
             ("...75" must be rejected as non-canonical)
```

---

## 17. M4: storage and local forwarder

Plan §8.1, §8.3, §9.3, §15 items 4 to 6, §17 M4. Owner: the M4 core
builder (`internal/storage`, `internal/forwarder`, `internal/daemon`,
`internal/localapi`, `cmd/bwf`, `cmd/bwfd`). End-to-end tests for this
section live in `test/e2e/storage_*` (another engineer).

### 17.1 Dependency

`github.com/restic/rest-server` v0.15.0 (BSD-2-Clause, pre-approved in
`DECISIONS.md`). Only its `repo` package is imported (which itself
imports `quota` for its `Options` type), never the root package (that
would compile in prometheus, cobra, gorilla and others). bwf does not use
rest-server's quota manager; see Accounting below. Import rules (§0.2): `internal/storage` and `internal/forwarder`
import no other bwf package; `internal/daemon` imports both.

### 17.2 Storage service (`internal/storage`)

One service per box, served by the daemon inside the netstack on
`[own tunnel address]:8000` (`storage.Port`), one `http.Server` with
`ReadHeaderTimeout` 10 s, `IdleTimeout` 2 min, `MaxHeaderBytes` 64 KiB
and **no** `ReadTimeout`/`WriteTimeout` (a pack upload over a home link can
take minutes). Instead, an upload body that delivers no byte for 2 min
(`bodyStallTimeout`) fails: the connection's read deadline is pushed
forward on every read that returns data, so a slow upload continues and a
stalled one (a partner that vanished without FIN or RST) frees its
connection slot, temporary file and quota reservation. net/http clears
the deadline when the body has been read to its end. A download to a
partner that vanished ends when gVisor's TCP gives up retransmitting (15
retries). Nothing else listens in the netstack except control (8001),
so every other port answers with a TCP reset.

```go
package storage

const Port = 8000
const MaxConfigSize = 64 << 10 // largest accepted POST /config body
const MaxConnsPerRepo = 32     // open connections per partner
const AllocUnit = 4096         // every stored file is charged in whole units

var ErrBusy error // Rescan: the repository changed during every walk

func Charge(size int64) int64    // size rounded up to whole AllocUnits, at least one
func MaxFiles(quota uint64) int64 // max(100 000, quota / 64 KiB)

type Policy struct {
    AppendOnly bool   // deletes refused (except locks/, which restic needs)
    QuotaBytes uint64 // the space this box offered the partner (state quota_offered_bytes)
}

func New(dir string, logger *slog.Logger) (*Service, error) // dir = <data>/repos, created 0700
func (s *Service) Add(ctx context.Context, id string, partner netip.Addr, p Policy) (*Repo, error) // one walk, cancellable
func (s *Service) Remove(id string)          // stop routing, close the partner's connections; files stay
func (s *Service) RemoveDirIfEmpty(id string) error
func (s *Service) Repo(id string) *Repo      // nil if not registered
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request)
func (s *Service) Serve(ln net.Listener) error // accept loop with the source check below
func (s *Service) Close() error
func (s *Service) RescanAll() (failed []string) // IDs not measured (busy or error)

func (r *Repo) ID() string
func (r *Repo) Dir() string                  // <dir>/<id>
func (r *Repo) Policy() Policy
func (r *Repo) SetAppendOnly(on bool)        // atomic handler swap, no restart (M7 prune window)
func (r *Repo) UsedBytes() uint64            // charge of the stored files (Charge), uploads in progress excluded
func (r *Repo) Rescan() error                 // exact, or ErrBusy
```

**Routing.** The caller is identified only by the TCP source address
(IPv4-mapped forms unmapped), which WireGuard's AllowedIPs (/128) ties to
the partner's key. `id` must be a state pairing ID (32 lowercase hex);
the directory is always `<dir>/<id>/`, created 0700 by `Add`. The URL path
never chooses a directory, so a partner cannot reach another partner's
repository. `Add` refuses an ID or a source address that is already
registered.

1. `Serve`: a connection from an address with no repository is closed at
   once, before anything is read and without touching the disk. A
   connection over `MaxConnsPerRepo` for its partner is closed the same
   way.
2. `ServeHTTP` (defence in depth, and for a pairing removed while its
   connection is open): unknown source → `403`, `text/plain`, body `this
   address is not a partner of this box`.
3. Known source: the request goes to that repository's wrapper
   (`Repo.ServeHTTP`) and from there to its rest-server handler
   (`repo.New(<dir>/<id>, repo.Options{AppendOnly, BlobMetricFunc,
   FsyncWarning})`), mounted at `/`. The restic URL is therefore
   `rest:http://host:port/`. The wrapper reserves quota for every object
   upload, and handles `POST /config` and `DELETE /config` itself (below).

`Remove` also closes every open connection of that partner. Files are
kept; deleting a repository belongs to the M7 grace period.
`RemoveDirIfEmpty` deletes the directory only if it holds nothing (used for
pairings that are dropped before they ever connected: crossed invites,
unconfirmed acceptor pairings, a lost accept race).

**Policy.**

| Request | Answer |
|---|---|
| `DELETE` of `data/`, `index/`, `keys/`, `snapshots/` objects or `config` while append-only | `403 Forbidden` (rest-server). `DELETE` of `locks/` objects is always allowed |
| `POST` of an object without `Content-Length` | `411 Length Required` |
| `POST` of an object whose charge (`Charge(Content-Length)`) does not fit in the quota left after stored files and the reservations of uploads in progress, or beyond the file allowance `MaxFiles(quota)` | `507 Insufficient Storage`, before anything is written. An upload that is accepted holds its reservation until it ends, so it cannot run out of quota half-way, also when several run at once: a client sees only `200` or `507`, never a `500` from a quota overrun |
| `POST /config` without `Content-Length`, or larger than `MaxConfigSize` | `411`, `413`; it counts against the quota like any file (`507` if it does not fit) |
| `POST /config` when a config exists | `403` (never replaced, as in rest-server) |
| `POST /config` whose body ends early | `400`; nothing is written (the body is read into memory first, then written to `config.rest-server-temp<n>`, synced and renamed) |
| `DELETE /config` while not append-only | `200`; the config stops counting only if this request removed it (concurrent deletes are serialised; deleting a missing config is `200`, as in rest-server) |
| anything with quota 0 | nothing can be stored: every object `POST` answers `507` |

What restic 0.18.0 prints (measured):

- over quota: `Save(<data/46e4d6da5c>) returned error, retrying after
  721.247226ms: unexpected HTTP response (507): 507 Insufficient
  Storage`. restic retries with growing backoff (more than 2 minutes
  measured, about 15 minutes in total); tests must run it with a timeout
  and look for the message.
- append-only: `restic forget` prints `Remove(<snapshot/44822be74c>)
  failed: unexpected HTTP response (403): 403 Forbidden` and **exits 0**.
  Tests must check that the snapshot is still listed, not the exit code.

`Add` deletes leftover temporary upload files (`*.rest-server-temp*`,
from uploads cut off when bwfd stopped) in the same walk that measures the
repository, before it is served; otherwise they would take space for ever
and an append-only partner could not delete them.

`SetAppendOnly` builds a new rest-server handler with the same metric
callback and swaps it in atomically: requests already running finish under
the old policy, every later request (also on an open keep-alive
connection) gets the new one. It is in memory only in M4; append-only is
the default after every start. M7 adds the prune window on top of it.

**Accounting (plan §9.3).** bwf keeps its own count per repository
(`internal/storage/ledger.go`), not rest-server's quota manager: that
manager counts apparent sizes (a 3-byte file costs 3 bytes), cannot
reserve an upload's size before it starts, and cannot be set to a
measured value. The ledger holds:

- the **charge of the stored files**: each regular file costs
  `Charge(size)`, its size rounded up to whole 4 KiB units and at least
  one unit, because that is what a block-based file system spends on it;
  this is `UsedBytes`, shown as `storage_used_bytes`;
- the **number of stored files**, against `MaxFiles(quota)` =
  max(100 000, quota / 64 KiB), which bounds the inodes a partner can use
  (ext4 makes one per 16 KiB of disk by default);
- the **reservations** of uploads in progress (charge and one file each).

An object upload reserves `Charge(Content-Length)` before rest-server
sees it and releases it when the request ends. A completed upload is
counted when rest-server reports it through `BlobMetricFunc`, which it
calls only after the object has its final name; a delete is subtracted
when rest-server reports it, which it does only when its own `os.Remove`
succeeded, with the size the file had. The config is counted by the
wrapper in the same way. Directories are not counted (a repository has a
fixed set of 261, whatever the partner does), nor are temporary files of
uploads in progress (their reservations stand for them).

A walk measures the repository when it is added (at every daemon start,
together with the removal of stale temporary files) and on `Rescan`; the
daemon calls `RescanAll` every 24 h. Rescan does not stop uploads: it
reads the ledger's generation (bumped by every commit and removal),
walks, and replaces the count with the walk's result only if the
generation is unchanged; otherwise it walks again, up to 3 times, then
returns `ErrBusy` and leaves the count alone. The daemon retries a busy
repository every 10 minutes until the next daily round. So the count is
exact after every successful rescan, and between rescans it can drift
only through rare error paths (a rename that succeeded followed by a
failing directory sync, two concurrent uploads of the same object) or
files changed by hand.

**Logging.** rest-server logs through the standard `log` package
(repository creation, internal errors), with file paths that contain the
local pairing ID and object IDs, neither of which is a secret (§0.5).
`bwfd` routes the standard logger into its slog handler
(`slog.SetDefault`).

### 17.3 Local forwarder (`internal/forwarder`)

```go
package forwarder

const DialTimeout = 10 * time.Second

type Config struct {
    Listen netip.AddrPort                             // bind address and the pairing's forwarder_port
    Dial   func(ctx context.Context) (net.Conn, error) // [partner tunnel address]:8000 through the netstack
    Ready  func() bool                                 // the tunnel to the partner is up
    DialTimeout time.Duration                          // 0 means DialTimeout
    Logger *slog.Logger
}
func Listen(cfg Config) (*Forwarder, error)
func (f *Forwarder) Addr() netip.AddrPort
func (f *Forwarder) Close() error // stops listening, closes every spliced connection, waits
```

Each accepted local connection is dialled through the netstack and spliced
in both directions (half-close passed on). An error in one direction does
not cut the other off at once: the other direction gets up to 2 s to pass
on what has already arrived (the receiving side is then half-closed), and
both connections are closed after that. This is what lets a 507 that the
storage service sends before reading an oversized upload, and then resets
the connection, reach restic (round-1 integration finding; regression test
`TestStorageEarlyAnswerReachesClient`). The storage service's tracked
connections pass `CloseWrite` through, so net/http's half-close-and-pause
before such a reset works inside the netstack too. When a connection
cannot be dialled at all, the
forwarder answers the local client itself with a complete HTTP response,
so that restic prints a clear reason and gives up the attempt at once:

| Case | Status line |
|---|---|
| `Ready()` is false (no handshake within the 180 s window) | `HTTP/1.1 503 bwf tunnel to partner is down` (no dial is attempted) |
| the dial fails or takes longer than `DialTimeout` | `HTTP/1.1 503 bwf cannot reach the partner's storage` |

The forwarder waits (up to 2 s) for the request header before it answers,
because an HTTP client discards an answer that arrives before its
request. The body is one plain-text sentence, `Connection: close`. restic prints,
for example, `Stat(<config/>) returned error, retrying after 1.25s:
unexpected HTTP response (503): 503 bwf tunnel to partner is down`, and
keeps retrying with backoff (measured). A connection already spliced when
the tunnel goes down is not cut by the forwarder; restic's own stuck-request
timeout handles it.

**Daemon wiring.** Every pairing manager runs its forwarder, and its
repository on this box (`storageLoop`), for as long as the manager runs
(`startManager`/`stopManager`, so also on removal and on a crossed-invite
replacement). `storageLoop` calls `Service.Add` in the manager's own
goroutine, so a slow first walk of one repository holds up neither the
other pairings nor shutdown; it removes the repository when the manager
stops, before `stopManager` returns. If `Add` fails (disk full, directory
not readable), the error is shown as `Partner.StorageError`, logged at
Warn and recorded as an event of kind `storage` once, and `Add` is retried
after 30 s, doubling to at most 10 min; meanwhile the partner's
connections to port 8000 are closed unanswered. For the forwarder:

- address: `settings.forwarder_bind` and the pairing's `forwarder_port`;
- `Ready`: the manager's tunnel judgement (`tunnelUp`, §12.5);
- a listen failure (port taken by another program) is not fatal: it is
  logged at Warn once, recorded as an event of kind `forwarder`, shown as
  `Partner.ForwarderError`, and retried every 30 s;
- `PUT /v1/settings` with a changed `forwarder_bind` re-binds every
  forwarder at once (no restart).

Tests that run several boxes on one host give each box its own loopback
bind (`127.0.0.<n>`, `bwf settings --forwarder-bind`), because every
state file allocates ports from 8431.

### 17.4 State

No schema change: schema v1 already has `settings.forwarder_bind` and
`pairings[].forwarder_port` (§9.2: allocated when the pairing is stored,
the smallest free port ≥ 8431, never changed). `quota_offered_bytes` is
the storage quota. The append-only toggle and the used bytes are not
stored. M7's prune window and grace fields will be schema v4 (M5 took v2, §18.7; M5b takes v3, §19.3). (Superseded by §20.12: M6 takes v4, M7 uses v5; and by §21.9: M5b slice 3 takes v5, **M7 uses v6**. The prune window is replaced by the delete hold, §21.)

### 17.5 Local API and CLI

`Partner` (§11.3) gains, and changes the meaning of:

```go
Forwarder         string `json:"forwarder"`           // "127.0.0.1:8431": bind setting and forwarder_port
RepoURL           string `json:"repo_url"`            // "rest:http://127.0.0.1:8431/"; see below
ForwarderError    string `json:"forwarder_error,omitempty"` // the forwarder could not listen
StorageUsedBytes  uint64 `json:"storage_used_bytes"`  // what the partner's files count against its quota (4 KiB units)
StorageAppendOnly bool   `json:"storage_append_only"` // this box's policy for the partner's repository
StorageError      string `json:"storage_error,omitempty"` // the partner's repository cannot be served (retried)
```

`repo_url` is `rest:http://<bind>:<port>/` with IPv6 in brackets. When the
bind is the unspecified address (`0.0.0.0` or `::`), the URL uses
`127.0.0.1` or `[::1]` (a wildcard is not an address a client can use;
other machines on the LAN use the box's LAN address).

**How a test or user gets the forwarder URL for a partner:**
`GET /v1/partners/{ref}` or `GET /v1/status` → `repo_url`
(`localapi.Client.Partner`, `Client.Status`), `bwf status --json`
(`partners[].repo_url`), or `bwf partner REF`, which prints the URL and the
`restic -r <url> init` / `backup` commands.

CLI: `bwf status` shows a `REPOSITORY` column (the `repo_url`) and a
`STORED HERE` column (`storage_used_bytes` of `quota_offered_bytes`), then
`<name>: forwarder: <forwarder_error>` for a forwarder that cannot listen,
and `<name>: storage here: <storage_error>` for a repository that cannot be
served. `bwf partner REF` adds `stored here`, `append-only` and `forwarder`
lines, and `storage problem` and `forwarder problem` lines when set.
`bwf settings --forwarder-bind IP` with an address that is not loopback
prints a warning that anyone on the LAN who can reach that address can
write encrypted data into the partners' quotas (the web UI warning is M6).

No new `bwfd` flags or environment variables.

### 17.6 Tests

Tests find restic through `BWF_RESTIC` (a path), then `PATH`, and skip
with a message saying how to get it when it is missing. On the dev host it
is at `.cache/restic/restic` (official 0.18.0 `linux_amd64` release,
checked against the release `SHA256SUMS`; `.cache/` is git-ignored). The
VM lab boxes have restic 0.18.0 installed.

Unit tests (`internal/storage`, `internal/forwarder`, `internal/daemon`,
`internal/state`): per-source routing; unknown source refused at accept
and with 403; two partners cannot see each other's repositories; delete
rejected while append-only and allowed after `SetAppendOnly(false)`;
locks deletable while append-only; write over quota rejected with 507;
missing `Content-Length` rejected; accounting after writes, failed writes
and deletes, and rescan drift correction; tiny files charged a whole unit
and the file allowance; concurrent config deletes counted once;
concurrent uploads near the quota get only 200 or 507; an interrupted
config upload leaves nothing; rescans racing uploads and deletes stay
exact (and a raced walk is discarded); a stalled upload frees its slot and
reservation, and a keep-alive connection works after an upload; a
repository that cannot be added is reported and retried; forwarder
splice, 503 when not ready and when the dial fails, close; forwarder port
stability across a restart and an M3-era v1 state file loading unchanged.

`internal/tunnel` proves at the receivers, with UDP, the two network
properties the source-address routing relies on:
`TestNoForwardingBetweenPeers` (a box's netstack does not relay between
partners, even for a partner whose WireGuard routes `::/0` to it and a
destination that would accept the relayed packets) and
`TestSourceAddressBoundToPeer` (a packet claiming another partner's
address over a peer's session never reaches the netstack).

End-to-end (`test/e2e/storage_*`): restic round trip both ways at once;
append-only and quota with restic and raw requests, also after a restart of
the storing box; forwarder URL stability across a restart with two
partners and fail-fast with the partner down; isolation: hand-made paths
and SHA-256-named writes aimed at other partners' repositories (each with
a control write that succeeds in the caller's own), closed ports, and the
same forwarding and spoofing probes from a hostile partner built from
wireguard-go, as an end-to-end confirmation (a TCP probe cannot fail on
its own there; the tunnel tests above are the proof).

---

## 18. M5: control status, liveness, health and alerts

Plan §8.2, §10, §12.2, §13 (versioning), §16 (version-mismatch test),
§17 M5, and the in-tunnel liveness ping approved after M3 (`DECISIONS.md`,
"Owner approvals after M3"). Owner: the M5 core builder
(`internal/control`, `internal/daemon`, `internal/state`,
`internal/localapi`, `internal/alert` (new), `cmd/bwf`, `cmd/bwfd`, small
read-only helpers in `internal/storage`). End-to-end tests:
`test/e2e/health_*`, `test/e2e/alert_*` (another engineer).

**Shape for later work.** The owner plans several repositories per
partner (per-laptop repositories, a "critical" set mirrored to several
friends). M5 does not build that, but every storage report is a **list of
repositories** in both directions, each with a stable `id`. Today the list
has exactly one entry, `id` `"default"`, served at the forwarder's `/`.
Alert state is keyed by condition **and** repository id, so more
repositories extend these types instead of changing them.

### 18.1 Control API: `GET /v1/status` (control version 1)

*(§23.5: "at most 16 entries" holds for a caller that does not send `max_repositories`; a caller that sends `max_repositories=1025` gets up to 1025, and `max_sets` is the storer's limit L for that caller)*

Served on `[own tunnel address]:8001` like hello (§10). The caller is
identified by its tunnel source address only (`Identify`), and it learns
only about its own repositories on this box. `/v1/status` was reserved in
v1 (501 until now), so no version bump is needed. The client calls
`/v{agreed}/status` with the version agreed by hello (1).

`200 OK`, `Content-Type: application/json`, at most 64 KiB:

```json
{
  "repositories": [
    {
      "id": "default",
      "used_bytes": 123904,
      "quota_bytes": 500000000000,
      "files": 57,
      "max_files": 7629394,
      "repo_initialized": true,
      "last_snapshot_at": "2026-12-04T10:00:00Z",
      "append_only": true,
      "prune_window_until": null,
      "grace_until": null
    }
  ]
}
```

- `used_bytes`, `files`, `max_files`: the M4 ledger (§17.2: 4 KiB
  allocation units, `MaxFiles(quota)`). `quota_bytes`: this box's
  `quota_offered_bytes` for the caller.
- `repo_initialized`: the repository's `config` file exists (plan §8.2).
- `last_snapshot_at`: the modification time of the newest regular file in
  `snapshots/` (plan §8.2; no restic parsing), `null` when there is none.
  Cached by the storage service and re-read only when the `snapshots/`
  directory's own mtime changes (or after 1 min).
- `append_only`: the current policy. `prune_window_until` and
  `grace_until`: `null` (M7: `grace_until` is set on an ended pairing,
  §22.7.4).
- Readers ignore unknown fields (a newer partner may add some).
- The client refuses (`ResponseError`, which still counts as an answer)
  a response with more than `control.MaxRepositories` (16) entries, an
  `id` outside `[a-z0-9_-]{1,64}`, or the same `id` twice. Duplicates
  would make an alert start and clear on every evaluation; the limit
  bounds what a partner can make this box show. (The alerts use only the
  repositories this box knows, §18.5.)

Errors (JSON `{"error","message"}` as in §10.1): `403 unknown_peer`,
`405 method_not_allowed`, `503 unavailable` when the caller's repository is
not being served yet (the walk at start is running, or `Add` failed and is
being retried, §17.3). `POST /v1/unpair` was `501` until M7 (§22.7.4).

```go
package control

type RepoStatus struct {
    ID               string     `json:"id"`
    UsedBytes        uint64     `json:"used_bytes"`
    QuotaBytes       uint64     `json:"quota_bytes"`
    Files            int64      `json:"files"`
    MaxFiles         int64      `json:"max_files"`
    Initialized      bool       `json:"repo_initialized"`
    LastSnapshotAt   *time.Time `json:"last_snapshot_at"`
    AppendOnly       bool       `json:"append_only"`
    PruneWindowUntil *time.Time `json:"prune_window_until"`
    GraceUntil       *time.Time `json:"grace_until"`
}
type StatusResponse struct {
    Repositories []RepoStatus `json:"repositories"`
}

// ServerConfig gains (control imports no storage package, §0.2):
//   Status func(pairingID string) (StatusResponse, error)
// A nil Status, or an error from it, answers 503 unavailable.

func (c *Client) Status(ctx context.Context, partner netip.Addr, version int) (StatusResponse, error)

// ResponseError: the partner's control server answered, but not with
// success (any status other than 200, or a malformed 200). Its Error()
// keeps the M2 form "control hello to ADDR: HTTP 404 (unknown_api)".
type ResponseError struct {
    Op      string     // "hello" or "status"
    Partner netip.Addr
    Status  int
    Code    string     // the error code if it looks like one of ours, else ""
}

// Answered reports whether err (from Hello or Status) means the partner
// answered at all: nil, *VersionError or *ResponseError. Transport errors
// and timeouts are not answers. The liveness ping uses it.
func Answered(err error) bool
```

A partner running M4 answers `501`; bwf shows "<name>'s bwf does not
report storage status yet (it runs an older version)" in `my_data.error`.

### 18.2 Liveness ping (approved departure from plan §7.3)

While a partner is **connected** (handshake within 180 s and a hello
since the tunnel came up), the manager's `livenessLoop` calls the
partner's `POST /v1/hello` every `Timing.LivenessInterval` (25 s, ±10 %
jitter, so many partners spread out) with a `Timing.LivenessTimeout`
(10 s) per call. Hello is the ping because every bwf version serves it.

- **Any HTTP answer is a reply** (`control.Answered`), including 409, 4xx
  and 5xx: it proves the tunnel carries traffic both ways. A transport
  error or the timeout is a **miss**.
- A reply resets the miss count and sets `last_liveness_reply_at`
  (in memory; see §18.5 for what is persisted).
- Pings start one interval apart, **start to start**: a ping that times
  out does not push the next one back.
- `Timing.LivenessMisses` (3) misses **in a row** declare the tunnel
  down: one slow or lost answer never does (no flapping). With the
  defaults that is 2 × 25 s + 10 s = 60 s after the first unanswered ping
  started; with the ±10 % jitter on every wait (including the first),
  about 55 to 92 s after the path broke.
- "Down" by liveness makes the manager's `tunnelUp()` false at once, so
  everything that uses it reacts as after the 180 s window: the forwarder
  answers `503 bwf tunnel to partner is down` immediately (§17.3), status
  shows `disconnected`, and `checkLoop` runs the plan §7.3 down-path
  (event, refetch, partner addresses installed again, discovery probe
  and republish, the connectivity check with hello every 5 s).
- The down mark is cleared only by the next successful hello of the
  connectivity check (a new handshake alone does not clear it, so the
  forwarder keeps refusing until the check confirms the partner).
  Installing addresses, however, asks `pathWorks()`, not `tunnelUp()`:
  a handshake newer than the moment the mark was set (and within 180 s)
  proves the path works, so `apply` and the larger key's
  `FirstInstallYield` re-check (§13.3) install nothing over it. Without
  the mark the two tests agree.
- **The answer never waits for the state store.** The partner's hello
  handler (`OnHello`) compares the caller's software string with an
  in-memory copy and writes `partner_software` only when it changed, in
  a separate goroutine after the answer. Otherwise a state write stuck
  behind slow disk writeback on the answering box (an fsync of
  `state.json` on a USB disk that also holds the repositories) would
  delay every ping, and three delayed pings make the other box declare a
  working tunnel down.
- A `VersionError` answer counts as a reply but also ends the
  connected state: the check then reports the mismatch (§18.6). The
  tunnel is **not** marked down (it works, and storage needs no control
  version): `tunnelUp()` stays true, the forwarder keeps working, and
  `checkLoop` only runs the connectivity check again, without the
  network down-path (no refetch, re-install or discovery probe).
- The 180 s handshake window stays as the fallback (`TunnelUpWindow`).
- Cost: one TCP connection inside the tunnel per partner per 25 s. The
  liveness loop sends nothing extra to the rendezvous and starts no
  handshake by itself; a ping into a dead path makes wireguard-go start
  its own handshake retries after 15 s (its "stopped hearing back"
  timer), at its usual one initiation per 5 s.
- The `disconnected` event says why: "No answer from the partner to 3
  liveness checks in a row: the tunnel is down; reconnecting." (or the
  M3 text for the handshake window).

`FastTiming()` keeps the liveness values at production (25 s, 10 s, 3),
like the 180 s window, so that the netsim suite and the VM lab measure
the production recovery time. Tests in Go set them through
`Config.Timing`.

### 18.3 Status polling of the partner

While connected, each manager fetches the partner's `GET /v1/status`
right after connecting and then every `Timing.StatusPoll` (5 min, ±10 %
jitter), with a 10 s timeout. The last good report is cached in memory
with its fetch time (lost on restart). It is **stale** when older than
`Timing.StatusStale` (15 min). A failed fetch keeps the cached report and
records the error, and the next fetch comes after 30 s (at most
`StatusPoll`) instead of a full `StatusPoll`: right after connecting the
partner may not serve our repository yet (503). A 501 (a partner older
than M5) waits the full interval and reads "the partner's bwf does not
report storage status yet (it runs an older version)".

### 18.4 Local API and CLI

`Partner` (§11.3, §17.5) keeps every M4 field (including `repo_url`,
`storage_used_bytes`, `storage_append_only`) and adds:

```go
LastLivenessReplyAt time.Time `json:"last_liveness_reply_at,omitzero"` // last answered control call (liveness ping or the check's hello); before the first answer since bwfd started, the persisted health.last_seen_at
ControlVersion      int       `json:"control_version,omitempty"`       // agreed by the last hello
MyData              DataView  `json:"my_data"`    // our repositories on the partner's box, as the partner reports them
TheirData           DataView  `json:"their_data"` // the partner's repositories on this box (local storage service)
Warnings            []Warning `json:"warnings"`   // never null
Alerts              []Alert   `json:"alerts"`     // active alert conditions for this partner; never null

type DataView struct {
    QuotaBytes   uint64       `json:"quota_bytes"`  // my_data: quota_received_bytes (or the partner's report); their_data: quota_offered_bytes
    UsedBytes    uint64       `json:"used_bytes"`   // sum over repositories
    Repositories []RepoStatus `json:"repositories"` // never null; my_data is empty until the first report
    FetchedAt    time.Time    `json:"fetched_at,omitzero"` // my_data: when the report was fetched; their_data: now
    Stale        bool         `json:"stale"`        // my_data only: the report is older than StatusStale
    Error        string       `json:"error,omitempty"` // my_data: why the last fetch failed; their_data: storage_error
}
type RepoStatus struct { // as control.RepoStatus, plus:
    RepoURL string `json:"repo_url,omitempty"` // my_data only: rest:http://<forwarder>/ (the Partner's repo_url)
    ...     // id, used_bytes, quota_bytes, files, max_files, repo_initialized,
            // last_snapshot_at (null), append_only, prune_window_until, grace_until
}
type Warning struct {
    Code       string `json:"code"`       // "not_initialized" | "quota_high" | "quota_mismatch" | "snapshot_in_future" | "prune_window_open" | "grace_period"
    Side       string `json:"side"`       // "my_data" | "their_data"
    Repository string `json:"repository"` // repository id
    Message    string `json:"message"`    // one plain sentence
}
type Alert struct {
    PartnerID  string    `json:"partner_id"`
    Partner    string    `json:"partner"`
    Condition  string    `json:"condition"`  // §18.5
    Repository string    `json:"repository,omitempty"`
    Since      time.Time `json:"since"`
    Message    string    `json:"message"`
}
```

Each partner object has exactly one key containing `liveness`, one
containing `my_data` and one containing `their_data`; each repository
entry has exactly one key containing `initialized`.

Warnings (plan §10), per repository and side: `not_initialized` (no
`config` yet), `quota_high` (used ≥ the alert `quota_percent`, default 90 %,
of the quota), `prune_window_open`, `grace_period` (both never before M7).
Two more come from checking what the partner reports, `my_data` only:
`quota_mismatch` (the reported quota differs from `quota_received_bytes`,
which cannot change after pairing; `repository` is empty) and
`snapshot_in_future` (a `last_snapshot_at` more than 5 minutes ahead of
this box's clock). Percentages in messages are capped at 999.

New endpoints:

| Method and path | Request | Response |
|---|---|---|
| `GET /v1/alerts` | none | `AlertList` |
| `POST /v1/alerts/test` | none | `AlertTestResult`; 400 `bad_request` when no destination is configured |

```go
type AlertList struct {
    Active       []Alert            `json:"active"`              // every partner's active conditions
    Pending      int                `json:"pending_deliveries"`  // notifications not yet delivered everywhere
    Destinations []AlertDestination `json:"destinations"`
    Dropped      int                `json:"dropped_since_start"` // notifications dropped undelivered (outbox full) since bwfd started
}
type AlertDestination struct {
    Kind        string    `json:"kind"`        // "webhook" | "email"
    Target      string    `json:"target"`      // redacted: "https://*.example.com/…", "smtp.example.com:587 → bob@example.org"
    LastOK      time.Time `json:"last_ok,omitzero"`
    LastError   string    `json:"last_error,omitempty"` // redacted, never the URL path or a password
    Pending     int       `json:"pending"`
}
type AlertTestResult struct {
    Results []struct{ Kind, Target string; OK bool; Error string `json:",omitempty"` } `json:"results"` // json: kind, target, ok, error
}
```

`Settings` (§11.3) gains `Alerts *AlertSettings \`json:"alerts,omitempty"\``.
PUT sets the fields present; absent fields are unchanged (also inside
`alerts` and `alerts.smtp`):

```go
type AlertSettings struct {
    WebhookURL        *string       `json:"webhook_url,omitempty"`        // WRITE-ONLY; "" turns the webhook off
    Webhook           string        `json:"webhook,omitempty"`            // GET only: redacted, "https://*.example.com/…"
    SMTP              *SMTPSettings `json:"smtp,omitempty"`
    UnreachableAfterS *int64        `json:"unreachable_after_s,omitempty"` // 0 = alert off; default 259200 (3 days)
    SnapshotMaxAgeS   *int64        `json:"snapshot_max_age_s,omitempty"`  // 0 = off; default 604800 (7 days)
    QuotaPercent      *int          `json:"quota_percent,omitempty"`       // 0 = off, else 1..100; default 90
}
type SMTPSettings struct {
    Host        *string `json:"host,omitempty"`     // "" turns email off
    Port        *int    `json:"port,omitempty"`     // default 587; 465 means implicit TLS
    Username    *string `json:"username,omitempty"` // "" = no AUTH
    Password    *string `json:"password,omitempty"` // WRITE-ONLY
    PasswordSet bool    `json:"password_set,omitempty"` // GET only
    From        *string `json:"from,omitempty"`     // one address
    To          *string `json:"to,omitempty"`       // one or more addresses, comma-separated
    Insecure    *bool   `json:"insecure,omitempty"` // no TLS at all; refused unless host is loopback (tests)
}
```

GET answers never contain the webhook URL or the SMTP password, and
neither do status, events, logs or error messages (plan §15.10; they are
secrets). The webhook is shown as `alert.RedactURL` prints it: scheme,
host and port, then `/…` if anything followed; user information, path,
query and fragment are dropped, and a host name of more than two labels
is shown as `*.` and its last two (`hooks.slack.com` → `*.slack.com`),
since some services put the token in the host name
(`https://<token>.m.pipedream.net`). IP addresses and one- or two-label
names are shown whole. Delivery errors replace the host name the same
way (DNS and dial errors name it). Unknown keys in a PUT are ignored (so `retry_*` keys some tests
send do nothing; retry timing is `Timing.AlertRetry`/`AlertRetryMax`).
Validation, all before anything changes: webhook `http` or `https` with a
host, at most 2048 bytes; SMTP port 1..65535, `from` one address and `to`
an address list (`net/mail`), `insecure` only with a loopback host
(`localhost`, `127.0.0.0/8`, `::1`); thresholds ≥ 0.

`localapi.Client` gains `Alerts(ctx) (AlertList, error)` and
`TestAlert(ctx) (AlertTestResult, error)`.

CLI:

- `bwf status`: columns `NAME`, `CONNECTION`, `LAST SEEN` (the last
  liveness reply), `MY DATA THERE` (used of quota, from the partner's
  report, "?" before the first, "(stale)" when stale), `THEIR DATA HERE`,
  `REPOSITORY`; then per partner its warnings and active alerts, then the
  M4 problem lines.
- `bwf partner REF [--json]` (`--json` prints the `Partner` object): adds `last reply`, a "My data on <name>'s box"
  block and a "Their data on this box" block per repository (used, quota,
  files, initialised, last snapshot, append-only), warnings and alerts.
- `bwf settings` gains `--alert-webhook URL|-`, `--alert-smtp-host H`,
  `--alert-smtp-port N`, `--alert-smtp-user U`, `--alert-smtp-password -`
  (only from standard input, never on the command line), `--alert-smtp-from A`,
  `--alert-smtp-to A[,B]`, `--alert-smtp-insecure=true|false`,
  `--alert-unreachable D`, `--alert-snapshot-age D` (`D`: Go duration or
  `<n>d` for days; `0` turns the alert off), `--alert-quota-percent N`, and
  `--test-alert` (sends a test notification to every destination and
  prints each result). `-` for the webhook reads it from standard input.
- `bwf alerts [--json]`: active alerts and the destinations' delivery
  state.

### 18.5 Alerts (plan §10)

Conditions, evaluated by one daemon loop every `Timing.AlertCheck`
(1 min), per pairing and repository. Each is **on, off or unknown**;
unknown keeps the previous state, so a restart, an empty cache or a
partner that cannot be asked never clears or restarts an alert.

| `condition` | repository | On when | Unknown when |
|---|---|---|---|
| `unreachable` | "" | not connected and the partner was last seen at least `unreachable_after_s` ago (last seen: the newest of the last answered control call, `health.last_seen_at`, `first_connected_at`, `created_at`) | the manager's first connectivity check after start is still running |
| `snapshot_old` | id | the newest snapshot of our repository on the partner's box (or, with none, `first_connected_at`) is at least `snapshot_max_age_s` old | no report from the partner yet in this run; a reported `last_snapshot_at` more than 5 min in the future |
| `quota_my_data` | id | our usage on the partner's box ≥ `quota_percent` % of the smaller of the reported quota and `quota_received_bytes` | no report yet |
| `quota_their_data` | id | the partner's usage on this box ≥ `quota_percent` % | the repository is not being served (walk running, error) |
| `not_initialized_my_data` | id | the partner reports our repository not initialised after a report said it was | no report yet |
| `not_initialized_their_data` | id | the partner's repository on this box has no `config` after it had one | not being served |

(Plan §10's "partner's repository on my box reports not initialised" is
read both ways, as the two `not_initialized_*` conditions.) *(M7 adds
`unpaired`, `grace_ending_their_data`, `grace_ending_my_data`,
`replace_waiting` and `recovery_identity_conflict`, §22.9; an unpaired
pairing evaluates only those and the two burst alerts.)* A threshold of
0 turns its alert off (an active alert of that kind then clears).

- **Hysteresis.** A quota alert starts at `quota_percent` and, once
  active, clears only below `quota_percent` − 2 (percentage points).
  Usage moves in 4 KiB units and restic adds and removes a lock file on
  every run; without the margin a repository at the threshold would start
  and clear the alert around every backup. (The `quota_high` warning has
  no margin: it shows the current value.)
- **Only known repositories.** The `my_data` conditions, and the
  `initialized_seen` bookkeeping, use only the repositories this box knows
  the pairing has: today only `"default"`. A report's other entries are
  shown in status but change no durable state, so what `state.json`
  keeps (seen flags, active alerts, queued notifications) is bounded by
  this box, not by what a partner reports. A known repository missing
  from a report is unknown (no change): a partner cannot clear an alert by
  leaving the entry out.
- **The partner's word.** The `my_data` conditions rely on the partner's
  report. Checked against this box's own knowledge: the quota (the
  smaller of reported and agreed is used, with a `quota_mismatch`
  warning when they differ), and the snapshot time (one in the future is
  not believed). A partner that lies about an old snapshot being new
  cannot be caught yet (known gap: the forwarder could record when it
  last relayed a snapshot upload).

**Edges, persisted.** When a condition turns on, it is added to the
pairing's `health.active_alerts` with `since`; when it turns off, it is
removed. The same `store.Update` appends a notification (`started` or
`cleared`) to `alert_outbox` for every destination configured at that
moment. A restart therefore never sends an edge twice, and an edge is
never lost. Every edge is also an event of kind `alert`. With no
destination configured nothing is queued (the alert is still shown in
status and `bwf alerts`); so a destination added while an alert is active
gets only its `cleared`, whose message starts with "Resolved: ".

**Delivery.** One worker per destination. Each destination (webhook, email) works through
the outbox in order (a `cleared` is never sent before its `started`),
retrying its first undelivered notification after `Timing.AlertRetry`
(30 s), doubling to `Timing.AlertRetryMax` (1 h), with ±10 % jitter, for
as long as it fails. A new notification does not cut the wait short; a
change of the alert settings does (the new settings are tried at once).
If the delivery succeeded but could not be recorded in the state file,
that counts as a failure: the notification is sent again later (same
`id`). A notification leaves the outbox when every
destination it was queued for has it. Removing a destination from the
settings drops its pending deliveries. The outbox holds at most 100
notifications. When an evaluation would go over, first, per destination,
a `started` and the `cleared` of the same alert that follows it cancel
out when both are still pending there (that receiver never heard of the
alert, so it needs neither); the notice first in line for a destination
is never cancelled, since it may be being sent at that moment. Only if
that is not enough are the oldest notices dropped, with a Warn log, an
`alert_delivery` event and the count in `GET /v1/alerts`
(`dropped_since_start`, also printed by `bwf alerts`). The first
failure of a run per destination is logged at Warn and recorded as an
event of kind `alert_delivery`; later ones at Debug.

**Webhook.** `POST` with `Content-Type: application/json`,
`User-Agent: bwf/<version>`, 15 s timeout, redirects not followed, HTTP
proxy from the environment. Any 2xx is success. Body:

```json
{
  "schema": 1,
  "event": "alert",
  "id": "0d3c...32 hex",
  "box": "Alice's NAS",
  "partner": "Bob's Pi",
  "partner_id": "9f2c4e6a8b0d1f3e5a7c9e1b3d5f7a9c",
  "condition": "unreachable",
  "repository": "",
  "state": "started",
  "since": "2026-12-01T10:00:00Z",
  "time": "2026-12-04T10:00:00Z",
  "message": "Bob's Pi has not been reachable for 3 days (last seen 2026-12-01 10:00 UTC).",
  "text": "bwf on Alice's NAS: Bob's Pi has not been reachable for 3 days (last seen 2026-12-01 10:00 UTC)."
}
```

`event` is `"alert"` or `"test"` (test: `condition` `"test"`, `state`
`"test"`, no partner). `id` is the same on every retry of one
notification (receivers can de-duplicate). `time` is when the edge
happened (for `cleared`, when it cleared); `since` is when the condition
started. `text` repeats the message with the box name, for chat services
that read a `text` field.

**Email.** One message per notification, `Subject: [bwf] <box>: <partner>
<condition> started|cleared`, plain-text UTF-8 body with the message and
the fields above. Over SMTP with `net/smtp`'s client on a connection with
a 30 s deadline: STARTTLS is **required** (no STARTTLS offered → error),
port 465 uses implicit TLS, `insecure` (loopback only) uses neither.
`AUTH PLAIN` when a username is set.

### 18.6 Version negotiation

Hello agrees on the highest common control version (§10, unchanged). A
`VersionError` in the connectivity check (or a liveness reply) sets the
partner's `last_error` to its message ("no common control API version:
this box supports [1], the partner's box supports [99]; update the older
box"), records an event of kind `version_mismatch` once per run and
message, and is retried hourly (M2). `GET /v1/diagnose` shows that message
for the partner (not the network explanation). `bwf status`, `bwf partner`
and `bwf diagnose` print it.

### 18.7 State schema v2

`state.SchemaVersion` becomes 2. M7 (unpair, grace) will be v4 (M5b takes v3, §19.3; superseded by §20.12: M6 takes v4, M7 uses v5; and by §21.9: S3 takes v5, **M7 uses v6**). Added:

```json
"settings": {
  "...": "as v1",
  "alerts": {
    "webhook_url": "",
    "smtp": {"host": "", "port": 0, "username": "", "password": "", "from": "", "to": "", "insecure": false},
    "unreachable_after_s": 259200,
    "snapshot_max_age_s": 604800,
    "quota_percent": 90
  }
},
"pairings": [{
  "...": "as v1",
  "health": {
    "last_seen_at": "2026-12-04T10:00:00Z",
    "initialized_seen": ["my_data/default", "their_data/default"],
    "active_alerts": [
      {"condition": "quota_my_data", "repository": "default", "since": "...", "message": "..."}
    ]
  }
}],
"alert_outbox": [
  {"id": "<32 hex>", "partner_id": "...", "partner": "Bob's Pi", "condition": "...", "repository": "",
   "state": "started", "since": "...", "time": "...", "message": "...", "pending": ["webhook", "email"]}
]
```

- `webhook_url` and `smtp.password` are secrets: in Go they are
  `state.SecretString` (§0.3 pattern; `Reveal()` is the explicit
  accessor).
- `last_seen_at` is written when the tunnel goes down and at most once an
  hour while connected (never per ping); `initialized_seen` when a side
  is first seen initialised. Times are RFC 3339 UTC; `last_seen_at`
  omitted while zero.
- Migration v1→v2 (`migrations[0]`): adds `settings.alerts` with the
  defaults above, `health: {}`-equivalent (`{"initialized_seen": [],
  "active_alerts": []}`) to every pairing, and `"alert_outbox": []`. The
  v1 file is kept as `state.json.v1.bak` (§9.4). Test: the M3/M4 v1
  fixture (`testdata/state-v1-m3.json`) loads, keeps its ports, binds and
  quotas, gets the defaults, and is written back as v2.
- `Validate` adds: thresholds ≥ 0, `quota_percent` 0..100, SMTP port
  0..65535, outbox entries with a valid id, a known `state`, and
  `pending` values `webhook`/`email`, at most 100 entries.

### 18.8 Configuration, flags and test hooks

*(Superseded by §23.6.3 for the new `bwfd` flags and variables)*

No new `bwfd` flags or environment variables. `BWF_TEST_FAST_TIMERS=1`
(§11.1) also shortens `StatusPoll` (1 min), `StatusStale` (3 min),
`AlertCheck` (5 s), `AlertRetry` (3 s) and `AlertRetryMax` (1 min), but
**not** the liveness values (§18.2).

`daemon.Timing` gains (zero means the default; e2e tests set them):

| Field | Default | FastTiming |
|---|---|---|
| `LivenessInterval` | 25 s | 25 s |
| `LivenessTimeout` | 10 s | 10 s |
| `LivenessMisses` (int) | 3 | 3 |
| `StatusPoll` | 5 min | 1 min |
| `StatusStale` | 15 min | 3 min |
| `AlertCheck` | 1 min | 5 s |
| `AlertRetry` | 30 s | 3 s |
| `AlertRetryMax` | 1 h | 1 min |

Suggested e2e values: liveness 2 s / 1 s / 3, `StatusPoll` 3 s,
`StatusStale` 15 s, `AlertCheck` 1 s, `AlertRetry` 1 s, `AlertRetryMax` 4 s; alert thresholds
through `PUT /v1/settings` (`unreachable_after_s` may be a few seconds).

Version override: `daemon.Config.ControlVersions` (exists since M2)
offers only the given control versions, in hello as client and server;
`Config.ProtoVersions` does the same for pairing.

### 18.9 Tests (unit, in the owners' packages)

- `internal/control` (status_test.go): status routed by the caller's
  source address, exact wire format, 503 without a report, 501 from an
  older partner, unknown-field tolerance, `ResponseError`/`Answered`
  classification, duplicate ids and more than 16 repositories refused
  (`TestStatusRefusesBadLists`).
- `internal/alert`: edge detection (start once, clear once, unknown and
  missing observations hold, input not modified), notification text and
  subject without line breaks; webhook body, redaction of the URL in every
  error (500, redirect, refused, DNS, EOF), URL validation; SMTP against a
  local fake server: STARTTLS with a test CA, implicit TLS (465),
  STARTTLS missing → nothing sent (not even AUTH), untrusted certificate,
  insecure only on loopback, rejected password not echoed, session
  timeout, address parsing.
- `internal/state`: v1→v2 migration of the M4 fixture
  (`testdata/state-v1-m3.json`, which carries the M4 fields
  `forwarder_bind`, `forwarder_port`, `partner_software`), schema-3
  framework test, round trip with secrets on disk but not in a printed
  State, validation cases, `SecretString` redaction.
- `internal/storage`: `Repo.Status` (initialised, last snapshot, temp
  files skipped), snapshot cache refreshed by the directory time.
- `internal/daemon` (m5_test.go): `Timing` defaults; the liveness state
  machine on a fake clock (no flap on one or two misses, down after 3 with
  start-to-start spacing, a clean count after a disconnected gap, a
  version mismatch ends the connected state); two daemons: liveness
  declares down within seconds (fast timers, production 180 s window), the
  forwarder answers 503 at once, re-install and reconnect when the
  partner is back (`TestLivenessDeclaresDown`); a version-mismatch reply ends the connected state but keeps the tunnel and the forwarder (`TestLivenessVersionKeepsTunnel`); the plan §16
  version-mismatch test (`ControlVersions: []int{99}`: last error,
  diagnose, exactly one event on both sides); status aggregation (both
  directions, warnings, initialised and quota_high, stale after the
  partner left); the unreachable alert's whole life (retries, no resend
  after a restart, one clear, the webhook secret absent from log,
  events, settings, alerts and status); delivery order with retries, a
  new notification not cutting the back-off short, a settings change
  ending it, pending deliveries dropped when the destination is removed,
  the outbox delivered after a restart; test alert; alert settings
  validation and write-only secrets; condition evaluation; a threshold of
  0 clearing its active alert.
- `internal/daemon` (m5_review_test.go, added after the M5 review): the
  partner's busy state store does not delay liveness answers
  (`TestLivenessSurvivesBusyStore`, store held for 4 s with 0.5 s pings)
  and a changed software string is still stored
  (`TestOnHelloRecordsSoftware`); after a liveness down, a handshake newer
  than the mark stops `apply` from installing over the path, an older one
  does not (`TestApplyKeepsWorkingPathAfterLivenessDown`); outbox trimming
  (`TestTrimOutbox`); the unreachable threshold just under and over
  (`TestUnreachableThreshold`); quota hysteresis and capped percentages
  (`TestQuotaHysteresis`); only known repositories, the agreed quota and a
  future snapshot time (`TestMyDataObservations`,
  `TestFutureSnapshotWarning`); the production liveness wiring uses the
  ±10 % jitter and `runLiveness` spaces pings by it (`TestLivenessJitter`);
  the not-initialised alert on both boxes, across a restart of both
  (`TestNotInitializedAlert`).
- End-to-end (test/e2e): webhook deliveries are matched by exact
  condition and the complete list is checked (no stray `unreachable`
  during restarts); the unreachable alert must not start before
  `unreachable_after_s` (30 s there, well above the ~7 s liveness
  detection); each box's version-mismatch message names its own list
  first; the dashboard pairs with different quotas each way, checks the
  `my_data`/`their_data` totals and that the report turns stale (with its
  data and `fetched_at` kept) when the partner stops. The liveness
  properties (no flap, any answer counts, only while connected, jitter)
  are proven by the unit tests; the e2e liveness test checks the
  detection time and the reply time.
- `cmd/bwf` (health_test.go): status and partner output of both
  directions, `partner --json`, `alerts [--json]`, every alert flag, the
  password only from standard input (never echoed), `--test-alert`
  success and failure, duration parsing.

---

## 19. M5b: backup sets, household key, multi-set storage, mirroring, scrub, restore

Owner decisions: `docs/design/product-model.md` §11 (they override the
proposal text there) and `DECISIONS.md` "Product model (owner decisions,
2026-12-04)". In short: bwf runs restic for the box's own backup sets with
a household key; bring-your-own restic through the forwarder and
`repo_url` keeps working unchanged; each backup set has its own list of
friends (possibly none) or "all friends"; set labels never reach a friend.

M5b is built in slices. This section is the contract for all of them
**except** delayed deletion, hold and freeze (§19.13), so later slices add
to it rather than rewrite it.

| Slice | Builds | Sections |
|---|---|---|
| **S1** (precise) | household key and recovery sheet; backup set definitions (state, local API, CLI); state schema v3; multi-set storage on the storing box; control status and alerts over every repository; the label privacy harness | §19.1 to §19.8, §19.14 to §19.16 |
| **S2** (precise, built) | restic runner, mirror engine, scrub, restore and household recovery | §19.9 to §19.12, §19.14 |
| S3 (reserved) | delayed deletion, hold, freeze | §19.13 |

**Out of scope for all of M5b:** devices and the bwf app (and the box's
local store for devices), the web UI (M6), unpair and the other lifecycle
work (M7).

**Ownership (S1):** the M5b builder owns `internal/household` (new),
`internal/state`, `internal/storage`, `internal/control`,
`internal/daemon`, `internal/localapi`, `cmd/bwf`, `cmd/bwfd`, and in
`internal/pairing` only the new `WordList` accessor (§19.2.3). End-to-end
tests: `test/e2e/sets_*`.

**Import rules (§0.2) gain one row:**

| Package | May import (internal) |
|---|---|
| `internal/household` | `internal/state` (for `SecretString`), `internal/pairing` (for the word list) |

`internal/daemon` may import it. `cmd/bwf` does not import it in S1: the
CLI only shows the words the daemon returns and sends typed words back.
(S2's offline `bwf recovery password`, §19.12, adds `internal/household`
to `cmd/bwf`'s row, with what it imports: `internal/state`, and through it
`internal/pairing`, `internal/tunnel` and `internal/echo`; `TestCLIImports`
lists exactly these.)

**Import rules, S2:**

| Package | May import (internal) |
|---|---|
| `internal/restic` (new: runs the restic binary) | `internal/state` (for `SecretString`) |
| `internal/mirror` (new: one mirror round) | none |
| `internal/scrub` (new: one scrub pass, the rate limiter) | none |

`internal/daemon` imports all three. Nothing imports restic's Go code:
restic is an external program.

### 19.1 Names and identifiers

| Name | Meaning |
|---|---|
| **set** (backup set) | One restic repository with its definition (§19.3). In S1 only box-run sets exist |
| **set id** | 16 random bytes as 32 lowercase hex characters (`state.NewID`). Chosen by the box that owns the set, never changed, never reused. It is sent to friends (URL paths, their disk, control status); it reveals nothing but the number of sets |
| **label** | The set's human name ("Photos"). Local to the owning box: never sent to a friend in any form, never written in plaintext on a friend's disk (§19.8) |
| **repository id** | What control status and alerts call a repository: `"default"` (the M4 repository at the forwarder's `/`) or a set id. The two namespaces cannot collide (`default` is not hex) |
| **area** | A partner's directory on the storing box, `<data>/repos/<pairing_id>/`, holding its `default` repository and its set repositories (§19.5). Quota, file allowance and ledger are per area |
| **household key** | 32 random bytes from which every set's restic password is derived (§19.2) |

### 19.2 Household key and recovery sheet [S1]

#### 19.2.1 The key

- 32 bytes from `crypto/rand`, generated **once**: by the first
  `POST /v1/sets` (in the same `store.Update` that adds the set), or by an
  explicit `POST /v1/recovery/init` / `bwf recovery init`. Never
  regenerated, rotated or deleted by any S1 or S2 path (a new key would
  orphan every existing repository).
- Stored in `state.json` (0600) as `recovery.household_key`, a
  `state.SecretString` holding the **standard base64 with padding** of the
  32 bytes (the §0 convention). `Validate`: empty, or decodes to exactly
  32 bytes.
- It leaves the box only on the recovery sheet. It is never logged, never
  in an event, error, argv or environment variable, and never in a local
  API answer except `POST /v1/recovery/sheet`.
- Anyone with the key and a copy of a set's repository (local, or a
  friend's mirror) can read that set. `state.json` already held keys of
  equal weight for the tunnel; it now also holds this one. The runner
  never backs up `<data>` (§19.9).

```go
package household

// Key is the household key. It follows the §0.3 pattern: String, Format,
// LogValue and MarshalText give "(household key)"; no UnmarshalText.
type Key [32]byte

func NewKey() (Key, error)                       // crypto/rand
func ParseKey(s state.SecretString) (Key, error) // from state; errors never contain the input
func (k Key) Secret() state.SecretString         // standard base64, padded. WARNING comment as Base64Secret
func (k Key) IsZero() bool

// SetPassword derives a set's restic password (§19.2.2). It fails only
// for a set id that is not 32 lowercase hex characters.
func SetPassword(k Key, setID string) (state.SecretString, error)
```

#### 19.2.2 Per-set restic password

```
okm      = HKDF-SHA256(ikm = household key (32 bytes),
                       salt = "bwf/v1/set-password" (ASCII, 19 bytes),
                       info = the set id's 16 raw bytes (hex-decoded, NOT the 32 ASCII characters),
                       length = 32)
password = base64url(okm) without padding   (RFC 4648 §5, 43 characters)
```

One `hkdf.Key` call (`crypto/hkdf`), as in §2.1. Two departures from §2,
both deliberate: the salt is a fixed string rather than nil, because the
per-set input travels in `info` and the salt then carries the domain
separation; and the encoding is base64url without padding rather than
standard base64, so the password is one word that a terminal selects with
a double click and that needs no quoting in a shell (people type it when
restoring with plain restic, §19.12). Known-answer vectors: §19.16.

The password is a `state.SecretString` in memory. It is never stored: it
is derived when needed and handed to restic on standard input (§19.9).

#### 19.2.3 Recovery sheet encoding

The sheet uses the 256-word list of §2.3 (`internal/pairing/wordlist.txt`,
whose SHA-256 is pinned by a test, so the mapping cannot drift).
`internal/pairing` gains one accessor:

```go
// WordList returns a copy of the 256 words; word i encodes byte value i.
func WordList() []string
```

Encoding (format 1), 42 words:

- **Key words:** byte `k[i]` (i = 0..31) is the word `W(k[i])`. They are
  numbered 1..32 and printed in 8 rows of 4: row r (1..8) holds key words
  4r-3 .. 4r.
- **Row check word:** each row ends with
  `W( SHA-256("bwf/v1/recovery-row" || byte(r-1) || k[4(r-1) .. 4(r-1)+3])[0] )`
  (the row index byte is **0-based**). It locates a wrong word to its row.
- **Final check words:** two words after the rows,
  `W(c[0]) W(c[1])` with `c = SHA-256("bwf/v1/recovery-check" || k)`.
  A wrong word that slips past its row check (1 in 256) is caught here
  (1 in 65536 more).

The hashes are integrity checks against transcription errors, not
cryptography; SHA-256 is used because it is already there.

Parsing (`household.ParseSheet(words []string) (k Key, miscopied []int,
err error)`): exactly 42 words in sheet order. Each word is lowercased
and trimmed; it matches the list word that equals it or, when it has at
least 4 letters, the list word with the same first four letters (the
§2.3 rules make both unique, so the first four letters are always
enough).

**The key words decide, the check words only help find a mistake.**
When the final check words match the 32 key words, the key is accepted
even if row check words do not match: those were copied wrong, and
`miscopied` lists their positions (1..42) for the caller to report ("the
check words at positions 5, 20 were copied wrong; the key is right"). A
wrong key word that still matches the final check words is 1 in 65536,
and restic then refuses the derived password, so nothing is ever read
with a wrong key. Without this rule a sheet confirmed by typing 4 key
words (§19.2.4) could be refused for one miscopied check word, with no
override.

Otherwise the error is a `*household.SheetError` and names **positions
and rows only, never words**: `Unknown []int` (word positions 1..42 not
on the list); `BadRows []int` (rows 1..8 whose check word does not match,
when the final check words do not match either: a word in those rows is
wrong); `FinalMismatch bool` (every row checks, the final words do not:
most likely word 41 or 42 was copied wrong, otherwise a key word slipped
past its row check; the message says to check words 41 and 42 first).
With `FinalMismatch` alone, `k` is still the key the key words spell, so
that a caller that can test it against a repository does so (S2's
`recovery import` and `bwf recovery password`, §19.12); with every other
error `k` is zero.

```go
func Sheet(k Key) (rows [8][5]string, final [2]string)
func ParseSheet(words []string) (k Key, miscopied []int, err error)
// CheckKeyWords compares typed key words (numbered 1..32) with k and
// returns the positions typed wrong; matching as in ParseSheet.
func CheckKeyWords(k Key, positions []int, typed []string) (wrong []int)
```

#### 19.2.4 Showing and confirming the sheet

- `POST /v1/recovery/sheet` (§19.4) is the **only** local API answer that
  contains the key (as words). It is a POST so that no status poll,
  prefetch or cache can fetch it by accident. Every call records an event
  of kind `recovery` ("The recovery sheet was shown.") and writes
  `recovery.sheet_shown_at`.
- The printable text (`RecoverySheet.Text`, also what `bwf recovery show`
  prints) contains: the title "bwf household recovery sheet (format 1)";
  the box's display name and the date; the 8 numbered rows (`1  acorn
  album alley amber | torch`); the final check words; the rendezvous
  address and the partners' display names (plan §11 "Recovery sheet");
  and these instructions: keep the sheet outside the home and **not** with
  a friend who stores your data; whoever holds it and a copy of your data
  can read all your backups; to recover, see `bwf recovery import`
  (§19.12). No restic password or other secret is printed.
- **Confirmation:** `POST /v1/recovery/challenge` picks 4 distinct key-word
  positions (1..32) with `crypto/rand` and returns them with a
  `challenge_id`. `POST /v1/recovery/confirm` takes the id and the 4 typed
  words. All 4 right: `recovery.sheet_confirmed_at` is set (event
  `recovery`, "The recovery sheet was confirmed."), and the challenge is
  used up. Otherwise the answer lists the wrong positions and the
  challenge stays valid; a failed attempt records a `recovery` event
  that gives only how many words were wrong (never a word or position). A challenge lives in memory only: one at a time
  (a new request replaces it), valid 30 min, and void after 5 failed
  attempts (`409` after that). A restart forgets it.
- **Sets before confirmation are allowed** (owner's choice in the brief;
  recorded in `DECISIONS.md` by the builder). While **any set exists** and
  the sheet is not confirmed, `RecoveryStatus.Warning` is set and shown by
  `bwf status`, `bwf set list` and `bwf recovery`: "Your recovery sheet is
  not confirmed. Without it, nobody can read your backups if this box is
  lost. Run: bwf recovery show, then bwf recovery confirm." This is wider
  than "sets with friend destinations": a home-only set's local repository
  also cannot be decrypted without the key once `state.json` is lost.
- Showing the sheet again does not clear a confirmation.

### 19.3 Backup sets in state, schema v3 [S1]

#### 19.3.1 On disk

`state.SchemaVersion` becomes **3**. Added at the top level:

```json
"recovery": {
  "household_key": "<base64 of 32 bytes, or empty>",
  "created_at": "2026-12-04T10:00:00Z",
  "sheet_shown_at": "2026-12-04T10:01:00Z",
  "sheet_confirmed_at": "2026-12-04T10:03:00Z"
},
"sets": [
  {
    "id": "0d3c5e7a9b1f2d4c6e8a0b2d4f6a8c0e",
    "label": "Photos",
    "sources": ["/srv/photos", "/mnt/fileserver/family"],
    "excludes": ["*.tmp", "/srv/photos/cache"],
    "destinations": [
      {"pairing_id": "9f2c4e6a8b0d1f3e5a7c9e1b3d5f7a9c", "added_at": "2026-12-04T10:00:00Z"}
    ],
    "all_friends": false,
    "schedule": {"interval_s": 86400, "at": "03:17", "jitter_s": 1800},
    "retention": {"keep_daily": 7, "keep_weekly": 4, "keep_monthly": 12, "keep_yearly": 3},
    "created_at": "2026-12-04T10:00:00Z",
    "paused": false
  }
]
```

- Times are RFC 3339 UTC as elsewhere; `recovery.created_at`,
  `sheet_shown_at`, `sheet_confirmed_at` and `all_friends_since` are
  omitted while zero. Empty lists are `[]`.
- `all_friends_since` (present only while `all_friends` is true): when the
  flag was last turned on.
- **v3 grows additively until M5b is released.** S2 and S3 add fields to
  v3 (no released binary writes v3 before then), each optional with a
  default so that a v3 file written by an earlier slice loads. At the M5b
  release v3 is frozen. **M7 must use schema v4** (this replaces the "M7
  must use v3" notes in §17.4, §18.7 and `DECISIONS.md`; the S1 builder
  updates the `DECISIONS.md` line). *(M6:)* superseded by §20.12: M6
  takes v4 and M7 uses v5. *(S3:)* superseded by §21.9: S3 takes v5,
  **M7 uses v6**.

#### 19.3.2 Go types (`internal/state`)

*(§23.5: `MaxSetsPerPartner` is replaced by `settings.max_sets_per_friend` (default 64, 1..1024) and `state.LegacySetsPerFriend` (15) for older partners; the bounds `MaxInitializedSeen`, `MaxActiveAlerts`, `MaxScrubRecords` and `MaxSetPurgesPerPairing` follow §23.5.5)*

```go
const (
    SchemaVersion     = 3
    MaxSets           = 64  // backup sets per box
    MaxSetsPerPartner = 15  // copied from storage.MaxSetsPerPartner (§19.5)
    MaxSetLabelRunes  = 64
    MaxSetSources     = 32
    MaxSetExcludes    = 64
    MaxSourceBytes    = 4096
    MaxExcludeBytes   = 1024
)

type State struct {
    ...                       // as v2
    Recovery Recovery         // schema v3
    Sets     []BackupSet      // schema v3, in creation order
}

type Recovery struct {
    HouseholdKey     SecretString // "" until generated; standard base64 of 32 bytes
    CreatedAt        time.Time
    SheetShownAt     time.Time
    SheetConfirmedAt time.Time
}

type BackupSet struct {
    ID              string           // 32 lowercase hex
    Label           string           // local only, never sent to a friend
    Sources         []string         // absolute, clean paths on this box
    Excludes        []string         // restic exclude patterns
    Destinations    []SetDestination // explicit friends; empty when AllFriends
    AllFriends      bool             // every pairing, including future ones
    AllFriendsSince time.Time        // zero unless AllFriends
    Schedule        Schedule
    Retention       Retention
    CreatedAt       time.Time
    Paused          bool
}
type SetDestination struct {
    PairingID string
    AddedAt   time.Time
}
type Schedule struct {
    Interval time.Duration // whole hours: 1,2,3,4,6,8,12 or 24 h, or 2..7 whole days
    At       string        // "HH:MM", local time of the first slot of a day (§19.9)
    Jitter   time.Duration // whole seconds, 0..1 h, less than Interval
}
type Retention struct { // restic forget --keep-*; provisional defaults 7/4/12/3
    KeepDaily, KeepWeekly, KeepMonthly, KeepYearly int // each 0..1000, at least one > 0
}

func DefaultRetention() Retention                     // 7, 4, 12, 3
func (s *State) BackupSet(id string) (*BackupSet, bool)
// SetsFor returns the ids of the sets that go to pairing id (AllFriends,
// or listed), sorted. At most MaxSetsPerPartner by Validate.
func (s *State) SetsFor(pairingID string) []string
// RemovePairing removes a pairing and strips it from every set's
// Destinations in the same change. Every path that removes a pairing
// (removePairing in accept.go, the crossed-invite replacement in
// invite.go, M7's unpair) MUST use it, or Validate fails and bwfd cannot
// start.
func (s *State) RemovePairing(id string) bool
```

`Clone` deep-copies `Sets` and their slices.

**Validate adds** (errors name the set by index and field, never a
secret; label text may appear, it is local):

- `recovery.household_key`: empty or 32 bytes of base64. A non-empty
  `sets` requires a key.
- At most `MaxSets` sets; ids valid (32 lowercase hex) and unique.
- Label: the rule of `pairing.ValidDisplayName` (1..64 code points
  after `strings.TrimSpace`, valid UTF-8, no control characters, no
  bidirectional controls or line separators), stored trimmed, unique among
  sets ignoring case (`strings.EqualFold`). `internal/state` may not
  import `internal/pairing` (§0.2), so it carries its own copy of the
  rule (`ValidSetLabel`, with a comment naming the source and a test that
  both agree on the same table of inputs); the local API uses it too.
- Sources: 1..`MaxSetSources`; each absolute (`filepath.IsAbs`), equal to
  `filepath.Clean` of itself, at most `MaxSourceBytes`, valid UTF-8, no
  control characters, unique. (Existence on disk is checked by the local
  API, not by `Validate`: a box must start with a disk unmounted.)
- Excludes: at most `MaxSetExcludes`; each 1..`MaxExcludeBytes`, valid
  UTF-8, no control characters (S2 may write them to a file, one per
  line).
- Destinations: pairing ids that exist, unique; empty when `all_friends`;
  `added_at` set. `all_friends_since` set exactly when `all_friends`.
- **Per-partner cap:** for every pairing, `len(SetsFor(id)) ≤
  MaxSetsPerPartner`, and the number of `all_friends` sets is
  ≤ `MaxSetsPerPartner` on its own (so a new pairing never breaks the
  cap).
- Schedule and retention ranges as in the types above; `created_at` set.
- Bounds on M5's health record, now that more repositories exist:
  `initialized_seen` at most 32 entries per pairing, `active_alerts` at
  most 64.

#### 19.3.3 Migration v2 to v3 (`migrations[1]`)

- Adds `"recovery": {"household_key": ""}` and `"sets": []`.
- In every pairing's `health.active_alerts`, an entry whose condition is
  `quota_my_data` or `quota_their_data` and whose repository is
  `"default"` gets repository `""` (quota alerts become pairing-wide,
  §19.7). Nothing else changes; the outbox is left as it is (a pending
  "cleared" for such an alert will carry `""` where its "started" carried
  `"default"`; receivers de-duplicate by `id`).
- The v2 file is kept as `state.json.v2.bak` (0600, §9.4). A v1 file
  migrates through both steps and keeps only `state.json.v1.bak`.
- **Rollback (going back to M5).** An M5 `bwfd` refuses a v3 file
  ("written by a newer bwf"). The only way back is to put
  `state.json.v2.bak` in place of `state.json`; that file has no
  household key and no sets, so everything S1 added is lost: **save the
  recovery sheet first** (without it the set repositories made under the
  old key, in S2 locally and on friends, cannot be opened). Starting the
  newer `bwfd` again migrates the restored file again; `backup` (§9.4)
  sees that a v2 backup already exists and logs at Warn that the file is
  migrated again and that the household key and sets of the newer bwf
  are not in it. The next `POST /v1/sets` would generate a **new** key.
  S2 must refuse to generate a key while `<data>/sets/` holds a
  repository and point to `bwf recovery import` (§19.12) instead; S1
  creates no `<data>/sets/`, so it has nothing to check.

**Fixture from a real M5 bwfd** (the builder makes it once, by hand): build
`bwfd`, `bwf` and `bwf-rendezvous` from the M5 commit (`1a94230`) in a
temporary `git worktree` outside the repository, run a loopback rendezvous
and two daemons (own `--data`, `--udp-port 0`, `BWF_TEST_FAST_TIMERS=1`),
pair them with `bwf invite`/`bwf accept`, let them connect, set an alert
webhook and an SMTP password on box A (so that v2 secrets are in the
file), stop both, copy A's `state.json` to
`internal/state/testdata/state-v2-m5.json`, and remove the worktree and
every process started. The keys in it are throwaway test keys. Test
`TestV2StateFileMigrates`: it loads as v3; `state.json.v2.bak` exists,
mode 0600, byte-identical to the fixture; keys, pairings, ports, binds,
quotas, counters, `health` and the alert settings (both secrets, compared
with `Reveal`) are unchanged; `recovery` is empty and `sets` is `[]`; the
file is written back as v3; opening it again makes no new backup.
`TestV1StateFileMigrates` (M4 fixture) now expects v3. A synthetic test
covers the quota-alert rewrite.

### 19.4 Local API and CLI for sets and recovery [S1]

#### 19.4.1 Endpoints

*(§23.5.4: the message "Bob already holds 15 ..." now names the friend's limit from its report (`max_sets`), else `partner_max_sets`, else 15; `all_friends` sets are not refused on the owner's box)*

| Method and path | Request | Response |
|---|---|---|
| `GET /v1/sets` | none | `SetList` |
| `POST /v1/sets` | `SetRequest` | `Set`. Generates the household key if there is none (same state write; event `recovery`) |
| `GET /v1/sets/{ref}` | none | `Set` |
| `PUT /v1/sets/{ref}` | `SetRequest` (partial: absent fields unchanged) | `Set` |
| `DELETE /v1/sets/{ref}` | none | `Set` (the definition just removed) |
| `GET /v1/recovery` | none | `RecoveryStatus` |
| `POST /v1/recovery/init` | `{}` | `RecoveryStatus`; `409 conflict` if a key exists |
| `POST /v1/recovery/sheet` | `{}` | `RecoverySheet` (the only answer with key material); `409` without a key |
| `POST /v1/recovery/challenge` | `{}` | `RecoveryChallenge`; `409` without a key |
| `POST /v1/recovery/confirm` | `RecoveryConfirmRequest` | `RecoveryConfirmResult`; `409` when there is no valid challenge; `400` unless exactly 4 words |

`{ref}` for a set: its id, a unique id prefix of at least 4 hex
characters, or its label (case-insensitive, exact); ambiguous → `409`
listing the matches (as partner refs, §11.3). In `destinations`, each
entry is a **partner** ref (§11.3), resolved to a pairing id; a ref that
matches no partner is `400` ("destinations: ..."), an ambiguous one `409`,
the same partner twice `400`. Labels are unique among the box's sets,
case-insensitively (`409`), and stored trimmed.

**Delete removes the definition only** (in every slice before S3): no
file is deleted, not `<data>/sets/<id>/`, not the copies on friends'
boxes, which keep counting against those friends' quotas. The deleted
set's repositories stay readable with the household key (the password
depends only on the key and the id), and S2's adopt (§19.12) can bring a
definition back. The answer and `bwf set delete` say so.

Errors use the §11.3 codes: `400 bad_request` (validation; the message
names the field and why, e.g. "sources: /srv/foto does not exist on this
box"), `404 not_found` (unknown set), `409 conflict` (duplicate label;
`MaxSets` reached; "Bob already holds 15 of your backup sets (the most a
box stores per friend; deleted sets still count until deletion is
supported)" (§19.5.3: Bob's last report counts only when Bob is named in
`destinations`, not for an `all_friends` set); "15 backup sets already
go to all friends, the most a box stores per friend"; ambiguous ref; the
recovery cases above). **Unknown
keys in a set request are refused (`400`)**, unlike `PUT /v1/settings`:
a mistyped `destinations` silently ignored would leave data home only.

Checks done by the API (not by `Validate`) on create and on any change to
`sources`: each source is absolute (a relative one is `400`) and is
stored as `filepath.Clean` of itself (`/srv/a/../b` becomes `/srv/b`);
each source exists (`os.Stat`: a directory or a regular file);
no source is the data directory or inside it, after
`filepath.EvalSymlinks` of both (a source that *contains* the data
directory is allowed; the runner always excludes `<data>`, §19.9).

Create defaults: `excludes` `[]`; no destinations and `all_friends`
false (home only); schedule `interval_s` 86400, `at` a random minute in
01:00..04:59 local time chosen at creation (spreads load), `jitter_s`
1800; retention `DefaultRetention()`; `paused` false. `label` and
`sources` are required.

PUT rules: `destinations` replaces the list (entries kept keep their
`added_at`, new ones get now) and turns `all_friends` off unless the same
request sets `all_friends: true`, which with a non-empty `destinations`
is `400`. `all_friends: true` clears `destinations` and sets
`all_friends_since`. `schedule` and `retention` fields are each optional
inside their objects. A change records an event of kind `sets`.

```go
package localapi

type SetList struct {
    Sets     []Set          `json:"sets"`     // never null
    Recovery RecoveryStatus `json:"recovery"`
}
type Set struct {
    ID           string           `json:"id"`
    Label        string           `json:"label"`
    Sources      []string         `json:"sources"`
    Excludes     []string         `json:"excludes"`      // never null
    AllFriends   bool             `json:"all_friends"`
    Destinations []SetDestination `json:"destinations"`  // effective list: with all_friends, every pairing; never null
    Schedule     SetSchedule      `json:"schedule"`
    Retention    SetRetention     `json:"retention"`
    CreatedAt    time.Time        `json:"created_at"`
    Paused       bool             `json:"paused"`
    LocalRepo    string           `json:"local_repo"`    // <data>/sets/<id>/repo; created by S2's runner
    // S2 adds: Run *SetRun `json:"run,omitempty"` and per-destination mirror state (§19.9, §19.10).
}
type SetDestination struct {
    PartnerID string    `json:"partner_id"`
    Partner   string    `json:"partner"`  // name (alias or display name)
    AddedAt   time.Time `json:"added_at"` // with all_friends: the later of all_friends_since and the pairing's created_at
}
type SetSchedule struct {
    IntervalS int64  `json:"interval_s"`
    At        string `json:"at"`
    JitterS   int64  `json:"jitter_s"`
}
type SetRetention struct {
    KeepDaily   int `json:"keep_daily"`
    KeepWeekly  int `json:"keep_weekly"`
    KeepMonthly int `json:"keep_monthly"`
    KeepYearly  int `json:"keep_yearly"`
}
type SetRequest struct { // POST: absent = default; PUT: absent = unchanged
    Label        *string               `json:"label,omitempty"`
    Sources      *[]string             `json:"sources,omitempty"`
    Excludes     *[]string             `json:"excludes,omitempty"`
    Destinations *[]string             `json:"destinations,omitempty"` // partner refs
    AllFriends   *bool                 `json:"all_friends,omitempty"`
    Schedule     *SetScheduleRequest   `json:"schedule,omitempty"`
    Retention    *SetRetentionRequest  `json:"retention,omitempty"`
    Paused       *bool                 `json:"paused,omitempty"`
}
type SetScheduleRequest struct {
    IntervalS *int64  `json:"interval_s,omitempty"`
    At        *string `json:"at,omitempty"`
    JitterS   *int64  `json:"jitter_s,omitempty"`
}
type SetRetentionRequest struct {
    KeepDaily, KeepWeekly, KeepMonthly, KeepYearly *int // json: keep_daily, keep_weekly, keep_monthly, keep_yearly (omitempty)
}

type RecoveryStatus struct {
    Initialized  bool      `json:"initialized"`  // a household key exists
    CreatedAt    time.Time `json:"created_at,omitzero"`
    SheetShownAt time.Time `json:"sheet_shown_at,omitzero"`
    Confirmed    bool      `json:"confirmed"`
    ConfirmedAt  time.Time `json:"confirmed_at,omitzero"`
    Warning      string    `json:"warning,omitempty"` // §19.2.4
}
type RecoverySheet struct {
    Format     int         `json:"format"` // 1
    Rows       [][]string  `json:"rows"`   // 8 rows: 4 key words, then the row's check word
    Final      []string    `json:"final"`  // 2 final check words
    Box        string      `json:"box"`
    Rendezvous string      `json:"rendezvous"`
    Partners   []string    `json:"partners"`
    CreatedAt  time.Time   `json:"created_at"` // when the key was generated
    Text       string      `json:"text"`       // the printable sheet
}
type RecoveryChallenge struct {
    ID        string    `json:"challenge_id"` // 32 hex, random
    Positions []int     `json:"positions"`    // 4 distinct key-word numbers, 1..32
    ExpiresAt time.Time `json:"expires_at"`
}
type RecoveryConfirmRequest struct {
    ChallengeID string   `json:"challenge_id"`
    Words       []string `json:"words"` // in the order of Positions
}
type RecoveryConfirmResult struct {
    Confirmed bool           `json:"confirmed"`
    Wrong     []int          `json:"wrong"` // positions typed wrong; never null
    Recovery  RecoveryStatus `json:"recovery"`
}
```

`Status` (§11.3) gains `Sets []Set \`json:"sets"\`` (never null) and
`Recovery RecoveryStatus \`json:"recovery"\``. These are local: labels may
appear in local answers, logs and events (they are the user's own).
`Client` gains `Sets`, `CreateSet`, `Set`, `UpdateSet`, `DeleteSet`,
`Recovery`, `RecoveryInit`, `RecoverySheet`, `RecoveryChallenge`,
`RecoveryConfirm`. Event kinds gain `sets` and `recovery`.

#### 19.4.2 CLI

| Command | Behaviour |
|---|---|
| `bwf set create --label L --source P [--source P]... [--exclude PAT]... [--to FRIEND]... [--all-friends] [--every D] [--at HH:MM] [--jitter D] [--keep-daily N] [--keep-weekly N] [--keep-monthly N] [--keep-yearly N] [--paused] [--json]` | creates a set. Without `--to`/`--all-friends` it prints that the set is home only. The first set also prints that a household key was created and that the sheet must be saved (`bwf recovery show`) |
| `bwf set list [--json]` | columns `ID` (first 8 hex), `LABEL`, `SOURCES`, `GOES TO` (names, "all friends" or "home only"), `SCHEDULE`, `PAUSED`; then the recovery warning if set |
| `bwf set show REF [--json]` | every field, the local repository path, each destination with its `added_at` |
| `bwf set edit REF [flags of create] [--no-excludes] [--home-only] [--all-friends=false] [--pause] [--resume] [--json]` | repeated `--source`, `--exclude` and `--to` **replace** their lists; the CLI GETs the set first only to print what changed |
| `bwf set delete REF [--json]` | removes the definition and prints what is kept (§19.4.1) |
| `bwf recovery [status] [--json]` | `RecoveryStatus` |
| `bwf recovery init` | creates the key, then prints the sheet (as `show`) |
| `bwf recovery show [--json]` | prints `Text` (or the `RecoverySheet` JSON) |
| `bwf recovery confirm [--json]` | asks for a challenge, prompts on stderr ("Word 7 (row 2, word 3):") and reads one word per line from **standard input**; words are never taken from argv. Prints "Confirmed." or the wrong positions (exit 1) |

Aliases: `bwf sets` for `bwf set`, `set ls` for `set list`, `set rm`
for `set delete`. Relative `--source` paths are made absolute against the
current directory by the CLI (the API takes only absolute paths).

`D` is a Go duration or `<n>d` (as the alert flags). `bwf status` adds one
line "Backup sets: N (M with friends)" and the recovery warning.
`bwf partner REF` (§18.4) shows, per repository, the set's label for my
sets, "not there yet" for `missing`, "no longer sent there" for `orphan`
(§19.7).

### 19.5 Multi-set storage on the storing box [S1]

#### 19.5.1 Layout

```
<data>/repos/<pairing_id>/                  the area; also the "default" repository (M4, unchanged)
<data>/repos/<pairing_id>/config, data/, index/, keys/, locks/, snapshots/   default's files
<data>/repos/<pairing_id>/sets/<set_id>/    one set repository (config, data/, ...)
```

Served at `[tunnel]:8000/sets/<set_id>/`; the default repository stays at
`/`, so the forwarder, `repo_url` and bring-your-own restic are unchanged
(`rest:http://127.0.0.1:8431/sets/<set_id>/` also works through the
forwarder).

**Why `sets/<set_id>/` rather than product-model §6's
`<pairing_id>/<set_id>/`.** Both are collision-free today: restic's
repository root holds only `config` and the five type directories, and
rest-server's router accepts only `/`, `/config` and
`^/(data|index|keys|locks|snapshots)/([0-9a-f]{64})?$`, so neither
`sets` nor a 32-hex name can be a restic path. `sets/` is chosen because
it reserves **one** fixed name instead of a pattern: the rule "everything
under `/sets/` belongs to the set router, nothing else does" is a single
prefix test, and it stays true if a future restic adds a root entry that
happens to be hex. This departs from the text of product-model §6 and the
`DECISIONS.md` summary (which say `repos/<pairing_id>/<set_id>/`); the
layout was not an owner decision, but it is flagged for the owner.

**Isolation (plan §4, §15.4) is unchanged:** the area is still chosen by
the TCP source address only; the URL can choose only a set id inside the
caller's own area, and a set id is exactly 32 characters of `[0-9a-f]`,
so it cannot contain `/`, `.` or anything else that leaves `sets/`.

#### 19.5.2 Routing (`storage.Repo.ServeHTTP`)

`Repo` keeps its M4 meaning of "one partner's area" (`Service.Add`,
`Service.Repo(id)` and `Repo.Dir()` are unchanged). For a request whose
`URL.Path` is `/sets` or starts with `/sets/`:

1. Split `/sets/<sid>[/<inner>]`. `<sid>` not exactly 32 lowercase hex →
   `404`, nothing touched. The inner path is `/` + `<inner>` (`/` when
   empty).
2. The set is served (its directory exists and is registered): the
   request, with its path replaced by the inner path, goes through the
   same wrapper as M4 (config handled by bwf, quota reservation before
   rest-server, body stall timeout, `411`/`413`/`507`) and then to that
   set's own rest-server handler (`repo.New(<area>/sets/<sid>, ...)`).
3. The set does not exist: **only** `POST` of inner `/` with
   `create=true` (restic init) or `POST` of inner `/config` (a mirror's
   first upload) creates it. Every other request for a missing set →
   `404` without touching the disk. (This check must come before
   rest-server: its `saveBlob` creates missing parent directories, so an
   unknown set reaching a handler would be created by any upload.)
   **A creating request that is refused creates nothing**: everything
   that can refuse it is checked before the set's directory is made, in
   this order: the cap (the area already has `MaxSetsPerPartner` sets →
   `403`, `text/plain`, "bwf: this box already stores 15 backup sets for
   you, the most it allows"); for `POST /config` the declared length
   (`411` without one, `413` above `MaxConfigSize`), the quota
   reservation (`507`) and the whole body (`400` when it is cut short);
   for `create=true` a reservation of one allocation unit as a room check
   (`507` when not even 4 KiB is free, so a partner with quota 0 or a full
   quota cannot make set directories). Only then, under the area's set
   mutex (which checks the cap again), create `<area>/sets/` and
   `<area>/sets/<sid>/` (0700), register a handler, and store the config
   or serve the init as in step 2. Without this order a refused request
   would keep its set's slot for as long as the directory exists
   (§19.5.3).
4. **Empty set directories are removed at `Add`.** A set directory that
   holds no file at all, only empty directories, is deleted when the
   area is added (bwfd start, before anything is served), and `sets/`
   too when nothing is left in it. It comes from a restic init whose
   config upload then failed (say `507`), or from a creation cut off by a
   crash (the temporary files of interrupted uploads under `sets/` are
   deleted first, so a set whose only file was one is empty); deleting
   it loses nothing and gives its slot back. While bwfd runs such a set
   keeps its slot. `Service.RemoveDirIfEmpty` likewise deletes an area
   that holds no file, only empty directories. This is the storing box
   tidying directories bwf itself made; no partner request deletes
   anything, so append-only (plan §15.5) is untouched. **For the owner**
   (an addition beyond the review's fix).

Every other path goes to the default handler as in M4; it never sees a
`/sets` path. The policy (append-only, quota) is per area: `SetAppendOnly`
switches every repository of the area. Locks stay deletable everywhere.
The 32-connection limit stays per partner.

#### 19.5.3 Cap

*(Superseded by §23.5: the cap is `Policy.MaxSets` = L = min(`settings.max_sets_per_friend`, callerMax − 1), checked at creation only (lowering keeps existing sets served); the area serves up to `storage.MaxSetsCeiling` (1024))*

```go
package storage
const DefaultRepoID     = "default"
const SetsDir           = "sets"
const MaxSetsPerPartner = 15 // control.MaxRepositories (16) minus "default"
func ValidSetID(id string) bool
```

The cap **includes** `default`: a status report lists `default` plus at
most 15 sets, which is `control.MaxRepositories`, the most an M5 or later
client accepts. `state.MaxSetsPerPartner` (the owning box's limit per
friend, §19.3.2) is the same 15. Sets are counted by their directories:
at `Add`, the valid set directories under `sets/` that hold at least one
file are registered (sorted; empty ones are removed, §19.5.2 step 4;
any beyond 15, which only a hand edit can make, are logged at Warn and
not served); entries with invalid names are ignored and logged once. A
set that holds a file never stops counting while its directory exists, also after its
owner deleted the definition or removed that friend as a destination
(storage is append-only until S3).

**Consequence: until S3, a friend stores at most 15 set ids for a
partner over the pairing's whole life**, not 15 at a time: a deleted
set keeps its slot (and its bytes) on every friend it reached. The owning
box therefore counts, for its per-friend check on set create and edit
(§19.4.1), `SetsFor(P)` **plus** the `orphan` ids in P's last report
(§19.7) when a report is in memory, **for a friend P named in the set's
`destinations`**. For an `all_friends` set it counts only `SetsFor(P)`
for every friend: one friend whose box is full must not block a choice
made for the whole household (the owner decision says `all_friends` also
covers future friends), so the set is accepted and only that friend
refuses it. Without a report it counts only `SetsFor(P)` in either case.
Whenever the report is not counted, the storing box's `403` is the final
word: S2's mirror shows it on that destination alone as `set_limit`
("Bob's box already holds 15 of your backup sets, including deleted
ones; no more can go there until deletion is supported") and raises the
`set_limit_reached` warning (my_data). (S1 has no mirror, so nothing
shows it yet.) Re-adopting a deleted set (§19.12) reuses its slot. **For
the owner.**

#### 19.5.4 Accounting

One ledger per area, as in M4 (quota, `MaxFiles(quota)`, reservations,
generation), **plus a sub-count (charge and files) per repository**.
Every handler's `BlobMetricFunc` and the config writes commit to the area
total and to their repository's sub-count; reservations are area-wide.
The walk (`scan`, at `Add` and on `Rescan`) still walks the whole area
once and attributes each file: under `sets/<valid id>/` to that set,
under `sets/` otherwise to the total only, anywhere else to `default`.
`setIfUnchanged` replaces the total and every sub-count together.
Therefore quota and file allowance are enforced **per pairing, summed
over all of that partner's repositories**, and two sets cannot together
exceed the quota (`TestSetsShareQuota`) or the file allowance
(`TestSetsShareFileAllowance`, §19.15).

Directories are not charged, as in M4: a restic repository has a fixed
set of them (rest-server creates 261 at init and accepts no others). An
area holds at most 16 repositories, so a partner can make at most
16 × 262 directories plus `sets/` (about 4200 inodes), against about 262
in M4; and only while at least 4 KiB of its quota is free (§19.5.2
step 3).

```go
// Status of one repository. UsedBytes and Files are this repository's
// own; QuotaBytes and MaxFiles are the area's (the same in every entry).
type Status struct {
    ID             string
    UsedBytes      uint64
    Files          int64
    QuotaBytes     uint64
    MaxFiles       int64
    Initialized    bool
    LastSnapshotAt time.Time // per repository, with its own snapshot cache
    AppendOnly     bool
}
type AreaStatus struct {
    UsedBytes    uint64   // everything the partner stores here: what the quota limits
    Files        int64
    QuotaBytes   uint64
    MaxFiles     int64
    Repositories []Status // "default" first, then the sets by id
}
func (r *Repo) Status() AreaStatus // replaces M5's Status() Status
func (r *Repo) UsedBytes() uint64  // unchanged: the area total
func (r *Repo) SetIDs() []string   // served set repositories, sorted
```

### 19.6 Control status additions (control version 1) [S1]

*(§23.5.2: the listing is cut to the caller's `max_repositories` (16 when absent), `default` first)*

`GET /v1/status` lists every repository the caller has on the answering
box: `default` first, then its sets, **ids only** (the storing box never
knows a label). Two top-level fields are added; readers ignore unknown
fields, so the control version stays 1.

```json
{
  "total": {"used_bytes": 2097152, "quota_bytes": 500000000000, "files": 411, "max_files": 7629394},
  "max_sets": 15,
  "repositories": [
    {"id": "default", "used_bytes": 0, "files": 0, "quota_bytes": 500000000000, "max_files": 7629394,
     "repo_initialized": false, "last_snapshot_at": null, "append_only": true,
     "prune_window_until": null, "grace_until": null},
    {"id": "0d3c5e7a9b1f2d4c6e8a0b2d4f6a8c0e", "used_bytes": 2097152, "files": 411, "...": "as above"}
  ]
}
```

```go
type StatusTotal struct {
    UsedBytes  uint64 `json:"used_bytes"`
    QuotaBytes uint64 `json:"quota_bytes"`
    Files      int64  `json:"files"`
    MaxFiles   int64  `json:"max_files"`
}
type StatusResponse struct {
    Total        *StatusTotal `json:"total,omitempty"`    // nil from a partner older than M5b
    MaxSets      int          `json:"max_sets,omitempty"` // set repositories the partner stores per friend; 0: an older partner that stores none
    Repositories []RepoStatus `json:"repositories"`
}
// Totals returns Total, or for an older partner: the sum of the entries'
// used_bytes and files, and the first entry's quota_bytes and max_files.
func (r StatusResponse) Totals() StatusTotal
```

- In each entry `used_bytes` and `files` are that repository's own;
  `quota_bytes` and `max_files` are the pairing's (unchanged meaning:
  "the space the answering box offers the caller"), repeated in every
  entry. **Never add up the entries' quotas.** (M5's `healthInfo` does,
  which would show N times the quota and a false `quota_mismatch`; S1
  fixes it.)
- `total.used_bytes` can exceed the sum of the entries (files under
  `sets/` outside any valid set, only possible by hand).
- An M5 client talking to an M5b box sees one entry unless it created
  sets itself through its forwarder; M5 clients accept 32-hex ids.
- Client checks are unchanged (at most 16 entries, ids
  `[a-z0-9_-]{1,64}`, no duplicates).

### 19.7 Daemon: status aggregation and alerts over every repository [S1]

**Known repositories** (all durable state is keyed only by these, so it is
bounded by this box, never by what a partner reports):

- `my_data` for pairing P: `default` plus `state.SetsFor(P)` (at most 16).
- `their_data` for P: `default` plus the set ids served in P's area on
  this box (at most 16, by the storage cap).

**Local view** (`Partner`, §18.4; no new top-level keys, so the §18.4
key-name invariants hold):

- `DataView` gains `Files int64 \`json:"files"\``, `MaxFiles int64
  \`json:"max_files"\`` and `MaxSets int \`json:"max_sets,omitempty"\``
  (my_data: from the report). `quota_bytes`, `used_bytes`, `files` and
  `max_files` are the pairing's totals (`Totals()` for my_data;
  `AreaStatus` for their_data).
- `RepoStatus` gains `Label string \`json:"label,omitempty"\`` (my_data
  entries that are my sets), `Missing bool \`json:"missing,omitempty"\``
  (my_data: a set this box sends there that the report does not list yet;
  added by this box with zero usage, the pairing's quota and allowance,
  `repo_initialized` false, and, since the M6 review, the set's `mirror`
  state like a reported set: a round may have copied it after the
  report) and
  `Orphan bool \`json:"orphan,omitempty"\`` (my_data: a reported set id
  that is not one of `SetsFor(P)`: a deleted set or a removed
  destination, whose data stays there until S3). Set entries get
  `repo_url` `rest:http://<forwarder>/sets/<id>/`. Each entry still has
  exactly one key containing `initialized`.

**Warnings** (§18.4) change:

- `quota_high` becomes pairing-wide (`repository` ""), on the totals.
- `not_initialized` for `default` is not shown on a side that has a set
  repository (my_data: `SetsFor(P)` is not empty; their_data: the
  partner has a set here, or, since the M6 review, the partner's report
  has `max_sets` > 0, so its bwf backs up with sets): a household that uses only sets never
  initialises `default`. No `not_initialized` warning for a `missing`
  set (S2 adds the mirror's own state) nor for an `orphan` one (it is no
  longer sent there). A set's `not_initialized` warning names my set by
  its label, a partner's by the first 8 hex digits of its id.
- New `sets_unsupported` (my_data, `repository` ""): this box sends sets
  to P and P's report has `max_sets` 0: "<name>'s bwf does not store
  backup sets yet (it runs an older version): your sets are not copied
  there."

**Alerts** (§18.5) change:

| `condition` | repository | Change in M5b |
|---|---|---|
| `quota_my_data`, `quota_their_data` | `""` (was `"default"`) | evaluated on the pairing totals; my_data uses the smaller of `Totals().QuotaBytes` and `quota_received_bytes` as before. Hysteresis unchanged |
| `snapshot_old` | each known my_data id | for a set, with no snapshot it counts from the later of the destination's `added_at` (with `all_friends`: `all_friends_since` or the pairing's `created_at`) and `first_connected_at`. For `default`: as M5, but **off** while `SetsFor(P)` is not empty and `my_data/default` was never seen initialised |
| `not_initialized_my_data`, `not_initialized_their_data` | each known id of that side | as M5 (only after it was seen initialised) |

- A known repository **missing from a report** reads as "not
  initialised, no snapshot" (the worst case), so a partner still cannot
  clear an alert by leaving an entry out, and a set the partner never
  created raises `snapshot_old` after the threshold. (Every bwf since M5
  lists `default` whenever it answers, so for `default` this is M5's
  behaviour.) With no report at all, the readings are unknown, as in M5.
- **S1 on its own** sends nothing to friends (the mirror is S2): every
  set with friends shows as `missing` in my_data and raises
  `snapshot_old` once the threshold has passed since `added_at`. That is
  correct (there is no off-site copy) and is why S1 is not released
  alone.
- **Ids that stop being known** (the set was deleted, the destination
  removed, `all_friends` turned off, a set directory vanished from this
  box): in the same evaluation, every active alert for that pairing, side
  and repository reads **off** (one "cleared" notice each, whose message
  says why, e.g. "Resolved: Photos is no longer sent to Bob."), and its
  `initialized_seen` entry is removed in the same state write. The
  messages: a set still defined, "Resolved: <label> is no longer sent to
  <name>."; a deleted set (its label is gone with the definition),
  "Resolved: your backup set <8 hex> was deleted on this box; it is no
  longer sent to <name>."; their_data, "Resolved: <name>'s backup set
  <8 hex> is no longer on this box.". `initialized_seen` entries that are
  not `my_data/<known>` or `their_data/<known>` are removed too. While
  P's area is not served (storage not running) the their_data side is
  not known and is left alone.
- Messages for my sets name the label ("Your backup set "Photos" has no
  snapshot on Bob's box for 7 days."); the label goes to the user's own
  alert destinations, never to a friend. their_data messages name a set
  by the first 8 hex digits of its id. The webhook body is unchanged
  (`repository` carries the id).

### 19.8 Privacy: labels never reach a friend [S1 harness, S2 extends]

Requirement: a set label appears nowhere on the wire to a friend (control
calls, storage requests, the forwarder) and never in plaintext on a
friend's disk. By construction in S1 nothing about a set except its id is
sent; S2's mirror sends only ids, restic object names and ciphertext (the
label travels inside restic's encrypted snapshot, §19.10).

Test hook (no flag or variable sets it):

```go
// daemon.Config gains:
//   TunnelConnHook wraps every TCP connection inside the tunnel, both
//   those this daemon dials (control client, liveness, status polls,
//   forwarder splices, S2's mirror) and those it accepts (control server
//   on 8001, storage service on 8000, through a wrapped listener), so a
//   test can record every plaintext byte the box sends to its partners,
//   requests and answers alike.
TunnelConnHook func(partner netip.AddrPort, c net.Conn, dialed bool) net.Conn
```

`TestSetLabelPrivacy` (e2e): box A creates sets labelled with a random
marker (`bwf-canary-<16 hex>`), one to B and one `all_friends`, writes to
`/sets/<id>/` on B with real restic through A's forwarder, and lets status
polls run both ways. The marker, and its standard base64, base64url,
hex and lowercase forms, must not appear in: every byte A wrote on any
tunnel connection, dialed or accepted (hook on A), any file under B's data directory (recursive, including
`state.json` and the repositories), B's log output, and B's local API
answers (`status`, `partner`, `events`, `alerts`). S2 repeats it with the
mirror running and with the `bwf-label:` tag in the snapshots.

### 19.9 restic runner [S2]

- **Finding restic** (runtime dependency, recorded in `DECISIONS.md` by
  S2; the M8 image bundles it): `bwfd --restic PATH`, else `BWF_RESTIC`,
  else `restic` on `PATH`. At start bwfd runs `restic version`; a missing
  binary, or one older than **0.18.0** (the minimum; S2 could verify no
  older version, §19.9.1), is not fatal: box-run sets show the reason in `run.last_error`, a
  box-level warning appears in status, an event of kind `restic` is
  recorded and the log says so at Warn. Mirroring, scrub and storage need
  no restic.
- **Password:** written to the child's **standard input** (the password
  and `\n`, then stdin is closed). restic reads it there when stdin is not
  a terminal (measured with 0.18.0 for `init`, `backup`, `snapshots`,
  `check`, `forget --prune` and `restore` on a local repository and over
  `rest:`; no older version could be tested, §19.9.1). Never in argv, the
  environment or a file. (`--key-hint <id>`, passed for reads from a
  friend since the S2 review, names a key file: its 64-hex name under
  `keys/`, which the friend stores and sees anyway; it is not a secret.)
  The child's
  environment is built from scratch (`PATH`, `HOME`, `TMPDIR`,
  `RESTIC_CACHE_DIR=<data>/cache/restic`); no `RESTIC_*` variable of
  bwfd's own environment is passed on. No command that reads anything
  else from stdin is ever used. A test checks that the password is not in
  the child's `/proc/<pid>/cmdline` or `environ` (Linux) nor in any log.
- **Repository:** `<data>/sets/<id>/repo` (restic local backend), created
  with `restic init` (repository format 2) before the first backup.
  `<data>/sets/` is 0700.
- **Backup:** `restic -r <repo> backup --json --host bwf --tag bwf-set
  --tag bwf-label:<base64url(label), no padding> --exclude=<data dir>
  [--exclude=<pattern>]... -- <sources...>`. `--host` is fixed so a
  replaced box continues the same history. restic exit 3 (some files
  unreadable, snapshot written) is success with a warning; any other
  non-zero exit is a failed run.
- **Schedule:** slots at `at` local time plus whole multiples of the
  interval within a day (intervals that divide 24 h), or every
  `interval/24h`-th day counted from `created_at`'s date (2..7 days); each
  run starts at its slot plus a delay in `[0, jitter)` (S2: derived from
  SHA-256 of the set id and the slot, so it is spread like a random one
  but `run.next_run_at` does not move when bwfd restarts). A
  box that was off runs once at start if the last success is older than
  the interval (no burst of missed slots). Paused sets do not run. At most
  one restic process per set, and one backup at a time per box.
- **Retention:** after the first successful backup of each day, `restic
  forget --prune --group-by '' --keep-daily N --keep-weekly N
  --keep-monthly N --keep-yearly N` (one repository per set, so all its
  snapshots form one group; measured with 0.18.0: `--group-by ''` groups
  snapshots of different hosts and tags together). Prune runs under the set's **exclusive**
  lock (§19.10). `restic check` weekly, and with `--read-data-subset=5%`
  monthly (provisional).
- **Per-set run status** (S2 adds `sets[].run` to v3 and `Set.Run`):

```go
type SetRun struct {
    State         string    `json:"state"`          // "idle" | "waiting" | "running" | "paused" | "unavailable"
    NextRunAt     time.Time `json:"next_run_at,omitzero"`
    LastRunAt     time.Time `json:"last_run_at,omitzero"`
    LastSuccessAt time.Time `json:"last_success_at,omitzero"`
    LastError     string    `json:"last_error,omitempty"`  // restic's own message, never the password
    Snapshots     int       `json:"snapshots"`
    SizeBytes     uint64    `json:"size_bytes"`            // the local repository on disk
}
```

  Endpoints: `POST /v1/sets/{ref}/run` (start a backup now; `409` while
  one runs); CLI `bwf set run SET`. New alert `backup_old` per set (no partner): no local
  success for `snapshot_max_age_s`; S2 adds a per-set health record to v3
  for it, bounded by `MaxSets`.

#### 19.9.1 As built (S2)

- **Minimum restic is 0.18.0**, not 0.16.0: 0.18.0 is the only version
  verified (password on stdin for `init`, `backup`, `snapshots`, `check`,
  `forget --prune`, `restore`, over the local backend **and over `rest:`**
  through bwf's own storage service; `--no-lock` reads; exit codes 3, 10,
  11, 12). An older version could not be obtained to test here, and the
  runner relies on `--json` exit_error messages and the exit codes of
  0.17+. `restic.MinVersion` holds it; lowering it needs those tests
  re-run against the older binary. **For the owner** (§19.17 item 19).
- Finding restic: `daemon.Config.ResticPath` (`bwfd --restic`), else
  `BWF_RESTIC`, else `restic` on `PATH`, read by the daemon at start and
  again (at most every 10 s) when a run is asked for while it is
  unavailable. `Status.Restic` = `{available, path, version, source
  ("flag"|"env"|"path"), error}`; with backup sets and no usable restic,
  `Status.Warnings` (new, box-wide, never null) holds
  `restic_unavailable`. Each set then shows `run.state` "unavailable"
  with the reason in `run.last_error`, `POST .../run` answers `409` with
  the reason, the log has a Warn and an event of kind `restic` is
  recorded (again when it changes).
- Before every backup: `<data>/sets` is created 0700, the repository is
  initialised if it has no `config`, and a plain `restic unlock` removes
  stale locks (a restic killed mid-run leaves an exclusive lock that
  makes every later command exit 11; plain `unlock` removes only stale
  ones). On shutdown restic gets SIGINT, then SIGKILL after 10 s.
- **The data directory is never in a snapshot** (it holds the household
  key and every partner's data). `daemon.New` makes `Config.DataDir`
  absolute. Before each backup bwfd writes `<data>/.bwf-data-directory`
  (0600, first line `bwf data directory: never backed up`; a failed
  write fails the run) and passes
  `--exclude-if-present=.bwf-data-directory:bwf data directory: never backed up`,
  so restic leaves the directory out however a source reaches it
  (through a symbolic link, or a source path through a linked parent).
  `--exclude=<data dir>` (metacharacters escaped), and the same for the
  path with symbolic links resolved when it differs, follow; then the
  set's own excludes.
- **Sources.** A source that is itself a symbolic link is refused when
  the set is created or edited (`400`, "is a symbolic link; restic would
  save only the link, not the files. Give the real path: X"); one that
  becomes a link later fails the backup with that message. A source
  missing at backup time (an unmounted disk) is not an error: restic
  skips it (with another source present it exits 0, printing
  `<path> does not exist, skipping` as plain text even with `--json`;
  measured with 0.18.0), and bwfd checks the sources itself before the
  run as well.
- **Warnings of a successful backup.** `run.warning` (persisted, at most
  2000 bytes) names the missing sources and the count of files restic
  could not read with the first one (from the JSON `error` items on
  stderr); `run.missing_sources` (at most 32, the source limit) lists them. They are
  replaced by the next successful backup. The event says "done with
  warnings". `Set.Warnings` adds `source_missing` (and the per-set alert
  `source_missing`, no partner, on while the last successful backup
  skipped a source) or, for unreadable files only, `backup_partial`.
- **Checks.** A failed `check` or read check is kept in
  `run.check_error` / `run.read_check_error` (its `last_*_at` is not
  advanced, so it runs again after the next backup), shown as the
  `check_failed` warning and raised as the per-set `check_failed` alert;
  a clean check clears it.
- **Postponed retention.** When retention is due but left to the next
  backup (an earlier mirror round still holds the set), the first such
  time is kept in `run.prune_postponed_at` (with an event); a successful
  retention clears it; after 24 h the set shows `retention_postponed`.
- **Locks.** One restic per repository (`op`) and one backup per box
  (the backup slot). A run takes the backup slot, then tries the set's
  `op`; when the set is busy (a local restore, a listing) it gives the
  slot back and tries again a second later, so a held set never stops
  the other sets' backups.
- **Set labels are visible in argv** (`--tag bwf-label:<label>`) to
  local users who can list processes: restic 0.18 cannot read tags from
  a file. The label is the user's own text and no secret; passwords are
  only ever on stdin (§19.9). **For the owner.**
- Run status `sets[].run` in state v3 (all optional, a slice 1 file loads
  unchanged): `last_run_at`, `last_success_at`, `last_error` (at most
  2000 bytes), `snapshots`, `size_bytes` (files under the repository),
  `last_prune_at`, `last_check_at`, `last_read_check_at`,
  `local_corrupt`, `local_corrupt_at`, `mirrors` (§19.10.1),
  `active_alerts` (the set's own alerts, also listed by `GET /v1/alerts`
  with `partner_id` and `partner` ""). `Set.Run` adds to the §19.9
  fields: `warning` (missing sources, unreadable files), `operation`
  ("backup", "forget", "check"), `last_prune_at`, `last_check_at`,
  `last_read_check_at`, `local_corrupt`, `check_error`,
  `read_check_error`, `prune_postponed_at`. State adds `warning`,
  `missing_sources`, `check_error`, `read_check_error`,
  `prune_postponed_at`. `Set.Warnings` (never null) holds
  `restic_unavailable`, `backup_old`, `local_corrupt`,
  `set_limit_reached`, `source_missing`, `backup_partial`,
  `check_failed`, `retention_postponed`, `mirror_damaged` and the
  informational `mirrors_grow` (every set that goes to a friend).
- Retention runs after the first success of a local day other than the
  set's creation day (`latest(last_prune_at, created_at)` is on an earlier
  day). It needs the set's exclusive lock, so on such a run the mirror
  rounds start after the retention, not after the backup; when an
  earlier round of the set still runs after 2 minutes the retention is
  left to the next backup (a first copy can take days) and the checks
  still run. `check` runs when `latest(last_check_at, created_at)` is 7 days
  old, `check --read-data-subset=5%` when `latest(last_read_check_at,
  created_at)` is 30 days old, both after a backup, under the set's lock.
- A paused set has no scheduled runs but `POST .../run` runs it (the
  user asked). An interrupted backup is recorded as failed ("the backup
  was interrupted: bwfd stopped while it ran").
- `backup_old`: on when `now - (last_success_at, or created_at without
  one) >= snapshot_max_age_s` and the set is not paused; the message
  names the label and the last error. `repository` is the set id, no
  partner (`partner_id` ""). Deleting a set queues the "cleared" notices
  of its active alerts in the same state write.
- Creating a household key (first set, `POST /v1/recovery/init`) is
  refused with `409` while `<data>/sets/<id>/repo/config` exists for any
  id: the message points to `bwf recovery import`.

### 19.10 Mirror engine [S2]

Copies each box-run set's local repository to each of its destinations
over the tunnel's storage API (rest-server protocol, prefix
`/sets/<id>/`, §19.5), dialled like the forwarder (`dialStorage`, only
while `tunnelUp`). No password is involved.

- **Capability:** only to a partner whose status report has `max_sets` >
  0; otherwise the destination shows "…runs an older bwf that cannot
  store backup sets" and the `sets_unsupported` warning (§19.7).
- **Rounds:** after each successful local backup or prune, on connect,
  and hourly; one worker per destination, sets in turn, at most 2
  uploads at once (the friend allows 32 connections per partner, shared
  with bring-your-own restic).
- **Under the set's shared lock;** the local prune takes it exclusively,
  so a prune never deletes a file a round has listed.
- **Listing order** (local directory reads): `snapshots/` → `index/` →
  `data/` → `keys/` → `config`. Because restic writes packs, then
  indexes, then the snapshot, everything a listed snapshot needs is
  already on disk when the later listings run, even while a backup is
  adding files.
- **Only object names are listed:** in `snapshots/`, `index/`, `keys/`
  and `data/<2 hex>/`, a file counts only if its name matches
  `^[0-9a-f]{64}$`, plus `config` at the root. Everything else is
  ignored without a read, an error or an alert: above all restic's own
  in-progress files, which restic 0.18's local backend writes as
  `<64 hex>-tmp-<n>` in the same directories while a backup runs
  (measured: 8 such files seen under `data/` during a 300 MB backup), and
  stray files such as rest-server's `.rest-server-temp`. A listed file
  that is gone when it is read (renamed or removed meanwhile) is skipped
  for this round, not counted as corrupt. S2 test: a mirror round during
  a local backup reports no `local_corrupt`.
- **Remote listing:** `GET /sets/<id>/<type>/` with `Accept:
  application/vnd.x.restic.rest.v2` (names and sizes). `404`: the set is
  not there yet → `POST /sets/<id>/?create=true`.
- **Config:** if the remote has one, it must be byte-identical to the
  local one, else the round stops with an error (never overwritten).
- **Copy order:** `config` → `keys/` → `data/` → `index/` →
  `snapshots/`, only files missing remotely, so the mirror is a valid
  repository at every step. `locks/` is never copied.
- **Hash first:** each listed object file is read and its SHA-256
  compared with its name before it is sent (re-read for sending; the file is immutable). A
  mismatch is local corruption: skipped, counted, an event and an alert
  (`local_corrupt`, per set), and `restic check` is suggested. The
  friend's rest-server checks the hash again on receipt.
- **Answers:** `200` done; `403` on an object upload: already there
  (confirmed by `HEAD` and size); `507`: the round stops for that
  destination with `quota_full` (the my_data quota alert reports it);
  other errors back off (30 s doubling to 1 h).
- **No deletes are propagated** until S3: mirrors only grow. A local
  prune repacks data into new packs, which are uploaded while the old ones
  stay, so a mirror can grow well beyond the local repository and needs
  quota for that; the quota alerts are the signal. A mirror stays a
  valid repository throughout: old indexes still point at packs that are
  still there.
- **Per-destination lag** (S2 adds `last_mirrored_at` per destination to
  v3; the rest is in memory): `last_round_at`, `last_complete_at` (a
  round that found nothing missing), `newest_snapshot_mirrored_at`,
  `files_behind`, `bytes_behind`, `repaired_files` (files the friend had
  lost and the round uploaded again), `last_error`. Shown in
  `Set.Destinations[]` and in `my_data` entries.
- **Labels for recovery** travel **inside restic's own format**: the
  `bwf-label:<base64url(label)>` tag of every snapshot (§19.9), encrypted
  by restic with the set's password, which is derived from the household
  key. So a recovery with the sheet reads the label from the newest
  snapshot, and no bwf-specific file is ever written into a mirror (none
  for the storing box to accept, count, scrub or route, and nothing that
  could confuse restic). A rename shows from the next snapshot on. A
  separate encrypted label file was considered and rejected for those
  reasons. (A file in the repository root is ignored by restic `check`,
  measured with 0.18.0, but is not reachable through the REST protocol.)

#### 19.10.1 As built (S2)

- **Stage barrier.** A stage of the copy order starts only when every
  file of the earlier stages is on the friend, or was skipped as locally
  damaged or vanished. Any failed upload (an error answer or no answer)
  ends the round before the next stage. So an index is never sent before
  the packs it names, nor a snapshot before its indexes. Extra packs that
  no index names yet (a round stopped inside `data/`) are harmless to
  restic (`check` reports them as additional, exit 0; measured). A pack
  skipped as damaged does not hold back the later stages: the copy is
  then exactly as damaged as the local repository, which restic check
  reports on both, and the rest of the round still protects everything
  else.
- **Config.** `GET config` first: equal bytes go on; other bytes stop the
  round ("the friend holds a different repository config for this set",
  nothing overwritten); `404` → `POST ?create=true` (`403` there:
  `set_limit`; `507`: `quota_full`) then `POST config` (`403` there: the
  config is read again and compared, or `set_limit` if still absent).
- **Object answers.** `200` done; `403` → `HEAD`: there with the same
  size counts as done, with another size is reported (the friend's copy
  is damaged and cannot be replaced until S3); `507` stops the round
  (`quota_full`); anything else backs off. The remote listing is filtered
  to 64-hex names and compared by name and size.
- At most 2 uploads at once per destination; Content-Length is always
  set. Rounds hold the set's shared lock; forget --prune the exclusive
  one.
- **Per-destination state:** `Set.Destinations[].mirror` (and
  `my_data.repositories[].mirror` for a set this box sends there):
  `{state ("idle"|"copying"|"waiting"|"error"|"quota_full"|"set_limit"|
  "unsupported"|"damaged"), last_round_at, last_complete_at,
  newest_snapshot_mirrored_at, newest_snapshot_mirrored, files_behind,
  bytes_behind, repaired_files, remote_damaged, remote_used_bytes,
  last_error, next_round_at}`. `last_complete_at` is a round that ended
  with nothing missing and nothing damaged, here or on the friend; it
  stays zero while the friend is full.
  Persisted in `sets[].run.mirrors[]`: `pairing_id`, `last_mirrored_at`,
  `newest_snapshot_mirrored_at`, `newest_snapshot_mirrored` (written when
  the newest snapshot changes, otherwise at most every 10 minutes);
  `RemovePairing` strips them.
- **Quota.** While a set's copy on a friend is in `quota_full`, that
  pairing's `quota_my_data` alert is on (when quota alerts are on) with a
  message naming the set: one pack that does not fit can leave the usage
  far below the percentage, so the usage alone would not say it. The
  alert and the mirror's `last_error` say what the user can do now
  (choose fewer folders, or stop sending the set there) and that
  changing the space offered is not available yet; they no longer name
  the HTTP status or say "ask for more space" (M6 review: the quota is
  fixed at pairing until M7).
- **Local damage.** Damaged local files are counted per set
  (`run.local_corrupt`: the largest count among the set's destinations'
  last rounds that reached the end or found damage; a friend that already
  holds a file does not hash it again), with an event (once, when the count grows) and the
  `local_corrupt` alert per set (no partner). Files restic is writing
  (`<64 hex>-tmp-<n>`) and other names are never read.
- **Repairs.** Object names confirmed on the friend are remembered in
  memory; one of them missing in a later round and uploaded again counts
  in `repaired_files` and records an event.
- **Spot-check.** The friend's listing gives names and sizes only, so
  every round ends by reading back, through the friend's storage, the
  newest snapshot there and `mirror.DefaultSpotChecks` (2) random small
  objects (keys, index, snapshots) that were not uploaded in this round,
  and once a day (`mirrorPackCheckEvery`, 24 h) one random pack, each
  compared with its SHA-256 name. A mismatch or a `404` for a listed
  object is **damage on the friend**: `remote_damaged` counts it, the
  round is not complete, `newest_snapshot_mirrored` skips a damaged
  snapshot, the state is `damaged` (the error names the count; the copy
  cannot be repaired until S3, since uploads over an existing object are
  refused), the set shows the `mirror_damaged` warning for that friend,
  the pairing's `scrub_corrupt_my_data` alert is on for the set
  (whatever the friend's own scrub reports), and an event is recorded
  when the count grows. The objects found damaged are kept in memory and
  checked again by every later round while they are in the local
  repository; a later round that finds them intact (or that no longer
  has them locally, after a prune) clears it.
- **Deadlines.** Each request to the friend has one: 2 min for `config`
  and small answers, 15 min for a listing, and 2 min plus the size at
  16 KiB/s for an upload or a read (`mirror.Timeouts`). A friend that
  stops answering fails the request ("the friend did not answer in
  time") instead of holding the set's shared lock, so retention is not
  postponed for ever. A round is also cancelled when the friend's
  tunnel goes down (checked every 2 s).
- **Listings** are decoded as a stream; only names that are in the local
  listing are kept (bounded by the local repository, not by what the
  friend sends), and one entry longer than 4 KiB ends the round.
- **Rounds** run: when a set going to the friend is created or changed,
  after each successful local backup and retention, when the friend
  connects (tunnel up and a status report with `max_sets` > 0), and every
  `Timing.MirrorInterval` (1 h); a failed round is retried after
  `Timing.MirrorRetry` (30 s) doubling to `Timing.MirrorRetryMax` (1 h),
  with jitter.

### 19.11 Scrub on the storing box [S2]

- Per area, a background pass re-hashes every file whose name is a
  64-hex object id (`data/`, `index/`, `keys/`, `snapshots/`, in every
  repository of the area; not `locks/`, not `config`) and compares the
  SHA-256 with the name. Rate-limited box-wide (token bucket, default
  8 MiB/s, provisional); a full pass at most every 30 days per area
  (provisional); a pass interrupted by a stop starts again.
- A corrupt or unreadable file is **reported, not touched**: it stays
  in place, so scrub adds no deletion path and plan §15.5 holds. Because
  the storage is append-only, the owner's mirror cannot replace it (an
  upload over an existing object is `403`); the alert tells the owner to
  run `restic check` and, for a set, that the copy on that friend is
  damaged until S3.
- **Proposed for the owner, not built without approval:** self-healing
  quarantine. The storing box moves a corrupt file to
  `<data>/quarantine/<pairing_id>/<repo_id>/<type>/<name>` (not served,
  not charged, deleted after 30 days); the owner's next mirror round
  finds it missing and uploads it again. This removes a partner's file
  outside a prune window, which changes plan §15.5.
- The storing box reports no "missing" count: it cannot know what should
  be there. Missing files are found by the owner's mirror, which compares
  its local listing with the friend's at every round and uploads what is
  absent; files it had uploaded before and finds absent again are counted
  as `repaired_files` (§19.10) and recorded as an event.
- Control status entries gain `"scrub": {"last_pass_at": "...",
  "checked_files": N, "corrupt_files": N}` (`null` before the first pass).
- Alerts: `scrub_corrupt_their_data` (storing side) and
  `scrub_corrupt_my_data` (owner side, from the report), per repository;
  on when the last pass found corrupt files, off after a clean pass.

#### 19.11.1 As built (S2)

- A pass covers the repositories of an area whose last pass is older
  than `Timing.ScrubInterval` (30 days); each repository has its own
  `last_pass_at`. `Timing.ScrubRate` (8 MiB/s) is a token bucket shared by
  every pass of the box (at most one second's worth is saved up). It is
  charged with the bytes actually read plus `scrub.FileCost` (4 KiB) per
  file, so a partner's many tiny files cost what they cost and no more
  (before, a whole 256 KiB chunk was charged per read). Pairings are
  scrubbed in the order of their area's oldest `last_pass_at` (never
  scrubbed first), so a large area does not keep the others waiting
  pass after pass. A pass interrupted by a stop starts that area again.
  Unreadable files count as corrupt; files that vanish meanwhile are
  skipped.
- Results are kept in memory (the control status answers from them) and
  in `pairings[].health.scrub[]` (`repository`, `last_pass_at`,
  `checked_files`, `corrupt_files`; at most 16), written when a count
  changes or at least hourly, and loaded at start. A partner's
  `their_data.repositories[].scrub` shows this box's result,
  `my_data.repositories[].scrub` the partner's report.
- `scrub_corrupt_my_data` is unknown (no change) while the report has no
  `scrub` (before a pass, or an older partner). The storing side's
  message names the set by its id only.

### 19.12 Restore and household recovery [S2]

| Method and path | Request | Response |
|---|---|---|
| `GET /v1/sets/{ref}/snapshots?from=local\|<partner ref>` | none | `{"snapshots": [{"id","time","paths","tags_label"}]}` (from `restic snapshots --json`) |
| `POST /v1/sets/{ref}/restore` | `{"from": "local"\|<partner ref>, "snapshot": "latest"\|<id>, "target": "/abs/dir", "include": ["/path"]}` | `RestoreJob` (async; as built, one at a time per source: `local` or each friend) |
| `GET /v1/restores/{id}` | none | `RestoreJob{id, set_id, from, snapshot, target, state ("running"\|"done"\|"failed"), started_at, ended_at, error, files, bytes}` |
| `POST /v1/recovery/import` | `{"words": [42 words]}` | `RecoveryStatus`; `409` if a key or a set exists; `400` with the `SheetError` positions and rows |
| `GET /v1/recovery/remote-sets` | none | per pairing: the set ids the partner reports that this box has no definition for, each with the label and time of its newest snapshot (from the `bwf-label:` tag, read with the derived password) or an error ("cannot be opened with this household key") |
| `POST /v1/recovery/adopt` | `{"partner": <ref>, "set_id": "<32 hex>"}` | `Set`: a definition with that id, the label and sources from the newest snapshot, `destinations` [partner], `paused` true; `409` if the id exists |

- The target must be absolute, not exist or be an empty directory, and
  not be inside the data directory. From a friend, restic uses
  `rest:http://<forwarder>/sets/<id>/` (wildcard binds as loopback, §17.5)
  and the derived password on stdin.
- `import` sets `sheet_confirmed_at` (typing the whole sheet proves it).
  It accepts miscopied row check words and reports their positions
  (§19.2.3). On `FinalMismatch` alone it does not refuse at once: it
  tries the key the key words spell against the `keys/` of one of the
  partners' set repositories (through the forwarder, with the derived
  password); if restic opens it, the key is right and the answer says
  that word 41 or 42 was copied wrong; if not, `400` as for any other
  `SheetError`. `bwf recovery password` (offline) prints the password
  with a warning in that case, since it cannot test it.
- CLI: `bwf snapshots SET [--from local|FRIEND] [--json]`, `bwf restore
  SET [--from local|FRIEND] [--snapshot ID] --target DIR [--include
  PATH]... [--wait]`, `bwf recovery import` (42 words from stdin),
  `bwf recovery remote-sets`, `bwf recovery adopt FRIEND SET_ID`, and the
  offline `bwf recovery password SET_ID` (reads the sheet from stdin,
  prints that set's restic password; needs no bwfd; for restoring with
  plain restic from a copy of a mirror directory).
- **As built (S2):** `GET .../snapshots` answers `{"from", "snapshots"}`.
  Restores and snapshot lists from a friend use `--no-lock` (nothing is
  written on the friend, not even a lock, so they also work when its
  quota is full; measured with 0.18.0) and need the friend connected
  (`409` otherwise). A local restore waits for the set's lock; a local listing answers `409` while a backup, retention or check runs.
  Restore jobs live in memory (the last 20); `files` and `bytes` count
  what is in the target afterwards; `--include` paths are absolute and
  matched literally. `POST /v1/recovery/import` also answers
  `miscopied` (positions) and `notice` in `RecoveryStatus` and sets
  `sheet_confirmed_at`; it is refused (`409`) when the box has a key or a
  set. `remote-sets` needs the key (`409` without) and lists, per pairing,
  the ids in the partner's last report that have no definition here.
  `adopt` makes a paused set with the newest snapshot's paths as sources
  and its label (`"Recovered <8 hex>"` without a tag; a clashing label
  gets " (2)"), the friend as its only destination, the default schedule
  and retention. Adopting does not bring the local repository back: if
  the adopted set is resumed without one, the runner initialises a new
  local repository whose config differs from the friend's copy, and the
  mirror then stops with the config error instead of overwriting it.
  *(M7: closed; an adopted set is `fetch_needed` and resume is refused
  until a friend's copy is fetched, §22.8.)*
- **As built after review (S2):**
  - Restores and listings from a friend also pass `--no-cache`, so
    restic reads the friend's copy itself and never answers from a
    local cache of the set's own repository (both have the same id), and
    `--key-hint <id>` with the local repository's key id when this box
    has it (restic tries that key first; a wrong hint falls back to the
    other keys). `GET .../snapshots` answers `{"from", "snapshots",
    "warnings"}` (never null): the lines restic printed on stderr while
    exiting 0 (`Ignoring "<id>": failed to load snapshot ...`) and, from
    a friend, a warning when the newest snapshot this box copied there
    is not in the list. A friend restore of `latest` checks the same
    first and puts it in `RestoreJob.warnings` (omitted when empty):
    restic then silently restores an older snapshot.
  - `POST /v1/restores/{id}/cancel` (empty body) stops a running
    restore (restic gets SIGINT); the job ends `failed` with an error
    starting "cancelled"; it answers the job, `404` for an unknown id.
    `bwf restore --cancel JOB`. A restore interrupted by bwfd stopping
    says so ("interrupted: bwfd stopped").
  - One restore at a time per source (`local`, or each friend), so a
    slow friend does not block a restore from home; `409` otherwise.
    A local restore holds the set's lock while it runs; the set's
    backups wait, the box's other sets do not (§19.9.1).
  - Recovery import with only words 41 and 42 wrong tries the key the
    sheet spells (not a key from state, which the box does not have
    yet) on a partner's set repository.
- **Depends on M7 for a new box** *(done: §22.5.6)*: a new box reaches its old area on a
  friend's box only after M7's "replace device" maps its new key to the
  old pairing. Until then S2 proves the flow on a box whose household key
  and sets were removed from state with its pairing kept, and the offline
  path works from a copied directory.

### 19.13 Delayed deletion, hold and freeze [S3: reserved]

**Superseded by §21** (owner confirmed the shape on 2026-12-05). The
paragraph below describes S1 and S2 only.

Not built and not specified until the owner confirms the shape in
product-model §11.2. Until then every repository on a storing box, sets
included, stays **append-only** exactly as M4 (plan §8.1, §15.5;
`locks/` deletable), the mirror propagates no deletes, and set
definitions are deleted without deleting data. Nothing in S1 or S2 may
lift append-only. S3 will extend `control.RepoStatus`, the v3 schema
(per-pairing hold settings) and the mirror (delete propagation).

### 19.14 Configuration, constants and test hooks [S1]

- No new `bwfd` flag or variable in S1 (S2 adds `--restic` /
  `BWF_RESTIC`). `BWF_TEST_FAST_TIMERS` is unchanged.
- Constants: `storage.MaxSetsPerPartner` 15, `storage.DefaultRepoID`
  `"default"`, `storage.SetsDir` `"sets"`, `state.MaxSets` 64,
  `state.MaxSetsPerPartner` 15 (copied), the limits of §19.3.2,
  recovery challenge 4 words, 30 min, 5 attempts (unexported, daemon),
  sheet format 1 (42 words).
- `daemon.Config.TunnelConnHook` (§19.8). Tests set label, sources (a
  `t.TempDir()`) and destinations through the local API.
- **S2:** `bwfd --restic PATH` / `BWF_RESTIC` (read by the daemon) and
  `daemon.Config.ResticPath`. Test hooks: `daemon.Timing` fields
  `MirrorInterval`, `MirrorRetry`, `MirrorRetryMax`, `ScrubInterval`
  (durations) and `ScrubRate` (bytes per second, int64); zero takes the
  default; `FastTiming` sets 1 min, 3 s, 1 min, 1 min. For bwfd (no
  flags, like `BWF_TEST_FAST_TIMERS`): `BWF_TEST_MIRROR_INTERVAL` and
  `BWF_TEST_SCRUB_INTERVAL` (Go durations; the first also sets the retry)
  and `BWF_TEST_SCRUB_RATE` (bytes per second); bwfd logs a warning when
  any is set. Constants: `restic.MinVersion` 0.18.0, `restic.StopGrace`
  10 s, `mirror.DefaultUploads` 2, `scrub.DefaultRate` 8 MiB/s,
  `scrub.DefaultInterval` 30 days, check every 7 days, read check (5 %)
  every 30 days, `state.MaxRunError` 2000, `state.MaxSetAlerts` 8,
  `state.MaxScrubRecords` 16. After the review: `mirror.DefaultSpotChecks`
  2, `mirror.Timeouts` defaults (request 2 min, listing 15 min, transfer
  rate 16 KiB/s), a listing entry at most 4 KiB, `scrub.FileCost` 4 KiB,
  and in `internal/daemon` (unexported) the data directory marker
  `.bwf-data-directory`, a pack spot-check every 24 h per copy, the
  tunnel checked every 2 s during a round, a busy set retried every 1 s,
  `retention_postponed` after 24 h, at most 20 restic warning lines kept
  per command.

### 19.15 Tests [S1]

- `internal/household`: the §19.16 vectors (sheet words, check words,
  passwords); `ParseSheet` round trip for random keys; each single-word
  substitution: a key word is refused (its row or the final check), a
  row check word is accepted with its position as miscopied, a final
  word is `FinalMismatch` with the spelled key returned; four-letter
  prefixes accepted, unknown words and bad rows reported by position;
  errors and every print of `Key` never contain a key word or byte;
  `SetPassword` refuses a bad id.
- `internal/pairing`: `WordList` returns a copy; the pinned SHA-256 is
  unchanged.
- `internal/state`: `TestV2StateFileMigrates` (§19.3.3), the §9.4
  framework test now pretending schema 4,
  `TestV1StateFileMigrates` to v3, the quota-alert rewrite, round trip
  with the household key on disk but not in a printed `State`, every
  `Validate` rule (table), `RemovePairing` strips destinations, the cap
  with `all_friends` (also with no pairing: 15 accepted, 16 refused);
  `TestMigrationBackupKept` (a damaged existing backup is kept and the
  new copy goes to `.bak.1`; a rollback migrates again, keeps the
  identical backup and warns).
- `internal/storage`: routing (`/sets/<id>/...` served from its
  directory; invalid ids, `/sets`, `/sets/` and path tricks → 404 with
  the disk untouched); creation only by `?create=true` or `POST /config`
  (a data upload, `HEAD`/`GET /config` to a missing set create nothing);
  the 16th set → 403 and nothing created; `TestRefusedSetCreateLeavesNothing`
  (411, 413, a body cut short, 507 on a full quota and quota 0: no
  directory, no slot; more refusals than the cap, then 15 sets still
  fit); `TestEmptySetRemovedAtStart` (a set with no file is removed at
  `Add`, `RemoveDirIfEmpty` removes an area of empty directories and
  keeps one with files); sets registered from disk at `Add`;
  **`TestSetsShareQuota`**: two sets and `default` filling one quota,
  concurrent uploads near it get only 200 or 507, the total never
  exceeds the quota, the refused new set is not created;
  `TestSetsShareFileAllowance`: the file allowance is the area's;
  per-repository and total counts after uploads,
  deletes of locks, rescans and rescans racing uploads; append-only in
  sets (403 on deletes, locks allowed); the 32-connection limit shared;
  `Status()` lists default first and quotas equal in every entry; two
  partners' sets isolated (same set id in two areas are two
  repositories).
- `internal/control`: `total` and `max_sets` on the wire; `Totals()` for
  an M5-style answer; 16 entries accepted, 17 refused (unchanged).
- `internal/daemon`: sets CRUD and validation through the local API (each
  error case and code, unknown keys refused, refs, destinations by alias
  and name, the per-friend cap (a friend's report counts for a named
  destination, not for `all_friends`), `all_friends` rules (the 16th
  `all_friends` set with no partner is 409), source checks including the
  data directory and symlinks into it); first set creates the key (one
  event, key never in any answer but the sheet); sheet, challenge and
  confirm (wrong positions, 5 attempts, expiry, restart; the failure
  events' text exactly; the key created by `recovery init` in no log
  line);
  the recovery warning; status aggregation with sets both ways (labels on
  my_data, `missing`, `orphan`, set `repo_url`, totals not multiplied,
  no false `quota_mismatch`); alerts: pairing-wide quota on the sum of two
  sets, `snapshot_old` for a set from `added_at`, the `default`
  suppression, a set missing from a report reads as not there, deleting a
  set or removing a destination clears its alerts once and prunes
  `initialized_seen`, durable state stays bounded when a partner reports
  junk ids; `sets_unsupported` against a partner whose report lacks
  `max_sets`.
- `cmd/bwf`: `set create/list/show/edit/delete` output and `--json`;
  `recovery init/show/confirm` (words only from stdin, never echoed back
  on failure, compared as whole words); `TestCLIImports` (the binary
  links no internal package but `localapi` and `version`; from S2 also
  `household` and its imports `state`, `pairing`, `tunnel`, `echo`).
- End-to-end (`test/e2e/sets_*`, real restic 0.18.0): restic `init`,
  `backup` and `restore` to `/sets/<id>/` through the forwarder with two
  sets and `default` side by side; the storing box's status lists all
  three with the right sizes; quota shared across them; isolation probes
  aimed at another partner's `sets/` (as §17.6); `TestSetLabelPrivacy`
  (§19.8); an M5 state file upgraded in place keeps the pairing working;
  `TestHouseholdKeyNeverLeaks` covers a key made by `bwf recovery init`
  and a failed confirmation. Each e2e test process binds its forwarders
  in its own random `127.<a>.<b>.0/24`, so two runs on one host cannot
  reach each other's boxes.

### 19.16 Test vectors

Computed with a stand-alone program from the definitions above (stdlib
`crypto/hkdf`, `crypto/sha256`, the pinned word list). If an
implementation disagrees, stop and report rather than change the vectors.

Key A: bytes 0x00..0x1f
(`AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=`).

```
row 1: acorn album alley amber | torch
row 2: anchor angel ankle apple | letter
row 3: apron arrow atlas attic | angel
row 4: autumn bacon badge bagel | basket
row 5: bamboo banana barrel basket | apron
row 6: beach beaver belt bench | potato
row 7: bicycle blanket boat book | skate
row 8: bottle bowl bread brick | thunder
final: bench hawk
```

Key B: bytes 0xff, 0xfe, ..., 0xe0
(`//79/Pv6+fj39vX08/Lx8O/u7ezr6uno5+bl5OPi4eA=`).

```
row 1: zipper zebra yacht worm | sponge
row 2: wolf winter window walnut | silver
row 3: wallet wagon volcano violin | harp
row 4: valley unicorn turtle turkey | letter
row 5: tunnel tractor towel torch | fridge
row 6: tooth tomato toast tiger | wagon
row 7: ticket thunder tent tennis | angel
row 8: temple teapot taco table | fruit
final: pocket brick
```

Set passwords (`SetPassword`):

| Key | Set id | HKDF output (hex) | Password |
|---|---|---|---|
| A | `000102030405060708090a0b0c0d0e0f` | `cfb2fc1533d5a21c6d6cc396a6aca9d6450943a3448797d0194b9b3a39aca19c` | `z7L8FTPVohxtbMOWpqyp1kUJQ6NEh5fQGUubOjmsoZw` |
| A | `fedcba98765432100123456789abcdef` | `0b45f30d265baf9566c2d882df7cc7a46a78aa3a558a16b156ad16576eb5fc4c` | `C0XzDSZbr5VmwtiC33zHpGp4qjpVihaxVq0WV261_Ew` |
| B | `000102030405060708090a0b0c0d0e0f` | `56429b6d666d8f7c2917f3d43906c581b5ba8e28294b64921f089c17d7a9a3b7` | `VkKbbWZtj3wpF_PUOQbFgbW6jigpS2SSHwicF9epo7c` |
| B | `fedcba98765432100123456789abcdef` | `632f3aa68791df000de04ce5e0685b8e918d4bd9b796d8d2c7539bacad6ec888` | `Yy86poeR3wAN4Ezl4GhbjpGNS9m3ltjSx1ObrK1uyIg` |

### 19.17 Departures and additions (for `DECISIONS.md`)

Owner-approved reversals (product-model §11.1): plan §2 "No backup
engine" and plan §11 "bwf never stores or asks for the restic password"
(the box holds the household key and derives every set's password).
Partners still never receive a key; plan §8.1/§15.4/§15.5 (isolation,
append-only) are unchanged.

Additions and choices made here:

1. Layout `repos/<pairing_id>/sets/<set_id>/` instead of product-model
   §6's `repos/<pairing_id>/<set_id>/` (§19.5.1). **For the owner.**
2. Quota alerts and the `quota_high` warning become pairing-wide
   (`repository` ""), with a migration of active ones (§19.3.3, §19.7).
3. `snapshot_old` and the `not_initialized` warning for `default` are off
   for a friend that receives sets while `default` was never used
   (§19.7). Plan §10 is not marked decided. **For the owner.**
4. Sets may exist before the sheet is confirmed; the warning shows while
   any set exists (§19.2.4).
5. Set password: fixed HKDF salt and base64url without padding
   (departures from §2.1 and the §0 base64 convention, §19.2.2).
6. Recovery sheet: 42 words (row check words and two final check words)
   from the pairing word list (§19.2.3). The key words decide: row check
   words that do not match are reported, not fatal, when the final check
   words match.
7. Cap 15 sets per friend plus `default` = `control.MaxRepositories`
   (§19.5.3); 64 sets per box. A friend's last report counts toward the
   cap only for a friend named in `destinations`, not for an
   `all_friends` set, so one full friend does not block a household-wide
   choice (§19.5.3). **For the owner.**
8. Unknown keys in set requests are refused (§19.4.1).
9. A known repository missing from a report reads as the worst case
   (§19.7).
10. Labels recovered from an encrypted restic snapshot tag, not a
    separate file (§19.10). **For the owner** (the brief suggested a
    file).
11. Control status gains `total` and `max_sets`; control version stays 1.
12. Schema v3 grows additively within M5b; M7 uses v4 (§19.3.1).
    (Superseded by §20.12: M6 takes v4, M7 uses v5; and by §21.9: S3 takes v5, M7 uses v6.)
13. Provisional values for the owner: default retention 7/4/12/3, the
    daily schedule between 01:00 and 05:00, minimum restic 0.18.0 (S2; was 0.16.0), scrub
    rate and interval, the 30-day quarantine (if approved).
14. Until S3 a friend holds at most 15 set ids per partner over the
    pairing's life (deleted sets keep their slots, §19.5.3). **For the
    owner.**
15. Scrub reports corruption but does not move files; self-healing
    quarantine is proposed and needs approval because it changes plan
    §15.5 (§19.11). The storing box reports no "missing" count; the
    owner's mirror finds and re-uploads missing files instead.
16. Recovery onto a new box needs M7's replace device (§19.12). **For the
    owner.**
17. A refused creating request creates no set, a set needs 4 KiB of free
    quota to be created, and empty set directories are removed at start
    (§19.5.2).
18. The state migration backup is written atomically and never replaced;
    rolling back to M5 loses the household key and sets (§9.4, §19.3.3).

19. (S2) Minimum restic 0.18.0 instead of the provisional 0.16.0: only
    0.18.0 could be verified (§19.9.1). **For the owner.**
20. (S2) The mirror's per-friend lag alert is the existing `snapshot_old`
    per (friend, set) of §19.7; no new condition. A friend answering 507
    turns that pairing's `quota_my_data` on (§19.10.1).
21. (S2) Stage barrier with damaged local files skipped, not blocking
    (§19.10.1).
22. (S2) New alert conditions `backup_old`, `local_corrupt` (per set, no
    partner), `scrub_corrupt_my_data`, `scrub_corrupt_their_data`; new
    event kinds `restic`, `backup`, `mirror`, `scrub`, `restore`.
23. (S2) Retention skips the set's creation day; checks count from the
    set's creation (no check right after the first backup) (§19.9.1).
24. (S2) `cmd/bwf` links `internal/household` and its imports (§19
    import rules).
25. (S2) The schedule's jitter is derived from the set id and the slot
    instead of drawn at random (§19.9), so the shown next run is stable.
26. (S2) Retention waits at most 2 minutes for the set's mirror rounds
    and is otherwise left to the next backup (§19.9.1).
27. (S2 review) The data directory is kept out of every snapshot by a
    marker file and `--exclude-if-present`, besides its path and its
    resolved path; the data directory is made absolute (§19.9.1).
28. (S2 review) A source that is a symbolic link is refused (§19.9.1).
29. (S2 review) Backup warnings, missing sources, check failures and a
    postponed retention are persisted and shown; new per-set alerts
    `source_missing` and `check_failed` (§19.9.1).
30. (S2 review) The mirror spot-checks the friend's copy; a copy with
    damaged or unserved objects is `damaged`, not complete, and raises
    `scrub_corrupt_my_data` for the set (§19.10.1).
31. (S2 review) Mirror requests have deadlines, rounds stop when the
    tunnel goes down, listings are streamed and bounded (§19.10.1).
32. (S2 review) Friend reads pass `--no-cache` and `--key-hint`;
    restic's exit-0 warnings are shown (§19.12).
33. (S2 review) Restores can be cancelled and run one at a time per
    source (§19.12).
34. (S2 review) A busy set gives the box's backup slot back (§19.9.1).
35. (S2 review) Scrub charges the bytes read plus 4 KiB per file;
    pairings are scrubbed oldest first (§19.11.1).
36. (S2 review) Set labels stay visible in restic's argv; restic 0.18
    cannot read tags from a file (§19.9.1). **For the owner.**

S1 changes no item of plan §15 and no other "decided" item beyond what
product-model §11 approved. S2 does not either: mirrors stay add-only
(nothing deleted on a friend, append-only unchanged), scrub only reports,
and the one proposal that would change §15.5 (scrub quarantine, item 15)
waits for the owner.

---

## 20. M6: web UI

Plan §12.1, §15.9, §17 M6; `docs/design/product-model.md` §3 A (the
first-run path), §3 C (the Friends page) and §4 (the sheet is
mandatory); §18 (health and alerts) and §19 (sets, household key,
mirror, restore) for what the pages show. Owner: the M6 builder
(`internal/web` (new), `internal/web/webtest` (new, test helper),
`internal/daemon` (web wiring and `/v1/web`), `internal/localapi`,
`internal/state` (schema v4), `cmd/bwf`, `cmd/bwfd`). End-to-end
tests: `test/e2e/webui_*`.

**The UI is a thin client.** Every box operation goes through the local
API with `localapi.Client`, the same calls `bwf` makes; `internal/web`
holds no backup, pairing or set logic and never touches `state.json`
except through the small `AdminStore` interface (§20.13) for its own
record (password hash, wizard markers). What `internal/web` owns is what
only a browser front end needs: TLS, sessions, the admin password,
CSRF, the Host check, templates and the bring-your-own command text.

**Done when (plan §17 M6, adapted to box-run sets):** two boxes, each
set up through the browser (setup token from the log, admin password,
wizard), paired through the browser, a set created and run through the
browser, the set's copy reaches the friend, and a restore from the
friend's copy through the browser matches the source. Also: the
bring-your-own restic commands shown on the friend page work when pasted
(§20.10). Both are e2e tests (§20.15).

**Out of scope for M6** (the UI shows nothing, or one sentence "Not
available in this version yet."; no route, no API call): allow pruning,
replace device and unpair (M7; plan §9.1, §11, §9.2); grace periods
(M7); deletion hold and freeze (M5b slice 3, §19.13); devices, laptops
and the bwf app; more than one admin account; a folder browser (paths
are typed, §20.9); partner aliases (no API to set them).

### 20.1 Package layout, ownership and import rules

```
internal/web/
  web.go          Config, Server, New, Run, Handler, Info; the http.Server
  tls.go          certificate load/create/renew, fingerprint, plain-HTTP redirect listener (§20.2)
  guard.go        security headers, Host allow-list, cross-origin check, body limits (§20.4)
  auth.go         password policy, Argon2id hashing (PHC string), verify, PasswordHash type (§20.5)
  ratelimit.go    token buckets for password and token attempts (§20.5)
  session.go      in-memory sessions, cookie, CSRF tokens, recent auth, flash (§20.6)
  setup.go        setup token, first-run gate, wizard (§20.7)
  render.go       template loading (embed.FS), template funcs, page data, error pages
  pages.go        the route table, the per-route wrapper (body, session, gate, CSRF), shared helpers
  pages_auth.go   setup, login, logout, re-authentication
  pages_welcome.go the wizard (§20.7)
  pages_friends.go dashboard, friends, friend detail, invite, accept
  pages_sets.go   sets, set form, run, snapshots, restore, restore job
  pages_recovery.go recovery status, sheet, confirm, import, remote sets, adopt
  pages_settings.go settings, alert test, password change, diagnostics
  commands.go     bring-your-own restic command text (§20.10), a pure function
  templates/*.html  html/template files (§20.9)
  static/style.css, static/app.js, static/icon.svg
internal/web/webtest/  Browser and Page helpers for tests only (§20.15); never imported by non-test code
internal/daemon/web.go  starts the web server, AdminStore adapter over state, /v1/web handlers
```

The directory `internal/web` is the plan §13 name (it already exists,
empty). Templates and static files are embedded with
`//go:embed templates static`; nothing is read from disk at run time
except the certificate files (§20.2).

**Import rules (§0.2) gain:**

| Package | May import (internal) | Modules |
|---|---|---|
| `internal/web` | `internal/localapi` | stdlib; `golang.org/x/crypto/argon2` (module already required) |
| `internal/web/webtest` | `internal/localapi` | stdlib; `golang.org/x/net/html` (module already a direct dependency) |

`internal/daemon` imports `internal/web`. `cmd/bwf` does not (it talks
to `/v1/web` with `localapi`; `TestCLIImports` is unchanged). No
package other than `_test.go` files and `test/e2e` imports
`internal/web/webtest`; a test checks that `go list -deps ./cmd/bwfd`
contains neither `internal/web/webtest` nor `golang.org/x/net/html`.
**No new module.** `golang.org/x/crypto/argon2` is a new package of an
existing module (one `DECISIONS.md` line).

### 20.2 Transport: HTTPS with a self-signed certificate (decision)

> **Superseded in part by §25.1:** a device bound to loopback serves plain HTTP (no certificate); a box, and a device started with `--web-allow-remote`, keep this section.

**Decision: the web UI speaks only HTTPS**, with a certificate bwfd
creates on first start, on every bind address including loopback.
There is no plain-HTTP mode and no flag for one.

Why: the admin password, the setup token, the invite string and the
recovery sheet (which *is* the household key) all cross this listener;
the plan wants the UI on a LAN port (plan §12.1, scenario A uses it
from another machine, a phone or through Docker's port mapping, which
needs a non-loopback bind), and plan §12.1 asks for secure cookies,
whose `Secure` attribute cannot work over plain HTTP. The alternative,
HTTP on loopback by default with a LAN opt-in, would send the password
and the sheet in clear on the LAN for everyone who opts in, which is
most users, and would weaken plan §15.9 in practice. The cost is a
browser warning on the first visit; the fingerprint shown by bwfd lets
the user check it. Plan §15 is unchanged. **For the owner.**

- **Files:** `<data>/web/tls-cert.pem` (one `CERTIFICATE` block) and
  `<data>/web/tls-key.pem` (PKCS #8 `PRIVATE KEY`). The directory is
  created 0700, both files 0600, written to a temporary file in the same
  directory, synced and renamed (key first, then certificate). The key
  is a secret: never logged, never in an API answer.
- **Made by bwf:** ECDSA P-256 key; serial 128 random bits; subject
  `CN=bwf web UI, O=bwf self-signed`, issuer = subject; `NotBefore` now
  − 1 h, `NotAfter` now + 397 days; key usage digital signature, extended
  key usage server auth, `BasicConstraintsValid` true, `IsCA` false.
  SANs at creation: DNS `localhost`, the host name, `<host name>.local`,
  each `settings.web.allowed_hosts` entry; IP `127.0.0.1`, `::1` and
  every unicast address of every up interface except link-local. A
  name or address missing from the SANs only adds another reason to the
  same overridable browser warning, so the certificate is **not**
  re-created when addresses or settings change (deleting the two files
  and restarting re-creates it).
- **Renewal:** at start and every 24 h, a certificate whose subject
  organisation is `bwf self-signed` and whose `NotAfter` is less than 30
  days away is replaced by a new key and certificate (new fingerprint:
  log line, event `web`). The server takes the certificate through
  `tls.Config.GetCertificate` from an atomic pointer, so renewal needs no
  restart.
- **Your own certificate:** a user may replace both files with their own
  pair (for example from their own CA) and restart. A certificate whose
  organisation is not `bwf self-signed` is never replaced or renewed;
  when it has expired, bwfd logs a Warn at start and daily and keeps
  serving it. A pair that does not load (`tls.X509KeyPair` fails):
  if the certificate file is missing, empty or bwf-made, both files are
  created again (Warn: "the web UI certificate could not be loaded and
  was created again; its fingerprint changed"); otherwise the web UI does
  not start and `GET /v1/web` reports the error (bwfd keeps running).
- **Fingerprint:** SHA-256 of the certificate's DER bytes, uppercase hex
  pairs joined with `:` (`3A:7F:...`, 95 characters), the usual form
  of certificate viewers. Shown in the start log line, `GET /v1/web`
  (`cert_sha256`), `bwf web`, and the Settings page.
- **TLS:** `MinVersion` TLS 1.2, Go's default cipher suites, no client
  certificates, HTTP/1.1 and HTTP/2.
- **No HSTS header**, ever: with a self-signed certificate, HSTS turns
  the overridable warning into an error the user cannot get past.
- **Plain HTTP on the TLS port** (a user typing `192.168.1.10:8420`):
  the listener peeks at the first byte of each connection (5 s
  deadline). `0x16` (a TLS handshake record) goes to TLS. Anything else
  is read as one HTTP/1.x request (5 s deadline, 8 KiB of header at
  most); if its `Host` passes the allow-list (§20.4), the answer is
  `302 Found` to `https://<Host as received>/` with `Connection: close`
  and an empty body; otherwise `421` as in §20.4. The connection is then
  closed. Nothing else is ever served over plain HTTP.

### 20.3 Listening, configuration and precedence

| Flag | Env | State setting | Default | Notes |
|---|---|---|---|---|
| `--web ADDR` | `BWF_WEB` | `settings.web.listen` | `:8420` (every address, IPv4 and IPv6) | `host:port` with an IP literal or empty host, or `off`. Supersedes the §11.1 row |

- Precedence as §11.1: flag, environment variable, state setting,
  built-in default. The flag and variable do not write state. `off`
  turns the UI off for this run (flag or variable) or until changed
  (setting). The flag and variable also accept port 0 (tests); the
  setting does not.
- `daemon.Config` gains:

  ```go
  // WebUI makes Run serve the web UI (contracts §20). cmd/bwfd sets it.
  // Programs that embed the daemon, such as tests, leave it false unless
  // they test the UI, so several daemons on one host never compete for
  // port 8420 and no existing test changes.
  WebUI bool
  // WebAddr overrides settings.web.listen for this run: "host:port" or
  // "off"; "" means the setting. Port 0 picks a free port (tests).
  WebAddr string
  // WebAddrSource is "flag" or "env" (cmd/bwfd); "" with a non-empty
  // WebAddr reports "config".
  WebAddrSource string
  // WebHostname and WebKDF are passed to web.Config's Hostname and KDF
  // test hooks ("" and nil in production). WebKDF is also used by
  // POST /v1/web/password while the UI is not served.
  WebHostname string
  WebKDF      *web.KDFParams
  ```

  This departs from "zero values mean production" (§11.2) on purpose:
  with `WebUI` false, `GET /v1/web` answers `enabled: false` and the
  `/v1/web` POSTs answer as for `off` (§20.11).
- **Startup:** a new step after §11.2 step 6 (the local API's socket
  is listening; the step runs just before the API server starts
  answering, so that a `bwf web token` right after start already sees
  the web server; builder's change): create the web server (`web.New`: certificate, setup token
  when there is no password) and start `Server.Run` in a goroutine.
  `web.New` failing (for example an unreadable user certificate) is
  logged at Error, recorded as an event `web` and in `GET /v1/web`
  `error`; bwfd keeps running.
- **A bind failure is not fatal** (like a forwarder, §17.3): Error log
  once, event `web`, `GET /v1/web` `error`, retried every 30 s.
- **Shutdown:** the web server is shut down (2 s, like the local API)
  before the local API.
- `settings.web.listen` changed through `PUT /v1/settings` takes effect
  at the next start (like `udp_port`); the answer and the Settings page
  say so. `settings.web.allowed_hosts` takes effect at once (read per
  request).
- "Binds only where configured" (plan §15.9) holds: the UI listens on
  exactly the resolved address and nowhere else. The default of every
  address is what plan §12.1 ("a LAN port") and the Docker bridge set-up
  need; before an admin password exists only the setup page answers,
  and it needs the setup token from the log (§20.7). **For the owner.**

### 20.4 Request pipeline

Every request passes these layers in this order. Each refusal is a
small HTML page with the headers of item 1, never a stack trace or a
Go error string from the standard library.

1. **Headers on every answer** (pages, redirects, errors, static files):

   ```
   Content-Security-Policy: default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'
   X-Frame-Options: DENY
   X-Content-Type-Options: nosniff
   Referrer-Policy: same-origin
   Cross-Origin-Opener-Policy: same-origin
   Cross-Origin-Resource-Policy: same-origin
   Permissions-Policy: camera=(), microphone=(), geolocation=(), usb=()
   ```

   HTML and redirects also get `Cache-Control: no-store`; static files
   `Cache-Control: no-cache` with an `ETag`. HTML is `text/html;
   charset=utf-8`. The CSP allows no inline script, no inline style, no
   `style=` attribute and no external resource: every page uses
   `/static/style.css`, at most `/static/app.js`, and `/static/icon.svg`.
   `Referrer-Policy: same-origin` (not `no-referrer`) keeps the Referer
   that item 4 falls back on.
2. **Host allow-list** (against DNS rebinding). The host is `r.Host`
   without its port (`net.SplitHostPort` when it has one, brackets
   removed), lowercased, one trailing `.` removed. **The port is never
   compared** (Docker and port forwards remap it). Allowed:
   - any IP literal (`netip.ParseAddr` succeeds; a DNS-rebinding page
     can only send a DNS name, never an IP literal, as its Host);
   - `localhost`;
   - the host name (`os.Hostname()`, lowercased) and its first label,
     each also with `.local` appended;
   - every entry of `settings.web.allowed_hosts` (read per request).

   Otherwise `421 Misdirected Request`, a standalone page
   (`host_refused.html`, no session, no forms, no layout): "This box
   does not answer to the name <host>. Open it by its IP address, or add
   the name on the box: bwf settings --web-allowed-hosts <host>". The
   host is HTML-escaped by the template. The check runs before sessions,
   so a refused request never creates or reads one.
3. **Routing** with Go 1.22 `http.ServeMux` patterns (§20.8). A path
   that matches nothing: signed in, the `404` error page; otherwise a
   303 to `/login` (or `/setup` during first run). A known path with a
   wrong method: `405` from the mux (with the item 1 headers).
4. **Cross-origin check for every non-GET/HEAD request:** the standard
   library's `http.CrossOriginProtection` (Go 1.25+; `Sec-Fetch-Site`,
   then `Origin` against `Host`) wraps the mux, with no trusted origins
   and no bypass patterns, and `SetDenyHandler` set to the 403 page
   below (so the refusal carries the item 1 headers). In addition, an
   `Origin` header, when present, must equal `https://` + `r.Host`
   (case-insensitive; `null` is refused) even when `Sec-Fetch-Site` is
   `same-origin`, since the standard library then ignores `Origin` and
   no browser sends the two disagreeing (builder's addition). And when a request carries neither
   `Sec-Fetch-Site` nor `Origin` but has a `Referer`, the Referer's
   scheme and host must be `https` and `r.Host`, else `403`. (Requests
   with none of the three, such as Go test clients, are left to the CSRF
   token, item 6.) Refusal: `403`, page "This request came from another
   site and was refused."
5. **Bodies:** only `POST` changes anything; there are no `PUT`, `PATCH`
   or `DELETE` routes (HTML forms only send GET and POST). A POST must
   be `application/x-www-form-urlencoded` (else `415`), at most 64 KiB
   (`http.MaxBytesReader`; else `413`). No state changes on GET or HEAD:
   GET handlers call only `GET` local API endpoints (a test enforces
   this, §20.15). (A GET may create an anonymous session, consume a
   flash message or touch a session's idle timer; these are in memory
   and are not the box's state.)
6. **Session and CSRF** (§20.6): every POST must carry the hidden field
   `csrf` equal (`subtle.ConstantTimeCompare`) to its session's token,
   else `403` with the page "This form has expired. Go back, reload the
   page and try again." The login and setup forms use an anonymous
   session's token.
7. **First-run gate** (§20.7), then the route's auth requirement
   (§20.8). For a POST the session and token checks come first: a POST
   without a signed-in session on an admin route is `403` "Your session
   has ended. Sign in again.", and a POST without its session's token
   is the item 6 `403`, also on a route whose GET the gate would
   redirect (`POST /setup` once a password exists, `POST /login` during
   first run); a POST is never answered with a redirect it has not
   earned (builder's clarification).

`http.Server` settings: `ReadHeaderTimeout` 10 s, `ReadTimeout` 30 s,
`WriteTimeout` 6 min (the slowest page waits for a local API call of up
to 5 min, §20.8), `IdleTimeout` 30 s (an idle keep-alive holds a
connection slot), `MaxHeaderBytes` 16 KiB, at most 128 open connections
and at most 16 per source (IPv4 address or IPv6 /64, as for the rate
limits): a counting listener closes a source's connection beyond its
16 at once (M6 review), `ErrorLog` discarding
everything (TLS handshake errors from browsers that do not yet trust
the certificate would otherwise fill the log, and the standard
library's lines name client addresses).

### 20.5 Admin password

- **One admin**, no user name. The login form has a password field
  only.
- **Policy:** at least 12 characters (Unicode code points; nothing is
  trimmed), at most 1024 bytes, valid UTF-8, not only
  whitespace, and the two "new password" fields equal. No composition
  rules, no normalisation (a password typed with a different Unicode
  normalisation on another device will not match; documented). The
  minimum length is provisional. **For the owner.**
- **Hash: Argon2id** (`golang.org/x/crypto/argon2.IDKey`), memory
  64 MiB (65536 KiB), 3 passes, 4 lanes (RFC 9106 §4, second recommended
  option), 16-byte salt from `crypto/rand`, 32-byte output. Stored as
  the PHC string
  `$argon2id$v=19$m=65536,t=3,p=4$<salt>$<hash>` (standard base64
  **without** padding, as the PHC format requires), at most 256 bytes.
  The parameters travel with the hash, so they can be raised later:
  after a successful verification with parameters other than the
  current ones, the password is hashed again with the current ones and
  stored (one state write).
- **Verify:** parse the PHC string; refuse (as "wrong password",
  logged at Error once: "the stored admin password hash is damaged")
  a string that does not parse or whose parameters are outside
  `m` 8 MiB..256 MiB, `t` 1..10, `p` 1..16 (a damaged or hand-edited
  state file must not make every login allocate gigabytes); parameters
  equal to the server's own `KDFParams` are always accepted (the test
  hook `Config.KDF` uses 64 KiB, below the bound; builder's fix); compute;
  compare with `subtle.ConstantTimeCompare`.
- **At most one hash at a time** (a semaphore of 1, so two attempts
  never hold 128 MiB on a Pi). A request that waits more than 10 s for
  it gets `503` "The box is busy; try again in a moment."
- **Rate limits** (checked **before** hashing; in memory; lost on
  restart). Two token buckets, both charged one token per attempt
  before the password or token is checked:
  - per source: the client address from `r.RemoteAddr` (IPv4 address
    or IPv6 /64; no proxy header is trusted), capacity 5, one token back
    every 60 s; at most 1024 sources tracked (the least recently used
    is dropped);
  - global: capacity 20, one token back every 30 s.

  An empty bucket answers `429` with `Retry-After` (whole seconds until
  the next token) and the page "Too many attempts. Try again in N
  minutes. If someone else is trying passwords on your network, set a
  new password on the box with: bwf web password". A **successful**
  attempt refills its source's bucket and makes the source **known**
  (the last 16 sources that signed in or finished setup, in memory): a
  known source with tokens of its own is not held back by an empty
  global bucket, so guessing from other addresses cannot lock the owner
  out of their own browser (M6 review). These are delays, never a lockout:
  buckets refill by themselves, and `bwf web password` over the socket
  (§20.11) always works and also refills both buckets. Behind a Docker
  bridge every client has the same source address; the global bucket
  then decides. Charged attempts: `POST /login`, `POST /setup` (the
  token check; the password policy is checked first and a refused
  password costs no attempt, since it reveals nothing about the token;
  builder's clarification), and every password re-entry (`POST /recovery/sheet`
  with a password, `POST /settings/password`).
- **Logging of failures:** at most one Warn line per source per 10
  minutes: "web UI: failed sign-in attempts" with `from` (the address)
  and `count`. Never the password, token or cookie.
- **Changing the password** (Settings): current password, new password
  twice. On success: stored, every other session revoked, the current
  session's token rotated (§20.6), event `web` "The web UI admin
  password was changed.".
- **`PasswordHash` type** in `internal/web`: a string type following
  §0.3 (`String`, `Format`, `LogValue`, `MarshalText` print
  `"(password hash)"`; `Reveal() string` with the §0.3 WARNING; no
  `UnmarshalText`). In state it is a `state.SecretString` (§20.12).

### 20.6 Sessions and CSRF

> **Superseded in part by §25.1.2:** in a device's plain-HTTP mode the cookie is `bwf_session` without `Secure`; everything else here stays.

All in memory (lost on restart: everyone signs in again). **No session
activity ever writes `state.json`**; only a password change, the wizard
markers and a re-hash do (the §18.2 lesson: a slow fsync must not
delay requests).

- **Cookie:** name `__Host-bwf_session`, value 32 random bytes as
  base64url without padding (43 characters); attributes `Path=/`,
  `Secure`, `HttpOnly`, `SameSite=Strict`, no `Domain`, no `Expires` or
  `Max-Age` (a browser-session cookie). The `__Host-` prefix makes the
  browser refuse it unless it is Secure, host-only and for `/`. Logout
  sends the same cookie with `Max-Age=0`.
- **Server side:** a map keyed by SHA-256 of the cookie value (the value
  itself is not kept). A session holds: `authenticated` (bool),
  `createdAt`, `lastSeenAt`, `authAt` (the last time a password or the
  setup token was entered in it), `csrf` (32 random bytes, base64url),
  and at most one pending flash message.
- **Anonymous sessions** (before sign-in): made by `GET /login` and
  `GET /setup` when the request has no valid session, so their forms
  can carry a CSRF token. They are **stateless** (M6 review: a map of
  them could be flooded until the owner's own sign-in form expired):
  the cookie value is `a.` + base64url(16 random bytes ‖ creation time,
  8 bytes) + `.` + base64url(HMAC-SHA-256 under a key made at start);
  its CSRF token is HMAC("csrf" ‖ nonce) under the same key. Valid for
  1 h from creation (no idle expiry, nothing stored, no cap); a restart
  ends them like every session.
- **Signed-in sessions:** idle expiry 30 min, absolute 12 h, at most
  32 (the least recently used is evicted). Every request through a
  session sets `lastSeenAt` (memory only). Meta-refresh pages keep a
  session alive like any other request.
- **Rotation:** a successful setup, sign-in or password change makes a
  new session (new cookie value, new CSRF token, `authenticated`,
  `authAt` = now) and deletes the old one (no session fixation).
- **Re-entering the password for the sheet:** `POST /recovery/sheet`
  always needs the admin password in the request, with one exception:
  in the wizard (`from=welcome`) a session whose `authAt` is at most
  5 min old (it has just set or entered the password) is not asked
  again, and only while setup is not complete and the sheet is not
  yet confirmed (M6 review: the exemption must not reach a box that is
  already set up). The form shows the password field exactly when the
  server will require it.
- **The sheet's grant for its confirmation** (M6 review): the words
  the confirmation asks for are part of the sheet, so asking for them
  is gated like the sheet. Showing the sheet grants the session 30 min
  and at most 3 challenges; `POST /recovery/challenge` without a grant
  (or after it is used up) needs the admin password again (the form
  then has the field), which grants anew. The session remembers the
  challenge it was given; `POST /recovery/confirm` with another
  `challenge_id` gets `409` "Confirmation expired" with a "Give me new
  words" form, and makes no API call.
- **Revocation:** `POST /logout` (that session), a password change in
  the UI (every other session), `bwf web password` and `bwf web
  logout-all` (all sessions), a bwfd restart (all).
- **Expiry:** an expired session counts as absent; a janitor removes
  expired sessions every minute. A POST with an expired or missing
  signed-in session gets `403` "Your session has ended. Sign in again."
  (with a link), never a silent redirect that would drop the form.
- **CSRF token:** one per session (synchronizer token), rotated with the
  session, sent as the hidden input `<input type="hidden" name="csrf"
  value="...">` in **every** POST form (templates use one partial,
  `{{template "csrf" .}}`), compared in constant time. Never in a URL,
  never logged.
- **Flash messages** ("Backup started.", "Set deleted; its data is
  kept, see below."): stored in the session by a POST and shown once by
  the next GET (POST/redirect/GET), never in a query string.

### 20.7 Setup token and first-run state machine

**Setup token.**

- Made by `web.New` when the stored password hash is empty: 20 bytes
  from `crypto/rand`, base32 (RFC 4648 alphabet, lowercase, no padding;
  32 characters), shown as 8 groups of 4 joined by `-`
  (`abcd-efgh-...`). Input is normalised by removing spaces and `-` and
  lowercasing, then compared with `subtle.ConstantTimeCompare`.
- Lives **in memory only** (never in state, never in a URL). A restart
  with no password makes a new one (the old one is void).
- **Logged exactly once per process**, at Info, the first time the web
  server listens, as the one exception to "secrets never in logs" that
  plan §12.1 requires:
  `msg="web UI: no admin password yet; open the web UI and enter this one-time setup token" setup_token=abcd-efgh-ijkl-mnop-qrst-uvwx-yz23-4567 url=https://192.168.1.10:8420/setup`.
  No other log line, event, error or API answer contains it, except
  `POST /v1/web/setup-token` over the socket (`bwf web token`, §20.11).
- Void (zeroed in memory) as soon as a password exists: set through
  `POST /setup`, or through `bwf web password`. There is no path back to
  "no password": `bwf web password` replaces a forgotten password
  instead.
- Token attempts are rate-limited with the passwords (§20.5).

**States** (derived on every request; only the markers in **bold** are
stored, in `web_admin`, §20.12):

| State | Condition | What the UI does |
|---|---|---|
| S0 first run | **`password_hash`** empty | only `GET/POST /setup` and `/static/*` answer; every other path is a 303 to `/setup` |
| S1 signed out | a hash exists, no signed-in session | `/login`, `/static/*`; other GETs 303 to `/login`; `/setup` 303 to `/login` |
| S2 wizard | signed in, setup not complete | `GET /` is a 303 to `/welcome`; every other page works and shows the banner "Setup is not finished. Continue setup" |
| S3 normal | signed in, setup complete | everything |

`POST /setup` (token, password, password again; §20.5 policy): on
success the hash is stored with `password_set_at`, the token is voided,
the session rotates to signed in, event `web` "The web UI admin password
was set.", then 303 to `/welcome`.

**Wizard (scenario A).** The steps are derived from the box's state
through the local API, so the wizard resumes after a restart and fits a
box already configured with the CLI:

| Step | Page | Done when |
|---|---|---|
| W1 name the box | `/welcome/name` | **`wizard_named_at`** is set (the display name always has a default, so this needs a marker) |
| W2 choose folders, or recover | `/welcome/folders` | `len(Status.Sets) > 0` or `Status.Recovery.Initialized` |
| W3 save and confirm the sheet | `/welcome/sheet` | `Status.Recovery.Confirmed` |
| W4 invite or accept | `/welcome/friend` | setup complete |

**Setup complete** = **`wizard_done_at`** is set, or (W2 and W3 are done
and `Status.Partners` is not empty), so that a box paired before M6 with
a confirmed sheet never sees the wizard. `GET /welcome` is a 303 to the
first step not done (W1, W2, W3 in that order), else to W4, or to `/`
when complete.

- **W1:** the display name field, pre-filled with the current name;
  `POST /welcome/name` calls `UpdateSettings{DisplayName}` and stores
  `wizard_named_at`.
- **W2:** a set form reduced to label (pre-filled "Home"), folders (one
  absolute path per line) and the checkbox "Copy to every friend,
  including friends you add later" (`all_friends`, **checked by
  default**: scenario A's "Off-site", and the only choice that works
  before the first friend exists). Schedule, retention and excludes take
  the API defaults (§19.4.1); the page says they can be changed under
  Backup sets. Two more choices on the same page:
  - "I only want to store a friend's backups" (`POST
    /welcome/folders/skip`): calls `RecoveryInit` (a household key is
    still made, so the sheet step means something and later sets use a
    confirmed key);
  - "I have a recovery sheet from an earlier box" → `/recovery/import`
    (offered only while `Recovery.Initialized` is false and there is no
    set, because import is refused after that, §19.12). After an import,
    W2 and W3 are done. The page says what M6 can and cannot do next:
    "Your friends' boxes still know your old box. Connecting this box to
    them again ('replace device') comes in a later version; until then
    a friend's copy can be read with plain restic from a copy of the
    files and `bwf recovery password`." (§19.12 depends on M7.) *(M7:
    the page asks each friend to replace the old box, §22.13.)*

  A `409` from `CreateSet` or `RecoveryInit` because old set
  repositories exist without a key (§19.9.1) is shown with a link to
  `/recovery/import`.
- **W3:** explains the sheet (keep it outside the home and not with a
  friend who stores your data; without it nobody can read your backups
  if this box is lost) and has the "Show the recovery sheet" form (`POST
  /recovery/sheet`, `from=welcome`; no password field while the session
  is at most 5 min old, §20.6). The sheet page then offers
  "I have printed or written it down: confirm it" (`POST
  /recovery/challenge`), and a correct confirmation returns to
  `/welcome`. There is no way to finish setup without confirming:
  `GET /welcome/friend` before W3 is a 303 to the step not done, and
  an invite or accept with `wizard=1` stores `wizard_done_at` only when
  W1..W3 are done (M6 review).
- W2's set is backed up at once (`RunSet` after `CreateSet`; an error
  is ignored, the schedule runs it later), so that the first copy to a
  friend does not wait for the schedule (M6 review). Until a set has a
  successful backup, Home and the set pages say "! Not backed up yet"
  or "◐ Making the first backup now" and "no copy of this set is on a
  friend's box yet".
- **W4:** the invite form and the accept form (both with the hidden
  field `wizard=1`) and a "Later" button (`POST /welcome/finish`).
  Creating an invite or accepting one with `wizard=1` also stores
  `wizard_done_at` (when W1..W3 are done). `POST /welcome/finish` with
  W1..W3 not all done answers `409` with the step to finish.

### 20.8 Routes

Auth column: **public** (no session needed), **first-run** (only in S0),
**anon** (any session, for the CSRF token), **admin** (signed in;
otherwise a GET is a 303 to `/login` and a POST is `403` "session
ended"), **admin+pw** (signed in, and the admin password in the field
`password` of this request; in the wizard, a session authenticated at
most 5 min ago is exempt, §20.6). Every
POST needs the CSRF token and no GET has or needs one (this sentence
stands for a CSRF column, which would say "yes" on every POST row and
"no" on every GET row). "API" names `localapi.Client` methods;
"web" means in-process `web.Server` code with no local API call.
Results: a POST that succeeds answers `303 See Other` to the page in the
last column (POST/redirect/GET), **except** the three that show a
one-time secret, which render it directly with `200` and `no-store`
(marked ⚑): the invite string (only in the `POST /v1/invites` answer),
the recovery sheet (only in `POST /v1/recovery/sheet`) and the
confirmation challenge. A validation error re-renders the form with the
API's message and status (400, 404, 409, 422, 502) and the user's
input, **except secret fields, which are never re-filled**: passwords,
the setup token, the invite string, the webhook URL and the SMTP
password. (The 42 words of a recovery import are re-filled, deliberately:
the user typed them from paper, the page is `no-store`, and retyping 42
words is the error-prone part; §20.16.)

Local API call timeouts (context per call): 30 s by default; `Accept`
90 s; `CreateInvite` 60 s; `Snapshots`, `RecoveryImport` and
`RecoveryAdopt` 150 s; `RecoveryRemoteSets` 5 min. A timeout or
transport error renders `502` "bwfd did not answer: ...".

| Method | Path | Auth | Calls | Result |
|---|---|---|---|---|
| GET | `/static/{file}` | public | embedded file | `style.css`, `app.js`, `icon.svg`; anything else 404 |
| GET | `/setup` | first-run | web (anonymous session) | `setup.html` |
| POST | `/setup` | first-run, anon | web: token check, policy, hash, `AdminStore` | → `/welcome` |
| GET | `/login` | public (S1) | web (anonymous session) | `login.html`; signed in → `/` |
| POST | `/login` | anon | web: verify | → `/welcome` or `/` |
| POST | `/logout` | admin | web | → `/login` |
| GET | `/welcome` | admin | `Status` | → the current step (§20.7) |
| GET | `/welcome/name` | admin | `Settings` | `welcome_name.html` |
| POST | `/welcome/name` | admin | `UpdateSettings{DisplayName}`, web: `wizard_named_at` | → `/welcome` |
| GET | `/welcome/folders` | admin | `Status` | `welcome_folders.html` |
| POST | `/welcome/folders` | admin | `CreateSet{Label, Sources, AllFriends}`, then `RunSet` (error ignored) | → `/welcome` |
| POST | `/welcome/folders/skip` | admin | `RecoveryInit` (only when not initialised) | → `/welcome` |
| GET | `/welcome/sheet` | admin | `Recovery` | `welcome_sheet.html` |
| GET | `/welcome/friend` | admin | `Status` | `welcome_friend.html`; before W3 is done → the step not done (303) |
| POST | `/welcome/finish` | admin | `Status`, web: `wizard_done_at` | → `/` (409 if W1..W3 not done) |
| GET | `/{$}` | admin | `Status`, `Alerts` | `dashboard.html` (S2: → `/welcome`); `{$}` because the mux pattern `/` matches every path |
| GET | `/friends` | admin | `Status` | `friends.html` |
| GET | `/friends/{id}` | admin | `Partner(id)`, `Sets` | `friend.html`; meta refresh while connecting |
| GET | `/invite` | admin | none | `invite_new.html` |
| POST | `/invite` | admin | `CreateInvite(quota)` (+ web `wizard_done_at` with `wizard=1` once W1..W3 are done) | ⚑ `invite_created.html` |
| GET | `/invites/{id}` | admin | `Invite(id)` | `invite.html`; meta refresh while waiting |
| POST | `/invites/{id}/cancel` | admin | `CancelInvite(id)` | → `/friends` (409 shown: it was accepted) |
| GET | `/accept` | admin | none | `accept.html` |
| POST | `/accept` | admin | `Accept(invite, quota)` (+ web `wizard_done_at` with `wizard=1` once W1..W3 are done) | → `/friends/{partner id}` |
| GET | `/sets` | admin | `Sets` | `sets.html` |
| GET | `/sets/new` | admin | `Status` (friends for the destination list) | `set_form.html` |
| POST | `/sets/new` | admin | `CreateSet` | → `/sets/{id}` |
| GET | `/sets/{id}` | admin | `Set(id)` | `set.html`; meta refresh while running or copying |
| GET | `/sets/{id}/edit` | admin | `Set(id)`, `Status` | `set_form.html` |
| POST | `/sets/{id}/edit` | admin | `UpdateSet` (every field, §20.9) | → `/sets/{id}`; taking every friend off a set that goes to friends without `confirm_local_only`: `set_form.html` again (409), no API call |
| GET | `/sets/{id}/delete` | admin | `Set(id)` | `set_delete.html` (what is kept, §19.4.1) |
| POST | `/sets/{id}/delete` | admin | `DeleteSet` | → `/sets` (flash: data kept) |
| POST | `/sets/{id}/run` | admin | `RunSet` | → `/sets/{id}` (409 shown) |
| POST | `/sets/{id}/resume` | admin | `UpdateSet{paused: false}` | → `/sets/{id}` (M6 review) |
| GET | `/sets/{id}/snapshots?from=local\|{partner id}` | admin | `Snapshots` | `snapshots.html` |
| GET | `/sets/{id}/restore?from=…&snapshot=…` | admin | `Set(id)` | `restore_form.html` (query only pre-selects) |
| POST | `/sets/{id}/restore` | admin | `Restore` | → `/restores/{job id}` |
| GET | `/restores/{id}` | admin | `RestoreStatus` | `restore_job.html`; meta refresh while running |
| POST | `/restores/{id}/cancel` | admin | `CancelRestore` | → `/restores/{id}` |
| GET | `/recovery` | admin | `Recovery`, `Status` | `recovery.html` |
| POST | `/recovery/sheet` | admin+pw | `RecoverySheet` | ⚑ `recovery_sheet.html` (printable) |
| POST | `/recovery/challenge` | admin + the sheet's grant, or pw (§20.6) | `RecoveryChallenge` | ⚑ `recovery_confirm.html`; without a grant or password: the form with a password field (403) |
| POST | `/recovery/confirm` | admin + the session's own challenge (§20.6) | `RecoveryConfirm` | right: → `/welcome` (`from=welcome`) or `/recovery`; wrong: `recovery_confirm.html` again with the same challenge and the wrong positions (422); another session's or an old challenge, or the API's 409 (attempts used up): "Confirmation expired" with `new-words-form` (409) |
| GET | `/recovery/import` | admin | `Recovery`, `Sets` | `recovery_import.html` (or why it is not offered) |
| POST | `/recovery/import` | admin | `RecoveryImport(words)` | → `/recovery` (with `miscopied`/`notice` as flash) |
| GET | `/recovery/remote-sets` | admin | `RecoveryRemoteSets` | `recovery_remote.html` |
| POST | `/recovery/adopt` | admin | `RecoveryAdopt(partner, set_id)` | → `/sets/{id}` |
| GET | `/settings` | admin | `Settings`, `Status`, web `Info` | `settings.html` |
| POST | `/settings/box` | admin | `UpdateSettings{DisplayName}` | → `/settings` |
| POST | `/settings/network` | admin | `UpdateSettings{Rendezvous, UDPPort, ManualEndpoint}` (only fields not overridden by a flag or variable) | → `/settings` |
| POST | `/settings/forwarder` | admin | `UpdateSettings{ForwarderBind}` | → `/settings` |
| POST | `/settings/alerts` | admin | `UpdateSettings{Alerts}` (§20.9 write-only rules) | → `/settings` |
| POST | `/settings/alerts/test` | admin | `TestAlert` | `settings.html` with the results (200): `#alert-test-ok` when every destination got it, else `#form-error` naming each failure; with no destination (400) a sentence about filling one in |
| POST | `/settings/web` | admin | `UpdateSettings{Web}` | → `/settings` |
| POST | `/settings/password` | admin (+ current password, always) | web: verify, policy, hash, revoke, rotate | → `/settings` |
| GET | `/diagnostics` | admin | `Diagnose` (up to ~15 s), `Events` | `diagnostics.html` |
| — | allow pruning, replace device, unpair | **not in M6** | none | the friend page says "Not available in this version yet." |
| — | deletion hold, freeze, devices, accounts | **not in M6** | none | nothing shown |

`{id}` for friends is the pairing id, for sets the set id, for invites
and restore jobs their ids: all 32 lowercase hex (validated before any
call; anything else is 404). The query parameter `from` is `local` or a
pairing id; `snapshot` is `latest` or a restic snapshot id
(`[0-9a-f]{8,64}`). No secret is ever put in a URL: not the invite
string, password, setup token, sheet words, challenge words, webhook URL
or SMTP password. **No web route calls a `/v1/web/*` endpoint**: those
exist for the CLI over the socket; the UI reaches its own state
in-process.

### 20.9 Pages, templates and visual design

**Templates** (`internal/web/templates/`; each page is parsed with
`layout.html` and `partials.html` into its own `*template.Template` at
`web.New`; a parse error fails `web.New`, and a unit test parses them
all):

| File | Purpose |
|---|---|
| `layout.html` | `<html lang="en">`, head (charset, viewport, title, CSS, icon, optional `app.js`, optional meta refresh), skip link, header with box name, nav, banners, flash, `main`, footer (software version) |
| `partials.html` | `csrf`, `nav`, `banners` (setup unfinished, recovery warning, box warnings such as `restic_unavailable`), `flash`, `form-error`, `usage` (a `<meter>` plus text), `conn` (connection state), `time` (`<time datetime>` with local time and "3 hours ago"), `warnings`, `alerts`, `mirror` (one destination's state), `copy-button`, `print-button` |
| `host_refused.html` | standalone 421 page (§20.4) |
| `error.html` | 403, 404, 405, 409, 413, 415, 429, 502, 503 pages |
| `setup.html`, `login.html` | first run, sign-in |
| `welcome_name.html`, `welcome_folders.html`, `welcome_sheet.html`, `welcome_friend.html` | wizard W1..W4 (each shows "Step N of 4") |
| `dashboard.html` | home |
| `friends.html`, `friend.html` | friends list and detail |
| `invite_new.html`, `invite_created.html`, `invite.html`, `accept.html` | pairing |
| `sets.html`, `set.html`, `set_form.html`, `set_delete.html`, `snapshots.html`, `restore_form.html`, `restore_job.html` | backup sets |
| `recovery.html`, `recovery_sheet.html`, `recovery_confirm.html`, `recovery_import.html`, `recovery_remote.html` | household recovery |
| `settings.html`, `diagnostics.html` | settings, diagnostics |

**Escaping.** Everything goes through `html/template`'s contextual
escaping. **No `template.HTML`, `template.URL`, `template.JS`,
`template.CSS` or `template.HTMLAttr` conversion of any value** (a test
greps the package). Partner display names, set labels, paths, event and
error messages come from users and partners and are untrusted text.
Template funcs: `bytes` (`localapi.FormatQuota`), `pct`, `when` (box
local time, `2006-01-02 15:04 MST`), `ago` / `until` (relative to
`Config.Now`), `short` (first 8 characters of an id), `days` (seconds to
"3 days"), and word maps for the state enums (`connWord`, `runWord`,
`mirrorWord`, `restoreWord`) that turn each documented value into a
plain sentence and any unknown value into itself.

**Every page works without JavaScript.** `app.js` (at most about 60
lines, no framework) only adds: copy buttons (`<button type="button"
data-copy="ELEMENT-ID" hidden>Copy</button>`, un-hidden by the script;
`navigator.clipboard.writeText`, falling back to selecting the text)
and the print button on the sheet (`window.print()`). Without the
script the buttons stay hidden and the text is selectable. Auto-refresh
is `<meta http-equiv="refresh" content="N">`, stops once the state is
final, and is said under the page heading with a "Stop reloading" link
(`#refresh-off`, the same URL with `?refresh=0`), so that a screen
reader or someone reading a long page is not interrupted. Intervals
(M6 review; slower than first planned): 15 s on a friend page while
connecting, an invite while waiting and a set while running, copying or
waiting; 10 s on a running restore.

**Stable hooks for tests and users' scripts** (ids and `data-*`
attributes; tests use these, never wording):

- every POST form has an `id` (below) and the hidden `csrf` input;
- `#flash`, `#form-error` (also `role="alert"`), every time is
  `<time datetime="RFC 3339">`;
- invite: `textarea#invite-string` (readonly), `time#invite-expires`,
  `#invite-state[data-state]` (an `InviteInfo.State`);
- friend: `#connection[data-state]` (`connecting` | `connected` |
  `disconnected`), `#verification-phrase`, `#last-error`,
  `#repo-url`, `pre#byo-env`, `pre#byo-init`, `pre#byo-backup`,
  `pre#byo-restore` (each with `data-run`), `pre#byo-cron` (no
  `data-run`);
- every self-reloading page: `#refresh-off` (the "Stop reloading" link);
- set: `#run-state[data-state]` (a `SetRun.State`), `time#last-success`,
  one `[data-mirror-partner="<pairing id>"]` per destination with
  `data-state` (a `MirrorState.State`) and `data-newest-snapshot` (the
  mirrored snapshot id, "" before one);
- snapshots: `tr[data-snapshot="<id>"]`;
- restore job: `#restore-state[data-state]`, `#restore-error`;
- sheet: `#sheet`; each word `span.word[data-sheet-pos="1..42"]`, key
  words also `data-key-pos="1..32"`; confirm form inputs `word1`..`word4`
  with `<label>` "Word 7 (row 2, word 3)" and the hidden `challenge_id`,
  `positions` (the four positions, comma-separated, so that a wrong
  answer can label the inputs again without a new challenge) and `from`;
- form ids: `setup-form`, `login-form`, `logout-form`, `name-form`,
  `folders-form`, `folders-skip-form`, `sheet-form`, `challenge-form`,
  `confirm-form`, `finish-form`, `invite-form`, `invite-cancel-form`,
  `accept-form`, `set-form`, `run-form`, `delete-form`, `restore-form`,
  `restore-cancel-form`, `import-form`, `adopt-form-<set id>`,
  `box-form`, `network-form`, `forwarder-form`, `alerts-form`,
  `alert-test-form`, `web-form`, `password-form`; since the review
  round also `resume-form` (set page, a paused set) and
  `new-words-form` (confirm page); the set form's checkbox
  `confirm_local_only` appears when asked for (§20.8). The restore
  form's sources are this box, the set's friends and friends that still
  hold a copy of the set (`my_data` lists its repository).

**Form field names** (the handlers' contract with the templates):

- setup: `token`, `password`, `password2`; login: `password`;
  password change: `current`, `password`, `password2`;
- invite: `quota` (`localapi.ParseQuota` syntax, e.g. `500G`); accept:
  `invite`, `quota`; wizard forms also `wizard=1`;
- set (`set-form`, create and edit): `label`, `sources` and `excludes`
  (textareas, one entry per line, blank lines ignored), `all_friends`
  (checkbox), `dest` (one checkbox per friend, value the pairing id;
  ignored when `all_friends` is checked, so the API never gets both),
  `every` (select: `1h 2h 3h 4h 6h 8h 12h 24h 2d 3d 4d 5d 6d 7d`), `at`
  (`HH:MM`), `jitter_min` (0..60), `keep_daily`, `keep_weekly`,
  `keep_monthly`, `keep_yearly`, `paused` (checkbox). **Edit sends every
  field** (a full `SetRequest` with every pointer set): an unchecked box
  is `false`, no `dest` is an empty list, so the result is exactly what
  the form shows; with `all_friends` checked `destinations` is left out
  (the API clears it; it would refuse a non-empty one);
- restore: `from`, `snapshot`, `target` (absolute path on the box),
  `include` (textarea, optional, one absolute path per line);
- recovery: `password` (§20.6), `from` (`welcome` or empty),
  `challenge_id`, `word1`..`word4`, import `words` (one textarea; split
  on whitespace; 42 words), adopt `partner`, `set_id`;
- settings: `display_name`; `rendezvous`, `udp_port`,
  `manual_endpoint`; `forwarder_bind`; alerts `webhook_url`,
  `webhook_off` (checkbox), `smtp_host`, `smtp_port`, `smtp_username`,
  `smtp_password`, `smtp_password_clear` (checkbox), `smtp_from`,
  `smtp_to`, `unreachable_days`, `snapshot_age_days`, `quota_percent`;
  web `listen`, `allowed_hosts` (one per line).

**Page contents** (what each shows, all from the calls in §20.8):

- **Dashboard.** Banners. Friends: name, connection (§ below), last
  seen, "Mine on their box: used of quota" and "Theirs on this box:
  used of quota" (`my_data`, `their_data` totals, with "(report from N
  minutes ago, out of date)" when `stale`), warning count, link. Backup
  sets: label, last successful backup, next run, run state, and per
  destination the mirror state and how old the newest copied snapshot
  is. Active alerts (`AlertList.Active`) and delivery problems
  (destinations with `last_error`, `dropped_since_start`). Pending
  invites with expiry. Empty states say what to do ("No friends yet.
  Invite a friend.").
- **Friends** list: the same friend rows plus pending invites (each
  links to `/invites/{id}`).
- **Friend detail** (product-model §3 C, plan §10, §12.1 item 4): name
  and display name; connection, last seen, endpoint, the partner's
  software, created; the **verification phrase** with "Compare these
  six words with your friend, for example by phone"; quotas both ways
  ("You offer them X; they use Y" / "They offer you Z; you use W");
  **what they store for me**, one row per `my_data` repository: my set
  label (or "Your own restic repository" for `default`), size, last
  snapshot there, the set's mirror state with `files_behind` /
  `bytes_behind` / `remote_damaged`, notes for `missing` ("not there
  yet") and `orphan` ("no longer sent there; the data stays until
  deletion is supported"), and scrub results; **what I store for
  them**, one row per `their_data` repository: "Their own restic
  repository" or "Backup set <8 hex>" (labels are never known here),
  size, initialised, last snapshot, scrub; the report's `error` /
  `stale`; warnings and alerts; `last_error` (the plain-language
  connection explanation) with a link to Diagnostics; the
  bring-your-own section (§20.10); and "Allow pruning, replace device
  and unpair are not available in this version yet." While
  `connection` is `connecting` the page refreshes every 15 s; when it is
  `disconnected` with a `last_error` it shows it and stops refreshing.
  Connection words: `connected` "● Connected", `connecting` "◐
  Connecting…", `disconnected` "○ Not connected" (a shape and a word,
  never colour alone).
- **Invite** form: quota, with "This is the space you offer your friend
  on this box". **Invite created** (⚑): the string in
  `textarea#invite-string` with a copy button, its expiry ("valid until
  … (24 hours), for one friend only"), "Send it to your friend over any
  chat app; anyone who has it can pair with this box until it is used
  or expires", and a link to `/invites/{id}`. **Invite** status page:
  state words; refresh every 15 s while `waiting`; `paired` links to
  the friend; cancel form while `waiting`.
- **Accept** form: `invite` (`autocomplete="off"`, `spellcheck="false"`),
  quota; on success the friend page watches the connection check.
- **Backup sets** list: label, sources, goes to (names, "all friends" or
  "home only"), schedule, last backup, state, warnings; "New set". **Set**
  page: every field, `local_repo`, run state and `last_error` /
  `warning`, snapshots count and size, per destination its full mirror
  state, warnings; forms Run now, Edit, Delete; links Snapshots (local
  and per friend) and Restore. Refresh every 15 s while the run state is
  `running` or `waiting` or a destination is `copying`. **Set form**:
  the fields above; paths are typed (no folder browser in M6, §20.16);
  the API's validation message ("sources: /srv/foto does not exist on
  this box") is shown at the field. **Delete** confirmation: says that
  only the definition is removed and the data on this box and on friends
  is kept (§19.4.1). **Snapshots** (`from` local or a friend): time, id,
  paths, label tag, a "Restore this" link per row, and the API's
  `warnings`. **Restore form**: source (local, or each destination
  friend), snapshot (`latest` or the chosen id), target, include; the
  page says the target must be an absolute folder on this box that is
  empty or does not exist. **Restore job**: state, from, snapshot,
  target, started/ended, error, `files` and `bytes` (counted when done),
  warnings, cancel while running; refresh every 10 s while `running`.
- **Recovery**: `RecoveryStatus` (created, shown, confirmed) and the
  warning; forms "Show the recovery sheet" (with the admin password
  field) and "Confirm the sheet"; link to import (only while no key and
  no set) and to "Sets your friends hold for you"
  (`/recovery/remote-sets`). **Sheet** (⚑, print-friendly): the title,
  box, date, the 8 rows as a table (key words numbered 1..32 and the
  row's check word), the two final check words, the rendezvous address,
  the friends' names, and the §19.2.4 instructions in the same wording
  as `RecoverySheet.Text`; a print button; "I have printed or written it
  down: confirm it" (`challenge-form`). `@media print` hides
  everything but the sheet. **Confirm**: four labelled inputs, wrong
  positions shown after a failed try (never the words), the 5-attempt
  limit explained. **Import**: one textarea for the 42 words; `SheetError`
  positions and rows shown; on success the flash names miscopied
  positions and the notice. **Remote sets**: per friend the set ids the
  friend holds that have no definition here, with label and newest
  snapshot or the error, and an "Adopt" form each.
- **Settings** (sections, each its own form): **Box**: display name.
  **Storage directory**: `BoxStatus.DataDir`, read-only, with "set with
  --data or BWF_DATA when bwfd starts". **Network**: rendezvous, UDP
  port, manual public endpoint; a value overridden by a flag or variable
  (`rendezvous_source` `flag`/`env`) is shown read-only with the stored
  value and "set by --rendezvous / BWF_RENDEZVOUS for this run"; the UDP
  port says "takes effect when bwfd restarts" and stays editable when
  the port in use differs from the setting (the API does not say whether
  a flag set it), with "this run uses port N" (builder's change). **Forwarder address**: with the plan
  §8.3 warning shown whenever the value is not loopback: "Anyone on your
  network who can reach this address can write encrypted data into your
  friends' space on their boxes." **Alerts**: the webhook as
  `AlertSettings.Webhook` (redacted) with an empty `webhook_url` field
  ("leave empty to keep") and the `webhook_off` checkbox; SMTP host,
  port, user, from, to, an empty `smtp_password` field ("leave empty to
  keep"; "a password is stored" from `password_set`) and
  `smtp_password_clear`; thresholds in days and percent ("0 turns this
  alert off"); "Send a test alert" shows each destination's result.
  Write-only rule: an empty secret field sends nothing (the pointer
  stays nil, so the API leaves it unchanged); only the explicit checkbox
  sends `""`. **Web UI**: listen address ("takes effect when bwfd
  restarts"; read-only with its source when set by `--web`/`BWF_WEB`),
  allowed host names, the certificate fingerprint and expiry with "Check
  that your browser shows the same fingerprint", and how to use one's
  own certificate (§20.2). **Admin password**: current, new, new again.
- **Diagnostics**: "Checking the network can take up to 15 seconds."
  Then `Diagnosis.Summary`, the network classification
  (`Network`, per family available / observed / mapping / direct), the
  rendezvous (reachable, versions, error), each friend's connection and
  message, restic availability (`Status.Restic`), and the events
  (newest first, all `EventList` entries).

**Visual design.** Calm and plain, one column, `max-width: 52rem`,
readable on a phone (`<meta name="viewport" content="width=device-width,
initial-scale=1">`; tables become stacked rows under 40rem). Colours
are the public site's (`deploy/site/style.css`, read only): `--ink
#1d2422`, `--muted #5b6662`, `--paper #fbfaf7`, `--line #e4e1d9`,
`--green #2f6f5e`, `--amber #d98e3a`, and in `prefers-color-scheme:
dark` `--ink #e8ebe9`, `--muted #a3aca8`, `--paper #151a19`, `--line
#2b3331`, `--green #6fbba4`; plus one addition for errors, `--red
#a8322d` (dark `#f08a80`). The system font stack of the site; no web
fonts. Amber is never used for text (it fails contrast on paper); it
marks warning boxes as a border, with the word "Warning:" in the text.
Errors say "Problem:". Status is never colour alone: a word and a shape
(● ◐ ○ ✓ !). Accessibility: every input has a `<label for>`; errors are
tied with `aria-describedby` and summarised at the top with
`role="alert"`; the nav is `<nav aria-label="Main">` with
`aria-current="page"`; a skip link; visible `:focus-visible` outlines
(3 px, `--green`); targets at least 44 px high; usage is a `<meter>`
with the same numbers in text ("412 GB of 500 GB, 82 %"); tables use
`<th scope>`; WCAG 2.1 AA contrast for text in both schemes; no
animation. Password inputs use `autocomplete="current-password"` or
`"new-password"`; the invite and sheet inputs `autocomplete="off"
autocapitalize="none" spellcheck="false"`.

### 20.10 Bring-your-own restic commands (friend page)

Plan §12.1 item 4 and owner decision product-model §11.1 (bring-your-own
restic stays supported). Built by `commands.go`
(`func BYOCommands(p localapi.Partner) BYO`, pure, unit-tested) from
**locally generated values only**: `p.RepoURL` (made by this box, §17.5)
and `id8`, the first 8 hex digits of the local pairing id. The partner's
display name, which the partner chose, is **never** put into a command.
The URL is single-quoted (it may contain `[` for IPv6). Exact text,
for `RepoURL` `rest:http://127.0.0.1:8431/` and pairing id
`9f2c4e6a…`:

`pre#byo-env`:
```
export RESTIC_REPOSITORY='rest:http://127.0.0.1:8431/'
export RESTIC_PASSWORD_FILE="$HOME/.config/bwf-restic/9f2c4e6a.password"
```

`pre#byo-init` (once):
```
umask 077
mkdir -p "$HOME/.config/bwf-restic"
test -e "$RESTIC_PASSWORD_FILE" || head -c 32 /dev/urandom | base64 > "$RESTIC_PASSWORD_FILE"
restic init
```

`pre#byo-backup`:
```
restic backup /path/to/data
```

`pre#byo-restore`:
```
restic snapshots
restic restore latest --target /path/to/restore
```

`pre#byo-cron` (crontab line, daily at 02:30):
```
30 2 * * * RESTIC_REPOSITORY='rest:http://127.0.0.1:8431/' RESTIC_PASSWORD_FILE="$HOME/.config/bwf-restic/9f2c4e6a.password" restic backup --quiet /path/to/data
```

Text around them on the page:

- "This repository uses **your own password**, made by the first block
  and kept in that file. bwf never sees it and it is **not** on your
  recovery sheet: keep a copy somewhere safe, or nobody can restore this
  data." (Box-run backup sets use the household key instead; they are
  restored under Backup sets.)
- "Run these on this box. The forwarder listens on <Forwarder>; to back
  up another computer through this box, change the forwarder address in
  Settings." (only while the bind is loopback); otherwise "From another
  computer on your network, use this box's address instead of
  127.0.0.1/0.0.0.0." When `ForwarderError` is set, it is shown first.
- "Replace /path/to/data with the folder to back up and /path/to/restore
  with an empty folder. If cron cannot find restic, use its full path."
- "Deleting old snapshots (restic forget --prune) is refused: your
  friend's box keeps everything (append-only)."
- `kind: replace` (M7) shows `byo-restore` before `byo-backup` with
  "This box replaced an earlier one: restore first." (plan §11 step 5).

The placeholders are exactly `/path/to/data` and `/path/to/restore`; the
e2e test substitutes only these two strings (§20.15). The `test -e`
guard keeps a pasted block from overwriting an existing password.

### 20.11 Local API and CLI additions

**Local API** (`internal/localapi` types, served by `internal/daemon`):

| Method and path | Request | Response |
|---|---|---|
| `GET /v1/web` | none | `WebStatus` |
| `POST /v1/web/setup-token` | `{}` | `{"token":"abcd-efgh-…"}` while no password is set; `409` once one is ("an admin password is set; replace it with: bwf web password"); `409` when the UI is off |
| `POST /v1/web/password` | `{"password":"…"}` | `WebStatus`. Sets or replaces the admin password (§20.5 policy, `400` with the reason), voids the setup token, revokes every session, refills the rate-limit buckets; event `web` "The web UI admin password was set from the command line; every web session was signed out." Works with the UI off too (it only stores the hash) |
| `POST /v1/web/logout-all` | `{}` | `{"signed_out": N}`; `409` when the UI is off |

```go
package localapi

type WebStatus struct {
    Enabled        bool      `json:"enabled"`         // the daemon serves the UI and listen is not "off"
    Listen         string    `json:"listen"`          // resolved, e.g. ":8420"
    ListenSource   string    `json:"listen_source"`   // "flag" | "env" | "config" | "state" | "default"
    Addresses      []string  `json:"addresses"`       // where it listens now, e.g. "[::]:8420"; never null; empty while not listening
    URLs           []string  `json:"urls"`            // suggestions: https://<address>:<port>/ per non-loopback unicast interface address, then https://<host name>:<port>/; never null
    Error          string    `json:"error,omitempty"` // why it is not listening or not running
    CertSHA256     string    `json:"cert_sha256,omitempty"` // "3A:7F:…"
    CertNotAfter   time.Time `json:"cert_not_after,omitzero"`
    CertSelfSigned bool      `json:"cert_self_signed"` // made by bwf (renewed automatically)
    PasswordSet    bool      `json:"password_set"`
    SetupComplete  bool      `json:"setup_complete"`  // §20.7
    Sessions       int       `json:"sessions"`        // signed-in sessions now
    AllowedHosts   []string  `json:"allowed_hosts"`   // the effective allow-list of DNS names (§20.4); never null
}
type WebSettings struct {   // in Settings
    Listen       *string   `json:"listen,omitempty"`        // "" (default :8420), "off", or "host:port" (IP literal or empty host, port 1..65535); next start
    AllowedHosts *[]string `json:"allowed_hosts,omitempty"` // DNS names; live
}
// Settings gains:   Web *WebSettings `json:"web,omitempty"`
// BoxStatus gains:  DataDir string `json:"data_dir"` // the data directory (absolute)

func (c *Client) Web(ctx) (WebStatus, error)
func (c *Client) WebSetupToken(ctx) (string, error)
func (c *Client) WebSetPassword(ctx, password string) (WebStatus, error) // the password only in the body
func (c *Client) WebLogoutAll(ctx) (int, error)
```

`PUT /v1/settings` validates `web` with the rest, before anything
changes: `listen` as in the comment (an IP literal or empty host; a
host name is refused, so "binds only where configured" means an
address); `allowed_hosts` at most 16 entries, each a DNS name of at
most 253 bytes with labels `[a-z0-9-]{1,63}` not starting or ending
with `-` (stored lowercased, trailing dot removed, unique), and not an
IP literal (those are always allowed). A changed `listen` records an
event `web` "The web UI address changes to X when bwfd restarts.".
`GET /v1/settings` includes `web` (no secret in it).

The daemon fills `listen`, `listen_source`, `enabled`, `password_set`
(the stored hash is not empty) and `setup_complete` (§20.7, computed
from state: `wizard_done_at`, sets, the recovery key's confirmation and
pairings) itself; `web.Server.Info()` supplies only addresses, URLs,
`error`, the certificate fields, sessions and the allow-list. So the
answer works with the UI off and never makes a local API call from
inside a local API handler.

`/v1/web` answers never contain the password, its hash, the session
tokens or the certificate key; the token appears only in the
`setup-token` answer.

**CLI** (`cmd/bwf`):

| Command | Behaviour |
|---|---|
| `bwf web [status] [--json]` | listen address and source, where it listens, the URLs, the certificate fingerprint and expiry ("made by bwf" or "your own"), whether a password is set ("not yet: run bwf web token and open one of the URLs"), whether setup is complete, sessions, `error` |
| `bwf web token` | prints the setup token on its own line; exit 1 with the `409` message when a password exists |
| `bwf web password` | reads the new password from **standard input** (one line; never from argv), sends it, prints "Admin password set. Every web session was signed out." The prompt on stderr says the input is shown as typed and that it can be piped in (as `--alert-smtp-password -`, §18.4; there is no terminal library) |
| `bwf web logout-all` | signs out every session, prints how many |
| `bwf settings --web-listen ADDR` | `""` default, `off`, or `host:port`; prints that it takes effect at the next start |
| `bwf settings --web-allowed-hosts a,b` | replaces the list; `""` clears it |

`bwfd --help`: `--web` now reads "web UI listen address: host:port or
off (env BWF_WEB; default: the stored setting, :8420)".

### 20.12 State schema v4

**Decision: M6 bumps the schema to v4.** v3 was allowed to grow only
within M5b (§19.3.1); M6 is another milestone, the decoder rejects
unknown fields (§9.3), and a bump gives an older bwfd the clean
"written by a newer bwf (schema 4)" refusal and keeps
`state.json.v3.bak` for a rollback, where adding to v3 would make an S2
bwfd fail on an unknown field with no backup. v4 grows additively only
within M6 (its review rounds) and is frozen when M6 is done. **The next
change to persisted state takes v5: M7 (unpair, grace, replace) uses
v5**, and S3 (§19.13), if built after M6, takes the next free number. *(S3:)* S3 takes v5 and **M7 uses v6** (§21.9).
This supersedes "M7 uses v4" in §17.4, §18.7, §19.3.1 and §19.17
item 12, and the two `DECISIONS.md` lines that say so (M5, M5b S1).

On disk, added:

```json
"settings": {
  "...": "as v3",
  "web": {"listen": "", "allowed_hosts": []}
},
"web_admin": {
  "password_hash": "$argon2id$v=19$m=65536,t=3,p=4$<salt>$<hash>",
  "password_set_at": "2026-12-06T10:00:00Z",
  "wizard_named_at": "2026-12-06T10:01:00Z",
  "wizard_done_at": "2026-12-06T10:09:00Z"
}
```

```go
package state

const (
    SchemaVersion      = 4
    DefaultWebPort     = 8420 // copied by internal/web (§1: "web UI port (M6)")
    MaxWebAllowedHosts = 16
)
type Settings struct {
    ...              // as v3
    Web WebSettings  // schema v4
}
type WebSettings struct {
    Listen       string   // "" = default ":8420"; "off"; or host:port
    AllowedHosts []string // lowercase DNS names
}
type State struct {
    ...                // as v3
    WebAdmin WebAdmin  // schema v4
}
type WebAdmin struct {
    PasswordHash  SecretString // "" until set; a PHC string (§20.5)
    PasswordSetAt time.Time
    WizardNamedAt time.Time
    WizardDoneAt  time.Time
}
```

- Times RFC 3339 UTC, omitted while zero; `allowed_hosts` `[]` when
  empty; `password_hash` `""` when unset. `Clone` copies
  `AllowedHosts`.
- **Validate adds:** `listen` empty, `off`, or `host:port` with an empty
  host or an IP literal and a port 1..65535; `allowed_hosts` at most
  `MaxWebAllowedHosts`, each as §20.11, unique; `password_hash` empty or
  starting with `$argon2id$` and at most 256 bytes (`internal/web`
  parses it fully); `password_set_at` set exactly when the hash is not
  empty.
- **Migration v3→v4** (`migrations[2]`): adds `settings.web` =
  `{"listen": "", "allowed_hosts": []}` and `"web_admin":
  {"password_hash": ""}`. Nothing else changes. The v3 file is kept as
  `state.json.v3.bak` (§9.4). A v1 or v2 file migrates through every
  step and keeps only the backup of its own version.
- **Rollback to M5b:** put `state.json.v3.bak` back. Only the admin
  password, the wizard markers and the web settings are lost (the next
  M6 start prints a new setup token).
- **Fixture from a real M5b bwfd**, made once by the builder as in
  §19.3.3: build `bwfd`, `bwf` and `bwf-rendezvous` from commit `f800b4e`
  in a temporary `git worktree` outside the repository, run a loopback
  rendezvous and two daemons, pair them, create a set with a household
  key on box A, run a backup with restic 0.18.0 so that `sets[].run`
  and `run.mirrors` are written, set an alert webhook and an SMTP
  password, stop everything, copy A's `state.json` to
  `internal/state/testdata/state-v3-m5b.json`, remove the worktree and
  every process. `TestV3StateFileMigrates`: loads as v4; the backup is
  byte-identical (0600); keys, pairings, sets, runs, mirrors, the
  household key and both alert secrets (compared with `Reveal`) are
  unchanged; `settings.web` and `web_admin` have the defaults; written
  back as v4; a second open makes no new backup.
  `TestV2StateFileMigrates` and `TestV1StateFileMigrates` now expect v4;
  the §9.4 framework test pretends schema 5.

`internal/daemon/web.go` implements `web.AdminStore` with
`state.Store.Get` / `Update` on `WebAdmin`, converting between
`state.SecretString` and `web.PasswordHash`; `Update` is called only
when a password, re-hash or wizard marker changes, never per request.

### 20.13 Go API of `internal/web` and daemon integration

```go
package web

const DefaultPort = 8420 // copied from state.DefaultWebPort

type Config struct {
    Listen       string           // resolved address, e.g. ":8420" or "127.0.0.1:0"; never "" or "off"
    ListenSource string           // "flag" | "env" | "config" | "state" | "default", shown on Settings (builder's addition)
    CertDir      string           // <data>/web
    API          *localapi.Client // the local API over the unix socket: localapi.NewClient(socketPath), the CLI's path
    Admin        AdminStore
    AllowedHosts func() []string  // settings.web.allowed_hosts, read per request
    Event        func(msg string) // records an event of kind "web"; nil: none
    Logger       *slog.Logger     // nil: discard
    Software     string           // footer, e.g. "bwf/0.6.0"

    // Test hooks; zero values mean production.
    Listener net.Listener     // serve here instead of listening on Listen
    Now      func() time.Time // sessions, expiry, "ago"; default time.Now
    Hostname string           // "" = os.Hostname() (Host allow-list, SANs, URLs)
    KDF      *KDFParams       // nil = Argon2id 64 MiB, t=3, p=4
}
type KDFParams struct {
    MemoryKiB uint32
    Time      uint32
    Threads   uint8
}

type AdminRecord struct {
    PasswordHash  PasswordHash // "" = first run (§20.7)
    PasswordSetAt time.Time
    WizardNamedAt time.Time
    WizardDoneAt  time.Time
}
type AdminStore interface {
    Admin() AdminRecord
    // UpdateAdmin applies fn to a copy and persists it in one
    // state.Store.Update; on error nothing changes.
    UpdateAdmin(fn func(*AdminRecord) error) error
}

func New(cfg Config) (*Server, error)        // loads or creates the certificate, parses templates, makes the setup token when no password
func (s *Server) Run(ctx context.Context) error // listens (retry every 30 s), serves, renews the certificate daily; nil when ctx ends
func (s *Server) Handler() http.Handler      // the whole chain of §20.4 (for in-process tests)
func (s *Server) TLSConfig() *tls.Config     // the server's TLS config (tests: httptest.Server.TLS)
func (s *Server) Certificate() *x509.Certificate
func (s *Server) Info() Info                  // addresses, URLs, error, certificate, sessions, allow-list (no API call)
func (s *Server) SetupToken() (string, bool)  // "", false once a password exists
func (s *Server) SetPassword(pw string) error // the socket path (§20.11): policy, hash, store, void token, revoke all, refill buckets
func (s *Server) LogoutAll() int
func HashPassword(pw string, p *KDFParams) (PasswordHash, error) // for the daemon when the UI is off
```

`web` imports no daemon or state package; the daemon converts (§0.2
pattern). `daemon.Daemon` keeps the `*web.Server` (nil while the UI is
not served) for the `/v1/web` handlers. The daemon passes
`localapi.NewClient(<its socket>)`: the UI uses exactly the CLI's
transport and the same handlers, validation and errors. (An in-process
transport would save a socket round trip, about 0.1 ms, and was not
chosen: one path is simpler to audit.)

### 20.14 Logging, events and secrets

- **Never logged, never in an event, an error, an API answer or a URL:**
  the admin password (new, current or wrong), its hash, session cookie
  values, CSRF tokens, the certificate key, invite strings, sheet and
  challenge words, the webhook URL and the SMTP password (the last four
  already by §0.5, §18.4, §19.2). **The setup token** appears only in
  its one log line (§20.7) and in the `setup-token` answer.
- Form values are never logged; a handler logs at most the route and
  the API error code. There is no access log.
- Info logs: "web UI listening" (`addr`, `url`, `cert_sha256`); the
  setup token line; certificate created or renewed (`cert_sha256`);
  "web UI sign-in" (`from`), "web UI sign-out". Warn: failed attempts
  (§20.5), an expired user certificate, a re-created certificate.
  Error: cannot listen (once per change of error), a damaged hash.
- **Event kind `web`** (one sentence each): password set (UI or command
  line), password changed, every session signed out, certificate
  created or renewed (with the fingerprint), cannot listen, the listen
  setting changed.

### 20.15 Tests

**Unit, `internal/web`** (fake local API: an `http.Handler` serving the
needed `/v1` paths from memory on a unix socket in `t.TempDir()`, used
through `localapi.NewClient`, recording every call's method, path and
body; an in-memory `AdminStore`; `Config.Now` a settable fake clock;
`Config.KDF` cheap (64 KiB, t=1, p=1) except in the KDF tests; the
server run on a `127.0.0.1:0` `Config.Listener`, the browser trusting
`Certificate()`):

- `TestPasswordHashFormat` (PHC string, parameters, salt length, verify
  right and wrong, `ConstantTimeCompare` used), `TestRehashOnLogin`
  (old parameters upgraded once), `TestDamagedHashRefused` (bad string,
  `m` too large: no allocation), `TestPasswordPolicy` (table),
  `TestHashConcurrency` (one at a time; 503 after the wait).
- `TestSessionExpiry` (idle 30 min and absolute 12 h on the fake clock;
  anonymous sessions stateless, 1 h; cap 32 with eviction),
  `TestSessionRotation` (new cookie on setup, login, password change;
  the old one refused), `TestLogoutAndRevocation` (logout, password
  change revokes others, `LogoutAll`), `TestCookieAttributes` (exact
  `__Host-bwf_session; Path=/; HttpOnly; Secure; SameSite=Strict`, no
  Domain or Expires).
- `TestCSRF`: every POST route without the token, with another
  session's token and with a wrong one → 403 and **no** API call;
  login and setup need the anonymous session's token.
- `TestCrossOrigin`: `Sec-Fetch-Site: cross-site` → 403;
  `Origin: https://evil.example` → 403; a foreign `Referer` without
  `Origin` → 403; same-origin passes.
- `TestHostAllowList`: IP literals v4/v6 with any port, `localhost`,
  the hostname (`Config.Hostname`) and `.local`, a configured name
  (changed live) pass; `evil.example` → 421 with the escaped host and no
  session created.
- `TestSecurityHeaders`: the exact §20.4 set on a page, a redirect, a
  403, a 404, a 421, a 429 and a static file; no
  `Strict-Transport-Security`; `no-store` on HTML.
- `TestNoStateChangeOnGet`: walks every GET route (signed in, with ids
  from the fake) and fails on any non-GET API call or `AdminStore`
  update. The fake fails the test on **any** `/v1/web/*` call from any
  route (§20.8).
- `TestRateLimit`: the 6th attempt from one source → 429 with
  `Retry-After` and **no** hash computed (counted through the KDF hook);
  a token comes back after 60 s (fake clock); the global bucket across
  sources; success refills the source; `SetPassword` refills both.
- `TestSetupToken`: format and normalisation; a wrong token → error and
  rate charge; the right one sets the password and voids the token;
  after `SetPassword` the token is gone and `/setup` redirects; a new
  `Server` with no password makes a different token; the token is logged
  exactly once (captured slog) and appears in no URL, header or other
  log line.
- `TestFirstRunStates`: S0..S3 redirects; the wizard order, resume after
  a "restart" (new `Server`, same store), W2 skip calls `RecoveryInit`,
  the import branch offered only with no key and no set, finish refused
  before W3, `wizard=1` completing setup, a CLI-configured box (sets,
  confirmed, partner) never sees the wizard.
- `TestOneTimeSecretsNotInURLs`: the invite page, the sheet page and
  the challenge page are POST answers with `no-store`; no `Location`
  header and no link on any page contains the invite string, a sheet
  word or a password.
- `TestSecretFieldsNotRefilled` (passwords, token, invite, webhook, SMTP
  password after a 400) and `TestImportRefill` (the 42 words are).
- `TestWriteOnlyAlertSettings`: empty secret fields send no
  `webhook_url` / `password` key in the PUT body (checked on the fake);
  the checkboxes send `""`.
- `TestSetFormFullRequest`: edit sends every field; unchecked boxes
  false; `all_friends` drops `dest`.
- `TestEscaping`: a partner named `<script>alert(1)</script>` and a set
  label with quotes render escaped everywhere; `TestNoTrustedTypes`
  greps the package for `template.HTML(` and the other conversions.
- `TestTemplatesParse`, `TestEveryFormHasCSRFAndID` (parsing every
  rendered page with `webtest`), `TestPagesWithoutJS` (every action is a
  `<form method="post">` or a link; no `on*=` attribute; no inline
  `<script>` or `style=`).
- `TestBYOCommands`: the exact §20.10 text for an IPv4, an IPv6
  (`[::1]`) and a wildcard bind; a display name with shell
  metacharacters appears in no command.
- `TestCertificate`: creation (files 0600, dir 0700, SANs, validity,
  fingerprint format), reuse across restarts, renewal inside 30 days
  (fake clock; fingerprint changes), a user certificate never replaced,
  a mismatched bwf pair re-created; `TestPlainHTTPRedirect` (302 to
  `https://<host>/`, 421 for a refused host, TLS still works on the same
  port).
- `TestSecretsNotLogged`: one full scripted session (setup, wizard,
  invite, accept, sheet, confirm, password change, alerts with secrets)
  with the log captured: no password, hash, cookie value, CSRF token,
  invite string, sheet word, webhook URL or SMTP password in it; the
  setup token exactly once.

**`internal/web/webtest`** (the browser for tests; `golang.org/x/net/html`):

```go
type Browser struct{ /* http.Client with a cookiejar; TLS pinned to a SHA-256 fingerprint
                        (InsecureSkipVerify + VerifyConnection comparing the leaf), as a user checks it;
                        redirects followed; Base URL */ }
func NewBrowser(t testing.TB, baseURL, certSHA256 string) *Browser
func (b *Browser) Get(path string) *Page
// Submit posts the form with this id from p: its hidden fields (csrf, challenge_id, …),
// its defaults, then values overriding them; method and action from the form.
func (b *Browser) Submit(p *Page, formID string, values url.Values) *Page
// Until reloads p's URL (honouring its meta refresh delay, at most every 250 ms in tests)
// until cond holds or timeout; fails the test with the last page's #flash/#form-error otherwise.
func (b *Browser) Until(p *Page, timeout time.Duration, cond func(*Page) bool) *Page
type Page struct {
    Status int; URL string; Header http.Header; Body string
}
func (p *Page) ByID(id string) (text string, ok bool)   // text content; textarea value
func (p *Page) Attr(selectorID, attr string) string     // e.g. Attr("connection", "data-state")
func (p *Page) All(attr, value string) []map[string]string // elements with attr (= value if not ""): their attributes, plus "#tag" (element name) and "#text" (text content)
func (p *Page) Forms() map[string]Form                  // by id
func (p *Page) MetaRefresh() (seconds int, ok bool)
```

Go's `net/http/cookiejar` never sends a `Secure` cookie over plain
HTTP; every test therefore runs over TLS (which is also the only
transport the UI has), pinned by fingerprint.

**Daemon and state:** `TestV3StateFileMigrates` and the other §20.12
tests; `/v1/web` (status, token while unset and 409 after, password
from the socket revoking sessions and voiding the token, logout-all,
answers with `WebUI` false and with `off`); listen precedence (flag,
env, config, state, default) and `listen_source`; a bind failure is
retried and reported, not fatal; `PUT /v1/settings` `web` validation
(table) and live `allowed_hosts`; `BoxStatus.DataDir`.

**CLI** (`cmd/bwf/web_test.go`): `bwf web` and `--json`, `bwf web
token` (and its 409), `bwf web password` reading only stdin (never an
argument), `logout-all`, `bwf settings --web-listen/--web-allowed-hosts`.

**End-to-end (`test/e2e/webui_*`, real restic 0.18.0, in-process
daemons from the harness with `WebUI: true, WebAddr: "127.0.0.1:0"`,
fingerprint and address from `localapi.Client.Web`):**

- `TestWebUIDoneWhen` (the M6 acceptance): a loopback rendezvous and two
  boxes. For each box, through the browser only: read the setup token
  from that box's log line (as a user would) and check it equals
  `bwf web token`'s; `/setup`; W1 name; W2 one folder of random files
  (a `t.TempDir()`), all friends; W3 show the sheet, read the words
  from `span.word[data-key-pos]`, confirm through `challenge-form` /
  `confirm-form`. Box A: W4 `invite-form` → `#invite-string`. Box B: W4
  `accept-form` with it → the friend page, `Until` `#connection`
  `data-state` is `connected` (following the meta refresh); both pages
  show the same `#verification-phrase`. Box A: the wizard has started
  the first backup, so the set page has no `run-form` while it runs;
  `Until` the form is back, then `run-form`;
  `Until` `#run-state` is `idle` with a `#last-success`, and the
  `[data-mirror-partner=<B>]` element has `data-newest-snapshot` equal
  to the newest local snapshot (from `/sets/{id}/snapshots?from=local`).
  Then `/sets/{id}/snapshots?from=<B>` lists that snapshot, and
  `restore-form` with `from=<B>`, `snapshot=latest` and an empty target
  → `Until` `#restore-state` is `done`; the target tree equals the
  source (names, sizes, contents, modes). Apart from the harness's
  per-box set-up (rendezvous, forwarder bind addresses, §19.15), the test
  makes no local API call except `Web` (address, fingerprint) and
  `WebSetupToken` (the cross-check).
- `TestWebUIBringYourOwnCommands`: on box B's friend page for A, take
  the text of every `pre[data-run]` in page order
  (`byo-env`, `byo-init`, `byo-backup`, `byo-restore`), replace only
  `/path/to/data` and `/path/to/restore` with temporary directories,
  and run the result with `sh -ec` (`HOME` a temporary directory,
  `PATH` with restic's directory); the restore equals the data; the
  password file exists with mode 0600; `byo-cron` parses as five time
  fields and a command that contains `RESTIC_REPOSITORY='<repo_url>'`.
  Running `byo-env` and `byo-init` a second time stops at `restic init`
  (the repository exists) and leaves the password file unchanged.
- `TestWebUISecretsNotLogged`: after the two tests' flows, neither box's
  log contains the admin password, a cookie value, a CSRF token, the
  invite string, a sheet word (with the key word list), or the setup
  token except in its one line.
- `TestWebUIHostAndTLS`: against a real daemon: `Host: evil.example` →
  421; plain HTTP → 302 to https; the served certificate's fingerprint
  equals `WebStatus.CertSHA256`; a restart keeps the fingerprint.

Each test process binds in its own `127.<a>.<b>.0/24` as §19.15 says.
`WebUI` is false by default, so tests that embed the daemon start no
web server and need no change for it. Tests that do change: the state
migration tests (they now expect v4) and any test that compares exact
`Settings` or `BoxStatus` JSON (new `web` and `data_dir` keys).
`cmd/bwfd` tests that start a daemon through `run` must pass `--web
off` (or `127.0.0.1:0`), since `cmd/bwfd` always sets `WebUI`.

**Review-round tests** (§20.17; each was mutation-checked against the
line it guards): in `internal/web`, `recovery_gate_test.go`
(`TestRecoveryGateAfterWizard`, `TestRecoveryChallengeNeedsPasswordAgain`,
`TestRecoveryGrantExpires`, `TestRecoveryExemptionNeedsBoth`,
`TestRecoveryGateInWizard`, `TestWizardSheetStepMandatory`,
`TestSheetWordsOnlyOnTheSheet`), `TestSignInFormSurvivesFloods`,
`TestKnownSourceNotLockedOut`, `TestConnectionsPerSource`,
`TestSetupTokenRateLimited`, the suffix and prefix negatives of
`TestHostAllowList`, `TestRestoreFormFullRequest`, `sheetwords_test.go`
(`TestExplainSheetError`, `TestImportTypedLikeThePrintedSheet`), and
`review_ux_test.go` (first backup, sheet wording, plain errors, refresh,
does-not-fit, copy state and `TestLatestThere`, mirrors-grow note,
restore pages, alert test, paused sets, local-only confirmation and old
copies, the sheet on a phone); in `internal/daemon`,
`TestQuotaFullMessageIsActionable`, `TestTheirDefaultWarningOnlyWithoutSets`
and the copy state of a set missing from a report in
`TestSetStatusAggregation`; in `test/e2e`, `TestSheetWordLeakPatterns`
and the wider `assertNoSheetWords`.

### 20.16 Departures and additions (for `DECISIONS.md`)

1. **HTTPS only, with a self-signed certificate made by bwfd** (§20.2);
   fingerprint in the log, `bwf web` and Settings; no plain-HTTP mode,
   no HSTS; a user may supply their own certificate. Plan §12.1 says
   "secure cookies" and does not name the transport. **For the owner.**
2. **Default listen address `:8420` on every address** (§20.3), safe
   before setup because only the setup page answers and it needs the
   token from the log. **For the owner.**
3. `daemon.Config.WebUI` (default false) departs from "zero values mean
   production" so that embedding programs and tests never open port
   8420 (§20.3).
4. **Argon2id** (64 MiB, t=3, p=4, RFC 9106 second recommended option)
   from `golang.org/x/crypto/argon2`, a new package of an existing
   module; one hash at a time; parameters stored in a PHC string
   (§20.5).
5. Password at least 12 characters, no composition rules, no Unicode
   normalisation (§20.5). **For the owner** (provisional).
6. Rate limits: 5 attempts per source (refill 1/min) and 20 in total
   (refill 1 per 30 s), delays rather than lockout; `bwf web password`
   over the socket is the reset path (§20.5).
7. Sessions in memory only (a restart signs everyone out); idle 30 min,
   absolute 12 h; the recovery sheet always needs the password again,
   except in the wizard within 5 min of entering it (§20.6). **For the
   owner** (the exemption).
8. CSRF: per-session synchronizer token plus the standard library's
   `http.CrossOriginProtection` plus a Referer check; anonymous sessions
   for the login and setup forms (§20.4, §20.6).
9. Host allow-list (any IP literal, `localhost`, the host name, `.local`,
   `settings.web.allowed_hosts`), ports never compared (§20.4).
10. Setup token in memory only, a new one at every start until a
    password is set, logged once (the plan's requirement) and readable
    with `bwf web token` (§20.7).
11. **Wizard** of product-model §3 A with stored markers
    `wizard_named_at` and `wizard_done_at`; the sheet step cannot be
    skipped; "all friends" checked by default for the first set; the
    "store only for a friend" choice still creates and confirms a
    household key (§20.7). **For the owner.**
12. **State schema v4** (`settings.web`, `web_admin`); **M7 uses v5** (*S3:* v6, §21.9)
    (supersedes §17.4, §18.7, §19.3.1, §19.17 item 12 and the two
    `DECISIONS.md` lines) (§20.12).
13. The UI calls the local API over the unix socket with the CLI's
    client (§20.13); new `/v1/web` endpoints and `bwf web` commands for
    the token, the password and sessions (§20.11); `BoxStatus.DataDir`.
14. One-time secrets (invite string, sheet, challenge) are rendered in
    the POST answer with `no-store`, never fetched by a GET or put in a
    URL (§20.8).
15. The 42 words of a recovery import are re-filled after an error,
    unlike every other secret field (§20.8). **For the owner.**
16. Bring-your-own commands use the user's own password in
    `~/.config/bwf-restic/<id8>.password` (not on the recovery sheet,
    said on the page) and interpolate only local values (§20.10).
17. No folder browser in M6: paths are typed and checked by the API
    (§20.9).
18. Colours from the public site plus one error red (§20.9).
19. The certificate and its key are PEM files in `<data>/web/`, outside
    `state.json` (plan §13 says one JSON file for state), so a user can
    replace them with their own (§20.2).
20. The bwf-made certificate is valid 397 days and renewed 30 days
    before it ends, so its fingerprint changes about once a year and the
    browser warns again then (§20.2). **For the owner.**

**Builder's changes to this section** (made while implementing; each
is also noted where it applies):

21. The package is `internal/web` (this contract and plan §13), not
    `internal/webui` as the M6 task text said.
22. `parsePHC` accepts parameters equal to the server's own `KDFParams`
    even outside the 8 MiB..256 MiB bound, so the 64 KiB test hook
    verifies (§20.5).
23. `web.Config.ListenSource`, and `daemon.Config.WebHostname` /
    `WebKDF` (test hooks passed through to `web.Config`; `WebKDF` also
    hashes `POST /v1/web/password` while the UI is off) (§20.3, §20.13).
24. The confirm form carries hidden `positions` and `from` besides
    `challenge_id` (§20.9); `webtest.Page.All` maps also hold `#tag` and
    `#text` (§20.15).
25. The Settings UDP port stays editable with "this run uses port N"
    when the port in use differs (§20.9); with `all_friends` checked the
    set form leaves `destinations` out (§20.9).
26. `POST /setup` checks the password policy before charging an attempt
    (only the token check is charged) (§20.5); an `Origin` that
    disagrees with `Sec-Fetch-Site: same-origin` is refused (§20.4);
    POSTs get the session and token `403` before any gate redirect
    (§20.4); `/static/<unknown>` is `404` in every state (§20.8).
27. The file layout of §20.1 (pages.go, pages_auth.go, pages_welcome.go;
    no pages_home.go or pages_diag.go). The 10 s wait for the hash slot
    is a package variable so that a test can shorten it.

M6 changes no item of plan §15 and no "decided" item: §15.9 is met
(authentication, CSRF, binding only where configured), §15.10 holds
(the setup token's one log line is plan §12.1's own requirement), and
nothing touches storage policy, pairing or keys.

### 20.17 Review round (M6 review)

A review of the built UI found 29 points; the changes are in the
sections above and listed here for `DECISIONS.md` (numbers continue
§20.16):

28. The confirmation words are gated like the sheet (§20.6): a grant of
    30 min and 3 challenges from showing the sheet, else the password
    again; a confirm with a challenge the session was not given is `409`.
    The wizard's sheet exemption needs setup not complete and the sheet
    not confirmed. bwfd's own challenge endpoint keeps no limit (the
    socket is trusted, §19.14).
29. The wizard cannot be finished, nor marked done by an invite or
    accept with `wizard=1`, before the sheet is confirmed (§20.7); W2's
    set is backed up at once.
30. Anonymous sessions are stateless signed cookies, valid 1 h (§20.6);
    known sources (signed in before) are not held back by the global
    bucket (§20.5); connections are capped per source, idle keep-alives
    end after 30 s (§20.4).
31. Self-reloading pages reload every 15 s (10 s for a restore), say so
    under the heading and offer `?refresh=0` (§20.9).
32. Error pages have plain headings by status ("Not found", "Not
    allowed", "This box is busy", ...); API errors lose their
    `field: ` prefix and transport details.
33. A recovery import's errors and notices name the printed sheet's
    places ("row 3, word 1 (key word 9)", "the check word of row 3",
    "the first check word at the end"), not bwfd's positions 1..42; the
    printed table is accepted as typed (numbers and headings dropped).
34. The banner and the sheet say how to get to the sheet in the UI; the
    recovery and home pages say when the printed sheet lists fewer
    friends than there are now ("print it again").
35. Copy state agrees across Home, the friend page and the set page:
    friend cards say why a friend is not connected and how old its
    report is; the friend page dates the report and prefers this box's
    copy state to an older report; the set page says "Not there yet"
    while the friend's newest snapshot is older than the start of the
    last successful run (a snapshot's time is when restic started it;
    after a failed run: while no round has completed since the last
    success); the snapshot's time is labelled "taken", not "copied".
36. A set that does not fit says so on Home, the friend card and the
    set page with what can be done (§19.10's wording).
37. "Copies only grow" (`mirrors_grow`) is a note on the set page, not a
    warning banner.
38. Restore pages say that files keep their full original paths under
    the target, name the source ("this box", "<friend>'s box"), and say
    that no progress figures are shown; the set page lists the last 5
    restores started through the UI (in the UI's memory: the local API
    has no list of jobs). A friend that still holds a copy of a set the
    set no longer goes to is offered for snapshots and restore.
39. The test alert's outcome is shown at the top of Settings; with no
    destination the page says to fill one in and save.
40. A paused set is said on Home and its page, which has "Resume
    backups" (`POST /sets/{id}/resume`, §20.8); the flash after bringing
    a set back says how to resume it.
41. An edit that takes every friend off a set that goes to friends asks
    for the "Keep this set on this box only" box first (`409`).
42. On a phone the sheet stays a table and each row's check word is
    labelled for screen readers; a wrong word on the confirm form is
    marked inside its label (`aria-invalid`, `aria-describedby`).

---

## 21. M5b slice 3: delayed deletion, freeze, delete propagation; web UI Let's Encrypt

Owner decisions: `DECISIONS.md` "Owner decisions after M6 (2026-12-05)"
and `docs/design/product-model.md` §5 and §11.2. Deletion protection is
option (a): it **replaces** the plan's manual 24-hour prune window
(plan §9.1) and changes plan §15.5 (the replacement text is §21.15).
Web UI certificates: self-signed stays the default, Let's Encrypt is an
option for a box with a public DNS name. This section replaces the
reservation in §19.13. **No other item of plan §15 changes**; §21.15
lists every plan sentence this slice makes obsolete.

**Owner of the slice:** the S3 builder (`internal/storage`,
`internal/mirror`, `internal/scrub`, `internal/control`,
`internal/state` (schema v5), `internal/daemon`, `internal/localapi`,
`internal/alert`, `internal/web`, `cmd/bwf`, `cmd/bwfd`). End-to-end
tests: `test/e2e/hold_*` and `test/e2e/webacme_*` (another engineer),
plus the updates of existing e2e tests listed in §21.14.

**Out of scope:** unpair, grace periods and replace device (M7); the bwf
app and roaming laptops (own milestone, approved); devices; a box-wide
default hold setting (every pairing starts at the default, §21.2).

**Dependencies.** No new Go module. New packages of modules already
required: `golang.org/x/crypto/acme` and `golang.org/x/crypto/acme/autocert`
(module `golang.org/x/crypto` v0.59.0), and through autocert
`golang.org/x/net/idna` (module `golang.org/x/net` v0.62.0, already
direct) with `golang.org/x/text/...` (already required, indirect).
`go.sum` already holds both modules (checked: `go list -deps
golang.org/x/crypto/acme/autocert` resolves offline). There is no
`vendor/` directory. One `DECISIONS.md` line records the new packages.

**Import rules (§0.2):** unchanged between bwf packages. `internal/web`
gains the modules column entries `golang.org/x/crypto/acme`,
`golang.org/x/crypto/acme/autocert`. `internal/storage` still imports no
bwf package, `internal/mirror` none, `internal/control` none.

### 21.1 Names

| Name | Meaning |
|---|---|
| **owner** | The box whose data a repository holds (the caller of storage and control requests on the storing box) |
| **storer** | The box that stores it (the friend) |
| **hold setting** | A value per side per pairing: `days` (7..365) or `until_approved`. A box's own setting for a pairing (`mine`) asks how long the friend must hold deletes of *my* data there, and is also the floor it applies to the friend's data *here* |
| **effective hold** | What a storer applies to one owner's area: the longer of the two in-force settings (§21.2). It is computed **by the storer** and is the same for every repository of the area (`default` and the sets) |
| **held file** | An object a partner deleted, kept in the holding area of its area until it is purged |
| **holding area** | `<area>/.bwf-hold/`, outside every served repository tree (§21.4) |
| **purge** | Removing a held file for good (§21.5) |
| **approval** | The storer's owner releasing everything held for one partner at that moment (§21.5.2) |
| **freeze** | A flag that stops every purge of one area. Two independent flags per area: set by the storer locally, or by the owner over control (§21.5.3) |
| **put back** | Moving held files back into the served tree, only while frozen (§21.5.4) |
| **propagation** | The owner's mirror deleting on a friend the objects that a local prune removed (§21.8) |
| **set purge** | The owner deleting a whole set's copy on a friend after the set's definition is gone, so that the friend's slot is freed (§21.6) |

### 21.2 Hold settings: values, in force, pending, exact rules

> **Amended by §25.6:** while the storing box holds none of the partner's data, a change of either record applies there at once (this replaces §23.4's exception in G2).

**Values.** `HoldValue` is exactly one of `days: n` with
`MinHoldDays` (7) ≤ n ≤ `MaxHoldDays` (365, provisional) or
`until_approved: true`. Order: `days a` < `days b` iff a < b; every
`days` value < `until_approved`. `longer(a, b)` is the larger.
`DefaultHoldDays` is 30. One hold "day" is `Timing.HoldDay` (24 h;
tests shorten it, §21.13).

**Records.** Each box keeps, per pairing, two records:

- `mine`: this box's own setting for the pairing;
- `theirs`: the partner's setting **as this box learned it** from the
  partner's `POST /v1/hold` (§21.3). `known` is false until the first
  push arrives; until then `theirs` is `days 30` (the default, the
  conservative assumption for an older partner, which never pushes).

Each record is `{value, since, pending}` where `pending` is null or
`{value, recorded_at, effective_at}`; `effective_at` is null when the
pending change waits for an approval (below). Times are always **this
box's own clock**; a time sent by the partner is never used for any rule.

**Definitions** (rec is a record, t a time on this box):

```
target(rec)      = rec.pending.value if rec.pending != null, else rec.value

promote(rec, t):           # applied before every read and every change
  if rec.pending != null and
     ( (rec.pending.effective_at != null and t >= rec.pending.effective_at) or
       (rec.pending.effective_at == null and approved_at >= rec.pending.recorded_at) ):
      rec.since = rec.pending.effective_at, or approved_at for an approval
      rec.value = rec.pending.value
      rec.pending = null
  # approved_at: the time of the latest approval on THIS box for this
  # pairing (pairings[].hold.approved_through, §21.5.2), or never.

change(rec, v, t):         # t = when this box records the change
  promote(rec, t)
  if v == target(rec):           return               # (C1) a re-send changes nothing
  if v >= rec.value:                                  # (C2) lengthening or equal: at once
      rec.value, rec.since, rec.pending = v, t, null  #      (also cancels a pending shortening)
  else:                                               # (C3) shortening: delayed
      rec.pending = { value: v, recorded_at: t,
                      effective_at: t + D * HoldDay   if rec.value == days D
                                    null              if rec.value == until_approved }

in_force(rec, t) = (promote(rec, t); rec.value)

effective(t) on the storer, for the partner's area
             = longer(in_force(mine, t), in_force(theirs, t))
```

- (C3) replaces a pending change that was already there; its delay
  counts from t and from the value **in force** (not from the earlier
  pending value). Example: in force 60, pending 30 recorded at t1; at t2
  the user picks 7: pending 7, effective at t2 + 60 days.
- Leaving `until_approved` (its old period is unbounded) is a
  shortening that takes effect at the **first approval on the box that
  applies it**, recorded at or after the change (`effective_at` null).
  On the storer that is the storer's owner approving (§21.5.2); for a
  box's own `mine` record applied to the partner's data on that box it
  is that box's own approval.
- Before the first push `theirs` is `days 30, known: false`; the first
  value learned is an ordinary `change` at its arrival time, so a
  partner's 7 days applies on this box 30 days after it was first
  learned (**for the owner**, §21.16). *(Superseded by §23.4: the first
  value learned applies at once (`Learn`); later values follow C1 to
  C3.)*
- `mine` starts at `days 30` when a pairing is stored (and at the v5
  migration, §21.9). The user changes it with `PUT
  /v1/partners/{ref}/hold` (§21.10): `change(mine, v, now)`.
- A box **pushes** `target(mine)`, never its pending times; the
  partner runs its own `change(theirs, v, arrival)`.
- The daemon promotes due pending changes in its hold loop (§21.5.1) and
  stores the result (`store.Update`, event `hold`).

**Guarantees** (each has a unit test, §21.14):

- G1: every held file is kept at least `MinHoldDays` (the effective hold
  is never shorter), unless the storer's owner approves or removes it
  (§21.5.2, §23.2).
- G2: a shortening of either side's setting, recorded at t on the box
  that applies it, takes effect there no earlier than t plus that side's
  old in-force period, or at the next approval there when the old value
  was `until_approved`. Neither box alone, so no single compromised
  box, can shorten what the other box applies faster than that.
  *(§23.4: except the first value a box learns from the partner, which
  applies at once, floored by the storer's own setting.)*
- G3: re-sending the same value never restarts, extends or shortens a
  delay (C1); pushes are idempotent.
- G4: lengthening applies at once, also to files already held (the purge
  rule reads the effective hold at purge time, §21.5.1).
- G5: no time sent by a partner enters any formula.

A file deleted while a shortening is pending is purged at the earliest
when the shortening has taken effect and its own new period has run out;
the storer's owner has had the old period's notice (the
`hold_shortening` alert, §21.7).

### 21.3 Control API additions (control version 1)

Everything is additive: readers ignore unknown fields (§18.1) and the
control version stays **1**. A storer with S3 adds a `hold` object to its
`GET /v1/status` answer; **its presence is the capability** (like
`max_sets`, §19.6). An older storer has no `hold` and answers the new
endpoints `404 unknown_api`; the owner never calls them then (§21.3.4).

#### 21.3.1 `GET /v1/status` additions

*(§23.5.3: "16 entries ... inside the 64 KiB limit" holds for an older caller; a caller that sends `max_repositories` accepts up to 1025 entries and 4 MiB. §23.2.5 and §23.3.4 add `removals`, `week_window_s` and `week_moved_bytes`)*

Top level (about the caller's area on the answering box; the caller is
the owner, the answering box the storer):

```json
"hold": {
  "storer":    {"value": {"days": 30}, "since": "2026-12-05T10:00:00Z", "pending": null},
  "owner":     {"known": true, "value": {"days": 30}, "since": "2026-12-05T10:05:00Z",
                "pending": {"value": {"days": 7}, "recorded_at": "2026-12-06T09:00:00Z",
                            "effective_at": "2027-01-05T09:00:00Z"}},
  "effective": {"days": 30},
  "frozen_by_owner": false,
  "frozen_by_owner_at": null,
  "frozen_by_storer": false,
  "frozen_by_storer_at": null,
  "approved_through": null,
  "held_bytes": 0,
  "held_files": 0,
  "oldest_held_at": null,
  "next_purge_at": null,
  "window_s": 86400,
  "moved_bytes": 0,
  "moved_snapshots": 0
}
```

*(Review:)* each `repositories[]` entry also carries `"moved_keys": n`,
the key files moved to the hold within the window (§21.7).

- `storer`: the answering box's own setting for this pairing (its
  `mine`), `owner`: the caller's setting as the answering box recorded
  it (its `theirs`), both after `promote`. `effective`: what it applies
  now. `pending.effective_at` null: waits for the storer's approval.
- `frozen_by_*`: the two freeze flags of this area (§21.5.3).
  `approved_through`: the storer's latest approval for this area.
- `held_*`, `oldest_held_at`, `next_purge_at`: the area's holding area
  (`next_purge_at` null when frozen, empty, or `until_approved`).
- `window_s`, `moved_bytes`, `moved_snapshots`: what moved to hold in
  the last `window_s` seconds (`Timing.HoldBurstWindow`, 24 h), for the
  owner's burst alert (§21.7).

Each `repositories[]` entry gains:

```json
"held_bytes": 0, "held_files": 0,
"moved_bytes": 0, "moved_snapshots": 0,
"snapshot_files": 12,
"scrub": {"last_pass_at": "...", "checked_files": 411, "corrupt_files": 1,
          "corrupt_objects": ["data/9f2c...64 hex"]}
```

- `used_bytes` and `files` stay the repository's **served** files;
  `held_*` are its files in the holding area. `total.used_bytes` and
  `total.files` include held files (the quota and the file allowance
  limit both, §21.4.5).
- `snapshot_files`: served files in its `snapshots/` (the burst
  denominator, §21.7).
- `scrub.corrupt_objects`: up to `control.MaxCorruptObjects` (16) object
  names (`<type>/<64 hex>`, no fan-out directory) of `corrupt_files`,
  sorted; the owner repairs them (§21.8.4). Omitted when empty.
- `append_only` is **false** from an S3 storer (deletes are accepted
  into the hold); `prune_window_until` stays `null` for ever (the window
  is replaced); `grace_until` is M7's (§22.7.4).
- Size: 16 entries with 16 names each stay below 30 KiB, inside the
  64 KiB limit. The client additionally refuses (`ResponseError`) a
  `corrupt_objects` list longer than 16 or a name that does not match
  `^(data|index|keys|snapshots)/[0-9a-f]{64}$`.

#### 21.3.2 `POST /v1/hold` (owner → storer)

A **full-state, idempotent** put of the caller's wishes for its own area.
Body at most 4 KiB, `Content-Type: application/json`, unknown fields
ignored:

```json
{"setting": {"days": 30}, "freeze": false}
```

- Both fields are required (`400 bad_request` otherwise, or for a value
  outside §21.2).
- `setting`: `change(theirs, setting, arrival)` on the storer (C1 makes
  a re-send a no-op; `known` becomes true).
- `freeze`: sets or clears **only** `frozen_by_owner` (the storer's own
  flag is untouched; §21.5.3). Setting an already set flag keeps its
  `frozen_by_owner_at`.
- `200`: the `hold` object of §21.3.1 after the change.
- Errors: `403 unknown_peer`, `405`, `503 unavailable` (the area is not
  served yet; state is not changed then).
- The storer records an event `hold` for a change it did not have
  before ("Bob's box asks to hold deletes for 7 days instead of 30; this
  takes effect here on 2027-01-05 (after the old 30 days)."; "Bob froze
  his data on this box."), never for a no-op.

#### 21.3.3 `POST /v1/hold/put-back` (owner → storer)

```json
{"repositories": ["default", "0d3c5e7a9b1f2d4c6e8a0b2d4f6a8c0e"]}
```

Puts the caller's held files of the listed repositories (empty list:
all) back (§21.5.4). `409 not_frozen` unless the area is frozen (either
flag). `200`: `{"put_back": n, "put_back_bytes": n, "already_there": n,
"damaged": n, "failed": n, "remaining": n}` (*review:* `failed` counts
held files that could not be moved back, an I/O error on the storer;
they stay held and are not in `remaining`); each call works at most 20 s
(`storage.PutBackBudget`) and the owner calls again while `remaining` >
0. Unknown repository ids are ignored. Client timeout 2 min.

#### 21.3.4 Client, push schedule and older partners

```go
package control

const MaxCorruptObjects = 16

type HoldValue struct {
    Days          int  `json:"days,omitempty"`
    UntilApproved bool `json:"until_approved,omitempty"`
}
type HoldPending struct {
    Value       HoldValue  `json:"value"`
    RecordedAt  time.Time  `json:"recorded_at"`
    EffectiveAt *time.Time `json:"effective_at"`
}
type HoldSetting struct {
    Known   bool         `json:"known,omitempty"` // owner record only
    Value   HoldValue    `json:"value"`
    Since   time.Time    `json:"since"`
    Pending *HoldPending `json:"pending"`
}
type HoldReport struct { /* the fields of §21.3.1, json names as shown */ }
type HoldRequest struct {
    Setting *HoldValue `json:"setting"`
    Freeze  *bool      `json:"freeze"`
}
type PutBackResult struct {
    PutBack, PutBackBytes, AlreadyThere, Damaged, Remaining int64 // json: put_back, put_back_bytes, already_there, damaged, remaining
}
// StatusResponse gains  Hold *HoldReport `json:"hold,omitempty"`  (nil: an older storer)
// RepoStatus gains      HeldBytes, HeldFiles, MovedBytes, MovedSnapshots, SnapshotFiles int64
// ScrubStatus gains     CorruptObjects []string `json:"corrupt_objects,omitempty"`
// ServerConfig gains    Hold    func(pairingID string, req HoldRequest) (HoldReport, error)
//                       PutBack func(ctx context.Context, pairingID string, repos []string) (PutBackResult, error)
// (nil: 404 unknown_api; an error wrapping ErrNotFrozen: 409 not_frozen; other errors: 503)
// (builder) an error wrapping ErrBadHold (a setting outside 7..365 days): 400 bad_request
// (builder) func ValidObjectName(s string) bool: "<type>/<64 hex>", for corrupt_objects
func (c *Client) Hold(ctx context.Context, partner netip.Addr, version int, req HoldRequest) (HoldReport, error)
func (c *Client) PutBack(ctx context.Context, partner netip.Addr, version int, repos []string) (PutBackResult, error)
```

`HoldValue` validation is in `control` (`Valid() bool`) and repeated in
`state` (no import between them, §0.2).

**Push (each pairing manager, as owner):** while connected and the
partner's last report has `hold`, the manager sends `POST /v1/hold` with
`target(mine)` and its `freeze_there` flag when any of these holds:

1. the report's `hold.owner` differs from what this box wants (`known`
   false, or `target(report.owner) != target(mine)`), or
   `frozen_by_owner != freeze_there`;
2. the user just changed `mine` or `freeze_there`;
3. the first report after connecting.

The answer replaces the cached report's `hold`. A failure is retried
after 30 s, doubling to `Timing.StatusPoll`, and shown as
`Partner.Hold.PushError`. While the partner is not connected the wish is
only stored (state), and sent on connect. A partner without `hold` in its
report is never sent hold calls; it shows `hold_unsupported` (§21.7).

**Trust.** The storer identifies the caller by its tunnel address as for
every control call; a caller can change only its own `theirs` record and
its own `frozen_by_owner` flag, and put back only its own area. It
cannot approve anything, cannot clear the storer's freeze and cannot
make anything happen sooner than §21.2 allows.

### 21.4 Storage: deletes go to the holding area

#### 21.4.1 What restic sends (measured with restic 0.18.0)

Against a rest-server with deletes allowed and every request logged
(scratch measurement, 2026-12-05): `forget` sends `DELETE
/snapshots/<id>` per removed snapshot; `prune` first uploads the new
index (`POST /index/<new>`), then `DELETE /index/<old>` for every
replaced index file, then `DELETE /data/<id>` for every removed pack;
`key remove` sends `DELETE /keys/<id>`; every command ends with `DELETE
/locks/<id>`; `unlock` deletes only `locks/`. restic never deletes
`config`. Afterwards `restic check` passed. So restic's own order is
snapshots → index → data, the order §21.8 uses.

#### 21.4.2 DELETE per path type (every repository of an area: `/` and `/sets/<sid>/`)

The rest-server handlers are now **always** built with `AppendOnly:
true`, so rest-server itself never removes anything but lock files.
Every other delete is bwf's wrapper (`Repo.serveRepo`), before
rest-server:

| Request (inner path) | Answer |
|---|---|
| `DELETE /locks/<64 hex>` | rest-server, removed at once (`200`; missing: `200`). Locks are not data: restic writes and deletes one per command and lists `locks/` to find other clients |
| `DELETE /{data,index,keys,snapshots}/<64 hex>`, object served | moved to the holding area (§21.4.4), `200` |
| the same, object not served (absent, or already held) | `200`, nothing changes (idempotent, as rest-server; restic retries deletes) |
| `DELETE /config` | `403`, `text/plain`, "bwf: a repository config is never deleted"; always (it was `200` outside append-only before) |
| any other `DELETE` | rest-server's answer (`404`/`405`), nothing touched |
| a `DELETE` for a set that is not served | `404` before anything is touched (§19.5.2) |

`HEAD`, `GET` and listings never show held files: they are outside the
served tree, so after a `200` restic sees the object gone, exactly as
with a real delete. An upload of an object whose name is held is an
ordinary upload (§21.4.6).

Plan §15.4 is unchanged: the holding area is not reachable by any URL
(rest-server routes only `/`, `/config` and the five type directories,
bwf only `/sets/<32 hex>/...`), and it is per area.

#### 21.4.3 Holding area layout and naming

```
<area>/.bwf-hold/                               one per area (pairing); 0700, made on first use
<area>/.bwf-hold/<repo_id>/                     repo_id: "default" or a set id
<area>/.bwf-hold/<repo_id>/snapshots/<64 hex>
<area>/.bwf-hold/<repo_id>/index/<64 hex>
<area>/.bwf-hold/<repo_id>/keys/<64 hex>
<area>/.bwf-hold/<repo_id>/data/<2 hex>/<64 hex> data keeps restic's fan-out (a large prune holds many packs)
<area>/.bwf-hold/<repo_id>/<type>/[<2 hex>/]<64 hex>.pending   a move in progress (§21.4.4)
```

- **Inside the area, outside every served tree**: the same file system
  as the served file for sure (an atomic `rename`, also when
  `<data>/repos` is a separate mount), and removed together with the
  area (after the grace period, §22.3.5). A set's repository directory
  (`sets/<sid>/`) never contains it. The area root **is** the `default`
  repository's root, so `.bwf-hold/` sits there beside `sets/` (as
  `sets/` already does); it cannot collide with restic's root entries
  (`config`, `data`, `index`, `keys`, `locks`, `snapshots`). restic
  0.18.0 ignored a stray *file* in the root (§19.10); the builder
  measures `restic check` and `restore` on a copied area directory with
  `.bwf-hold/` and `sets/` present and records the result.
- **Named by the object's hash**, one file per (repository, type, id):
  a held copy can be found with one `stat`. A second hold of the same
  id (re-uploaded, then deleted again) replaces the first (§21.4.4).
- **Held since = the file's mtime**, which bwf sets when it moves the
  file (the upload time is lost; nothing needs it). No index file: the
  purge walks the directory (§21.5.1), so memory does not grow with the
  number of held files.

#### 21.4.4 The move, and crash safety (fails towards a longer hold)

Under the area's `holdMu` (one mutex per area; deletes, purges, put-back
and the drop of §21.4.6 take it; uploads do not):

1. `Lstat` the served path; not a regular file → `200`, done.
2. `MkdirAll` the hold directory (0700).
3. `rename(served, held + ".pending")`. From here on the object is not
   served.
4. Open the `.pending` file, `Chtimes(now, now)`, `Sync`, close.
5. If `held` exists (an earlier hold of the same id), subtract its charge
   from the held count (ledger, §21.4.5).
6. `rename(held + ".pending", held)` and sync the hold directory and the
   served directory.
7. Ledger: the charge moves from the repository's served count to its
   held count (the area total is unchanged); record the move in the
   burst window (§21.7); call `Hooks.OnHold(repoID, "<type>/<id>")`
   (the daemon's scrub list, §21.8.4). Answer `200`.

A failure in steps 2..6 answers `500` after undoing what it can (a
`.pending` file is renamed back if step 6 was not reached); restic
retries.

**Crash recovery, at `Add`** (the walk that measures the area, §17.2):
every `*.pending` file under `.bwf-hold` gets `Chtimes(now)` (the time of
the walk, later than the real hold time), `Sync`, and is renamed to its
final name, replacing one that exists. A crash can therefore only make a
hold **longer**. A rescan (not `Add`) counts `.pending` files as held
and leaves them.

**Clock floor.** A held file whose mtime is earlier than
`HoldRule.NotBefore` (the pairing's `created_at`, passed by the daemon)
cannot be right (a box that booted with its clock at 1970 before NTP).
The purge resets such a file's mtime to now (Warn log once per pass,
event `hold`) instead of purging it. A clock that is wrong by a smaller
amount is not detected (known gap, §21.16).

#### 21.4.5 Accounting (quota and file allowance)

The ledger (§19.5.4) keeps, per repository, a **served** count (charge,
files) and a **held** count; the area total is their sum over every
repository plus anything else in the area.

- Quota and `MaxFiles` are checked against the area total, so **held
  files count against both** (product-model §5). A partner that fills
  its quota and then deletes does not gain room until the purge.
- Moves: served → held. Purge and the drop of §21.4.6: held → gone.
  Put back: held → served. Each bumps the generation (§17.2).
- `scanArea`: a regular file under `.bwf-hold/<repo_id>/` counts as held
  for that repository when `repo_id` is `default` or a served set;
  anything else under `.bwf-hold` (a hand edit, a set not served) counts
  in the total only and is logged once. Upload temporary files are not
  removed there (there are none).
- `Status` (§19.5.4) gains per repository `HeldBytes`, `HeldFiles`,
  `MovedBytes`, `MovedSnapshots`, `SnapshotFiles`, and on `AreaStatus`
  `HeldBytes`, `HeldFiles`, `OldestHeldAt`, `NextPurgeAt`, `MovedBytes`,
  `MovedSnapshots`. `UsedBytes`/`Files` of a repository are its served
  files only; the area's include held files.
- The 4 KiB charge rule is unchanged (a held file costs what it cost
  served).

#### 21.4.6 An upload of a held object; races

- **Re-upload (decision).** An upload of `<type>/<id>` while that id is
  held in the same repository is written normally by rest-server (which
  verifies that the body's SHA-256 is the name). When rest-server has
  answered `200`, the wrapper (under `holdMu`) removes the held copy, if
  any, and subtracts it (held → gone). The served copy is verified, so
  the held one was either identical or damaged; nothing is lost. There
  is **no cheap restore** from the hold on upload: restoring without
  reading the body would trust the held bytes, and an owner that
  re-uploads (a repair, §21.8.4) sends the body anyway. The upload needs
  room for one more copy while it runs (no reservation credit): in a
  completely full area a repair answers `507` like any upload. An upload
  that fails (bad hash, `507`, cut off) leaves the held copy alone, so
  an upload attempt can never remove a held file.
- **Upload and delete of the same id at once:** the delete either finds
  nothing served yet (`200`, no-op; the upload then lands served) or
  moves the finished file; both are outcomes rest-server could produce.
- **Two deletes at once:** serialised by `holdMu`; the second finds
  nothing served (`200`).
- *(Builder:)* **Two uploads of the same id at once** are serialised per
  object (a per-name lock in the wrapper, held from before rest-server's
  existence check until the ledger is updated). Before, both could pass
  rest-server's check and both were counted, so the ledger drifted
  upwards (a pre-existing race since M4, found by the delete/re-upload
  race test). The drop of the held copy after a re-upload also requires
  the served file to exist when `holdMu` is taken.

#### 21.4.7 Go API changes (`internal/storage`)

```go
const HoldDir = ".bwf-hold"

// Policy loses AppendOnly: handlers are always append-only for
// rest-server, and object deletes go to the hold (plan §15.5 as replaced).
// Repo.SetAppendOnly is deleted (the prune window it served is replaced).
type Policy struct {
    QuotaBytes uint64
    // RefuseDeletes answers every object delete 403 as M4..M6 did
    // (locks still go). Only daemon.Config.HoldUnsupported sets it, so
    // that tests can play an older storer (§21.13).
    RefuseDeletes bool
}

// HoldRule is how the daemon wants an area's held files treated
// (§21.2, §21.5). The repository keeps the last one set.
type HoldRule struct {
    Frozen          bool          // either flag: nothing is purged
    UntilApproved   bool          // effective hold is until_approved
    Hold            time.Duration // effective days * Timing.HoldDay (when !UntilApproved)
    ApprovedThrough time.Time     // files held at or before this are released
    NotBefore       time.Time     // the clock floor (§21.4.4)
    Window          time.Duration // burst window (Timing.HoldBurstWindow)
}
type Hooks struct {
    OnHold func(repoID, object string) // after a move to the hold ("data/<id>")
    Now    func() time.Time            // the area's clock (nil: time.Now); *(builder)* the daemon passes its own, tests a fake
}
type PurgeResult struct {
    Purged, PurgedBytes int64
    Released            []string  // set ids whose slot was released (§21.6.1)
    NextPurgeAt         time.Time // zero: nothing due later (frozen, empty, until approved)
    FloorReset          int64     // *(builder)* held files whose time was before NotBefore; their hold restarted (§21.4.4), for the event
}
type PutBackResult struct{ PutBack, PutBackBytes, AlreadyThere, Damaged, Remaining int64 }

const PutBackBudget = 20 * time.Second
var MinPurgeHold = 24 * time.Hour // a rule with a shorter numeric hold purges nothing (tests lower it)

var ErrNotFrozen = errors.New("storage: put back needs the area to be frozen")

func (s *Service) Add(ctx context.Context, id string, partner netip.Addr, p Policy, rule HoldRule, h Hooks) (*Repo, error)
func (r *Repo) SetHoldRule(rule HoldRule)
func (r *Repo) Purge(ctx context.Context, now time.Time) (PurgeResult, error)
func (r *Repo) PutBack(ctx context.Context, repoIDs []string) (PutBackResult, error) // ErrNotFrozen
```

`storage.Status.AppendOnly` stays (always false) so the control and
local fields keep their meaning "deletes are refused outright".

### 21.5 Purge, approval, freeze, put back

#### 21.5.1 Purge algorithm and timing

A held file with mtime h is **due** at time t when

```
not rule.Frozen  and  ( h <= rule.ApprovedThrough
                        or (not rule.UntilApproved and t >= h + rule.Hold) )
```

**A rule that would purge without a hold is treated as frozen:**
`!UntilApproved && Hold < 24 h` (a zero `HoldRule`, a repository that was
never given one, a zero `Timing.HoldDay` slipping through) purges
nothing at all (approvals included), `NextPurgeAt` is zero, and a Warn
is logged once. (The daemon never builds one in production: `HoldDay` zero means the
default, §21.13.) The floor is `storage.MinPurgeHold`, a variable that
tests with a short `HoldDay` lower (bwfd sets it from
`BWF_TEST_HOLD_DAY` × 7; *integration:* the in-process e2e boxes share
one variable, so `test/e2e`'s `TestMain` lowers it once before any test,
never while a box runs). Test: a zero rule purges nothing.

`Repo.Purge(now)` (under `holdMu`, in batches so uploads are not held
up; cancellable): walks `.bwf-hold/*/`, skips `.pending`, applies the
clock floor, removes every due file (`os.Remove`; the ledger subtracts
it only when the remove succeeded), computes `NextPurgeAt` = the
smallest `h + Hold` of the files not due (zero when frozen, empty or
until approved), removes empty type and fan-out directories (never
`.bwf-hold/<repo_id>/` itself: §21.6.1 needs it), then runs the slot
release check (§21.6.1).

**Timing (daemon `holdLoop`, one per box):** for every served area, at
start right after `Add`, every `Timing.HoldPurge` (1 h), and at once
after an approval, an unfreeze, or a pending change taking effect. The
loop first promotes due pending changes (§21.2) and gives every served
area its current `HoldRule` (`SetHoldRule`), then purges. A purge that
removed files records one event `hold` per area and pass ("Purged 12
files (48 MB) that Bob deleted more than 30 days ago."). Purge is
precise to `Timing.HoldPurge`: a file is removed at the earliest when
due, at the latest one interval later.

The effective hold always reads the **current** settings (G4): a
lengthening keeps files already held longer, an approval or a shortening
that took effect releases them on the next pass.

#### 21.5.2 Approval ("hold until approved"; also "delete held files now")

**Interpretation (for `DECISIONS.md`, for the owner):** approval is given
**on the storer by its owner** (local API, CLI, web UI), per partner. It
matches the plan's manual prune window, which the storing friend opened
to protect against a compromised source box: if the owner's own box
could approve, a compromised owner box could approve the purge of its
own off-site copy. So an owner who picks "hold until approved" for its
data asks **the friend** to approve; the friend's UI shows what waits
(warning `hold_waiting_approval`, §21.7), and the owner's box shows that
it waits for the friend.

- `POST /v1/partners/{ref}/hold/approve` on the storer sets
  `pairings[].hold.approved_through = now` (persisted, event `hold`),
  which releases every file **held at or before now**; files deleted
  later are not covered. The hold loop purges them at once.
  *(Review: bound to what the user saw.)* The body is
  `{"through": "<time>", "confirm_burst": bool}`. `through` is required
  (`400` without it): it is the `as_of` of the hold view
  (`Partner.Hold.as_of`, this box's clock read **before** the held
  counts) that the page or the prompt showed, and
  `approved_through = max(approved_through, min(through, now))`. So
  files the partner deleted after the page or prompt was shown stay
  held (the answer's `still_held_files` counts what is still held, and
  its message says so), and a pending shortening recorded after it is
  not completed. While the `hold_burst_their_data` alert is on for the
  partner (`Partner.Hold.burst_here`), an approval without
  `confirm_burst: true` is refused (`409`): the approve page shows the
  warning and a checkbox, `bwf hold FRIEND approve` shows it in the
  prompt (the answer confirms it) and refuses `--yes`. Both name the
  pending shortenings the approval completes.
  *(Builder:)* the handler runs that purge itself before it answers, so
  the answer's counts (`released_files`, `released_bytes`) are real,
  and then kicks the hold loop.
- The same approval completes every pending change of that pairing that
  waits for an approval (`effective_at` null, recorded at or before now),
  in both records (§21.2).
- **Allowed in `days` mode too** ("Delete held files now", for example
  when the partner asks to get its quota back): the storer could always
  delete its own disk's files; the protection is against a compromised
  owner, which cannot approve.
- **Refused while frozen** (`409 conflict`, "Bob's data on this box is
  frozen (by you / by Bob); unfreeze it first."), by either flag.
  *(Superseded by §23.2.2: refused while frozen unless
  `override_freeze`; the message names the override.)*
- No control endpoint can approve.

#### 21.5.3 Freeze

Per area (the partner's data on a storer) two flags, each with its time:

| Flag (storer's state) | Set and cleared by | How |
|---|---|---|
| `frozen_here` | the storer's owner | local API/CLI/UI: freeze `here` |
| `frozen_by_partner` | the owner | its `freeze_there` wish, pushed by `POST /v1/hold` (§21.3.2) |

**Unfreeze only by the side that froze:** the storer cannot clear
`frozen_by_partner`, and the owner's push cannot clear `frozen_here`.
The area is frozen while either flag is set; both are persisted and
shown on both boxes (the storer's `Partner.Hold.Here`, the owner's
`Partner.Hold.There` from the report).

While frozen:

- nothing in the area is purged (and `next_purge_at` is null);
- approvals are refused (§21.5.2);
- the owner's box sends **no deletes** to that area: no propagation, no
  set purge and no repair deletes (§21.8), so that a put back stays;
  this holds when the report says frozen or this box's own
  `freeze_there` wish is set (before the push arrived);
- deletes from the partner still go to the hold (bring-your-own restic
  keeps working; nothing is lost);
- put back is allowed (§21.5.4).

An owner that froze and then vanished leaves its held files on the
friend, counted in its quota, until the owner unfreezes it (**for the
owner**); an ended pairing does not lift it (§22.3.5, §22.17 item 1).
*(Superseded by §23.2.2, §23.2.3: the storer's owner can remove them;
the freeze still binds every automatic purge.)*

#### 21.5.4 Put back (addition)

Without it, held data would be recoverable only by hand. `Repo.PutBack`
(under `holdMu`, only while frozen, `ErrNotFrozen` otherwise), for each
held file of the chosen repositories:

- the served path exists → the held copy is removed (the served copy was
  verified on upload; counted `already_there`). *(Review:)* the served
  path is looked at again **under `holdMu`** before the removal: a
  delete may have moved the served copy into the hold since the first
  look (replacing the held copy), and then the held copy is the only
  one and stays;
- otherwise its SHA-256 is compared with its name **outside** `holdMu`;
  then, under `holdMu`, if the held file is unchanged (same size and
  mtime) and the served path is still absent: equal → it is renamed
  back to the served path (fan-out directory made 0700 if needed), held
  → served, and then the served file's mtime is set to
  `HoldRule.NotBefore` (the pairing's creation, never newer than the
  original upload, whose time the hold did not keep); different or
  unreadable → left held, counted `damaged`. *(Review:)* the rename
  comes first so that a held file's time (its held-since time) is never
  changed while it is held: a failed rename, or a stop between the two
  steps, leaves the held file with its own time (counted `failed`, not
  `remaining`, logged) or a served file, never a backdated held file
  that the next purge would take at once.

So a restored snapshot file never makes `last_snapshot_at` look recent
(which could hold off the `snapshot_old` alert); restored snapshots
count as old.

**Bounded calls.** One `PutBack` call works for at most
`storage.PutBackBudget` (20 s) and returns `remaining` (held files of the
chosen repositories not yet handled); a later call continues. The local
API answer and the control answer carry `remaining`; `bwf hold put-back`
repeats the call until `remaining` is 0, printing progress; the web UI
shows "N files left" with a Continue button; for `where: "there"` the
owner's daemon repeats `POST /v1/hold/put-back` itself until done (an
event at the end).

Started by the storer's owner (`POST /v1/partners/{ref}/hold/put-back`
with `where: "here"`) or by the owner (`where: "there"`, which calls
`POST /v1/hold/put-back`). Event `hold` on both boxes. Restoring through restic is
then the ordinary friend restore (§19.12).

### 21.6 Deleted sets: set purge (owner) and slot release (storer)

#### 21.6.1 Slot release on the storer

A partner can never delete a `config`, and a slot lasts as long as the
set directory (§19.5.3). Rule: **a set repository is released** when

- its served tree holds **no object file** (no regular file named by 64
  hex under `data/`, `index/`, `keys/`, `snapshots/`; `config`, `locks/`
  and empty directories do not count), **and**
- `.bwf-hold/<sid>/` **exists and holds no file**.

The directory `.bwf-hold/<sid>/` exists only after something of that set
was held, and the purge keeps it (empty) when its last file goes, so the
rule means "everything of this set was deleted and every held file has
left the hold". A new set (config and keys, nothing held) is never
released; a set with put-back files is not released; a crash between
the last purge and the release is caught at the next `Add` (the check
also runs there, before the area is served).

**The empty-set removal at `Add` (§19.5.2 step 4) yields to the
hold:** a set directory that holds no file is removed at `Add` only when
`.bwf-hold/<sid>/` holds no file either. (A set made by `?create=true`
whose objects were all deleted before it got a config has files only in
the hold; it stays registered and keeps its slot, its held files can be
put back, and once they are purged the rule above releases it.) Held
files of an id that is not a served set (a hand edit) are purged by the
same rule as any other and their directory is removed when empty.

*(Review:)* no set is released while the area is frozen (the rule is
read again under the locks): nothing leaves a frozen area, its
`config` included.

Release (under the area's `mu` and `holdMu`): unregister the set (later
requests for it are `404`, or create a new set), close nothing (the
partner's other requests keep their connections), remove
`sets/<sid>/` recursively (its config, locks, empty directories) and
`.bwf-hold/<sid>/`, drop its ledger sub-counts, log, event `hold` ("Bob
deleted backup set 0d3c5e7a; it has left the hold and its slot is
free."). Its scrub record, `initialized_seen` entry and alerts go by the
"ids that stop being known" rule (§19.7). The `default` repository is
never released.

#### 21.6.2 Set purge on the owner

The definition of a deleted set is gone, so the owner keeps a **purge
record** per (set id, friend) in state (`set_purges`, §21.9):

- `DELETE /v1/sets/{ref}?purge_friends=true` (CLI `bwf set delete REF
  --purge-friends`, UI checkbox) removes the definition as before and
  records a purge for every friend that holds the set: its effective
  destinations plus every friend whose last report lists the id.
- `POST /v1/set-purges` `{"set_id": "<32 hex>", "partners": [refs]}`
  (empty: every friend whose last report lists it) purges an **orphan**
  (a set deleted before S3, or without the flag). `409` when a set with
  that id is defined and goes to that friend ("remove Bob from the set's
  friends first"); `400` for a bad id.
- `DELETE /v1/set-purges/{set_id}?partner=REF` cancels (no partner: all
  of that id). Files already held there stay held (and can be put back).
- `POST /v1/recovery/adopt` of an id with a purge record is `409`
  ("cancel the deletion from friends first").

**The purge round** (in the friend's mirror worker, after the rounds of
defined sets): only while connected, the report has `hold`, and the area
there is not frozen (§21.5.3). It lists the remote set (`GET
/sets/<sid>/<type>/` v2, the four object types) and deletes everything
listed, in the order snapshots → index → data → keys, a stage starting
only when the previous one has no failed delete, at most
`mirror.MaxDeletesPerRound` per round; never `config`, never `locks/`.
A `404` for the set means it is already gone. When a listing finds no
object left, `objects_gone_at` is set (event `hold`). The record is
removed when the friend's report no longer lists the set id (the slot
was released after the hold, §21.6.1), or with the pairing
(`RemovePairing`). *(Integration:)* only a report whose request was sent
after the record's `requested_at` counts: an older one may predate the
set's arrival on the friend (`purgeRecordDone`). Purge rounds use the mirror's back-off on errors.

While a record exists the id still counts in the per-friend cap (it is
in the report, §19.5.3). `my_data` shows the entry as `orphan` with
`purge` progress (§21.10). Friends without `hold` keep the record
waiting ("Bob's bwf cannot delete yet (older version)").

The local repository `<data>/sets/<id>/` is **not** deleted by any of
this (unchanged from §19.4.1); the answer says where it is.

### 21.7 Alerts and warnings

**Settings:** `settings.alerts.hold_burst_percent` (default 20, 0 =
off, else 1..100), local API `alerts.hold_burst_percent`, CLI
`--alert-hold-burst N`. Constants (daemon): `holdBurstMinBytes` 16 MiB,
`holdBurstMinSnapshots` 3.

**Burst window.** The storer counts, per repository, what moved to the
hold in the last `Timing.HoldBurstWindow` (24 h): bytes (charges) and
snapshot files, in 24 buckets. At `Add` the window is rebuilt from the
held files' mtimes, so it **survives a restart** (files approved and
purged within the window drop out of it: a smaller count, never a false
alert).

**Condition** for one repository r (`repository` = its id) and for the
whole area (`repository` ""), with p = the evaluating box's
`hold_burst_percent`:

```
moved_b = bytes moved in the window      base_b = served bytes now + moved_b
moved_s = snapshot files moved           base_s = served snapshot files now + moved_s
on  when  p > 0  and  ( (moved_b >= holdBurstMinBytes     and moved_b * 100 > p * base_b)
                     or (moved_s >= holdBurstMinSnapshots and moved_s * 100 > p * base_s) )
```

The snapshot criterion catches `forget` without `prune`, which moves
only a few kilobytes. For the area, base and moved are the sums over its
repositories.

*(Review:)* **any key file** moved within the window (`moved_k >= 1`)
also turns it on (while p > 0). Deleting only `keys/` makes a copy
unreadable after the hold, yet moves a few KiB and no snapshot; bwf
itself never deletes a key (only `restic key remove` or `restic key
passwd` by the owner, whose change the mirror then propagates), so this
raises no alert in normal use. The storer counts key files per
repository in the burst window like snapshot files; the report carries
`moved_keys` per repository, and the messages name the key files.

**Known gaps (review, recorded for the owner):** (1) *dilution*: the
storer cannot tell real objects from junk (any content named by its
SHA-256 is accepted), so an owner box that first uploads junk snapshot
files and packs inflates the base and can then delete all real data
within one window below p; (2) *pacing*: deleting less than p per
window, or less than the minimums, is never alerted. The hold itself
still holds in both cases (nothing is purged before the effective hold
or an approval); only the early warning is missing. An absolute
threshold (for example N snapshot files or X GiB per window whatever
the percentage) or a slower cumulative window would narrow both, but
changes the owner's "more than 20 %" rule and raises alerts on large
legitimate prunes, so it is left to the owner (§21.16).

| `condition` | Box | repository | On when | Unknown when |
|---|---|---|---|---|
| `hold_burst_their_data` | storer | id or "" | the condition, from its own counts | the area is not served |
| `hold_burst_my_data` | owner | id or "" (known ids only, §18.5) | the condition, from the report's `moved_*`, `used_bytes`, `snapshot_files` with **the owner's own** p | no report, or a report without `hold` |
| `hold_shortening` | storer | "" | a pending shortening of the partner's setting (`theirs.pending` set) | never |

Edges are persisted and delivered exactly as §18.5 (started once,
cleared once). Messages: "Bob's box deleted 35 % of backup set 0d3c5e7a
on this box within 24 hours (420 MB, 4 snapshots). The files are held
until 2027-01-04 at the earliest. If Bob did not mean this, freeze his
data: bwf freeze Bob --here." / owner: "Your backup set "Photos" lost 35
% of its copy on Bob's box within 24 hours. ... freeze it: bwf freeze
Bob --there." / "Bob's box asks to shorten the delete hold for its data
here from 30 to 7 days; this takes effect on 2027-01-05." A threshold of
0 clears active burst alerts. *(Superseded by §23.3: three more
settings (`hold_burst_bytes`, `hold_burst_snapshots`,
`hold_burst_week_percent`), the condition of §23.3.2 and the known gaps
of §23.3.6; all four burst settings at 0 clear active burst alerts.)*

**Warnings** (`Partner.Warnings`, repository ""):

| `code` | side | Shown when |
|---|---|---|
| `hold_frozen` | both | the area is frozen; message names who froze it and when |
| `hold_waiting_approval` | both | their_data: held files of an `until_approved` area wait for **your** approval; my_data: yours wait for the partner's |
| `hold_pending_change` | both | a shorter setting is pending on that storer, with its date or "at the next approval" |
| `hold_unsupported` | my_data | the partner's report has no `hold`: "Bob's bwf cannot delete yet (it runs an older version): your copies there only grow." |
| `hold_push_failed` | my_data | the last `POST /v1/hold` failed (with the error) |

The `prune_window_open` code is never produced any more (the constant
stays for older clients reading old output).

**Set warnings:** `mirrors_grow` (§19.9.1) is now shown only for
destinations whose friend has no `hold` *(integration: a report without
`hold` was received; with no report yet, nothing is claimed, as for
`hold_unsupported`)*; the set page note "copies only
grow" goes with it (§21.11). New `mirror_extra_objects` (per set, with
the friend's name): the friend holds objects that are not in the local
repository and no local prune explains them, so nothing was deleted
there (§21.8.1 P5); "run a check of this set".

### 21.8 Mirror: delete propagation and repair

#### 21.8.1 Preconditions (all must hold in a round, else no delete is sent)

- **P1** The friend's last report has `hold` (capability).
- **P2** The area there is not frozen (report flags) and this box's own
  `freeze_there` wish is not set.
- **P3** The round's upload stages ended without an error, with nothing
  behind (`FilesBehind == 0`), nothing local found corrupt or vanished,
  and the remote config byte-identical to the local one. *(Review:)*
  and no object damaged on the friend left unrepaired in this round:
  none in `RemoteDamaged` (another size, or a `403` + `HEAD` mismatch
  beyond the repair budget) and none of the right size found or
  suspected damaged (reported by the friend's scrub, or known from an
  earlier round) that the round did not repair (repair off, or the
  budget of 64 spent). Otherwise `delete_skipped` is "not complete";
  this keeps R ⊇ L of §21.8.2 true for the content, not only the
  names.
- **P4** The local listing has at least one snapshot.
- **P5** A successful local `forget --prune` ended after the last
  completed propagation to this friend: `run.last_prune_at >
  mirrors[friend].last_propagated_at` (a zero `last_propagated_at`
  counts as before any prune). **Local loss is never propagated:**
  objects missing locally with no prune since (a lost disk, a hand
  deletion, a restore of an older local copy) are counted as
  `extra_remote`, deleted nowhere, and shown as the
  `mirror_extra_objects` warning.
- **P6** The set is defined here and still goes to that friend (a set
  being purged uses §21.6.2 instead).
- **P7** (M7, §22.8.2) The friend is not in the set's `merge_pending`:
  an adopted set's copy on that friend is merged first. Otherwise
  `delete_skipped` is "its copy is not merged yet" (repairs are not sent
  either).

When P1..P7 hold, the deletion set is `remote ∖ local` per type, taken
from this round's listings (local listings under the set's shared lock,
after the prune that held the exclusive lock, §19.10).

#### 21.8.2 Order, bound, and what is never deleted

After the copy stages (`keys` → `data` → `index` → `snapshots`, §19.10)
and before the spot-check:

1. `snapshots/` objects in the deletion set,
2. then `index/`,
3. then `data/`,
4. then `keys/`.

A stage starts only when every delete of the earlier stage answered
`200` **and the earlier type has nothing left to delete**; any other
answer, or no answer, ends the round (the usual back-off, §19.10.1).
`config` is never deleted; `locks/` is never listed or deleted. At most
`mirror.MaxDeletesPerRound` (50 000) deletes per round. When the cap is
reached, or a type's listing held more names than were kept, the round
ends **after the current stage** and no later stage starts; the next
round lists again and continues (so old snapshots are always gone before
any index is deleted, and so on). `last_propagated_at` is set only by a
round whose four delete stages finished with nothing left. The remote listing now
also keeps names that are not local, at most `MaxDeletesPerRound` per
type (more are only counted), so a friend's listing still cannot make
this box use unbounded memory. Deadlines: each `DELETE` has the request
timeout (2 min, `mirror.Timeouts`). At most `DefaultUploads` (2)
requests at once.

**Invariant:** let L be the local repository (valid) and R the friend's
copy when the delete stages start; by P3, R ⊇ L. During stage 1 every
remaining snapshot is in L, or an old one whose index files and packs
are all still there; during stage 2 every remaining snapshot is in L
and L's index files (present) name only L's packs (present); old index
files left over name only packs still present; during stage 3 no
remaining index names a pack being deleted (unindexed packs are
harmless: `restic check` reports them, exit 0, §19.10.1); during stage
4 L's keys are present. So **the friend's copy is a valid restic
repository after every single delete**. Proven with real restic
(§21.14): random stopping points inside every delete stage, `restic
check` after each stop.

The first complete round after updating to S3 deletes everything
earlier prunes left on the friend while mirrors were add-only (S2): a
zero `last_propagated_at` counts as before any prune, and an S2 box has
pruned (P5; a set that never pruned waits for its first prune). That can
raise the burst alert once on both boxes (**for the owner**).

#### 21.8.3 State and results

`mirror.Config` gains `Delete bool` (P1..P6 checked by the daemon,
except P3, which the round checks itself), `Repair []string`,
`MaxDeletes int` (0: `MaxDeletesPerRound`) and the test hook
`afterDelete func(rel string)`. *(Builder:)* also `AllowRepair bool`:
a repair (§21.8.4) needs only P1 and P2, not the propagation's P5/P6,
so the daemon passes that check separately from `Delete`; without it a
damaged copy is only reported. `PurgeResult` (of `PurgeRound`) is
`{Listed, Deleted int; DeletedBytes int64; Gone, Missing bool}`: `Gone`
when the listing found nothing left, `Missing` when the set does not
exist there at all. `mirror.Result` gains `Deleted`,
`DeletedBytes`, `ExtraRemote` (remote objects not local, counted always),
`DeleteSkipped string` (why no delete was sent: "frozen", "not complete",
"no prune since the last propagation", ...), `Propagated bool` (the
delete stages finished with nothing left), and `Repaired` now also counts
§21.8.4. New `mirror.PurgeRound(ctx, PurgeConfig) (PurgeResult, error)`
for §21.6.2 (remote URL, client, timeouts, max deletes, `afterDelete`).

Per destination: `run.mirrors[].last_propagated_at` (persisted, v5);
`MirrorState` gains `deleted_files` (last round), `extra_remote`,
`delete_skipped`, `last_propagated_at`. Events `mirror` for a round
that deleted something ("Deleted 37 objects (210 MB) from the copy on
Bob's box after the local prune; Bob's box holds them for 30 days.").

#### 21.8.4 Repair

Names to repair, per set and friend, at the start of a round:

- `damagedNames` (the spot-check and the size mismatches of earlier
  rounds, §19.10.1),
- size mismatches found by this round's listing,
- the friend's report: `scrub.corrupt_objects` of that set.

For each name that is in the local listing **and** whose local file
hashes to its name, the repair happens **inside the copy stage of its
type**: `DELETE` on the friend (it goes to the hold there) immediately
followed by the upload of the local file, so an interrupted round
leaves at most the objects being repaired at that moment missing; it
counts in `repaired_files`, with an event `mirror`. A name taken only
from the friend's report is first read back from the friend and hashed
(as the spot-check does); one that turns out intact is not repaired. A name not in the
local listing is left to propagation (P5); a name whose local file is
damaged too is left alone (the `local_corrupt` alert already says so).
Repairs need P1 and P2 (not P5), at most `mirror.MaxRepairsPerRound`
(64) per round. The `403` + `HEAD` size-mismatch path of an upload
(§19.10.1) now repairs the same way instead of only reporting.

**On the storer**, `Hooks.OnHold` removes a held object from its
repository's `health.scrub[].corrupt_objects` and decrements
`corrupt_files` (persisted at once). When `corrupt_files` reaches 0 the
`scrub_corrupt_their_data` alert clears, and the owner's
`scrub_corrupt_my_data` with the next report: **the scrub report
clears**. When the list empties while `corrupt_files` is still above 0
(more damage than listed), that repository's `last_pass_at` is reset so
the next scrub loop passes it again and lists the rest. Scrub keeps up to
`state.MaxScrubCorruptObjects` (64) names per repository; the report
shows the first 16.

### 21.9 State schema v5

*(M7 uses v6 (§22.10.4); **the owner follow-ups use v7** (§23.8))*

**Decision: S3 bumps the schema to v5** (§20.12 left S3 the next free
number). **M7 (unpair, grace, replace) uses v6.** This supersedes "M7
uses v5" in §20.12 and the notes that point to it (§17.4, §18.7,
§19.3.1). v5 grows additively only within this slice (its review
rounds) and is frozen when the slice is done.

On disk, added:

```json
"settings": {
  "...": "as v4",
  "alerts": {"...": "as v4", "hold_burst_percent": 20},
  "web": {"...": "as v4",
          "acme": {"domain": "", "email": "", "challenge": "tls-alpn-01",
                   "directory_url": "", "terms_accepted_at": "2026-12-06T10:00:00Z"}}
},
"pairings": [{
  "...": "as v4",
  "hold": {
    "mine":   {"value": {"days": 30}, "since": "2026-12-06T10:00:00Z", "pending": null},
    "theirs": {"known": false, "value": {"days": 30}, "since": "2026-12-06T10:00:00Z",
               "pending": {"value": {"days": 7}, "recorded_at": "...", "effective_at": "..."}},
    "frozen_here_at": "2026-12-07T08:00:00Z",
    "frozen_by_partner_at": "2026-12-07T08:01:00Z",
    "freeze_there_at": "2026-12-07T08:02:00Z",
    "approved_through": "2026-12-08T09:00:00Z"
  },
  "health": {"...": "as v4",
             "scrub": [{"...": "as v3", "corrupt_objects": ["data/<64 hex>"]}]}
}],
"sets": [{"...": "as v4", "run": {"...": "as v4",
          "mirrors": [{"...": "as v4", "last_propagated_at": "..."}]}}],
"set_purges": [
  {"set_id": "<32 hex>", "pairing_id": "<32 hex>", "requested_at": "...", "objects_gone_at": "..."}
]
```

- A freeze flag is "set" when its `*_at` time is present (omitted while
  not set). `approved_through`, `terms_accepted_at`,
  `last_propagated_at`, `objects_gone_at` are omitted while zero.
  `pending` is always present (`null` when there is none), and so is
  `pending.effective_at` (`null` while waiting for an approval). Empty
  lists `[]`.
- Go: `state.HoldValue{Days int; UntilApproved bool}`,
  `state.HoldPending{Value HoldValue; RecordedAt, EffectiveAt time.Time}`
  (zero `EffectiveAt`: waits for an approval), `state.HoldRecord{Known
  bool; Value HoldValue; Since time.Time; Pending *HoldPending}`,
  `state.Hold{Mine, Theirs HoldRecord; FrozenHereAt, FrozenByPartnerAt,
  FreezeThereAt, ApprovedThrough time.Time}` as `Pairing.Hold`;
  `state.SetPurge{SetID, PairingID string; RequestedAt, ObjectsGoneAt
  time.Time}` as `State.SetPurges`; `AlertSettings.HoldBurstPercent
  int`; `WebSettings.ACME ACMESettings{Domain, Email, Challenge,
  DirectoryURL string; TermsAcceptedAt time.Time}`;
  `ScrubRecord.CorruptObjects []string`; `MirrorRun.LastPropagatedAt`.
  The rules of §21.2 live in `internal/state` (`(*HoldRecord).Promote`,
  `Change`, `InForce`, `Longer`), pure functions with the approval time
  passed in, so the daemon and the tests use the same code.
- Constants: `SchemaVersion = 5`, `DefaultHoldDays = 30`, `MinHoldDays =
  7`, `MaxHoldDays = 365`, `DefaultHoldBurstPercent = 20`,
  `MaxSetPurgesPerPairing = 16`, `MaxScrubCorruptObjects = 64`,
  `ACMEChallengeTLSALPN = "tls-alpn-01"`, `ACMEChallengeHTTP =
  "http-01"`.
- **Validate adds:** every `HoldValue` valid (§21.2); `since` set;
  `pending.value` strictly shorter than `value`; `pending.effective_at`
  zero exactly when `value` is `until_approved`, and after
  `recorded_at` otherwise; `known` only on `theirs`;
  `hold_burst_percent` 0..100; `set_purges` entries with valid ids, an
  existing pairing, unique (set id, pairing), at most
  `MaxSetPurgesPerPairing` per pairing; `corrupt_objects` at most 64,
  each `^(data|index|keys|snapshots)/[0-9a-f]{64}$`; `acme` as §21.12.5.
  `RemovePairing` also removes the pairing's `set_purges`. `Clone`
  copies the new slices and pointers.
- **Migration v4→v5** (`migrations[3]`, `migrateV4toV5`): each pairing
  gets `hold` with `mine` and `theirs` = `days 30`, `since` = the time of
  the migration (UTC, whole seconds), `theirs.known` false, no pending,
  no flags, no approval; `settings.alerts.hold_burst_percent` = 20;
  `"set_purges": []`. Nothing else changes. *(Builder:)*
  `settings.web.acme` is **not** written by the migration: a v5 file
  without it decodes to the defaults (ACME off, challenge
  `tls-alpn-01`), which keeps the migration independent of the ACME
  part; the fixture test checks the decoded defaults. The v4 file is kept as `state.json.v4.bak` (§9.4, written
  atomically, never replaced). Older files migrate through every step
  and keep only the backup of their own version.
- **Rollback to M6:** put `state.json.v4.bak` back. Lost: hold settings,
  freezes, approvals, set purges, the ACME setting (the `<data>/web/acme`
  cache stays, unused). The M6 storage service is append-only again; any
  `<area>/.bwf-hold/` stays on disk, is counted by M6's walk as part of
  the `default` repository (so it counts against the quota) and is never
  purged; remove it by hand if needed.
- **Fixture from a real M6 bwfd** (made once by the builder, as
  §20.12): build `bwfd`, `bwf` and `bwf-rendezvous` from the current
  `HEAD` (M6 and its review, commit `31606e6` or later on `main` before
  any S3 code) in a temporary `git worktree` outside the repository; run
  a loopback rendezvous and two daemons (own `--data`, `--udp-port 0`,
  `BWF_TEST_FAST_TIMERS=1`, `--web 127.0.0.1:0` on box A); pair them;
  create a set with a household key on A going to B; run a backup with
  restic 0.18.0 so that `sets[].run` and `run.mirrors` are written; set
  an alert webhook and an SMTP password; set the web admin password
  (`bwf web password`) and an allowed host; stop everything; copy A's
  `state.json` to `internal/state/testdata/state-v4-m6.json`; remove the
  worktree and every process started. `TestV4StateFileMigrates`: loads
  as v5; the backup is byte-identical (0600); keys, pairings, sets,
  runs, mirrors, the household key, the web admin hash and both alert
  secrets (compared with `Reveal`) are unchanged; `hold`, `set_purges`,
  `hold_burst_percent` and `web.acme` have the defaults; written back as
  v5; a second open makes no new backup. The v1, v2 and v3 fixture tests
  now expect v5; the §9.4 framework test pretends schema 6.

### 21.10 Local API and CLI

#### 21.10.1 Types (`internal/localapi`)

```go
type HoldValue struct { // exactly one field set
    Days          int  `json:"days,omitempty"`
    UntilApproved bool `json:"until_approved,omitempty"`
}
type HoldPending struct {
    Value       HoldValue  `json:"value"`
    RecordedAt  time.Time  `json:"recorded_at"`
    EffectiveAt *time.Time `json:"effective_at"` // null: at the next approval on the storing box
}
type HoldSetting struct {
    Known   bool         `json:"known"`   // false: the partner never sent it (the default is assumed)
    Value   HoldValue    `json:"value"`   // in force
    Since   time.Time    `json:"since"`
    Pending *HoldPending `json:"pending"`
}
// HoldArea is one direction: the partner's data on this box ("here"),
// or this box's data on the partner's box ("there", from its report).
type HoldArea struct {
    Supported        bool        `json:"supported"`         // there: the partner's report has hold; here: true
    Effective        HoldValue   `json:"effective"`
    StorerSetting    HoldSetting `json:"storer_setting"`    // as the storing box applies it
    OwnerSetting     HoldSetting `json:"owner_setting"`
    FrozenByOwner    bool        `json:"frozen_by_owner"`
    FrozenByOwnerAt  time.Time   `json:"frozen_by_owner_at,omitzero"`
    FrozenByStorer   bool        `json:"frozen_by_storer"`
    FrozenByStorerAt time.Time   `json:"frozen_by_storer_at,omitzero"`
    ApprovedThrough  time.Time   `json:"approved_through,omitzero"`
    HeldBytes        int64       `json:"held_bytes"`
    HeldFiles        int64       `json:"held_files"`
    OldestHeldAt     time.Time   `json:"oldest_held_at,omitzero"`
    NextPurgeAt      time.Time   `json:"next_purge_at,omitzero"`
    WaitingApproval  bool        `json:"waiting_approval"`  // until_approved and something held
    MovedBytes       int64       `json:"moved_bytes"`       // in the burst window
    MovedSnapshots   int64       `json:"moved_snapshots"`
    WindowS          int64       `json:"window_s"`
}
type HoldView struct { // Partner.Hold
    Mine            HoldSetting `json:"mine"`             // this box's setting for this pairing, as applied here
    Theirs          HoldSetting `json:"theirs"`           // the partner's, as learned here
    Here            HoldArea    `json:"here"`
    There           HoldArea    `json:"there"`
    FreezeRequested bool        `json:"freeze_requested"` // this box asks the partner to freeze my data there
    PushError       string      `json:"push_error,omitempty"`
    AsOf            time.Time   `json:"as_of"`      // (review) this box's clock, read before Here's counts: an approval's through
    BurstHere       bool        `json:"burst_here"` // (review) hold_burst_their_data is on: an approval needs confirm_burst
}
type HoldApprove struct { // (review) body of POST /v1/partners/{ref}/hold/approve
    Through      time.Time `json:"through"`                 // required: the as_of of the view shown to the user
    ConfirmBurst bool      `json:"confirm_burst,omitempty"` // required while burst_here
}
type HoldActionResult struct {
    Released      int64    `json:"released_files,omitempty"` // approve
    ReleasedBytes int64    `json:"released_bytes,omitempty"`
    StillHeld     int64    `json:"still_held_files,omitempty"` // (review) not covered by this approval
    Message       string   `json:"message"`
    Hold          HoldView `json:"hold"`
}
type PutBackResult struct {
    PutBack      int64    `json:"put_back"`
    PutBackBytes int64    `json:"put_back_bytes"`
    AlreadyThere int64    `json:"already_there"`
    Damaged      int64    `json:"damaged"`
    Failed       int64    `json:"failed"`    // (review) could not be moved back (I/O error); stay held, not in Remaining
    Remaining    int64    `json:"remaining"` // call again while > 0 (each call works at most 20 s)
    Message      string   `json:"message"`
    Hold         HoldView `json:"hold"`
}
type SetPurge struct {
    SetID         string    `json:"set_id"`
    PartnerID     string    `json:"partner_id"`
    Partner       string    `json:"partner"`
    RequestedAt   time.Time `json:"requested_at"`
    ObjectsGoneAt time.Time `json:"objects_gone_at,omitzero"`
    State         string    `json:"state"` // "waiting" | "deleting" | "held" (gone there, waiting for its hold) | "unsupported" | "frozen"
    FilesLeft     int64     `json:"files_left"`  // from the last purge round's listing
    HeldBytes     int64     `json:"held_bytes"`  // the set's held bytes from the partner's report
    NextPurgeAt   time.Time `json:"next_purge_at,omitzero"`
    LastError     string    `json:"last_error,omitempty"`
}
type SetPurgeList struct { Purges []SetPurge `json:"purges"` } // never null
```

- `Partner` gains `Hold HoldView \`json:"hold"\`` (the §18.4 key-name
  invariant holds: no new top-level key contains `liveness`, `my_data`
  or `their_data`). `StorageAppendOnly` stays, always false.
- `RepoStatus` (both sides) gains `held_bytes`, `held_files`,
  `moved_bytes`, `moved_snapshots`, *(review)* `moved_keys` and, my_data only, `purge *SetPurge`
  (`omitempty`) for an orphan being purged.
- `MirrorState` gains `deleted_files`, `extra_remote`, `delete_skipped`,
  `last_propagated_at`.
- `AlertSettings` gains `HoldBurstPercent *int \`json:"hold_burst_percent,omitempty"\``.
- `WebSettings` gains `ACME *ACMESettings` and `WebStatus` gains `ACME`
  (§21.12.4).
- Warning codes of §21.7 become `localapi` constants.

#### 21.10.2 Endpoints

| Method and path | Request | Response |
|---|---|---|
| `GET /v1/hold` | none | `{"partners": [{"partner_id", "partner", "hold": HoldView}]}` |
| `PUT /v1/partners/{ref}/hold` | `HoldValue` (`{"days": 14}` or `{"until_approved": true}`) | `HoldView`; `400` outside §21.2. `change(mine, v, now)`, pushed at once when connected |
| `POST /v1/partners/{ref}/hold/approve` | `HoldApprove` (*review:* `{"through": as_of, "confirm_burst": bool}`, §21.5.2) | `HoldActionResult`; `400` without `through`; `409` while frozen, or while `burst_here` without `confirm_burst` |
| `POST /v1/partners/{ref}/hold/freeze` | `{"where": "here"\|"there"\|"both"}` | `HoldView`. `there` stores the wish and pushes it (also when not connected: sent on connect) |
| `POST /v1/partners/{ref}/hold/unfreeze` | same | `HoldView`; clears only this box's own flags (`here`: `frozen_here`; `there`: the wish) |
| `POST /v1/partners/{ref}/hold/put-back` | `{"where": "here"\|"there", "repositories": [ids]}` | `PutBackResult`; `409` not frozen; `there`: `409` when the partner is not connected or has no hold, `502` when its call fails. `here`: one bounded call (`remaining`); `there`: the daemon makes the repeated calls in the background and answers with the first call's result |
| `DELETE /v1/sets/{ref}?purge_friends=true` | none | `{"set": Set, "purges": [SetPurge]}` (without the parameter: `Set`, as before) |
| `GET /v1/set-purges` | none | `SetPurgeList` |
| `POST /v1/set-purges` | `{"set_id", "partners": [refs]}` | `SetPurgeList`; `409`/`400` as §21.6.2 |
| `DELETE /v1/set-purges/{set_id}?partner=REF` | none | `SetPurgeList`; `404` when there is none |
| `POST /v1/partners/{ref}/allow-prune` | | `400 bad_request`: "allow-prune was replaced by the delete hold: see bwf hold (deletes are held on the storing box)". `replace` and `unpair`: served since M7 (§22.11) |

Unknown keys in hold requests are refused (`400`), as set requests
(§19.4.1). `GET /v1/settings` and `PUT /v1/settings` carry
`alerts.hold_burst_percent` and `web.acme`. Events of the new kind
**`hold`**: own or partner setting changed or taking effect, freeze and
unfreeze (by whom), approval (counts), a purge pass that removed
something, put back, a slot released, set purge progress, the clock
floor. `Status.Warnings` (box-wide) gains `web_certificate` (§21.12.4).

`localapi.Client` gains `Hold`, `SetHold`, `ApproveHold`, `FreezeHold`,
`UnfreezeHold`, `PutBack`, `DeleteSetPurgingFriends`, `SetPurges`,
`PurgeSet`, `CancelSetPurge`, `SetACME` (a `PUT /v1/settings` with only
`web.acme`).

#### 21.10.3 CLI (`cmd/bwf`)

| Command | Behaviour |
|---|---|
| `bwf hold [--json]` | per friend: my setting, theirs, effective here and there, pending changes with dates, held here/there (size, files, next purge), frozen flags, "waiting for your approval" |
| `bwf hold FRIEND [--json]` | one friend in detail (`GET /v1/partners/{ref}` → `hold`) |
| `bwf hold FRIEND set DAYS\|until-approved` | `DAYS`: `n` or `nd`, 7..365; prints when it takes effect here and that the friend applies its own delay |
| `bwf hold FRIEND approve [--yes]` | without `--yes` prints what would be released and asks "Delete N held files (X) of FRIEND now? [y/N]" on stderr, reading the answer from stdin; exit 1 when frozen |
| `bwf hold FRIEND put-back [--there] [--set SET_ID]...` | default `here`; needs a freeze |
| `bwf freeze FRIEND [--here\|--there]` | default both |
| `bwf unfreeze FRIEND [--here\|--there]` | default both of this box's own flags; prints a flag it cannot clear ("Bob froze his data here; only Bob can unfreeze it") |
| `bwf set delete REF --purge-friends [--json]` | deletes the definition and the copies on friends through their hold; prints per friend what happens |
| `bwf set purge SET_ID [--from FRIEND]... [--json]` / `bwf set purge SET_ID --cancel [--from FRIEND]` | orphans |
| `bwf set purges [--json]` | the list |
| `bwf settings --alert-hold-burst N` | 0 = off |
| `bwf partner REF allow-prune` | prints the replacement message (exit 1) |

`bwf status` adds per partner one line when anything is held or frozen
("Bob: 1.2 GB held here until 2027-01-04; frozen by Bob"). `bwf partner
REF` adds a "Delete protection" block (the `bwf hold FRIEND` text).
Usage text: `partner REF replace|unpair` (allow-prune removed from the
list, the action still answers with the message).

### 21.11 Web UI: delete protection

Routes (§20.8 rules: POST/redirect/GET, CSRF on every POST, ids are 32
hex):

| Method | Path | Auth | Calls | Result |
|---|---|---|---|---|
| POST | `/friends/{id}/hold` | admin | `SetHold` (`mode` = `days` with `days`, or `until_approved`) | → `/friends/{id}#hold` |
| GET | `/friends/{id}/hold/approve` | admin | `Partner` | `hold_approve.html`: what is released, a password field |
| POST | `/friends/{id}/hold/approve` | admin+pw | `ApproveHold` | → `/friends/{id}#hold` (flash with the counts; 409 shown) |
| POST | `/friends/{id}/hold/freeze` | admin | `FreezeHold{where}` (`here`, `there`) | → `/friends/{id}#hold` |
| POST | `/friends/{id}/hold/unfreeze` | admin | `UnfreezeHold{where}` | → `/friends/{id}#hold` |
| POST | `/friends/{id}/hold/put-back` | admin+pw | `PutBack{where}` | → `/friends/{id}#hold` (flash with the counts) |
| POST | `/friends/{id}/sets/{set_id}/purge` | admin+pw | `PurgeSet` (orphan, this friend) | → `/friends/{id}` |
| POST | `/friends/{id}/sets/{set_id}/purge/cancel` | admin | `CancelSetPurge` | → `/friends/{id}` |
| POST | `/sets/{id}/delete` | admin | `DeleteSet`, or `DeleteSetPurgingFriends` when the checkbox `purge_friends` is on | → `/sets` (flash: kept or being deleted) |
| POST | `/settings/alerts` | admin | adds `hold_burst_percent` | as §20.8 |
| POST | `/settings/web/acme` | admin | `SetACME` (§21.12) | → `/settings#acme` |

Pages:

- **Friend page**, new section `Delete protection` (`id="hold"`,
  between "What you store for them" and the warnings): your setting
  (form: number of days, or "Hold until <friend> approves"), their
  setting, what applies to your data there and to theirs here, pending
  changes with dates; "Held for them here" (size, files, oldest, next
  deletion, frozen by whom) with Freeze/Unfreeze, "Delete held files
  now" (or "Approve deletions" when waiting for approval) and, while
  frozen, "Put back"; "Held for you there" from their report, with
  Freeze/Unfreeze and, while frozen, "Ask to put back". For an older
  friend: "Their bwf cannot delete yet; your copies there only grow."
  Orphan set cards gain "Delete from <friend>" (a confirm form with the
  password) and, while purging, the progress and "Stop".
- **Set delete page:** a checkbox "Also delete its copies on friends'
  boxes. They are held there for the delete protection period (N days
  with <friend>) and then removed." Unchecked: the §19.4.1 text.
- **Set page:** the "copies only grow" note (§20.17 item 37) is shown
  only for destinations without hold, naming them; a destination line
  shows "N old objects deleted there after the last prune" and the
  `mirror_extra_objects` warning.
- **Home:** burst alerts and freezes appear through the existing alert
  and warning partials; a frozen friend card says "Deletes frozen".
- **Settings:** the alerts form gains "Alert when more than [20] % of a
  backup is deleted within a day (0 turns it off)"; Web UI gains the
  Let's Encrypt form (§21.12.5).

No secret is involved in any of these forms. GET handlers call only GET
endpoints (§20.4 item 5).

### 21.12 Web UI: Let's Encrypt (ACME)

Self-signed (§20.2) stays the default and is always kept: it is served
to every name other than the configured one, and whenever no Let's
Encrypt certificate is available. Let's Encrypt is opt-in, for a box
with a public DNS name.

#### 21.12.1 Requirements and challenges (decision)

- A **public DNS name** (A and/or AAAA record, dynamic DNS is fine) that
  resolves, from the internet, to the home's public address.
- Let's Encrypt validates only on the standard ports **443** (TLS-ALPN-01)
  or **80** (HTTP-01), never on 8420. Both are supported, chosen in the
  setting `challenge`:
  - **`tls-alpn-01` (default):** forward public TCP 443 to the box's
    port 8420 (or run the UI on 443: `--web :443`, which needs the
    privilege to bind a low port; Docker: map host 443 to 8420). The
    web UI's own TLS listener answers the challenge; nothing else is
    opened.
  - **`http-01`:** forward public TCP 80 to the box's port 8420. The
    plain-HTTP path on the TLS port (§20.2, the first-byte peek) serves
    `GET /.well-known/acme-challenge/<token>` for the configured name;
    every other plain-HTTP request is answered as before (302 or 421).
    No new listener, so "binds only where configured" (plan §15.9) is
    unchanged. autocert always tries TLS-ALPN-01 first (read in
    autocert v0.59.0, `verifyRFC`); with only port 80 forwarded that
    costs one failed validation per issuance; Let's Encrypt limits failed
    validations per account and name per hour (5 at the time of
    writing), which bwf's back-off (§21.12.3) stays under.
- The forward exposes the web UI's sign-in page to the internet for as
  long as it stays, and renewal (about every 60 days) needs it to stay.
  Authentication, CSRF, rate limits and the Host check (plan §15.9,
  §20.4..§20.6) are the protection. **For the owner.**
- Inside the home the name must reach the box (the router's hairpin NAT,
  or a local DNS entry); otherwise use the box's address and the
  self-signed certificate as before.

#### 21.12.2 Serving (never blocks a handshake)

`tls.Config.GetCertificate(hello)`:

1. ACME on and `hello.SupportedProtos` is exactly `["acme-tls/1"]` →
   the autocert manager's `GetCertificate` (it returns the challenge's
   token certificate, or an error; it never starts an issuance for such
   a hello).
2. ACME on, the server name (lowercased, one trailing dot removed)
   equals the configured name, and bwf holds a Let's Encrypt
   certificate that is valid now → that certificate.
3. Otherwise → the self-signed or own certificate (§20.2).

So a handshake never waits for the CA: issuance runs only in the
background obtainer (§21.12.3), not through step 2 (autocert's own
`GetCertificate` would issue inline for up to 5 minutes and fail the
handshake on error). **As built:** step 1 is `tls.Config.GetConfigForClient`:
for a hello whose only ALPN protocol is `acme-tls/1`, while ACME is on and
the obtainer's current Manager was made for the configured name and CA, it
returns a separate configuration that offers only `acme-tls/1` and
answers with the Manager's token certificate (no token: the handshake
fails); with ACME off such a hello fails. Every other hello keeps the
normal configuration, whose `NextProtos` do **not** gain `acme-tls/1`
(net/http clones the configuration at `Run`, so a global list could not
follow the setting; a normal client offering `acme-tls/1` among others
never negotiates it). net/http (Go 1.27) closes a connection whose
negotiated protocol it does not serve right after the handshake, so an
`acme-tls/1` connection never reaches the HTTP handlers (tested). Step 2
serves the certificate only while the setting still names the
certificate's name **and** directory (§21.12.3 "Changes") and while it is
valid by the server's clock. The configured name is added to the
effective Host allow-list (§20.4 item 2; shown in
`WebStatus.allowed_hosts`) while ACME is on. Still **no HSTS** (the
self-signed certificate may be served again after a failure).

#### 21.12.3 The obtainer

- `autocert.Manager{Prompt: (terms accepted), Cache:
  autocert.DirCache(web.ACMECacheDir(<data>/web, directory_url)), HostPolicy:
  autocert.HostWhitelist(name), Email: email, Client: &acme.Client{
  DirectoryURL: directory_url or Let's Encrypt's production directory,
  HTTPClient: (test hook)}, RenewBefore: (test hook)}`.
  `HTTPHandler` is called only with `challenge` `http-01` (it turns
  HTTP-01 on in autocert).
- Started by `Server.Run` once the listener accepts connections (the
  TLS-ALPN-01 challenge needs it); `web.New` never contacts the CA, so
  **startup is never blocked**. The cache directory is created (and
  chmod) 0700 before the first attempt.
- **As built, one Manager per attempt until the first certificate:** a
  failed autocert Manager keeps its failed state for a minute
  (`createCertRetryAfter`) and runs no renewal timer, so each attempt
  before the first success uses a fresh Manager with the current setting
  (the account key is reused from the cache; autocert's registration of
  an existing account is one extra request). The Manager that obtains a
  certificate is kept for the rest of the run. Exception: an attempt
  abandoned for a new setting (below) keeps running in the background
  until autocert ends it; if it still completes (a CA that validates
  through the shared token cache), its Manager runs its own renewal timer
  until bwfd restarts. Cost: at most one extra certificate and a
  duplicate renewal per such change; the certificate is not served
  unless it matches the setting.
- autocert's calls cannot be cancelled (it uses its own 5-minute
  context), so an attempt runs in its own goroutine and the obtainer
  never waits for it when `Run` ends; every request to the CA goes
  through a transport that `Run`'s context cancels, so a hanging CA or a
  renewal stops with bwfd. Requests time out after 1 min waiting for
  headers (2 min in all).
- An attempt calls the manager's `GetCertificate` with a synthetic
  hello (`ServerName` = the name, ECDSA P-256 signature scheme, curve
  and cipher suite), so autocert makes an ECDSA P-256 key and
  certificate, within autocert's own 5-minute limit. Success: the
  certificate is kept (atomic pointer), state `ok`, Info log and event
  `web` with its fingerprint and expiry. Then every
  `ACMERecheck` (12 h) the same call picks up autocert's own renewal
  (autocert renews 30 days before expiry by itself) and swaps the
  pointer when it changed.
- Failure: state `failed`, the error (at most 500 bytes; it names the
  CA's problem, never a key), Warn log and event `web` once per
  distinct error, the box warning `web_certificate`, the self-signed
  certificate served meanwhile, next attempt after 30 min, doubling to
  24 h (`ACMERetry`, `ACMERetryMax`), with ±10 % jitter.
- **Changes (as built):** turning ACME on starts the obtainer at once
  (no restart). **Before the first certificate** of the run a changed
  setting is used at once (the next attempt makes a Manager with it; an
  attempt in flight under an older setting is abandoned, and the
  back-off starts again). **After a certificate was obtained**, autocert
  offers no way to stop that Manager's renewal timers, so a new name,
  e-mail, challenge or directory is used for issuance only from the next
  start: `WebStatus.acme.state` is `restart_needed` until then (the
  obtainer makes no attempt meanwhile), and the Settings page and
  `bwf web` say so. Serving follows the setting at once: the certificate
  stops being served when the **name or the directory** changes or ACME
  is turned off; a new e-mail address or challenge keeps serving it
  (the certificate is still valid for the name; departure from the
  first draft, which stopped serving on any change). Turning the same
  setting back on serves it again without a restart.
- **Files:** `<data>/web/acme/<16 hex>/` (*review:* one directory per
  ACME directory URL, the first 16 hex digits of its SHA-256, "" counted
  as Let's Encrypt's production URL; both levels 0700; autocert writes
  its files 0600 through a temporary file and rename): the ACME account
  key, the certificate and key per name, token certificates during a
  challenge. autocert names a cached certificate by the domain only and
  keeps one account key, so one shared cache served the first CA's
  certificate after a switch (staging, then production, as the docs
  advise) with state `ok` until its renewal; per-CA directories make a
  switch order from the new CA after the restart it needs.
  All are secrets: never logged, never in an API answer. Removing the
  directory forces a new account and certificate (Let's Encrypt limits
  identical certificates per week; 5 at the time of writing).

#### 21.12.4 Status

`WebStatus` keeps its `cert_*` fields for the self-signed or own
certificate and gains:

```go
ACME *ACMEStatus `json:"acme,omitempty"` // nil while off (but see "As built" below)
type ACMEStatus struct {
    Domain        string    `json:"domain"`
    Email         string    `json:"email,omitempty"`
    Challenge     string    `json:"challenge"`            // "tls-alpn-01" | "http-01"
    Directory     string    `json:"directory"`            // the directory URL in use
    State         string    `json:"state"`                // "starting" | "obtaining" | "ok" | "failed" | "restart_needed"
    Error         string    `json:"error,omitempty"`
    LastAttemptAt time.Time `json:"last_attempt_at,omitzero"`
    NextAttemptAt time.Time `json:"next_attempt_at,omitzero"`
    CertSHA256    string    `json:"cert_sha256,omitempty"`
    CertNotAfter  time.Time `json:"cert_not_after,omitzero"`
    CertIssuer    string    `json:"cert_issuer,omitempty"`
}
```

`web.Info` gains the same (`*localapi.ACMEStatus`; the states are
`localapi.ACMEState*`, and `localapi.LetsEncryptDirectory` is a copy of
autocert's default, checked by a test, so that `bwf` needs no web
import). **As built:** `ACME` is nil while off, except after a
certificate was obtained in this run: then it stays non-nil with
`domain` "", `challenge` and `directory` "" and state `restart_needed`
(the old Manager still renews until bwfd restarts). The `cert_*` fields
of `ACMEStatus` are filled only while the certificate is served (§21.12.2
step 2). Box-wide warning `web_certificate` (`localapi.WarnWebCertificate`,
in `Status.Warnings`) while ACME is on, the state is not
`restart_needed`, and the state is `failed`: "The web UI could not get a
certificate for NAME from Let's Encrypt: <error>. It uses its
self-signed certificate meanwhile."; or `ok` with less than 14 days
left: "The web UI's Let's Encrypt certificate for NAME ends on DATE and
has not been renewed yet. Check that the port forward for the challenge
still works."

#### 21.12.5 Settings, UI, CLI and flags

- State `settings.web.acme` (§21.9). Local API `WebSettings.ACME
  *ACMESettings{Domain, Email, Challenge, DirectoryURL *string;
  AcceptTerms *bool (write-only); TermsAcceptedAt time.Time (GET only,
  omitzero); Overridden []string (GET only: "domain", "email",
  "challenge" set by a bwfd flag or variable; GET shows those fields as
  in force)}`; a PUT with `terms_accepted_at` or `overridden` is `400`.
  As for `listen`, a PUT may change the stored value of an overridden
  field; it applies once the flag is gone. **State as built (S3 part B):**
  the `acme` object is optional when read (a v4 file without it is
  off), always written; `challenge` "" is valid and means
  `tls-alpn-01`; `terms_accepted_at` must be set while `domain` is set
  (Validate). Validation, before anything changes: `domain` "" (off)
  or a DNS name by the §20.11 rule with at least two labels, not an IP
  literal, not `localhost`, not ending in `.local`; `email` "" or one
  address (`net/mail`); `challenge` one of the two; `directory_url` ""
  or an `https` URL of at most 2048 bytes without user information.
  Turning it on needs `accept_terms: true` in the same request unless
  terms were accepted before (sets `terms_accepted_at`); otherwise `400`
  "accept_terms: the certificate authority's subscriber agreement must
  be accepted". Event `web` for each change.
- Web UI: Settings → Web UI gains a form `id="acme"`, `POST
  /settings/web/acme`: the name, an optional e-mail address, the
  challenge as two radio buttons each with its port-forward sentence, a
  checkbox "I accept Let's Encrypt's subscriber agreement" with a plain
  link to `https://letsencrypt.org/repository/` (a link, no external
  resource), Save, and "Turn off". The section shows the state, the
  error, the Let's Encrypt certificate's fingerprint and expiry, and the
  self-signed fingerprint (still used for other names).
- CLI: `bwf web acme NAME [--email A] [--challenge tls-alpn-01|http-01]
  [--directory URL] --accept-terms`, `bwf web acme off`; `bwf web`
  prints the ACME block.
- `bwf web acme` without a name prints the Let's Encrypt block
  (`--json`: the `ACMEStatus`, `null` while off); flags without a name
  are a usage error (exit 2). The client helper is
  `localapi.Client.SetACME`.
- `bwfd` flags (and variables), precedence as §20.3 (flag, variable,
  state; they do not write state; checked by
  `daemon.WebACMEOverride.Normalize`, since `cmd/bwfd` imports no
  `internal/state`): `--web-acme NAME|off`
  (`BWF_WEB_ACME`; giving a name accepts the certificate authority's
  terms, the help text says so), `--web-acme-email A`
  (`BWF_WEB_ACME_EMAIL`), `--web-acme-challenge C`
  (`BWF_WEB_ACME_CHALLENGE`). Fields overridden by a flag or variable
  are read-only on the Settings page (as `listen`).

#### 21.12.6 Go API (`internal/web`)

```go
type ACMEConfig struct {
    Domain, Email, Challenge, DirectoryURL string // Domain "" = off
    TermsAccepted bool
}
// Config gains:
//   ACME func() ACMEConfig // the resolved setting, read at start and on SetACME
//   Test hooks (zero = production):
//   ACMEHTTPClient  *http.Client  // the acme.Client's HTTP client (trusts a fake directory)
//   ACMERetry, ACMERetryMax, ACMERecheck, ACMERenewBefore time.Duration
func (s *Server) SetACME(c ACMEConfig) // the daemon calls it after PUT /v1/settings
func (s *Server) ACMEWarning() string  // the web_certificate text, or ""
```

As built: the cache is `<Config.CertDir>/acme` (no separate field);
`ACMEConfig` with `TermsAccepted` false counts as off; the HTTP-01 answer
is built on the plain-HTTP path (`servePlainHTTP`) from autocert's
`HTTPHandler` for GET and HEAD of `/.well-known/acme-challenge/` with the
configured name as Host (any case, port and one trailing dot removed),
only while the challenge setting is `http-01`; every other plain request
is answered as before (302 or 421).

`daemon.Config` gains `WebACMEOverride` (flags; `struct{Domain, Email,
Challenge *string}`) and the test hooks `ACMEDirectoryURL string`,
`ACMERoots *x509.CertPool` (bwfd: `BWF_TEST_ACME_DIRECTORY`,
`BWF_TEST_ACME_ROOTS` = a PEM file; a Warn is logged when either is
set). The daemon code is in `internal/daemon/web_acme.go`; `api.go`
(settings GET/PUT), `web.go` (web.Config, `WebStatus.ACME`) and
`setalerts.go` (the warning) have one hook each.

#### 21.12.7 Tests of the ACME part

- `golang.org/x/crypto/acme/autocert/internal/acmetest` is internal to
  x/crypto and **cannot be imported**. The builder writes a fake ACME
  directory as a test helper (built as `webtest.ACMECA` in
  `internal/web/webtest/acme.go`, integration round 2: a non-test
  package, like the rest of `webtest`, so that `internal/web`'s tests
  and `test/e2e` share one fake; bwfd never links it, checked by
  `TestDepsOfBwfd`): an
  `httptest.NewTLSServer` serving the RFC 8555 subset autocert uses
  (directory, new nonce, new account, new order, authorization,
  challenge, finalize, order, certificate); JWS bodies decoded but not
  verified; its own test CA signs the CSR. It validates like a CA:
  TLS-ALPN-01 by dialling the web listener with SNI = the name and ALPN
  `acme-tls/1` and checking the `id-pe-acmeIdentifier` extension
  against the key authorization's SHA-256; HTTP-01 by a plain-HTTP GET
  of `/.well-known/acme-challenge/<token>` with `Host: <name>` to the
  listener. Per test it can offer one challenge type only, refuse, or
  hang.
- Tests: issuance over TLS-ALPN-01, and over HTTP-01 through the peek
  path; the ACME certificate for the matching name (any case, trailing
  dot), the self-signed one for an IP literal, `localhost` and another
  name; the name in the allow-list; `web.New` returns and pages answer
  while the fake hangs; a failure gives state `failed`, the warning, the
  fallback, and the retry schedule on a fake clock, with one log line
  per distinct error; renewal with short-lived certificates and
  `ACMERenewBefore`; a restart reuses the cache (no new order); off
  stops serving the ACME certificate at once and asks for a restart;
  `accept_terms` missing → `400`; account and certificate keys absent
  from logs, events and every API answer; a token request for another
  name gets no certificate.
- **As built** (`internal/web/acme_test.go`, run with `-race`): the list
  above, plus: an `acme-tls/1` connection gets no HTTP answer; a normal
  client offering `acme-tls/1` among others does not negotiate it; an
  expired certificate is not served; with `tls-alpn-01` the plain
  challenge path gets the usual 302; the cache directory is 0700 and its
  files 0600; a changed setting before the first certificate applies
  without waiting for the back-off; `Run` stops promptly while the CA
  hangs; the Settings form (fixed fields not sent, terms checkbox only
  until accepted, "Turn off"). `internal/daemon/web_acme_test.go`: the
  PUT checks and the `400`, the change reaching the running UI without a
  restart, `web_certificate` in `Status.Warnings` and gone after off,
  the events, flags overriding without reaching `state.json`.
  `cmd/bwf/web_acme_test.go`, `cmd/bwfd/acme_test.go`,
  `internal/state/acme_test.go`. Mutants checked once: serving any name,
  serving an expired certificate, no token configuration, the HTTP-01
  host check, one log line per error, attempting after a certificate
  under a changed setting; each fails a test. Two do not, by design: the
  HTTP-01 challenge check is redundant with the handler existing only
  for `http-01`, and not waiting for an attempt at shutdown is also
  ensured by the cancelling transport.
- **End to end** (`test/e2e/webacme_test.go`, integration round 2):
  `TestWebACMEIssueTLSALPN` (turned on from the Settings page, terms
  required, TLS-ALPN-01 issuance without a restart, a browser that
  trusts only the fake's CA opens the UI under the name with full chain
  and name verification, the self-signed certificate for no SNI and
  another name, no `web_certificate` warning, a restart serves the
  cached certificate with no new order, "Turn off" goes back to the
  self-signed certificate at once, no key in the log, cache 0700/0600);
  `TestWebACMEHTTP01Fallback` (over the local API with HTTP-01: a
  refusing CA gives state `failed`, the reason, a next attempt, the
  warning and the self-signed certificate for every name while the UI
  answers; once the CA works a changed e-mail is tried at once and the
  certificate arrives, the warning clears, a challenge path for another
  Host is not answered with `200`); `TestWebACMEThroughBwfd` (the real `bwfd`
  binary with `--web-acme NAME` and `BWF_TEST_ACME_DIRECTORY` /
  `BWF_TEST_ACME_ROOTS` gets and serves the certificate, warns about the
  test CA, shows `overridden`, and does not write the name into
  `state.json`). Mutant checked once: never serving the Let's Encrypt
  certificate fails all three.
- *(Review round:)* `TestACMECacheIsPerCA` (internal/web: a certificate
  from CA A, then a restart with CA B and the same `CertDir` orders from
  B and serves a certificate that chains to B; killed by a shared cache
  directory) and `TestWebACMEBwfdStartsWithFailingCA` (test/e2e: the real
  `bwfd` with `--web-acme` and a CA that refuses every order answers the
  local API within 20 s of its start, serves the self-signed certificate
  for the name, shows state `failed` with a reason and the
  `web_certificate` warning; killed by a `startWeb` that waits for the
  first attempt).
- **Not testable without a public name** (to record in `DECISIONS.md`):
  issuance by the real Let's Encrypt, its challenge ordering and rate
  limits in production, public DNS, a router's port forward and hairpin
  NAT, and browser trust of the real chain. The owner can try it once on
  a box with a public name, first against Let's Encrypt's staging
  directory (`bwf web acme NAME --directory
  https://acme-staging-v02.api.letsencrypt.org/directory --accept-terms`).

### 21.13 Configuration, constants and test hooks

*(§23.14 adds `Timing.HoldBurstWeekWindow`, `Config.M7Wire`, `Config.ForwarderFirstPort`, `Config.AlertOverrides` and `storage.MaxSetsCeiling`; the set constants follow §23.5)*

- **`daemon.Timing`** (zero = default):

  | Field | Default | FastTiming | Meaning |
  |---|---|---|---|
  | `HoldDay` | 24 h | 24 h | one "day" of a hold setting (tests shrink it) |
  | `HoldPurge` | 1 h | 1 min | purge pass interval |
  | `HoldBurstWindow` | 24 h | 24 h | the burst window |
  | `HoldPushRetry` | 30 s | 3 s | first retry of a failed push |

  bwfd test variables (no flags; Warn logged): `BWF_TEST_HOLD_DAY`,
  `BWF_TEST_HOLD_PURGE`, `BWF_TEST_HOLD_WINDOW` (Go durations),
  `BWF_TEST_ACME_DIRECTORY`, `BWF_TEST_ACME_ROOTS`
  (`BWF_TEST_HOLD_DAY` also lowers `storage.MinPurgeHold` to 7 such
  days, §21.5.1). Suggested e2e:
  `HoldDay` 2 s (so 7 days = 14 s), `HoldPurge` 1 s, window 30 s.
- **`daemon.Config.HoldUnsupported`** (tests only): the control server
  omits `hold` and answers the hold endpoints `404 unknown_api`, and
  the storage service refuses object deletes with `403`
  (`storage.Policy.RefuseDeletes`), as an M6 box does; so "older partner" behaviour is tested without an old binary.
- **Constants:** `state.DefaultHoldDays` 30, `MinHoldDays` 7,
  `MaxHoldDays` 365, `DefaultHoldBurstPercent` 20,
  `MaxSetPurgesPerPairing` 16, `MaxScrubCorruptObjects` 64;
  `control.MaxCorruptObjects` 16; `storage.HoldDir` `.bwf-hold`;
  `mirror.MaxDeletesPerRound` 50 000, `mirror.MaxRepairsPerRound` 64;
  daemon (unexported) `holdBurstMinBytes` 16 MiB,
  `holdBurstMinSnapshots` 3; web ACME retry 30 min to 24 h, recheck
  12 h, error text 500 bytes, `web_certificate` 14 days.
- `mirror.Config.afterDelete` (unexported test hook, like
  `afterUpload`).

### 21.14 Tests

*(The "16th set is accepted afterwards" test now uses a lowered limit (§23.15))*

Each unit test below must fail when the rule it names is broken (check by
applying the mutant once, as in the S2 and M6 reviews).

- **`internal/state`:** the §21.2 rules as a table (C1 re-send, C2
  lengthening and equal, C3 shortening from days and from
  `until_approved`, a chained change while one is pending, promotion at
  the exact `effective_at` and by an approval at or after
  `recorded_at`, an approval before it not counting, unknown `theirs` =
  30 days, the first push treated as a change); G1..G5 as properties
  over random change sequences; every new `Validate` rule;
  `TestV4StateFileMigrates` (§21.9); `RemovePairing` drops
  `set_purges`.
- **`internal/storage`:** the §21.4.2 table for `/` and a set (locks at
  once, objects to hold, missing and already held `200`, `config`
  `403`, other paths untouched); held files not listed and `HEAD`/`GET`
  `404`; no URL reaches `.bwf-hold` (path tricks `404`, disk
  untouched); another partner's area unaffected; quota and file
  allowance include held files (`507` while held files fill the quota,
  accepted after a purge); the move's crash points (a `.pending` file at
  `Add` gets the walk time, never an older one); the clock floor; the
  purge rule at its boundaries (`h + Hold` exactly, `approved_through`
  equal to h, frozen, until approved); re-upload of a held id drops the
  held copy only after `200` (a bad-hash, cut-off or `507` upload keeps
  it); a delete racing an upload; rescans exact with held files and
  `.pending` files; slot release (a new set never, all deleted and
  purged released, put back not released, the crash between caught at
  `Add`, `default` never); put back (only frozen; damaged stays;
  already-there dropped); the burst window rebuilt at `Add`.
- **`internal/control`:** exact wire format of `hold` and the new entry
  fields; `POST /v1/hold` validation, idempotence (same answer, no
  state change on a re-send), `503`; put-back `409 not_frozen`; a
  status without `hold` gives `Hold == nil`; the client refuses a bad
  `corrupt_objects` list.
- **`internal/mirror` (real restic 0.18.0):** propagation after a local
  `forget --prune` that repacks: **random stopping points inside every
  delete stage**, `restic check` of the friend's copy after each stop
  (as `TestRoundDuringBackupStoppedAtRandom`); after the full round
  `check --read-data` and a restore of the newest snapshot from the
  friend match the source; each of P3, P4, P5 blocking alone (a pack
  removed locally by hand without a prune: nothing deleted,
  `ExtraRemote` counted); repair from `KnownDamaged`, from a size
  mismatch and from `Repair` names (deleted to hold, uploaded, check
  passes); `PurgeRound` order, never `config`; a friend flooding its
  listing stays within `MaxDeletes`; the random-stop test also runs with
  a small `MaxDeletes` (for example 3), so that rounds end inside every
  stage and no later stage ever starts while an earlier type has names
  left.
- **`internal/daemon`** (two daemons, short `HoldDay`): settings pushed
  and learned both ways, re-sends without effect; a shortening delayed
  by the old period on the other box (G2) and lengthening at once;
  `until_approved` released only by the storer's approval (no
  endpoint on the owner can do it); freeze from either side stops
  purges, approval refused while frozen, each side clears only its own
  flag, both boxes show both flags; propagation stops while frozen;
  put back here and there; burst alerts on both boxes (bytes and
  snapshot criteria, the owner's own threshold, started and cleared
  once, surviving a restart); `hold_shortening`; `set delete
  --purge-friends` and an orphan purge free the slot after the hold (a
  16th set is accepted afterwards); a friend's scrub corrupt object
  repaired and the scrub alert cleared on both boxes; an older partner
  (`HoldUnsupported`): no push, `hold_unsupported`, `mirrors_grow`, no
  deletes, deletes refused there.
- **`internal/web`:** the §21.11 routes (CSRF, password on approve, put
  back and orphan purge, GET calls only GET endpoints), the friend
  page's hold section in each state, the set page note per destination,
  templates parse; ACME (§21.12.7).
- **`cmd/bwf`:** argument parsing of `hold`, `freeze`, `unfreeze`, `set
  delete --purge-friends`, `set purge`, `web acme`; the approve prompt
  (answer from stdin; `--yes`); the `allow-prune` message.
- **End to end** (`test/e2e/hold_*`, `webacme_*`, another engineer):
  bring-your-own restic `forget --prune` through the forwarder (the
  listing loses the objects, the quota does not drop until the purge,
  purge after 7 short days); burst alert webhooks on both boxes; freeze,
  put back, restore; set propagation with `restic check` of the friend's
  directory; set purge and slot release; ACME against the fake
  directory. **Existing tests to update** (they assert M4's `403` or
  schema 4): `test/e2e/storage_policy_test.go`,
  `test/e2e/sets_storage_test.go`, the `append_only` expectations in
  `test/e2e/health_*`, `TestM5StateUpgrade` and the household tests
  (schema 5), and the storage unit tests of append-only.

- **Review round (adversarial review of the slice):** regression tests,
  each mutation-checked (the mutant named fails the test):
  `internal/storage/hold_review_test.go` — `TestPutBackDeleteInGap`
  (a delete in put back's gap, through the `putBackGap` test hook; mutant:
  no second look under `holdMu`), `TestPutBackRaceStress` (the same race
  through HTTP requests only, 3 s; same mutant),
  `TestPutBackFailedRenameKeepsHoldTime` (a rename that fails leaves the
  held time and counts `failed`; mutant: backdating before the rename),
  `TestNoReleaseWhileFrozen` (mutant: no freeze check in the release),
  `TestHeldFilesCountAgainstFileAllowance` (mutant: held files left out
  of the file allowance), `TestApprovalWhileFrozen` (mutant: an approval
  releasing while frozen); `internal/mirror`
  `TestPropagationWaitsForRemoteDamage` (mutants: `RemoteDamaged`
  ignored; same-size known damage beyond repair ignored);
  `internal/daemon/hold_review_test.go` — `TestApproveBoundToShownView`
  (mutant: `through` ignored), `TestApproveNeedsBurstConfirm` (mutant:
  no burst check), `TestBurstOn` (table: 19/20/21 % at 20, 49/51 % at
  50, the minimums, keys, 0; mutant: every threshold treated as 20),
  `TestHoldBurstThreshold` (75 % alerts at 20 %, clears at 90 %; same
  mutant), `TestHoldBurstKeys` (one key file; mutants: no key criterion,
  keys not counted by the storer); `cmd/bwf` `TestCLIApproveBound` and
  `internal/web` `TestHoldApproveBound` (the as_of sent back, the burst
  warning and its confirmation, the completed shortenings named, a form
  without `through` refused without an API call).

### 21.15 Plan text replaced, legacy names, notes superseded

**Plan text** (owner-approved replacement of §9.1 and §15.5; the other
lines follow from it):

- §15.5 becomes: "A partner's deletes on storage go to a holding area.
  Nothing a partner deletes is removed before the effective hold period
  has passed (the longer of both sides' settings, at least 7 days, or
  until the storing box's owner approves), and nothing is removed while
  either side has frozen it. A partner can never delete a repository's
  config." *(Amended by §23.16.1, owner decision 2026-12-06: before the
  last sentence, "The one exception is the storing box's own owner, who
  can always remove a friend's data from their own box, also over a
  freeze and before a hold or grace period ends, after a warning and a
  typed confirmation; the friend's box is told.")*
- §9.1 is replaced by §21.2 and §21.5 (no prune window, no
  `allow-prune`).
- §8.1 "Append-only by default. Deletes are rejected." becomes "Deletes
  go to the holding area (§15.5)."
- §8.2: `append_only` is false on a box with the hold, `prune_window_until`
  is always null, and a `hold` object is added (§21.3).
- §10: the warning "prune window open" is replaced by the hold warnings
  (§21.7).
- §12.2: `bwf partner <name> allow-prune` is replaced by `bwf hold`,
  `bwf freeze`, `bwf unfreeze`.
- §13 layout gains `<data>/repos/<pairing_id>/.bwf-hold/` and
  `<data>/web/acme/`.
- §16 policy tests become: "a delete moves the object to the hold and
  the listing no longer shows it; a held object is purged only after the
  effective period, never while frozen, and in until-approved mode only
  after the storing owner's approval; a config delete is refused; a
  write over the quota is rejected, held objects included;
  grace-period deletion (§22.3.5; a frozen area stays until unfrozen)."
  *(§23.16.1 adds: "the storing owner's removal works over a freeze and
  reports to the friend; no control call can remove anything".)*

**Legacy names:** `storage.Policy.AppendOnly`, `Repo.SetAppendOnly` and
`daemon.setAppendOnly` are deleted; `append_only` (control) and
`storage_append_only` (local) stay in the JSON, always false from an S3
box; `prune_window_until` stays, always null; `prune_window_open` is
never produced; `allow-prune` answers the replacement message (§21.10);
the self-healing quarantine proposed in §19.11 is not built: repair goes
through the owner's delete and the hold (§21.8.4), and scrub still only
reports.

**Earlier notes superseded by this section:** §17.4, §18.7, §19.3.1 and
§20.12 ("M7 uses v5"): **M7 uses v6**; §19.13 (reserved) is this
section; §19.4.1 "delete removes the definition only (in every slice
before S3)" gains `--purge-friends` (§21.6.2); §19.5.3 "until S3 a
friend stores at most 15 set ids over the pairing's life" ends: slots
are released (§21.6.1); §19.10 "No deletes are propagated until S3" and
§19.10.1's "cannot be repaired until S3": §21.8; §20's out-of-scope
"deletion hold and freeze" and the §20.8 row: §21.11.

### 21.16 Departures and additions (for `DECISIONS.md`) and for the owner

*(§23 supersedes item 5 (the first value applies at once, §23.4) and item 10 (the burst additions, §23.3); item 9 stays true for the flag, and the storer's removal goes past the freeze (§23.2))*

1. **Delayed deletion replaces the prune window** (owner-approved;
   plan §9.1, §15.5, with the consequential §8.1, §8.2, §10, §12.2,
   §13, §16 lines of §21.15). Plan §15 is otherwise unchanged; §15.4
   (isolation) and §15.6 (quota, held files included) hold.
2. **One setting per side per pairing** serves both directions (what
   each asks for its data there and the floor it applies here), so the
   effective hold is the longer of the two in both directions, each
   computed by the storer with its own clock (§21.2).
3. **Shortening formula:** delayed by the side's old in-force period
   from when the applying box recorded it; leaving "until approved"
   waits for the next approval on the applying box; a newer change
   replaces a pending one and counts its delay again (§21.2).
4. **Approval is the storer's** (interpretation of "hold until I
   approve"), allowed in days mode as "delete held files now", refused
   while frozen; no control call can approve (§21.5.2). **For the
   owner.**
5. **An unknown partner setting counts as 30 days**, and the first value
   learned is a normal change: a new pairing where both sides choose 7
   days applies 7 days only after 30 days. **For the owner.**
6. **Holding area** inside the area (`.bwf-hold`), named by hash,
   held-since in the mtime, a crash-safe two-step move that can only
   lengthen a hold, a clock floor at the pairing's creation (§21.4).
7. **No cheap restore from the hold on upload** (decision asked for):
   a re-upload is written and verified normally and then drops the held
   copy (§21.4.6).
8. **Put back** (addition beyond the task's list, only while frozen, by
   either side) so that held data is recoverable without hand work;
   bounded, resumable calls; restored files get the pairing's creation
   time as mtime, so they never look like new snapshots (§21.5.4).
   **For the owner.**
9. **Freeze stops the owner's own deletes too** (propagation, set
   purges, repairs), so a put back stays; an owner's freeze can be lifted
   only by the owner, also if that box is gone (an unpair does not lift
   it; a box that replaced the owner can, §22.5.6, §22.17 item 1).
   **For the owner.**
10. **Burst alert** on bytes **or** snapshot files moved within 24 h,
    with floors 16 MiB and 3 snapshots, per repository and per pairing,
    the owner using its own threshold on the storer's numbers; plus the
    storer-side `hold_shortening` alert (addition). The first
    propagation after updating may raise the burst alert once (§21.8.2).
    **For the owner.**
11. **Propagation only after a local prune** (P5): local loss is never
    propagated; the safe order snapshots → index → data → keys matches
    restic's own prune (measured, §21.4.1).
12. **Repair** of damaged copies through delete-to-hold and re-upload,
    from the spot-check and from the friend's scrub report, which now
    names up to 16 objects per repository (§21.8.4).
13. **Slot release** when everything of a set was deleted and has left
    the hold; set purges for deleted and orphan sets (§21.6). The local
    repository is still never deleted.
14. **`config` is never deletable** by a partner (it was deletable
    outside append-only in M4).
15. **`MaxHoldDays` 365** (provisional). **For the owner.**
16. **Schema v5** for S3; **M7 uses v6** (§21.9).
17. **Let's Encrypt:** TLS-ALPN-01 (default, public 443 → 8420) or
    HTTP-01 (public 80 → 8420 through the existing plain-HTTP peek); no
    new listener; background issuance with the self-signed fallback;
    ECDSA P-256; a changed setting applies at once until the first
    certificate of a run, and after that at the next start
    (`restart_needed`; serving stops at once when the name or the CA
    changes or it is turned off); the
    terms must be accepted explicitly (or by the `--web-acme` flag).
    New packages `golang.org/x/crypto/acme`, `.../acme/autocert` and
    `golang.org/x/net/idna` (no new module). **For the owner:** the
    forward exposes the sign-in page to the internet.
18. **What could not be tested** without a public name (§21.12.7).
19. *(Builder, part A; small API additions marked "builder" above:)*
    `storage.Hooks.Now`, `storage.PurgeResult.FloorReset`,
    `mirror.Config.AllowRepair`, the fields of `mirror.PurgeResult`,
    `control.ErrBadHold` and `control.ValidObjectName`,
    `state.ValidID`; same-object uploads serialised (fixes a ledger
    double count present since M4, §21.4.6); the approval handler purges
    before it answers (§21.5.2); the migration leaves `web.acme` out
    (§21.9). Plan §15 is unchanged apart from item 1.
20. *(Builder, part B; Let's Encrypt, §21.12:)* `acme-tls/1` is
    offered only to challenge hellos through `GetConfigForClient`; an
    abandoned attempt under an older setting can still finish until
    restart (at most one extra certificate); a new e-mail or challenge
    keeps serving the current certificate; `ACMESettings.Overridden`
    (GET only); the `ACMEState*`, `LetsEncryptDirectory` and
    `WarnWebCertificate` constants live in `localapi`; `cmd/bwfd` checks
    the flags through `daemon` helpers.
21. *(Review round, adversarial review of the slice; fixes in §21.5.2,
    §21.5.4, §21.6.1, §21.7, §21.8.1, §21.12.3, tests in §21.14:)*
    put back looks at the served copy again under `holdMu` before it
    drops a held copy (a race of re-upload, delete and put back could
    destroy an object at once), renames before it changes a time (never
    a backdated held file) and reports `failed`; no slot is released
    while frozen; an approval is bound to the `as_of` of the view the
    user saw (`through`, required) and needs `confirm_burst` while the
    burst alert is on; any key file moved within the window is a burst;
    deletes wait for damage on the friend that the round left
    unrepaired; the ACME cache is one directory per ACME directory URL.
    **For the owner:** the burst alert's remaining gaps (dilution by junk
    objects, pacing below the threshold) and whether an absolute
    threshold is wanted (§21.7); `bwf hold FRIEND approve --yes` is
    refused while the burst alert is on.

---

## 22. M7: lifecycle (unpair with a grace period, replace device, recovery onto a new box)

Plan §9.2, §11, §12.1 page 4, §12.2, §15.8, §16 (grace-period and
replace-device tests), §17 M7 and §18 ("If one box is destroyed, its
owner can restore everything onto a new machine with their friend's help
and their restic password"). Plan §17 M7 names "prune window, unpair
with grace period, replace device, recovery sheet": the prune window is
replaced by the delete hold (§21, owner-approved) and the recovery sheet
exists since M5b (§19.2), so M7 is **unpair, grace period, replace
device and recovery onto a new box**. Owner decisions that bind this
section: `DECISIONS.md` "Product model (owner decisions, 2026-12-04)",
"Owner decisions after M6 (2026-12-05)" (deletion protection option (a):
neither box alone can shorten the protection) and the M5b slice 3
entries.

**What changes in plan §15: nothing.** §15.5 as replaced in §21.15 holds
unchanged: the grace-end deletion is a delete of everything and follows
its rules (no earlier than the effective hold, never while either side
has frozen it, "until approved" only by the storer's approval; §22.3.5).
§15.8 holds: the old key is revoked at the moment a replacement takes
effect (§22.5.5), or earlier by an explicit block (§22.5.9). Two
choices need the owner (§22.17): item 1 (letting the storer delete over
the owner's freeze) **would** change §15.5 and is **not built**
*(superseded by §23: item 1 is decided and built, §23.2; plan §15.5 is
amended as §23.16.1)*; item 2
(the recovery identity, §22.4, and the explicit `without_proof` path)
gives friends new verifier material and **is built as specified**,
pending the owner's confirmation, with the fallback written in §22.17
if the owner refuses it.

**Owner of the milestone:** the M7 builder (`internal/pairing`,
`internal/household`, `internal/state` (schema v6), `internal/control`,
`internal/storage`, `internal/mirror`, `internal/daemon`,
`internal/localapi`, `internal/alert`, `internal/web`, `cmd/bwf`,
`cmd/bwfd`). End-to-end tests: `test/e2e/lifecycle_*` (another
engineer) plus the updates of existing e2e tests listed in §22.15.

**Out of scope:** the bwf app and roaming laptops (next milestone);
packaging (M8); any change to the rendezvous server or its API (the
public server runs API v1 and is not touched: §22.7.3); household key
rotation (§22.6, known gap).

**Dependencies.** No new Go module. New standard-library package:
`crypto/ed25519` (the recovery identity, §22.4). `crypto/hkdf` and
`crypto/sha256` are already used. One `DECISIONS.md` line records it.

**Import rules (§0.2):** unchanged between bwf packages.
`internal/household` gains the identity derivation (it already imports
nothing that would cycle); `internal/pairing` gains the proof transcript
and the new message fields, and does **not** import `internal/household`
(the daemon derives the key pair and hands `pairing` an
`ed25519.PrivateKey` to sign with, or a public key to verify with).
`internal/mirror` (fetch, §22.8) still imports no bwf package.

### 22.1 Names

| Name | Meaning |
|---|---|
| **unpair** | Either side ending a pairing. The pairing's `status` becomes `unpaired` on the box that records it (§22.3) |
| **initiator** / **other side** | The box whose owner asked for the unpair (`unpair.by = "me"` there) / the box that learned it from the partner (`by = "partner"`) |
| **grace period** | The time an unpaired pairing is kept: the storer keeps the partner's data **read-only** (restores work, uploads do not), the tunnel stays up. Its length on a box is that box's setting `unpair_grace_days` (default 30) **or longer** (§22.3.5) |
| **deletion (of an area)** | The storer removing the whole partner area `<data>/repos/<pairing_id>/` (served files, `sets/`, `.bwf-hold/`) at the end of the grace period, or earlier by its owner's "delete now" |
| **removal (of a pairing)** | The pairing record leaving `state.json` (peer removed, forwarder port freed, publishing ended) after its deletion (§22.3.6) |
| **undo** | The initiator taking its unpair back during the grace period (§22.3.7) |
| **recovery identity** | An Ed25519 key pair derived from the household key **and one friend's WireGuard public key**. The owner's box registers its public half with that friend (write-once); a replacement box proves the sheet with it (§22.4) |
| **replace** (plan §11) | The friend's box ("Bob") moving its pairing with "Alice" from her old box's key to a new box's key, keeping the pairing's local id, Alice's area and quota (§22.5) |
| **replace invite** | An invite of kind `replace` made by the friend for one pairing (§3.4, `ReplacesPairingID`) |
| **candidate** | The new box that answered a replace invite, stored on the friend's box until the friend confirms or declines it |
| **confirm** | The friend's explicit approval of a candidate, after comparing the verification phrase; the swap happens then |
| **block** | The friend cutting an old box off at once (peer removed) without a replacement yet (§22.5.9) |
| **fetch** | The new box downloading a set's copy from a friend into its local repository, hash-verified, so that the set can resume (§22.8) |
| **retired blob** | A final endpoint blob with `"retired"` set and no candidates, sealed with the pairing's keys, that tells the partner the pairing (or this key) is finished (§22.7.2) |

### 22.2 States and timings

**Pairing status** (`pairings[].status`): `active` or `unpaired`. Two
sub-states of `active` are recorded beside it: a replace in progress
(a pending replace invite or a stored candidate, §22.5) and `blocked`
(§22.5.9).

```
 active ──unpair (local, or POST /v1/unpair from the partner, or a retired blob)──▶ unpaired
   ▲                                                                                │
   └────────────── undo (initiator asks, other side agrees, nothing deleted) ───────┤
                                                                                    │ deletion of the
                                                                                    │ partner's area here
                                                                                    ▼
                                                                         unpaired, deleted_at set
                                                                                    │ partner's data of ours
                                                                                    │ gone (or 30 days), or forget
                                                                                    ▼
                                                                               (removed)
```

| Value | Default | Rule |
|---|---|---|
| grace period G | `settings.unpair_grace_days` = 30 | 7..365 whole days (`MinGraceDays`, `MaxGraceDays`); read once, when the unpair is recorded, and kept in the record (`unpair.grace_days`); plan §9.2's 30 days, provisional (plan §20.5) |
| deletion due | — | §22.3.5: on the storer's clock, from when **it** recorded the unpair (never before the pairing was made), after the longer of G and the effective hold in force, never while frozen, not while a replacement or an undo is in progress, and in `until_approved` only by its owner's "delete now" |
| grace-ending lead | 7 days | `grace_ending_*` alerts start this long before the deletion time (§22.9). *(§23.6: the setting `alerts.grace_ending_lead_days`, default 7, 1..365.)* |
| linger after deletion | 30 days | a record is removed at the latest this long after its own deletion, also when the partner never says that our data there is gone (§22.3.6) |
| unpair notification retry | 30 s doubling to `Timing.StatusPoll` | plus at once on every connect (§22.3.2) |
| replace invite lifetime | 24 h | `pairing.InviteTTL`, single use (plan §15.7) |
| candidate waiting for confirmation | 24 h after it arrived | then dropped; within the new box's 48 h unconfirmed rule (§12.3), because a replace invite lives at most 24 h |
| fetch | — | resumable; no backup, retention, check or propagation of the set before it completed and passed `restic check` (§22.8) |

One "day" in every value above is `Timing.HoldDay` (24 h; tests shrink
it, §22.14), the unit §21 already uses, so that grace, hold and lead
times move together in tests.

### 22.3 Unpair

#### 22.3.1 Starting it (the initiator)

`POST /v1/partners/{ref}/unpair` (§22.11; also `bwf unpair FRIEND`, the
reserved `bwf partner REF unpair`, and the friend page). Allowed only for
an `active` pairing (`409` otherwise: "the pairing with Bob has already
ended (on DATE)"). In **one** `store.Update`:

1. `status = "unpaired"`, `unpair = {at: now, by: "me", reason:
   "unpaired", grace_days: G, dropped_sets: [...]}`. *(Review round,
   §22.18: `at` is never earlier than the pairing's `created_at` or its
   `health.last_seen_at`, the clock floor of §21.4.4: a clock that is
   behind when the unpair is recorded cannot shorten the grace period.)*
2. **Sets drop the friend:** every set whose `destinations` names the
   pairing loses that entry; the set ids are recorded in
   `unpair.dropped_sets` (for undo). `all_friends` sets need no change:
   from M7 `all_friends` means every **active** pairing (`GoesTo`,
   `SetsFor`, the effective destination list and the per-friend caps
   ignore unpaired pairings). A set left with no destination and not
   `all_friends` gets the set warning `no_offsite` ("Photos no longer
   goes to any friend: the pairing with Bob has ended.") and one event.
3. The pairing's `set_purges` are removed (its whole area is deleted
   anyway).
4. A pending replace invite for the pairing is cancelled (its mailbox
   DELETEd after the write, best effort) and a candidate is dropped
   (§22.5). Only for an unpair made **here**: an unpair received from the
   partner (§22.3.3) keeps both, because a replacement may be the answer
   to it (§22.5.2).
5. **Alerts:** every active alert of the pairing **except**
   `hold_burst_their_data` and `hold_burst_my_data` clears in this write
   (one "cleared" notice each, message "Resolved: the pairing with Bob
   has ended."), and `unpaired` starts (§22.9). The burst alerts keep
   being evaluated through the grace period (§21.7): a mass delete
   followed by an unpair is exactly what the storer must still see.
   *(Review round: an unpair from the partner, which keeps a waiting
   candidate by step 4, also keeps its `replace_waiting` alert; no
   "cleared" notice is sent for a replacement that still waits.)*

After the write: the storage service switches the partner's area to
read-only (`SetPolicy`, §22.3.4), the mirror worker for that friend
stops at the end of its current request (a round in flight is
cancelled), the manager starts the notification (§22.3.2), and an event
`unpair` is recorded. The tunnel, the peer, the forwarder, the endpoint
publishing and the liveness ping stay as they were.

Works with the partner unreachable or blocked: nothing above needs the
partner.

#### 22.3.2 Telling the partner

While `unpair.by == "me"`, `notified_at` is zero, `cancel_requested_at`
is zero and the partner is connected, the manager sends `POST /v1/unpair`
(§22.7.4) at once on every connect and after a failure every 30 s
doubling to `Timing.StatusPoll`. A `200` sets `unpair.notified_at` and
stores what the answer says about our data there (§22.3.6). A `404
unknown_api` or `501` (an older partner, which also lacks `lifecycle` in
its status) sets `unpair.notify = "unsupported"`: nothing more is sent,
and the warning `unpair_unsupported` says "Bob's bwf cannot end a
pairing (it runs an older version): your data stays on Bob's box until
Bob removes it by hand; this box deletes Bob's data here as usual." A
partner that is never reachable learns it from the status report if it
connects later (its `GET /v1/status` answer from us carries `unpair`,
§22.7.4), or from the retired blob at removal (§22.3.6).

#### 22.3.3 Receiving it (the other side)

`POST /v1/unpair` from the partner, a report from the partner whose
`unpair.by` is `"storer"` (the partner ended it), or a retired blob
(§22.7.2), on an `active` pairing: the same write as §22.3.1 with
`by: "partner"` (`reason` from a retired blob, else `"unpaired"`) and
**this box's own** clock and `grace_days` (§21.2 G5: no time sent by the
partner enters any rule), except step 4 of §22.3.1 (a replace invite and
a candidate stay). Event `unpair`, alert `unpaired` ("Bob ended
the pairing on DATE. Bob's data on this box will be deleted on DATE2;
your data on Bob's box is kept until DATE3, as Bob's box reports.").

On a pairing that is already `unpaired`, nothing changes except
`unpair.partner_unpaired_at` (first time only) and, if the partner says
so, `partner_deleted_at` (§22.3.6). The answer is the same `200` either
way (idempotent).

*(Review round, §22.18.)* A report is acted on only if it is still the
current one when the unpair is written: a resume drops the cached report
and bumps a generation counter, and neither a status answer to a request
sent before that nor a report read before it can record an unpair.
**Resync:** an `active` box whose partner reports `unpair.by = "owner"`
(the partner records that this box ended the pairing, which this box
does not) sends `POST /v1/unpair/cancel`, as an undo does; the partner
resumes when it decided nothing itself (§22.3.7). A `cannot_resume`
answer gives one Warn log and one event ("… End the pairing here as
well …"); nothing else changes.

#### 22.3.4 During the grace period

| What | Rule |
|---|---|
| Tunnel, liveness, endpoint publishing, forwarder | unchanged, so restores work across address changes |
| Storage for the partner's area | **read-only** (`storage.Policy.ReadOnly`, §22.10.3): `GET`/`HEAD` and listings as before; `POST` and `DELETE` under `locks/` allowed (restic writes and removes one lock per command, also for `restore`; bwf's own friend reads use `--no-lock`); every other `POST` (objects, `config`, `?create=true`) and every other `DELETE` answers `403`, `text/plain`, "bwf: this pairing has ended; the repository is read-only until DATE" (or "...read-only; it is kept until Bob's owner deletes it"). Nothing goes to the hold. Lock files count against the quota as before |
| Hold (§21) | purges of files held **before** the unpair continue by §21.5.1; freeze, unfreeze and put back work from both sides (`POST /v1/hold` and `/v1/hold/put-back` are served for unpaired pairings); the hold setting can still be changed and pushed (it can lengthen the grace, §22.3.5) |
| Mirror, propagation, repair, set purge | none towards an unpaired friend (it is in no destination list). *(Review round: `DELETE /v1/sets/{ref}?purge_friends=true` and an automatic `POST /v1/set-purges` skip unpaired friends, an explicit one answers `409`, and the purge rounds skip an unpaired pairing.)* |
| Restore and snapshot lists from the friend | allowed (`from=<partner ref>`, §19.12), while connected; `remote-sets` lists unpaired pairings too, marked |
| Scrub of the partner's area | stops (the area is kept only to be read or deleted) |
| Control API | `hello`, `status`, `hold`, `hold/put-back`, `unpair`, `unpair/cancel` served; `recovery-identity` answers `409 unpaired` |
| Alerts | only `unpaired`, `grace_ending_their_data`, `grace_ending_my_data` and the two hold burst alerts are evaluated for the pairing (§22.9); `unreachable`, quota, snapshot and scrub alerts are not |
| New invites | a pairing with a box whose key belongs to an unpaired pairing is refused (`409`, "you are still in the grace period of an earlier pairing with Bob (until DATE); undo it (bwf unpair Bob --undo), or delete it first (bwf unpair Bob --delete-now, then --forget)"), on both the inviter (§12.2 step 3) and the acceptor (§12.3 step 5). `Validate` rejects two pairings with one key and storage refuses two areas per tunnel address, so an undo is the only way back to the same pairing (§22.3.7) |
| Replace | allowed on the **storer's** side when the partner ended it (`by: "partner"`) and nothing was approved or deleted here (`approved_at`, `deleted_at` zero): the owner's box may have sent the unpair just before it died, or a thief or ransomware may have sent it; a confirmed swap resumes the pairing (§22.5.5). Refused when this box ended it (`409`, "you ended the pairing with Alice; undo it first (bwf unpair Alice --undo)") or after a delete now or the deletion (`409`, "Alice's data here was deleted; pair with her new box instead") |

#### 22.3.5 Deleting the partner's data

The grace-end deletion removes everything the partner stores here, so it
is held to the delete hold's guarantees as if every file had been
deleted at the moment this box recorded the unpair. With `a =
max(unpair.at, created_at)` (the clock floor, review round), `G =
unpair.grace_days`, the hold records of §21.2 promoted at `t`, and
`frozen` = `hold.frozen_here_at` or `hold.frozen_by_partner_at` set:

```
eff(t)     = effective(t) on this box for this pairing     (§21.2: the longer of mine and theirs, in force)
deferred   = a replace candidate waits, or a replace invite for the pairing is pending,
             or this box ended it and asked to undo (cancel_requested_at set)
due(t)     = not frozen and
             ( unpair.approved_at is set                           # the storer's owner chose "delete now"
               or ( eff(t) is days E  and  t >= a + max(G, E) * HoldDay  and not deferred ) )
delete_at(t) = a + max(G, E) * HoldDay   when eff(t) is days E and not frozen and not deleted
             = null                       otherwise (frozen, until_approved, deleted)
```

*(Review round, §22.18: `deferred` only lengthens the time the data is
kept, so §15.5 is unchanged. A replacement in progress lives at most a
day (the invite) plus a day (the candidate); a deletion that fell due
meanwhile happens when it is confirmed (the pairing is then active
again), declined or expired. A pending undo waits for the partner's
answer; "delete now" is the way out and drops the undo.)*

- **G1/G2/G5 kept** for every deletion the partner can cause: never
  before the effective hold; a shortening of either side's setting after
  the unpair counts only once it is in force (§21.2 C3), a lengthening
  at once (G4); every time is this box's. The one earlier deletion is
  the storer's own "delete now" below, which is the §21.5.2 approval
  (the same exception §21 makes for "delete held files now") with the
  same safeguards.
- **`until_approved`:** the area is deleted only by "delete now"
  (`unpair.approved_at`); warning `unpair_waiting_approval` ("Bob's data
  here is kept until you delete it: you chose hold until approved").
- **Frozen:** never deleted while either flag is set (§15.5 as
  replaced), *unless the storer's owner deletes now with the override
  (§23.2.3)*. Warning `unpair_frozen` names who froze it. When the last
  flag is cleared, deletion is due at once if `t >= delete_at`.
- **"Delete now"** (`POST /v1/partners/{ref}/unpair/delete`, admin and
  password in the web UI, a prompt in the CLI; plan §9.2 "the storing
  user can delete earlier, behind a confirmation"): allowed only while
  unpaired and not frozen *(superseded by §23.2.3 and §23.2.4: also over
  a freeze with `override_freeze`, and on an active pairing, which it
  ends)* (`409` naming who froze it: "Bob froze his data
  on this box; only Bob can unfreeze it" / "you froze it; unfreeze it
  first"). Its body is §21.5.2's: `{"through": "<as_of>",
  "confirm_burst": bool}`; `through` (required, `400` without it) is the
  `as_of` of the `Partner.Hold` view the user saw, and the request is
  refused (`409`, "Bob's data changed since you looked; look again")
  when any file entered the hold after `through`; while
  `hold_burst_their_data` is on, `confirm_burst: true` is required
  (`409` otherwise, with the burst text). It sets `unpair.approved_at =
  now` and deletes at once (the handler waits for the deletion and
  answers its size). It is the storer's approval for the whole area, so
  no control call can trigger it. *(Review round: the approving write
  also drops a waiting candidate and cancels a pending replace invite
  for the pairing, with `replace_waiting` cleared; a pending undo ends
  with the deletion (below). The size answered is the area's usage,
  held files counted once.)*
- ~~No override of the partner's freeze in M7: §22.17 item 1.~~
  *(Deleted by §23.2: the storer's owner can delete over a freeze.)*

**Deletion procedure** (the hold loop checks `due` at every
`Timing.HoldPurge` pass, after an unfreeze, and at start; crash-safe,
it can only end with the area gone). *(Review round, §22.18: the write
comes first and decides; before, the area was renamed first, and a
write refused by `Validate` (a waiting candidate) left the area gone
with no `deleted_at`.)*

1. `store.Update`, the commit point: `due` is checked **again under
   the write** (a freeze, an undo or a replacement that arrived since
   the hold pass wins: nothing happens); a replace invite for the
   pairing still pending defers a grace-end deletion (above). Then:
   a waiting candidate and pending replace invites are dropped (only
   reachable after "delete now"), `unpair.deleted_at = now`, a pending
   undo ends (`cancel_requested_at` cleared, `cancel_error` "The pairing
   cannot be resumed: Bob's data on this box was deleted."), the scrub
   records and `initialized_seen` `their_data/*` entries of the pairing
   are dropped, alert `grace_ending_their_data` clears.
2. `storage.Service.Remove(id)` (stop serving; open connections closed).
3. `rename(<data>/repos/<id>, <data>/repos/.deleting-<id>)` (one
   atomic step; an existing `.deleting-<id>` from a crash is removed
   first), then `Remove(id)` again (a storage retry may have added it).
4. `os.RemoveAll(.deleting-<id>)` in the background. At start, before
   any area is served, bwfd renames and removes the area of every
   pairing recorded as deleted (a crash after step 1), then removes
   every `<data>/repos/.deleting-*` it finds (names that are not 32 hex
   are never served, §19.5). The hold loop does the same for a recorded
   deletion whose area is still there (a failed rename). An unpaired
   pairing with `due` true and no area at start gets `deleted_at` set.
5. Event `unpair` ("Deleted Bob's data on this box (12.3 GB): the
   pairing ended 30 days ago."). The pairing's offered quota is no
   longer used by anything; it disappears with the record (§22.3.6).

After deletion the control status for that pairing answers `200` with
`repositories: []`, a zero `total` and `unpair.deleted: true` (not
`503`), so the partner learns it.

#### 22.3.6 Removing the pairing record

A record is removed by the hold loop when `unpair.deleted_at` is set
**and** one of:

- `unpair.partner_deleted_at` is set: our data on the partner's box is
  gone, as the partner said (its `POST /v1/unpair` or
  `/v1/unpair/cancel` answer, or a report, with `unpair.deleted: true`;
  or a retired blob from it, which it publishes only at its own removal,
  and removal follows its own deletion);
- `now >= unpair.deleted_at + 30 days` (the partner is silent, older, or
  keeps our data until approved: we stop waiting; the warning before
  that says "Your data on Bob's box is still there; restore what you
  need before DATE");
- the user asks: `POST /v1/partners/{ref}/forget` (only after our own
  deletion, `409` before: "delete Bob's data here first").

Removal, in order:

1. One `store.Update`: `RemovePairing` (§19.3.2: destinations, mirror
   records and set purges of the pairing go with it); the active alerts
   it still has (`unpaired`, `grace_ending_my_data`) get their "cleared"
   notices in the same write ("Resolved: the pairing with Bob is
   removed.").
2. The **retired blob** (§22.7.2) `{"retired": "unpaired",
   "candidates": []}` for our slot at the pairing's rendezvous is sealed
   **before** step 1 and stored in that same write in the top-level
   `retired_blobs` outbox (§22.10.1: rendezvous, `pair_id`, slot, the
   sealed bytes; no key). A sender publishes each outbox entry and
   removes it on success; on failure it retries with the publish back-off
   for 7 days, then drops it (Warn log). So a crash after the write
   loses nothing; the old keys are not needed any more.
3. Stop the manager (no more publishing or fetching), `RemovePeer`, the
   forwarder closes (its port is free for a new pairing).
4. Event `unpair` ("The pairing with Bob is removed.").

The rendezvous keeps our last blob (the retired one) for its
`EndpointTTL` (30 days) and then forgets the `pair_id`; API v1 has no
endpoint DELETE and none is added (§6.3).

#### 22.3.7 Undo

Only the **initiator** can undo, and only by asking the other side,
which agrees automatically when it has not decided anything itself:

- `POST /v1/partners/{ref}/unpair/cancel` (CLI `bwf unpair FRIEND
  --undo`, web "Undo") is allowed while `by == "me"`, `approved_at` and
  `deleted_at` are zero; it sets `unpair.cancel_requested_at` (`409`
  otherwise: "Bob ended the pairing; ask Bob to undo it" / "Bob's data
  here was already deleted").
- While `cancel_requested_at` is set and the partner is connected, the
  manager sends `POST /v1/unpair/cancel` (§22.7.4; same retry as
  §22.3.2). No `POST /v1/unpair` is sent meanwhile. *(As built: the
  control status report leaves out `unpair` meanwhile too, so a partner
  that never learned the unpair does not learn it from a report just
  before the cancel; without this it would record an unpair and a
  resume.)*
- **The other side** answers `200 {"resumed": true}` and becomes
  `active` when its pairing is `active` already (it never learned the
  unpair) or its record has `by == "partner"` with `approved_at` and
  `deleted_at` zero. It answers `409 cannot_resume` when it ended the
  pairing itself too (`by == "me"`: "Bob ended the pairing too") or
  deleted or approved the deletion of our data.
- **Resuming** (either box, one `store.Update`; the in-memory report
  of the partner is dropped first, so that a cached report with
  `unpair` cannot unpair it again; reports fetched after the resume
  have none): `status = "active"`,
  `unpair = null`, the storage policy back to normal, the destinations
  in `dropped_sets` restored (each `added_at` = now) for sets that still
  exist and where the per-friend cap allows (the others are named in an
  event and in the answer's message), the `unpaired` and
  `grace_ending_*` alerts clear ("Resolved: the pairing with Bob is
  active again."), event `unpair`. Mirroring resumes with the next
  round.
- On `409` the initiator clears `cancel_requested_at`, stores the
  message as `unpair.cancel_error` and stays unpaired. *(As built: the
  stored text is worded by this box, "Bob's box did not agree to resume:
  it ended the pairing too, or already deleted your data there.", not
  the partner's message, which is partner-controlled text.)*
- An older partner (`notify` `"unsupported"`, or it never got the
  notification because it was never reachable) is the same as a
  partner that never learned it: once it is connected and answers
  anything but `200`/`409` to the cancel (`404`, `501`), the initiator
  resumes alone (it never told that box anything).
- There is no undo after either side deleted, and none by the other
  side; the way back is a new pairing after removal (a new pairing
  starts empty; the mirror re-uploads).
- *(Review round, §22.18.)* While the undo is pending the grace-end
  deletion waits (§22.3.5 `deferred`); "delete now" ends the undo with
  the deletion. Resuming refuses a pairing whose `deleted_at` or
  `approved_at` is set (`409`), whoever asks, and no cancel is sent for
  one; so an undo answered late, or a partner that never learned the
  unpair, can never make a pairing active over deleted data.

#### 22.3.8 Interactions

| With | Rule |
|---|---|
| Replace invite or candidate (§22.5) | a local unpair cancels them (§22.3.1 step 4); an unpair from the partner keeps them; replace of a pairing the partner ended is allowed until anything is deleted (§22.3.4) |
| Block (§22.5.9) | unpair of a blocked pairing works; the notification waits for an unblock or is never sent; the retired blob at removal still goes out |
| Set purges (§21.6.2) | dropped at unpair (step 3) |
| Crossed invites (§12.7) | unchanged; an unpaired pairing is never "the losing half" (it has connected) |
| A pairing that never connected | when `first_connected_at` is zero (this covers an acceptor pairing with `setup` and an unconfirmed one, §12.3) **and** the area holds no file, unpair removes the pairing at once (`RemovePairing`, the §12.3 clean-up, `RemoveDirIfEmpty`), with no grace and no notification: nothing was stored and the partner may not even know it. With any file in the area the normal grace applies |
| `pending_invites` of kind `pair` | unaffected |
| Hold settings changed during grace | apply to `due` through `eff(t)` (§22.3.5) |
| Recovery sheet | lists active pairings only |

### 22.4 Recovery identity

Plan §11 rests replace on "Bob recognising Alice, and the restic
password". The owner's requirement for M7 is stronger: a friend must not
accept a replacement without **the owner's recovery sheet and the
friend's explicit approval**. The friend holds no key material of the
owner's today, so the sheet can only be checked against something the
owner's box gave the friend **before** the disaster: a public verifier,
registered over the tunnel, write-once.

#### 22.4.1 Derivation

```
seed     = HKDF-SHA256(ikm  = household key (32 bytes),
                       salt = "bwf/v1/recovery-identity" (ASCII, 24 bytes),
                       info = the friend's WireGuard public key (32 raw bytes),
                       length = 32)
key pair = ed25519.NewKeyFromSeed(seed)         (crypto/ed25519, RFC 8032)
```

- One identity **per friend**: the friend's key is the `info`, so two
  friends hold different public keys and cannot tell (or show anyone)
  that they store for the same household. The friend's key does not
  change when the *owner's* box is replaced, so a replacement box with
  the same sheet derives the same identity for that friend.
- The seed and the private key are never stored, logged or sent: they
  are derived from the household key when needed (§19.2.1 rules) and
  dropped. `household.RecoveryIdentity(k Key, friend tunnel.PublicKey)
  (ed25519.PublicKey, household.IdentityKey, error)` (as built: the
  private key is returned already wrapped, and the HKDF error is
  returned rather than ignored); the wrapper gets the §0.3 treatment
  (printing as "(recovery identity)").
- The public key (32 bytes) is sent **to that friend only**, and is
  shown nowhere else. What it lets the friend do: check a proof
  (§22.4.3). What it does not: it reveals nothing about the household
  key (HKDF and Ed25519 are one-way), and it cannot decrypt anything.
- Vectors: §22.16.

#### 22.4.2 Registration (owner → friend, write-once)

`POST /v1/recovery-identity` (§22.7.4) with `{"public_key": "<base64,
32 bytes>"}`.

- **Push rule** (owner's manager, like the hold push §21.3.4): while
  connected, the pairing `active` and not blocked, this box has a
  household key, and the partner's last report has `lifecycle`: send it
  when the report's `recovery_identity` is null or differs from ours;
  right after the household key is created or imported (the key event
  wakes every manager); and on the first report after connecting. A
  failure retries after 30 s doubling to `Timing.StatusPoll`.
- **Friend (storer):** stores it in `pairings[].partner_identity =
  {public_key, registered_at}` when there is none (`200`, event
  `replace`: "Alice's box registered its recovery identity."). The same
  key again: `200`, nothing changes. **A different key: `409
  identity_conflict`**, nothing changes, one event and a Warn log per
  run. A box that answers `409` keeps its record for ever (until the
  pairing is removed); M7 has no way to clear it (§22.17 item 2).
  *(Review round, §22.18: a newly stored identity drops a waiting
  candidate that came without a proof (`replace_waiting` clears, one
  event): it could no longer be confirmed, §22.5.5.)*
- **Owner on `409`:** warning and alert `recovery_identity_conflict`
  ("Bob's box holds a different recovery identity for your household:
  replacing this box at Bob's will be refused. This happens when the
  household key changed after the first registration; to fix it, unpair
  from Bob and pair again."); retried once a day, not faster.
- **Pairings made before M7** register on the first connection after
  both boxes run M7. A pairing whose owner box has **no household key**
  (bring-your-own only, a box set up by the CLI before any set) registers
  nothing until a key exists.
- **An older friend** (no `lifecycle` in its report) cannot store it:
  warning `recovery_identity_unsupported` on the owner ("Bob's bwf
  cannot check your recovery sheet (it runs an older version): if this
  box is lost, Bob can only replace it without that check.").
- Status on both sides: `Partner.RecoveryIdentity` (§22.11): the
  owner's view `there` (`"registered"`, `"pending"`, `"conflict"`,
  `"unsupported"`, `"no_key"`) and the friend's view `here` (`true` /
  `false`) with `registered_at`.

#### 22.4.3 Proof (new box → friend, inside the replace exchange)

The new box, answering a replace invite, signs the exchange with the
identity it derives for the inviter's key (from slot a's
`wg_public_key`):

```
transcript = "bwf-replace-proof-v1"   (20 ASCII bytes)
          || 0x00
          || mailbox_id                (32 raw bytes, §2.1)
          || inviter wg_public_key     (32, from slot a)
          || key_share_a               (32, from slot a)
          || acceptor wg_public_key    (32, the new box's key, as sent in slot b)
          || key_share_b               (32, as sent in slot b)
                                       = 181 bytes
proof      = ed25519.Sign(identity private key, transcript)    (64 bytes)
```

carried in slot b's message as `replace_proof` (base64, §22.7.1). The
friend recomputes the transcript from its own `mailbox_id`, its own key,
its own `key_share_a` and slot b's fields, and checks it with
`ed25519.Verify(partner_identity, transcript, proof)`.

What the binding buys:

- a proof is good for **one** mailbox (one invite), so it cannot be
  replayed into another invite or to another friend (another friend has
  another identity, another key and another mailbox);
- it binds **both key shares**: a man in the middle who reads the
  invite must replace `key_share_b` (or `key_share_a` towards the new
  box) to learn the pair secret, and the signature then fails. So with a
  proof, the §2.2 phrase weakness does not apply to replace;
- it binds the new box's WireGuard key: the friend installs exactly the
  key that was signed for.

`pairing.ReplaceTranscript(mailbox MailboxID, inviter tunnel.PublicKey,
shareA KeyShare, acceptor tunnel.PublicKey, shareB KeyShare) []byte`;
signing and verifying use `crypto/ed25519` directly in the daemon.

### 22.5 Replace device

Scenario (plan §11): Alice's box is gone. Bob stores her data. Alice has
her recovery sheet and a new box with bwf installed.

#### 22.5.1 Flow

```
Alice's new box                       Rendezvous                    Bob's box (inviter, slot a)
---------------                       ----------                    ---------------------------
recovery import (42 words) ─ she phones Bob ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─▶ "Replace device" on Alice's page
                                                                      (one pending replace invite for P;
                                                                       msgA kind replace, proof_required)
            ◀─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ (chat app) ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─  invite string
accept: GET slot a, open, kind replace;
derive identity for Bob's key; sign transcript;
persist acceptor pairing (kind replace, setup)
PUT slot b (msgB + replace_proof) ──────▶ store b ──────────────────▶ open B, checks, VERIFY PROOF,
                                                                      derive new pair secret, store CANDIDATE
                                                                      (old key still active), DELETE mailbox
"waiting for Bob to confirm;                                          alert replace_waiting;
 read him these six words"     ◀─ ─ ─ ─ ─ phone: compare the six words ─ ─ ─ ─▶ "Confirm" (key + words match)
                                                                      SWAP (one store.Update, §22.5.5):
                                                                      new key, new pair secret, resets;
                                                                      RemovePeer(old), AddPeer(new);
                                                                      retired blob at the old pair_id
both: publish/fetch at the new pair_id, connect (connectivity check)
first report: adopt hold setting and freeze wish (§22.5.6)
remote-sets → adopt → fetch → check → resume backups and mirroring
                                                                      Bob's own sets: the mirror re-uploads
                                                                      everything to Alice's new box
```

#### 22.5.2 Bob: starting (the replace invite)

`POST /v1/partners/{ref}/replace` (the reserved route; body
`{"without_proof": false}`; CLI `bwf replace FRIEND`, reserved `bwf
partner REF replace`; web "Replace Alice's box"). This is §12.2 with:

- `kind: "replace"`, `ReplacesPairingID = P.ID`, offered quota =
  `P.QuotaOfferedBytes` (unchanged), the effective rendezvous;
- msgA gains `replace_proof_required` (§22.7.1): `true` when
  `P.partner_identity` is set;
- **preconditions** (`409` with the reason otherwise): P is `active`,
  or `unpaired` with `by: "partner"` and `approved_at`, `deleted_at`
  zero (§22.3.4); no other replace invite is pending for P and no
  candidate waits ("confirm or decline the waiting replacement first");
  the 10-invite cap (§12.2);
- **without a registered identity** (`P.partner_identity` null): the
  request must say `without_proof: true` (`409` otherwise: "Alice's old
  box never registered a recovery identity with this box (it had no
  recovery sheet, ran an older bwf, or was lost before it could), so bwf
  cannot check that the new box holds Alice's sheet. Continue only if
  Alice is on the phone with you, and compare the six words before you
  confirm."). With an identity, `without_proof: true` is refused (`400`):
  a registered identity can never be skipped. The flag is stored on the
  pending invite (`without_proof`) and shown on every later step;
- the old box keeps working (no revocation yet; §22.5.9 is the explicit
  early cut-off). If P is connected right now the page and the CLI say
  so: "Alice's box is connected right now. Replace it only if Alice asked
  you to."
- answer: `InviteInfo` with `kind: "replace"` and the invite string
  (only in this answer, §11.3). Event `replace`.

Cancelling it is the ordinary `DELETE /v1/invites/{id}` (§12.2): if a
reply was already there it is processed (§22.5.4) and the answer is
`409` "this invite has already been used: Alice's new box is waiting for
your confirmation".

#### 22.5.3 Alice's new box: accepting

`POST /v1/accept` (§12.3), with these additions when slot a's `kind` is
`replace` (all checked **before** slot b is written, so a refused accept
leaves the invite unused):

1. **Household key.** With a key, the new box derives the identity for
   the inviter's key and puts `replace_proof` into msgB. Without a key:
   - slot a has `replace_proof_required: true` → `409` "This is a
     replace invite from Bob. Bob's box needs your recovery sheet: import
     it first (bwf recovery import, or Recover in the web UI), then
     accept this invite again; it stays valid until TIME.";
   - otherwise the request must carry `without_proof: true` (`409`
     without it: "Bob's box cannot check your recovery sheet; continue
     only while you are on the phone with Bob.").
2. The pairing is stored with `kind: "replace"` as §12.4 already says
   (the restore-first commands of plan §11 step 5 stay).
3. The answer's `Partner` has `connection: "connecting"` and
   `replace.waiting_confirmation: true`; the unconfirmed message
   (§12.3) for a replace pairing reads: "Waiting for Bob to confirm the
   replacement on his box. Read him these six words: PHRASE." The 48 h
   unconfirmed rule removes the pairing if Bob never confirms.

Nothing else differs. The new box offers Bob the quota in the request
(Bob's old data on Alice's lost box is gone; §22.5.8).

#### 22.5.4 Bob: the reply arrives (candidate)

`completeInvite` for a replace invite (§12.2 step 3, extended); every
failure fails the invite with the message, leaves P exactly as it was,
and DELETEs the mailbox:

- `kind` must be `replace`; the key must not be our own, P's current
  key, or any other partner's key;
- versions as §12.2;
- **proof:** if P has `partner_identity`, msgB must carry
  `replace_proof` and it must verify (§22.4.3), else "the new box could
  not prove that it holds Alice's recovery sheet; nothing was changed"
  (event `replace`, Warn). If P has none, the invite must have been made
  `without_proof` (it was, §22.5.2); a proof that is sent anyway is
  ignored (there is nothing to check it against);
- then, in one `store.Update` (under `inviteMu` as §12.2): remove the
  pending invite, and store `P.replace_candidate = {public_key,
  display_name, software, pair_secret, proto_version,
  quota_received_bytes, rendezvous (the invite's), received_at, proof:
  "verified"|"none"}`. Outcome `confirm_needed` (a new `InviteInfo.State`,
  kept 24 h in memory like the others). DELETE the mailbox.
- The candidate starts the alert `replace_waiting` ("Alice's new box
  (\"bwf on new-box\") is waiting for you to confirm the replacement.
  Compare the six words with Alice: PHRASE. Confirm or decline before
  TIME."); event `replace`.

The candidate is persisted (its pair secret is a `state.PairSecret`,
§0.3), so a restart loses nothing; it is dropped 24 h after
`received_at` (event, the alert clears).

#### 22.5.5 Bob: confirm, decline

**Confirm:** `POST /v1/partners/{ref}/replace/confirm` with
`{"public_key": "<base64 of the candidate's key as shown>",
"words_match": true}` (both required, `400` otherwise). `409` when there
is no candidate, it has expired, or `public_key` differs from the
stored candidate (a newer reply cannot be confirmed by an older page).
The web form needs the admin password and a ticked "Alice read me these
six words and they match"; `bwf replace FRIEND --confirm` prints the
candidate and the phrase and asks "Do these six words match what Alice
reads to you? [y/N]" (answer from stdin; there is no `--yes`).

*(Review round, §22.18.)* The candidate is checked again **inside**
the swap's write, so that nothing that happened since it arrived is
skipped: §22.3.4's Replace row (`409` after a "delete now" or the
deletion) and the proof rule (`409` "Alice's box registered its recovery
identity after this replacement arrived, and the new box did not prove
that it holds Alice's recovery sheet: decline it, and make a new replace
invite" when the pairing has a `partner_identity` now and the
candidate's `proof` is `none`; a registered identity can never be
skipped, §22.5.2). The reply's own write (§22.5.4) refuses a proof-less
reply the same way when an identity was registered after the invite was
made.

The swap, in **one** `store.Update` (this replaces §12.4's timing: the
§12.4 changes happen at confirmation, not when slot b arrives):

- §12.4's list: `PartnerPublicKey`, `PairSecret` from the candidate;
  `Slot = "a"`; `Rendezvous` = the candidate's; display name, software,
  `ProtoVersion`, `QuotaReceivedBytes` from it; `PartnerBlobCounter =
  OurBlobCounter = 0`; `FirstConnectedAt` zero. Kept: `ID`, `Kind`,
  `QuotaOfferedBytes`, `ForwarderPort`, `Alias`, `CreatedAt`, the area
  and its files.
- **Kept on purpose:** `hold` (both records, both freeze flags,
  `approved_through`): Alice's wishes stay in force for her data here
  (§22.5.6 makes her new box adopt them); `partner_identity` (the same
  household and Bob's unchanged key give the same identity, §22.4.1);
  the scrub records and `initialized_seen` `their_data/*` (Alice's data
  on Bob's box is unchanged).
- **Reset, because Bob's data on Alice's lost box is gone:**
  `initialized_seen` entries `my_data/<set id>` are removed (the mirror
  starts those copies again, an alert would be noise); `my_data/default`
  is **kept**, so `not_initialized_my_data` fires for a bring-your-own
  repository (plan §11 "must raise an alert telling Bob to initialise
  and re-upload"); every set's `run.mirrors[]` entry for P is reset to a
  new copy (no last mirrored snapshot, not complete,
  `last_propagated_at` zero, no damage known); the active `my_data`
  alerts, the per-set `snapshot_old` alerts for P and `unreachable`
  clear ("Resolved: Alice's box was replaced; checking again.");
  `health.last_seen_at` = now. `set_purges` for P stay: their next round
  finds the set missing on the new box and completes (§21.6.2).
  *(§23: also reset are `partner_removal` and `partner_max_sets`, what
  the lost box said about removals of Bob's data there and its set
  limit. The new box numbers its removals from 1 and reports its own
  limit; keeping the old box's last removal id would make every notice
  of the new box look already learned, so Bob would never be told. The
  in-memory rate bound of removal notices for P starts again. Bob's own
  `removals` records about Alice's data here are kept: they are about
  the same data, and the new box learns them from Bob's report.)*
- `blocked_at` cleared, `replace_candidate = null`,
  `partner_replaced_at = now` (drives the `copies_lost` warning,
  §22.9).
- **An unpaired P is resumed** in the same write (§22.3.7's "Resuming":
  `status = "active"`, `unpair = null`, the storage policy back to
  normal, `dropped_sets` restored, the `unpaired` and `grace_ending_*`
  alerts clear). The old box learns nothing new from this (it is cut
  off); the retired blob below tells it it was replaced.

Then: the in-memory report cache of P is dropped; the **retired
blob** `{"retired": "replaced", "candidates": []}` for the **old**
`pair_id` in Bob's old slot, sealed with the old keys (counter
`NextCounter` of the old `OurBlobCounter`), was sealed before the write
and stored in the `retired_blobs` outbox in it (as §22.3.6 step 2), and
is published from there; `RemovePeer(old key)` unless
already blocked; `AddPeer(new key, new psk)`; restart P's manager (the
connectivity check starts); the alert `replace_waiting` clears; event
`replace` ("Alice's box was replaced by \"bwf on new-box\". Her old box
can no longer connect."). Plan §15.8: the old key can no longer complete
a handshake from this moment.

**Decline:** `POST /v1/partners/{ref}/replace/decline` (`{}`): the
candidate is dropped, the old key stays as it was (blocked or not),
the alert clears, event. Alice's new box removes its pairing after 48 h
(§12.3) or when she removes it. Bob may make another replace invite.

#### 22.5.6 Alice's new box after the swap

- **Connecting:** Bob publishes at the new `pair_id` after the swap; the
  new box's 48 h unconfirmed rule ends with the first blob (§12.3), the
  connectivity check connects, the identity push finds the same identity
  registered (no `409`).
- **Adopting the old wishes (hold and freeze).** Under §21.3.4 the new
  box would push its defaults (30 days, no freeze), which would start a
  pending shortening of an `until_approved` or longer setting and clear a
  freeze the old box had set. So, for a pairing with `kind: "replace"`
  and `hold_adopted_at` zero, **no hold push is sent** until the first
  report with `hold` arrived; then, in one write: `mine.value =
  target(report.hold.owner)`, `since` = now, no pending (so the next push
  is a no-op there, §21.2 C1), `freeze_there_at` = now (this box's
  clock, G5; the report's own time is only shown) when
  `report.hold.frozen_by_owner_at` is set, and `hold_adopted_at = now`; event `hold` ("Kept the delete protection your old box asked
  Bob for: 60 days; frozen since DATE."). From then on, the ordinary
  rules: the new box owns the owner flag and can unfreeze it, which
  closes the slice 3 gap "an owner's freeze outlives its box" for a
  replaced box.
- **Sets:** `GET /v1/recovery/remote-sets` (§19.12) lists the set ids
  that friends report and this box has no definition for. **Adopt**
  (`POST /v1/recovery/adopt`) gains `partners` (refs; default: **every
  active friend whose last report lists the set**), so a set mirrored to
  Bob and Carol comes back with both as destinations; the source of the
  label and paths is still `partner`. Adopt sets `sets[].adopted_at`,
  keeps the set paused, and sets `fetch_needed` when the box has no
  local repository for the set (`<data>/sets/<id>/repo/config` absent).
- **Fetch** (§22.8) brings the copy home into the local repository, so
  that the local repository **is** the friends' copy (same config, same
  keys); `restic check` runs on it; then `fetch_needed` clears and the
  set can be resumed. While `fetch_needed` is set: no backup, retention,
  check, mirror round or propagation runs for the set; resume (`paused:
  false`) answers `409` ("bring the copy home first: bwf set fetch SET
  --from Bob"); the set shows the warning `fetch_needed`. This closes the
  S2 known gap "an adopted set resumed without its local repository
  gets a new local repository whose config differs".
- **Restore** needs neither: `bwf restore SET --from Bob` works as soon
  as the set is adopted (§19.12), so files can be restored before the
  fetch finishes.
- **Bring-your-own:** the `kind: "replace"` pairing shows the restore
  command first (plan §11 step 5, already built in the web UI and CLI).

#### 22.5.7 Alice's old box, if it comes back

- Bob's box no longer has its key as a peer: its handshakes get no
  answer, and the control and storage ports cannot be reached (WireGuard
  drops the packets before any bwf code runs).
- It reads Bob's old slot at the rendezvous and finds the retired blob
  `"replaced"`: its pairing becomes `unpaired` with `by: "partner"`,
  `reason: "replaced"` and `partner_deleted_at` = now (its data there is
  no longer its own), §22.3.3. Its sets drop Bob, Bob's data on it is
  deleted after its grace period, and it shows the warning
  `replaced_elsewhere`: "Bob replaced this box with another one on DATE;
  Bob's box no longer accepts this one." If the retired blob has expired
  at the rendezvous (more than 30 days), the old box only sees an
  unreachable partner.
- It cannot register a new identity (it is not a peer) and cannot undo
  anything.

#### 22.5.8 Bob's own data that was on Alice's lost box

It is lost with the box (plan §11). Bob's box notices first through the
`unreachable` alert (3 days). After the swap:

- Bob's sets keep P in their destinations (P's id did not change), so
  **the mirror re-uploads every set** to Alice's new box with its next
  rounds, from the first stage (the new area is empty; §19.10). Nothing
  needs a click. The friend page shows the warning `copies_lost` ("Your
  copies on Alice's old box were lost with it. bwf is copying your
  backup sets to her new box again: 2 of 3 done.") until every set going
  to P had one complete round after `partner_replaced_at`.
- Bob's bring-your-own default repository: `not_initialized_my_data`
  fires (kept `initialized_seen`, above) and the page shows the init
  command again.
- `snapshot_old` for P counts from the new `first_connected_at` until
  the first copy is complete (§18.5's rule with the reset field).

#### 22.5.9 Block (explicit early cut-off)

For a stolen box, waiting for Alice's new box is too slow. `POST
/v1/partners/{ref}/block` (`{}`; admin and password in the web UI; CLI
`bwf block FRIEND`) on an `active` pairing:

- sets `blocked_at`; `RemovePeer(key)` at once; the manager stops
  publishing and fetching after publishing **one** blob with no
  candidates (so a thief holding the old pair secret no longer learns
  Bob's addresses from the rendezvous); storage and control cannot be
  reached;
- Alice's area and everything in it are kept; the hold loop runs as
  usual; Bob's mirror rounds to P stop (P counts as not connected, its
  sets keep P as a destination, nothing is lost); `unreachable`, the
  `my_data` alerts and `snapshot_old` for P are not evaluated while
  blocked (they clear at the block), the hold burst alerts are (the
  warning `blocked` says "You blocked Alice's box on DATE. Her data here
  is kept. Replace her box, or unblock it.");
- `POST /v1/partners/{ref}/unblock` (`{}`) re-adds the peer and restarts
  the manager; a confirmed replacement clears the block (§22.5.5);
  unpair of a blocked pairing works (§22.3.8). Event `replace` for each.

Blocking is never automatic: making a replace invite does not block
(a mistaken or tricked invite must not cut off a working box).

### 22.6 Threat analysis

Assets: the owner's off-site copies on the friend's box (ciphertext),
the control over them (delete into the hold, freeze, put back, unpair),
the household key, and availability of the pairing.

**An attacker with the replace invite string only** (it read the chat).
It can read slot a (and learns the friend's key and display name) and
post a slot b before Alice. Without the household key it cannot make a
proof, so Bob's box refuses at once ("could not prove"), nothing changes
on Bob's box, and the invite is used up; Alice's own accept then fails
with "already used by another box", which tells both that the chat was
read: Bob makes a new invite and sends it another way. A man in the
middle on both slots fails the same way (the proof binds both key
shares). Cost to the owner: a new invite. **Without a registered
identity** (§22.5.2 `without_proof`), the only barriers are Bob's
explicit confirmation and the six words: the same as pairing (§2.2: an
attacker who wins the race shows Bob a different phrase; matching
Alice's phrase is a deliberate 2^48 search), plus the fact that Bob has
to tick that the words match while on the phone with Alice.

**An attacker with the sheet only** (it found the printed sheet). It
can read any copy of the household's data it gets hold of (that is what
the sheet is, §19.2.1), but it gets no copy from Bob: a proof needs a
mailbox that only Bob's replace invite creates, and the swap needs Bob's
confirmation. To get those it must convince Bob, on the phone, that it
is Alice and that her box is gone, and read him matching words: the
social engineering of the plan's original model ("Bob recognising
Alice"). The sheet alone does nothing on the wire.

**An attacker with both** (the sheet and the chat): passes the proof;
stopped only by Bob comparing the six words with the real Alice before
confirming. This is why the confirmation is a separate step after the
exchange and is bound to the key shown (§22.5.5).

**A stolen old box.** It holds the WireGuard key, the pair secrets and
the household key (`state.json`). Until Bob blocks it or confirms a
replacement, it **is** Alice to Bob's box: it can read her copies,
delete into the hold (held for the effective period; a burst raises the
alert on Bob's box; Bob can freeze), unfreeze her owner freeze, unpair
(her data is then kept read-only for max(grace, hold), on Bob's clock,
§22.3.5, and Alice can still replace the box from that state, §22.3.4;
a mass delete before the unpair keeps its burst alert on Bob's box,
§22.3.1 step 5). It cannot approve a purge (the storer approves, §21.5.2),
cannot shorten the hold faster than §21.2 allows, and cannot change the
registered identity (write-once). After the block or the swap it cannot
complete a handshake (plan §15.8) and it learns that from the retired
blob. It keeps the household key: **any copy it obtains later stays
readable**, and it could try to talk Bob into another replacement (it
can make proofs). There is no household key rotation in v1 (a new key
would orphan every repository): known gap, §22.17. Bob's page shows
"Alice's box was replaced on DATE" for 30 days after a swap, so a second
replacement request soon after is visibly unusual.

**A malicious friend (Bob).** Bob could always delete or withhold
Alice's data and refuse to confirm; M7 adds nothing there. He cannot
replace Alice at another friend (Carol holds another identity; a proof
is bound to Bob's key and Bob's mailbox), cannot learn the household key
from the identity or from a proof, and cannot link Alice's identity at
his box with the one at Carol's (per-friend derivation). Swapping keys
in his own `state.json` gives some box of his access to data he already
stores. A `POST /v1/unpair` from Bob makes Alice's sets drop him: Alice
is told (alert `unpaired`, set warning `no_offsite`), and her data on
his box is his to keep or delete as before. *(§23.13:)* Bob was always
able to delete or withhold Alice's data; nothing changes except that bwf
now tells Alice when Bob does it through bwf.

**A compromised or careless storer (Bob's box, or someone with Bob's
web password).** With the admin password and the friend's name it can
now remove Alice's data at once, also over Alice's freeze: before, that
needed shell access to Bob's box. Mitigations: the web UI listens on the
home network by default (Let's Encrypt exposure is shelved), and every
removal needs the password again, the typed name, the override box when
frozen and the burst confirmation while the burst alert is on. Alice's
box is told at once over the tunnel, or from the next status report,
and raises a notice by webhook or e-mail, so Alice knows that this
off-site copy is gone and can make another (her local repository and
her other friends' copies are untouched). A storer that also suppresses
the notice (a modified bwf) could always delete without telling. The
removal record is a courtesy of honest software, not a proof.

**Social engineering.** Someone who convinces Bob that he is Alice and
asks Bob to "delete my data, my box is broken" can now get Alice's data
removed over her freeze. Bob's page names the freeze ("Alice froze her
data on this box on DATE. People do this when they think their own box
was attacked") and warns that Alice may lose her copy. Alice is told at
once. The owner accepted this trade-off: no data stranded on a friend's
box outweighs a freeze that binds the friend (DECISIONS 2026-12-06).

**A compromised owner box (ransomware on Alice's box).** It can unpair;
Bob's box then keeps her data for max(grace, effective hold) on Bob's
clock, or until Bob deletes it in `until_approved`, and never while
either side froze it; Bob's box raises `unpaired` (by e-mail or webhook
when configured) and keeps a hold burst alert on, so Bob can call Alice
and freeze; Alice can still replace the box at Bob's during the grace
period (§22.3.4). It can replace nothing (only a friend's invite starts
a replace). It cannot change a
registered identity. If no identity was registered yet (a pairing older
than M7 with one box not yet updated), it could register one derived
from a different key and so make the real sheet's proof fail later;
remedy: unpair and pair again (§22.17 item 2). *(§23.13:)* It cannot
approve or purge: every removal of §23.2 is a local action on the
storer. `POST /v1/removal` only carries a claim about the caller's own
storage of the answering box's data, so a compromised box can send
false notices about the friend's data on its own disk: a false alarm,
nothing more (§23.2.5 Trust). `max_repositories` lets a caller raise its
own area's set limit up to the storer's setting, never beyond it.

**First hold value at once (§23.4).** A source box whose first push is
`days 7` gets 7 applied on the storer at once, instead of after 30 days,
but only down to the storer's own setting (the effective hold is the
longer of the two). The window exists only before the first push: a new
pairing, or a pairing whose partner never pushed (older than S3) and
updates while compromised. After that, every later change follows C1 to
C3. `known` is never reset (§23.4), so neither a replacement nor a
stolen old box gets a second first value.

**A malicious rendezvous.** It sees a replace mailbox like any other
and can withhold or delay it. It cannot forge or alter a proof (sealed
in the pairing message, signed), a retired blob (sealed with the pair's
endpoint keys) or an unpair (control API, inside WireGuard). Replaying
an older blob after a retired one is refused by the counter rule
(§5.3). Withholding the retired blob delays only the partner's
knowledge; the record is removed after its linger time anyway.

**A network observer:** nothing new; every new message travels inside
the sealed pairing message or WireGuard.

### 22.7 Wire changes

Every change is additive. The pairing protocol stays version 1, the
control API version 1, the rendezvous API version 1.

#### 22.7.1 Pairing message (§4.2 table gains two optional fields)

| Field | JSON type | Rules |
|---|---|---|
| `replace_proof_required` | boolean | slot a of a `replace` message only; absent = false. True when the inviter holds a recovery identity for the pairing (§22.5.2) |
| `replace_proof` | string | slot b of a `replace` message only; standard base64 of exactly 64 bytes (an Ed25519 signature, §22.4.3); absent = no proof |

A `pair` message carrying either field, a `replace_proof` that is not 64
bytes, or `replace_proof_required` in slot b, is `ErrInvalidMessage`
("invalid replace_proof", never the value). Readers older than M7 ignore
both (unknown fields, §4.1); they could not complete a replace anyway
(§12.2 refused it before M7). The sealed size stays far below 4096
bytes. Go: `pairing.Message` gains `ReplaceProofRequired bool` and
`ReplaceProof []byte` (validated with the slot by `SealMessage` and
`OpenMessage`); `pairing.ReplaceProofSize = 64`;
`pairing.ReplaceTranscript(...)` (§22.4.3).

#### 22.7.2 Endpoint blob (§5.1 table gains one optional field)

| Field | Type | Rules |
|---|---|---|
| `retired` | string | absent, `"unpaired"` or `"replaced"`. When present, `candidates` must be `[]` |

- Writers: the removal of a pairing (§22.3.6, `"unpaired"`) and the
  friend's swap (§22.5.5, `"replaced"`, at the **old** `pair_id`),
  both through the persisted `retired_blobs` outbox. It
  is sealed, countered and published like any blob (§5.2, §5.3), so only
  the partner can write it and an older blob cannot be replayed over it.
- Readers (M7): after the counter rule accepts it, a retired blob is
  never installed; on an `active` pairing it is an unpair from the
  partner (§22.3.3, with `reason` from the field) and sets
  `partner_deleted_at`; on an `unpaired` pairing it sets
  `partner_deleted_at`. An unknown value is `ErrInvalidMessage`
  ("invalid retired").
- Older readers ignore the field and see an empty candidate list ("I am
  alive but know no address", §5.1): the partner shows as not connected.
- Go: `pairing.EndpointBlob.Retired string` with the constants
  `RetiredUnpaired`, `RetiredReplaced`.

#### 22.7.3 Rendezvous (no change)

The rendezvous server and API v1 are not changed (the public server is
not touched in M7). What M7 does there:

- unpair: the endpoint blobs keep being published during the grace
  period (restores need the tunnel to survive address changes); the
  last blob at removal is the retired one; after removal nothing is
  published or fetched for that `pair_id`, and the server forgets it
  after `EndpointTTL` (30 days). No endpoint DELETE is added (§6.3's
  "may add one later" is not taken up);
- replace: the invite uses a mailbox like any pairing (§6.2); after the
  swap the friend publishes at the new `pair_id` and writes the retired
  blob at the old one;
- block: one blob with no candidates, then nothing until unblocked.

#### 22.7.4 Control API (version 1)

**Capability.** An M7 box adds `"lifecycle": 1` at the top level of its
`GET /v1/status` answer and serves the three endpoints below. A partner
whose report has no `lifecycle` is older: it is never sent them, and
`POST /v1/unpair` on such a box answers `501` (as since M2) and the other
two `404 unknown_api`.

**`GET /v1/status` additions** (about the caller's area on the
answering box, the storer):

```json
"lifecycle": 1,
"unpair": {
  "at": "2027-01-01T10:00:00Z",
  "by": "owner",
  "reason": "unpaired",
  "delete_at": "2027-01-31T10:00:00Z",
  "deleted": false,
  "frozen": false,
  "waiting_approval": false
},
"recovery_identity": {"public_key": "<base64, 32 bytes>", "registered_at": "2026-12-20T10:00:00Z"}
```

- `unpair`: absent or `null` while the pairing is active. `at` is when
  the answering box recorded it (its clock), `by` is `"owner"` (the
  caller ended it) or `"storer"` (the answering box did), `delete_at` is
  §22.3.5's `delete_at(t)` (`null` while frozen, `until_approved`, or
  deleted), `deleted` true after the deletion, `frozen` either freeze
  flag, `waiting_approval` the `until_approved` case.
- Each `repositories[]` entry's `grace_until` (plan §8.2, reserved
  since M5) is `delete_at`; it stays `null` while active.
- `recovery_identity`: what the caller registered here, or `null`.
- After the deletion the answer is `200` with `repositories: []`, a
  zero `total`, and `unpair.deleted: true` (§22.3.5).
- The owner's box uses these for display and for `grace_ending_my_data`
  only; they enter no deletion rule on the owner's box (G5).

**`POST /v1/unpair`** (the reserved endpoint, plan §8.2). Body `{}`
(a JSON object; unknown fields ignored; at most 4 KiB). `200`:
`{"unpair": <the object above>}` after the change. Idempotent. Effect:
§22.3.3.

**`POST /v1/unpair/cancel`.** Body `{}`. `200 {"resumed": true}` when
the answering box is active (already, or now, §22.3.7); `409
cannot_resume` with a message otherwise.

**`POST /v1/recovery-identity`.** Body `{"public_key": "<standard
base64 of 32 bytes>"}`. `200 {"public_key", "registered_at"}` (stored or
already the same); `400 bad_request` (not 32 bytes, all zero); `409
identity_conflict` (another key is stored); `409 unpaired`.

Common errors: `403 unknown_peer`, `405`, `413`, `503 unavailable`
(state could not be written). Client timeouts 30 s.

```go
package control

const Lifecycle = 1

type UnpairReport struct {
    At              time.Time  `json:"at"`
    By              string     `json:"by"`     // "owner" | "storer"
    Reason          string     `json:"reason"` // "unpaired" | "replaced"
    DeleteAt        *time.Time `json:"delete_at"`
    Deleted         bool       `json:"deleted"`
    Frozen          bool       `json:"frozen"`
    WaitingApproval bool       `json:"waiting_approval"`
}
type IdentityReport struct {
    PublicKey    []byte    `json:"public_key"` // 32 bytes, base64 in JSON
    RegisteredAt time.Time `json:"registered_at"`
}
// StatusResponse gains:
//   Lifecycle        int             `json:"lifecycle,omitempty"`         (0: an older box)
//   Unpair           *UnpairReport   `json:"unpair,omitempty"`
//   RecoveryIdentity *IdentityReport `json:"recovery_identity,omitempty"`
// ServerConfig gains (nil: the older answers above):
//   Unpair           func(pairingID string) (UnpairReport, error)
//   CancelUnpair     func(pairingID string) (resumed bool, err error)   // ErrCannotResume → 409 cannot_resume
//   RegisterIdentity func(pairingID string, pub []byte) (IdentityReport, error) // ErrIdentityConflict, ErrUnpaired → 409
var ErrCannotResume, ErrIdentityConflict, ErrUnpaired error
func (c *Client) Unpair(ctx context.Context, partner netip.Addr, version int) (UnpairReport, error)
func (c *Client) CancelUnpair(ctx context.Context, partner netip.Addr, version int) (bool, error)
func (c *Client) RegisterIdentity(ctx context.Context, partner netip.Addr, version int, pub []byte) (IdentityReport, error)
```

The client refuses (`ResponseError`) an `unpair` with an unknown `by` or
`reason`, and a `recovery_identity` whose key is not 32 bytes.

**Trust.** As for every control call, the caller is identified by its
tunnel address. It can end the pairing (as it always could by going
away), ask to resume a pairing **it** ended, and register its own
identity once. It cannot delete, approve, shorten, or change a
registered identity.

### 22.8 Fetch: bringing a set's copy home

An adopted set's copies on its friends are copies of **one** lost
repository taken at different times (same `config`, content-addressed
objects). The new box brings one home as its local repository (first
fetch), then **merges** the objects every other friend holds and the
local repository lacks. Without the merge, the first local prune after
resuming would satisfy §21.8.1 P5 and the next round would propagate
`remote ∖ local` to a friend whose copy is newer than the one fetched,
deleting (into its hold) the newest snapshots.

#### 22.8.1 First fetch

`POST /v1/sets/{ref}/fetch` with `{"from": "<partner ref>"}` starts a
`FetchJob` (async; one per set and one per friend at a time). `409`
unless the set has `fetch_needed` ("this set already has a local
repository; bwf never overwrites one"), the friend is connected and its
last report lists the set, and restic is available (for the check).
Works with an `unpaired` friend during the grace period (reads only).
The UI and the CLI suggest as `from` the friend whose report shows the
newest `last_snapshot_at` for the set.

`mirror.Fetch(ctx, FetchConfig) (FetchResult, error)` (new; the same
REST client, timeouts and listing bounds as a round, §19.10.1):

1. Work directory `<data>/sets/<id>/repo.fetch-<pairing id>/` (0700),
   one per friend, kept across restarts and job failures, so a later job
   from the same friend resumes; `<data>/sets/<id>/repo` must hold no
   file (an empty directory is removed first). *(Review round, §22.18:
   per friend, so that what one friend served never counts as present
   for a fetch from another; removed when `restic check` fails (step 4:
   a hash-named object that is not restic's passes the hash check, so
   what is there cannot be trusted for a resume) or when the friend's
   config differs from the one in the work directory; the other
   friends' work directories are removed when a fetch is done. A
   `repo` that already holds a `config` while `fetch_needed` is set (a
   crash between the rename and the write of step 4) is checked with
   `restic check` and, if it passes, the fetch is recorded as done;
   otherwise the job fails and nothing is overwritten.)*
2. `GET config` (written as is; restic checks it in step 4). Then, in
   the order `keys`, `data`, `index`, `snapshots`: list the remote type
   (names `^[0-9a-f]{64}$` only), and for each name that is not already
   in the work directory with a matching hash: `GET` into `<name>.tmp`,
   compare the SHA-256 with the name and the size with the listing,
   `rename` into `<type>/[<2 hex>/]<name>` (restic's layout, data
   fanned out). A mismatch (or a listed object that answers `404`) is
   counted `damaged` and not kept; the job then ends before the next
   type (review round: no index or snapshot is fetched after a damaged
   pack). A transport error or a deadline ends the job (`failed`,
   resumable).
3. The job fails ("the copy on Bob has N damaged objects; bring it home
   from another friend, or ask Bob's box to scrub it") when any object
   was damaged.
4. `restic check` (no `--read-data`) with the set's derived password on
   the work directory (stdin, §19.9); on success `rename(repo.fetch,
   repo)`, then `store.Update`: `fetch_needed = false`, `fetched_at`,
   `fetched_from`, `merge_pending` = every other pairing the set goes
   to; event `fetch` ("Backup set Photos was brought home from Bob's box
   (412 GB, 98 211 objects). Resume it to continue its backups."). The
   set stays paused; resuming it is the user's step.

#### 22.8.2 Merge from the other friends

For each pairing in `merge_pending`, as soon as it is connected and its
report lists the set (automatic, no click; `POST /v1/sets/{ref}/fetch`
with that friend as `from` starts it at once), a merge job:

- takes the set's **exclusive** lock (as retention does, §19.10), so no
  backup, prune or mirror round runs meanwhile;
- `GET config` and compares it byte for byte with the local one; a
  different config (a copy that was re-initialised) is not merged: the
  pairing leaves `merge_pending` with the set warning
  `merge_config_differs` (and §21.8.1 P3 already keeps propagation to it
  off);
- for `keys`, `data`, `index`, `snapshots` in that order: downloads the
  names the friend lists and the local repository lacks, with the
  hash and size checks of §22.8.1 step 2 (and its stop before the next
  type after a damaged object). *(Review round, §22.18: never straight
  into the local repository. A hash check proves only that an object is
  the one its name says: an index naming a pack the friend lost, or a
  hash-named junk index, would break the local repository, the next
  backup would refer to data that is not there, and the next rounds
  would copy the damage to every friend.)* The merge works on a
  **staging clone**, `<data>/sets/<id>/repo.merge/` (removed before and
  after; same file system): the local repository's `config` and objects
  as hard links, `locks/` empty. The friend's objects are fetched into
  the clone; then `restic check` (no `--read-data`, the set's password)
  runs on the clone; only if it passes are the new objects renamed into
  the local repository, keys and data before index before snapshots,
  so the repository is valid after every rename (also after a crash).
  A failed check is `merge_failed` ("… did not pass restic check
  together with the local repository (a pack it names is missing, or an
  object is not restic's), so nothing of it was added …"): the local
  repository is unchanged (nothing of the friend's copy, data objects
  included, leaves the clone) and the friend stays in `merge_pending`;
- damaged objects: the job fails and the pairing stays in
  `merge_pending` (the set warning `merge_failed` names it);
  *(as built: the `merge_config_differs` and `merge_failed` warnings are
  kept in memory by the daemon, not in state: after a restart
  `merge_failed` comes back with the next automatic try, and
  `merge_config_differs` is gone, the friend having left
  `merge_pending`; the event of the first time stays in the log)*
- on success the pairing leaves `merge_pending` (event `fetch`: "Merged
  3 newer snapshots from Carol's copy of Photos.").

**Precondition P7** (added to §21.8.1 for adopted sets): no delete is
sent to a friend that is still in the set's `merge_pending`. A friend
removed from the set's destinations leaves `merge_pending`; an unpaired
friend is merged like the others during its grace period.

#### 22.8.3 Common rules

Nothing is written on the friend (no lock, no request other than `GET`).
Bytes count against nothing on the friend. A full local disk ends the job
with the system's error text. `FetchJob{id, set_id, from, kind
("fetch"|"merge"), state ("running"|"done"|"failed"), started_at,
ended_at, files, bytes, damaged, error}`; the last 20 in memory, like
restore jobs; `GET /v1/fetches/{id}`, `POST /v1/fetches/{id}/cancel`.

After the fetch the local repository equals the friend's copy, so the
next mirror round to that friend has nothing to upload; to the set's
other friends it uploads what they lack. Propagation waits for the
first local prune after the fetch (§21.8.1 P5, `last_propagated_at` is
zero on the new box) and for the merges (P7).

### 22.9 Alerts, warnings, events

*(§23.6, §23.12: `grace_ending_*` start `alerts.grace_ending_lead_days` (default 7) before the deletion, not a fixed 7 days; the notice `removed_my_data` and the warnings `removed_by_partner`, `removal_not_told`, `removal_unsupported`, `sets_over_limit` and `sets_limit_older_partner` are added)*

**Alert conditions** (edges persisted and delivered as §18.5):

| `condition` | Box | repository | On when | Unknown when |
|---|---|---|---|---|
| `unpaired` | both | "" | the pairing is `unpaired` (started in the unpair's write, cleared at undo or removal) | never |
| `grace_ending_their_data` | storer | "" | `delete_at(t)` is set, the area is not deleted, and `delete_at(t) − t ≤ 7 days` | the area is not served yet (walk at start) |
| `grace_ending_my_data` | owner | "" | the report's `unpair.delete_at` is set, not `deleted`, and within 7 days of this box's clock | no report in this run |
| `replace_waiting` | friend | "" | a candidate waits for confirmation | never |
| `recovery_identity_conflict` | owner | "" | the friend answered `409 identity_conflict` | before the first push of a run (keeps the stored state) |

Messages: "Bob ended the pairing on DATE. Bob's data on this box will be
deleted on DATE2; your data on Bob's box is kept until DATE3, as Bob's
box reports." / "Bob's data on this box will be deleted on DATE (in 7
days)." / "Your data on Bob's box will be deleted on DATE (in 7 days):
restore what you need before then." / the `replace_waiting` text of
§22.5.4 / §22.4.2's conflict text. Threshold-less: these alerts cannot
be turned off by a setting (they are rare and each needs a decision).

**Warnings** (`Partner.Warnings`, repository "" unless noted):

| `code` | side | Shown when |
|---|---|---|
| `grace_period` (reserved since M5) | their_data / my_data | unpaired: "Bob's data here is read-only and will be deleted on DATE." / "Your data on Bob's box is read-only and kept until DATE." |
| `unpair_frozen` | their_data | unpaired and frozen: "Not deleted while frozen (by Bob on DATE)." |
| `unpair_waiting_approval` | their_data | unpaired and `until_approved` |
| `unpair_notify_pending` | my_data | `by: me`, not notified yet |
| `unpair_unsupported` | my_data | §22.3.2 |
| `unpair_undo_pending` | my_data | `cancel_requested_at` set; or `cancel_error` |
| `replace_in_progress` | their_data | a replace invite is pending for the pairing |
| `blocked` | their_data | §22.5.9 |
| `replaced_recently` | their_data | within 30 days after `partner_replaced_at` |
| `copies_lost` | my_data | §22.5.8 |
| `replaced_elsewhere` | my_data | §22.5.7 |
| `recovery_identity_unsupported`, `recovery_identity_conflict` | my_data | §22.4.2 |

Set warnings: `no_offsite` (§22.3.1), `fetch_needed` (§22.5.6),
`merge_pending` ("Photos still has to merge the copy on Carol's box
before it deletes anything there"), `merge_config_differs` and
`merge_failed` (§22.8.2).
Box warning: none new.

**Events**, new kinds: `unpair` (unpaired by whom, notified, undo asked,
resumed, refused, deleted, removed), `replace` (invite made, refused
proof, candidate stored, confirmed, declined, expired, blocked,
unblocked, identity registered or in conflict), `fetch` (started, done,
failed). They hold what Info logs hold (§0.5): names, local pairing ids and
public keys; never a pair secret, an invite string, a proof, an identity
key or a sheet word.

### 22.10 State, storage, schema v6

#### 22.10.1 New fields

```jsonc
"settings": {
  "unpair_grace_days": 30                     // 7..365; absent in older files = 30
},
"pairings": [{
  "status": "active",                         // "active" | "unpaired"
  "unpair": null,                             // or the object below; non-null exactly when status is "unpaired"
  "partner_identity": null,                   // {"public_key": "<b64 32>", "registered_at": "..."}: the partner's recovery identity, stored here as storer (§22.4.2)
  "identity_push": "",                        // owner side: "" | "registered" | "conflict" | "unsupported" (last answer, for display and the conflict alert)
  "replace_candidate": null,                  // §22.5.4
  "partner_replaced_at": null,                // friend side, set at a confirmed swap
  "blocked_at": null,                         // §22.5.9
  "hold_adopted_at": null                     // §22.5.6; set to the migration time for every existing pairing
}],
"retired_blobs": [{                           // outbox of sealed retired blobs (§22.3.6, §22.5.5); ciphertext only
  "rendezvous": "https://...", "pair_id": "<64 hex>", "slot": "a", "blob": "<base64 sealed>", "since": "..."
}],
"pending_invites": [{ "without_proof": false }],
"sets": [{ "adopted_at": null, "fetch_needed": false, "fetched_at": null, "fetched_from": "",
           "merge_pending": [] }]                // pairing ids whose copy is not merged yet (§22.8.2)
```

`unpair` object:

```jsonc
{
  "at": "2027-01-01T10:00:00Z",        // this box's clock, when it recorded the unpair
  "by": "me",                          // "me" | "partner"
  "reason": "unpaired",                // "unpaired" | "replaced"
  "grace_days": 30,                    // the setting when recorded
  "dropped_sets": ["<set id>"],        // for undo (§22.3.7)
  "notified_at": null,                 // by "me": the partner answered 200 to POST /v1/unpair
  "notify": "",                        // "" | "unsupported"
  "partner_unpaired_at": null,         // by "me": the partner reported it ended it too
  "cancel_requested_at": null,
  "cancel_error": "",
  "approved_at": null,                 // "delete now"
  "deleted_at": null,                  // the partner's area here is gone
  "partner_deleted_at": null           // our data on the partner's box is gone, as it said (or a retired blob)
}
```

`replace_candidate` object: `public_key`, `display_name`, `software`,
`pair_secret` (base64, a `state.PairSecret`), `proto_version`,
`quota_received_bytes`, `rendezvous`, `received_at`, `proof`
(`"verified"` | `"none"`).

#### 22.10.2 Rules (`Validate`)

- `status` is `active` or `unpaired`; `unpair` is non-null exactly when
  `unpaired`, with `by`, `reason` from their sets, `grace_days` within
  range, `at` non-zero. A candidate's key differs from every pairing's
  key and from our own. *(Corrected in M7's build: `replace_candidate`
  may also sit on a pairing the **partner** ended, until anything is
  deleted (`approved_at` and `deleted_at` zero), because §22.17 allows
  replace there; never on one this box ended. `blocked_at` may stay on
  an unpaired pairing, because a blocked pairing can be unpaired. The
  earlier "only on an `active` pairing" contradicted both.)*
- Unique partner keys and unique forwarder ports **over every pairing,
  active or unpaired** (unchanged rule; it is what refuses a re-pairing
  during the grace period).
- `set.destinations` names only `active` pairings; `run.mirrors` may
  keep entries for unpaired ones until removal (they are ignored).
- `fetch_needed` only on a set with `adopted_at`.
- `BackupSet.GoesTo(p)` and every "friends of a set" helper are true
  only for `active` pairings (an `all_friends` set does not go to an
  unpaired friend); `State.ActivePairings()` is new.

#### 22.10.3 Storage

`storage.Policy` gains `ReadOnly bool` and `ReadOnlyUntil time.Time`
(zero: "kept until deleted", for the message). With `ReadOnly`, the
service answers as §22.3.4's table; `RefuseDeletes` and the hold are
not consulted for refused requests. `SetPolicy` switches it at once
(requests in flight finish). `storage.Service.Remove` is unchanged (it
stops serving and keeps the files); the deletion of the directory is
the daemon's (§22.3.5). Scrub skips read-only areas.

#### 22.10.4 Schema v6

*(M7 uses v6; the owner follow-ups use **v7** (§23.8))*

`state.SchemaVersion = 6`, `migrations[4] = migrateV5toV6`:

- every pairing: `status` stays `"active"`, `unpair`,
  `partner_identity`, `replace_candidate`, `partner_replaced_at`,
  `blocked_at` absent (null), `identity_push` `""`, `hold_adopted_at` =
  the migration time (an existing pairing has nothing to adopt);
- `settings.unpair_grace_days` = 30;
- pending invites: `without_proof` false; sets: `adopted_at` = null
  (also for sets adopted under M5b: they have a local repository or
  the S2 gap already hit them; `fetch_needed` false).

The store keeps `state.json.v5.bak` before writing v6 (as §9.4). A
file with a newer schema is refused as before. Fixture
`internal/state/testdata/state-v5-s3.json`, written by a real `bwfd`
built from commit `8f8dc62` (the slice 3 state, schema v5; not a later
`HEAD`) in a temporary worktree, two
boxes paired through a local rendezvous, one set mirrored, a hold
setting and a freeze on one side, a household key; display names "Box
A" and "Box B", paths under `/tmp/bwf-fixture/`, a webhook host of
`example.invalid`; then grepped for the development machine's host
name, user name and home path (none may appear). Every process the
generation starts is stopped. The migration test loads it, checks every
field above and that the `.v5.bak` file equals the input byte for byte.

### 22.11 Local API

*(§23.9: `POST /v1/partners/{ref}/unpair/delete` also works on an active pairing (end and delete; `204` for a pairing that never connected and stores nothing) and takes `override_freeze`; `POST /v1/partners/{ref}/removal/dismiss` is added)*

New routes (all `POST` bodies JSON, `{}` when empty; the §11 rules for
errors; secrets only where stated):

| Method and path | Body | Answer | Notes |
|---|---|---|---|
| `POST /v1/partners/{ref}/unpair` | `{}` | `Partner`; `204` (no body) when the pairing never connected and was removed at once (§22.3.1, as built) | reserved since M2 (was `501`); §22.3.1 |
| `POST /v1/partners/{ref}/unpair/cancel` | `{}` | `Partner` | undo; §22.3.7 (asks the partner; the pairing shows `unpair.cancel_requested_at` until it answers) |
| `POST /v1/partners/{ref}/unpair/delete` | `{"through": "<as_of>", "confirm_burst": false}` | `{"deleted_bytes": N, "partner": Partner}` | "delete now"; §22.3.5 (§21.5.2's bindings) |
| `POST /v1/partners/{ref}/forget` | `{}` | `204` | §22.3.6 |
| `POST /v1/partners/{ref}/replace` | `{"without_proof": false}` | `InviteInfo` (`kind: "replace"`, with `invite`) | reserved since M2 (was `501`); §22.5.2 |
| `POST /v1/partners/{ref}/replace/confirm` | `{"public_key": "<b64>", "words_match": true}` | `Partner` | §22.5.5 |
| `POST /v1/partners/{ref}/replace/decline` | `{}` | `Partner` | §22.5.5 |
| `POST /v1/partners/{ref}/block` | `{}` | `Partner` | §22.5.9 |
| `POST /v1/partners/{ref}/unblock` | `{}` | `Partner` | §22.5.9 |
| `POST /v1/accept` | gains `"without_proof": false` | as before | §22.5.3 |
| `POST /v1/recovery/adopt` | gains `"partners": ["<ref>", ...]` (optional) | as before; `BackupSet` has the new fields | §22.5.6 |
| `POST /v1/sets/{ref}/fetch` | `{"from": "<partner ref>"}` | `202 FetchJob` | §22.8 |
| `GET /v1/fetches/{id}` | | `FetchJob` | |
| `POST /v1/fetches/{id}/cancel` | `{}` | `FetchJob` | |
| `PUT /v1/settings` | gains `"unpair_grace_days": N` | `Settings` | `400` out of range |

`GET /v1/partners` lists unpaired pairings too (until removal), after
the active ones. A `{ref}` matches unpaired pairings as well (so undo,
delete and forget can name them); for an alias or display name that
fits an active and an unpaired pairing, the active one wins.
`InviteInfo.State` gains `"confirm_needed"`; a replace invite shows
`replaces: "<pairing id>"` and `without_proof`.

`Partner` gains:

```go
Status  string       `json:"status"`            // "active" | "unpaired"
Unpair  *UnpairView  `json:"unpair,omitempty"`
Replace *ReplaceView `json:"replace,omitempty"`
BlockedAt time.Time  `json:"blocked_at,omitzero"`
RecoveryIdentity RecoveryIdentityView `json:"recovery_identity"`

type UnpairView struct {
    At, By, Reason             // as the state record ("me"|"partner")
    GraceDays        int
    TheirDataDeleteAt *time.Time `json:"their_data_delete_at"` // §22.3.5 delete_at on this box; null: frozen, until approved, or deleted
    TheirDataDeleted  bool
    TheirDataFrozen   string     `json:"their_data_frozen"`    // "" | "here" | "partner" | "both"
    MyDataDeleteAt   *time.Time  `json:"my_data_delete_at"`    // from the partner's last report; display only
    MyDataDeleted     bool
    Notified          string     `json:"notified"`             // "yes" | "pending" | "unsupported" | "n/a" (by partner)
    CancelRequestedAt time.Time  `json:"cancel_requested_at,omitzero"`
    CancelError       string     `json:"cancel_error,omitempty"`
    CanUndo, CanDeleteNow, CanForget bool
}
type ReplaceView struct {
    InviteID      string    `json:"invite_id,omitempty"`   // a pending replace invite
    WithoutProof  bool      `json:"without_proof"`
    Candidate     *CandidateView `json:"candidate,omitempty"`
    ReplacedAt    time.Time `json:"replaced_at,omitzero"`  // partner_replaced_at
    WaitingConfirmation bool `json:"waiting_confirmation"` // on the new box: Bob has not confirmed yet
}
type CandidateView struct {
    PublicKey          string    `json:"public_key"`
    DisplayName        string    `json:"display_name"`
    Software           string    `json:"software,omitempty"`
    VerificationPhrase string    `json:"verification_phrase"`
    Proof              string    `json:"proof"`     // "verified" | "none"
    ReceivedAt, ExpiresAt time.Time
}
type RecoveryIdentityView struct {
    There        string    `json:"there"`  // owner side: "registered"|"pending"|"conflict"|"unsupported"|"no_key"
    Here         bool      `json:"here"`   // storer side: the partner registered one here
    RegisteredAt time.Time `json:"registered_at,omitzero"`
}
```

`BackupSet` gains `adopted_at`, `fetch_needed`, `fetched_at`,
`fetched_from`, and a running `fetch` job id. `Settings` gains
`unpair_grace_days`. `localapi.Client` gains one method per route.
Events (`GET /v1/events`) gain the kinds of §22.9. The candidate's pair
secret never appears in any answer.

### 22.12 CLI

*(§23.10: `bwf unpair FRIEND --delete-now` also on an active pairing, with `--override-freeze` and `--confirm-name`; the friend's name is typed for every removal)*

| Command | Route |
|---|---|
| `bwf unpair FRIEND` | unpair; prints what happens and when, asks "End the pairing with Bob? [y/N]" (`--yes` skips) |
| `bwf unpair FRIEND --undo` | `unpair/cancel` |
| `bwf unpair FRIEND --delete-now` | `unpair/delete`; always asks, with the size (`--yes` skips) |
| `bwf unpair FRIEND --forget` | `forget` |
| `bwf replace FRIEND [--without-proof]` | `replace`; prints the invite string once and how to send it |
| `bwf replace FRIEND --confirm` | shows the candidate (name, key, proof, phrase) and asks whether the six words match; then `replace/confirm` with the shown key. No `--yes`: the question is the point |
| `bwf replace FRIEND --decline` | `replace/decline` |
| `bwf replace FRIEND --cancel` | `DELETE /v1/invites/{id}` of the pending replace invite |
| `bwf block FRIEND`, `bwf unblock FRIEND` | `block` (asks, `--yes`), `unblock` |
| `bwf accept INVITE [--without-proof]` | as before; for a replace invite prints "waiting for Bob to confirm; read him these six words: ..." |
| `bwf set fetch SET --from FRIEND [--wait]` | `sets/{ref}/fetch`; `--wait` polls and prints progress |
| `bwf settings --unpair-grace DAYS` | `PUT /v1/settings` |
| `bwf recovery adopt SET [--from FRIEND] [--to FRIEND,...]` | adopt with `partners` (as built: the M5b form `bwf recovery adopt FRIEND SET_ID` is still accepted, as `--from FRIEND`) |

The reserved `bwf partner REF unpair` and `bwf partner REF replace`
are aliases of the first and fifth rows. `bwf status` and `bwf partners`
show the lifecycle line of each pairing ("ended by Bob on DATE; Bob's
data here deleted on DATE2", "replacement waiting for your
confirmation", "blocked since DATE"). Exit codes as before (0, 1, 2 for
usage).

### 22.13 Web UI

*(§23.11: the delete-now page also serves an active pairing ("Remove NAME's data from this box"), needs the typed name and, while frozen, the override box)*

Server-rendered as §20 (CSRF on every form; the **admin password** on
unpair, delete now, replace, confirm, block and the grace setting;
one-time secrets only in the `POST` answer page):

| Route | Page |
|---|---|
| `GET /friends/{id}` | the friend page gains a **Lifecycle** section, replacing "Replace device and unpair are not available in this version yet": the state (active, unpaired with both dates, replacement waiting, blocked), the identity line ("Alice's box registered its recovery identity on DATE" / "...has not registered a recovery identity"), and the buttons below |
| `GET`/`POST /friends/{id}/unpair` | what will happen (sets that lose Bob, `no_offsite` sets named; Bob's data here kept read-only until DATE or longer; your data on Bob's box kept as Bob's box decides), confirmation checkbox, password |
| `POST /friends/{id}/unpair/undo` | undo (button on the friend page) |
| `GET`/`POST /friends/{id}/unpair/delete` | "delete now": size, "this cannot be undone", the burst warning and its checkbox while the burst alert is on, typed confirmation of the friend's name, password; the form carries the view's `as_of` (as the approve page, §21) |
| `POST /friends/{id}/forget` | after deletion |
| `GET`/`POST /friends/{id}/replace` | explains plan §11 in three sentences; the `without_proof` checkbox only when no identity is stored, with §22.5.2's text; password. The answer page shows the invite once (like `/invite`) |
| `GET`/`POST /friends/{id}/replace/confirm` | the candidate: name, software, key fingerprint, "proof checked" or "NOT checked", the six words large, the "Alice read me these six words and they match" checkbox, password; Confirm and Decline buttons (decline needs no password) |
| `POST /friends/{id}/block`, `/unblock` | block asks for the password |
| `GET /recovery/remote` | each remote set gains "Adopt" (with the friends that hold it, all ticked) and, once adopted, "Bring home from ..." |
| `POST /sets/{id}/fetch`, `GET /fetches/{id}` | the fetch job page (auto-refresh like restore jobs) |
| `GET`/`POST /settings` | gains the grace period field |
| `GET /accept` | a replace invite shows "This invite replaces your box at Bob's"; the waiting page shows the six words and "Read these to Bob" |

The texts in `recovery_import.html` and `recovery_remote.html` that
say replace comes later are replaced by links to the steps above; the
recovery sheet's last line becomes "To recover on a new box: bwf
recovery import, then ask each friend to replace your box (bwf accept
their invite)."

### 22.14 Test hooks

| Hook | Effect |
|---|---|
| `Timing.HoldDay` (`BWF_TEST_HOLD_DAY`) | also the unit of the grace period, the 7-day lead, the 30-day linger and the 30-day `replaced_recently` |
| `Timing.HoldPurge` (`BWF_TEST_HOLD_PURGE`) | also the interval of the deletion and removal checks |
| `Timing.ReplaceConfirm` (default 24 h; `BWF_TEST_REPLACE_CONFIRM`) | how long a candidate waits |
| `Timing.UnpairRetry` (default 30 s) | first retry of unpair, cancel and identity pushes |
| `daemon.Config.LifecycleUnsupported` | the box behaves as an older one: no `lifecycle` in its report, `501`/`404` on the new control routes, no identity push, and (as built) it ignores the partner report's `unpair` and the blob's `retired` field, as an older reader does (tests of §22.3.2, §22.3.7, §22.4.2 against an older partner) |
| `mirror.FetchConfig.afterObject` (package test hook) | interrupt a fetch after N objects (resume test) |
| `daemon.Config.Now` (exists) | clock for the grace arithmetic in unit tests |

`settings.unpair_grace_days` keeps its 7..365 range in tests; tests
shrink the day instead. No hook bypasses the proof or the confirmation.

### 22.15 Tests (definition of done)

Unit (builder): the v6 migration with the fixture; `Validate` rules;
`GoesTo`; the `due`/`delete_at` table (hold shorter, longer, pending
shortening, `until_approved`, each freeze flag, approve, unfreeze after
due); the crash-safe deletion (crash after each step); the read-only
storage policy (each method and path); the message fields (pair with
proof field refused, wrong size, slot a/b placement); the retired blob
(valid, unknown value, candidates not empty, counter); the transcript
and identity vectors (§22.16); the control routes (each status, the
older-box behaviour); the swap's field list (each kept and reset field);
fetch (hash mismatch, resume, check failure, non-empty `repo`); merge
(older first copy, newer second copy: after merge, prune and a round,
nothing newer is deleted on the second friend; P7 holds deletes while
pending; a different config is skipped); delete now with a stale
`through` and during a burst; the burst alert surviving an unpair;
replace of a pairing the partner unpaired (resumed by the swap); the
`retired_blobs` outbox across a restart.

End-to-end (`test/e2e/lifecycle_*`, two or three real bwfd processes,
local rendezvous, restic, short `HoldDay`):

1. **Unpair, reachable partner:** A unpairs B; B learns it at once;
   both sets drop the friend; uploads from A to B and from B to A are
   refused (`403` read-only); a restore from B's copy on A works during
   grace; after grace both areas are gone, both records removed, the
   retired blobs published; the alerts start and clear (fake webhook).
2. **Unpair, unreachable partner:** B stopped; A unpairs; B started
   after some days; B learns it from A's report; deletion times on each
   box count from its own recording.
3. **Grace with hold and freeze:** a hold longer than G delays deletion;
   a freeze by the owner keeps the area past `delete_at`; unfreeze
   deletes; `until_approved` waits for delete now; delete now refused
   while frozen.
4. **Undo:** before the partner learned it; after (auto resume); refused
   after the other side's delete now; destinations restored.
5. **Replace with proof:** A has a sheet, B stores two sets of A's; A's
   data directory is deleted; a new box imports the sheet, accepts B's
   replace invite, B confirms; the old box's key fails to handshake; the
   new box adopts B's hold setting and A's old freeze, adopts both sets,
   fetches, checks, resumes, and its next backup mirrors to B (with a
third box C holding a newer copy: the merge brings C's newer snapshots
home before anything is deleted on C); B's own
   set is re-uploaded to the new box automatically (`copies_lost` shown
   then cleared). The old box, restarted with its saved data directory,
   finds the retired blob, shows `replaced_elsewhere`, and cannot
   connect.
6. **Unpair, then replace:** A unpairs B, A's data directory is then
   lost; a new box with A's sheet replaces it at B during grace; B's
   pairing is active again with the data intact.
7. **Replace attacks:** a box without the sheet answers the replace
   invite: refused, nothing changed on B; a box with a different
   household key: refused; a proof replayed into a second invite:
   refused; a candidate confirmed with the wrong `public_key`: `409`;
   a candidate not confirmed in time expires; `without_proof` refused
   when an identity exists; identity re-registration with another key:
   `409`.
8. **Older partner:** with `LifecycleUnsupported` on B: unpair is local
   with the warning; no identity; replace only `without_proof`.
9. **Block:** B blocks A; A cannot connect; B's data of A kept; unblock
   restores the tunnel.

Existing e2e tests that assert `501` on unpair or replace are updated
(contract change, not a regression).

### 22.16 Test vectors

Computed with a stand-alone program from §22.4 (stdlib `crypto/hkdf`,
`crypto/sha256`, `crypto/ed25519`). If an implementation disagrees,
stop and report rather than change the vectors. Inputs (raw bytes):
household key 0x00..0x1f; friend WireGuard key 0x20..0x3f; mailbox id
0x40..0x5f; key share a 0x60..0x7f; acceptor WireGuard key 0x80..0x9f;
key share b 0xa0..0xbf. The friend key is also the transcript's inviter
key.

```
identity seed      dc03197db423d6e4706f79e881cda45b7bb98a36cffd57ed8e3f158541e10982
identity public    7d17d47cf3e19b00b63e128d74a5723046b7506b28bffe5c095e1903e9c1a2a7
                   (base64 fRfUfPPhmwC2PhKNdKVyMEa3UGsov/5cCV4ZA+nBoqc=)
transcript         181 bytes, SHA-256 6ae1992b0ad1cdf3d17266173ef9922084efc3782a0f6b7b06781c2b82b8d7f9
proof (Ed25519)    e79daa40a55228d3f2c04e30495c34cdf9cb083ac87bb24556a3cd423791ccf6
                   dcdf699d5e14230ef3910b39664542e42ddea22ca20b2ca2398172266f259e0a
friend key 0x21..0x40 instead: identity public
                   cb9f2da397a6828217ecd6dff5cfce45cf3e9fd0c707d64572cc78a182957f95
```

### 22.17 Owner items, known gaps, superseded text

**Need an owner decision before they are built** (M7 does not build
them; the text above works without them):

1. **The storer's "delete now" over the owner's freeze.** Today (and in
   M7) an unpaired owner that is gone for good, or that froze its data
   and then ended the pairing, leaves the storer holding that area until
   the owner unfreezes it. §15.5 as replaced (§21.15) says "nothing is
   removed while either side has frozen it", so an override would change
   §15. M7 resolves the slice 3 gap only where §15.5 allows: a
   **replaced** box inherits the owner role and can unfreeze (§22.5.6);
   an owner that unpaired can still unfreeze over the tunnel during the
   grace period. Options for the owner: (a) keep it (a frozen area of an
   ended pairing stays until unfrozen; the storer's page says so); (b)
   let the storer's "delete now" ignore the owner's freeze after the
   pairing ended and an extra waiting time (for example 90 days after
   the unpair), with a §15.5 amendment. The builder implements (a).
   ***Decided** (DECISIONS 2026-12-06): §23.2 replaces option (a): the
   storer's owner can always remove the data, also over a freeze, with
   a warning, a typed confirmation and a notice to the friend; plan
   §15.5 is amended as §23.16.1.*
2. **Recovery identity: new verifier material at friends, and the
   without-proof path.** The identity (§22.4) gives each friend a
   public key derived from the household key; nothing in plan §15 or
   DECISIONS covers giving friends anything derived from it. And a
   pairing without a registered identity (pre-M7 box lost before both
   updated, a box without a household key, an older friend) can only be
   replaced `without_proof`, where the friend's confirmation and the
   six words are the only barrier (plan §11's original model). Also: an
   identity is write-once and M7 offers no way to reset it short of
   unpairing. Decisions wanted: accept the identity; accept the explicit
   `without_proof` path (or refuse replacement without a proof, leaving
   unpair and a new pairing as the only way, with a full re-upload);
   whether a reset is wanted. **M7 builds §22.4 and `without_proof` as
   written.** Fallback if the owner refuses the identity: drop §22.4, the
   two message fields and `/v1/recovery-identity` (they are additive;
   nothing else depends on them), and every replace runs as
   `without_proof` does now (the sheet is then needed only to read the
   data). Fallback if the owner refuses only `without_proof`: §22.5.2
   answers `409` without an identity, and such a pairing can only be
   unpaired and paired again (a full re-upload).

**Defaults and choices to confirm** (built as written; changing them
is a contract edit, not a §15 change): grace 30 days, range 7..365
(plan §20.5 provisional); deletion at max(grace, effective hold) and
never by the partner's time; undo only by the initiator and only with
the other side's agreement; the friend's explicit confirmation as a
separate, blocking step after the exchange (plan §11 has the phrase as
information only); revocation at confirmation (§15.8 "immediately"),
with block as the early cut-off; the per-friend identity (trust on
first registration); fetch before resume (closes the S2 gap); the
retired-blob field and its outbox; behaviour towards an older partner
(§22.3.2, §22.4.2); replace allowed on a pairing the partner ended
(until anything is deleted), so a dying or compromised owner box cannot
foreclose recovery; the merge of every friend's copy before any delete
propagates (P7); a pairing that never connected and stores nothing is removed
at once without grace.

**Known gaps:**

- Retired blobs older than the rendezvous's 30-day `EndpointTTL` are
  gone: an old box that comes back later learns nothing (it only sees
  an unreachable partner).

- **No household key rotation.** A stolen old box keeps the household
  key: copies it obtains stay readable, and it can make valid proofs
  (only the friend's confirmation and the six words stop a second
  replacement). Rotating would mean new set passwords for every
  repository (restic `key add`/`key remove` on every copy) and is not
  in v1 (§19.2.1).
- An identity registered by a compromised owner box before the real one
  (only possible for a pairing that had none) blocks proofs from the
  real sheet until unpair and a new pairing.
- `set_purges` of a replaced pairing complete without deleting anything
  (the new box has no such set); a set that the owner adopts later and
  deletes again starts a new purge.
- *(Review round.)* A merge from a friend whose copy does not pass
  `restic check` together with the local repository (it lost a pack,
  or serves junk) fails at every try and keeps that friend in
  `merge_pending`, so no delete is ever propagated to it (P7), until
  its copy is repaired (its scrub and the mirror's repair) or it is
  removed from the set's destinations. Each try downloads the friend's
  newer objects again (the staging clone is not kept).
- *(Review round.)* A leftover `repo.merge/` after a crash in a merge
  is removed by the next merge of that set, not at start.
- *(Review round.)* The clock floor of the grace period is the
  pairing's creation and the last contact with the partner, as for the
  hold (§21.4.4): a clock that is wrong but later than both is not
  detected.
- *(Review round.)* A replacement in progress (an invite up to a day,
  a candidate up to a day) defers a due grace-end deletion by at most
  about two days; a pending undo defers it until the partner answers
  or the storer chooses "delete now".

**Superseded text** (this section wins; the builder updates the
sources in the same change):

- §3.4 / §12.4 "M7; the contract is fixed now": the §12.4 changes happen
  at confirmation (§22.5.5), not when slot b arrives; the field list is
  extended. §12.2's "replace invites are not implemented yet" ends.
- §6.3 "Unpairing (M7) may add one later": not taken up (§22.7.3).
- §9.2 / §9.4 "`status` is always `active`", "M7 adds unpaired with
  grace fields": §22.10.
- §10.1, §11.3 and §21.10.2 rows answering `501` for unpair and replace:
  §22.7.4 and §22.11.
- §18.1 "`grace_until` null until M7": §22.7.4. §18.5 alert table:
  §22.9 adds rows.
- §19.12 "replace depends on M7" and the S2 note that an adopted set
  resumed without its local repository gets a new config: §22.5.6 and
  §22.8 (resume is refused until the fetch).
- §21.4 ("removed together with the area (M7's grace period)"),
  §21.5.3 ("until M7's unpair") and the §21.15 replacement text's
  "grace-period deletion (M7)": the area's deletion follows §22.3.5;
  a frozen area of an ended pairing stays until unfrozen (§22.17
  item 1).
- Web templates `friend.html`, `recovery_import.html`,
  `recovery_remote.html` and the sheet's last line: §22.13.
- §21.8.1 gains P7 (§22.8.2).
- `DECISIONS.md`: one line for `crypto/ed25519`; the slice 3 gap entry
  "until M7's unpair" points to §22.17 item 1; the M2 entry about `501`
  and `status`.

### 22.18 Review round (M7 review)

The review of the built M7 found these; each fix has a regression test
that was checked to fail against the mutant named (the change undone by
hand), and the text above is updated where marked "review round".
Guards added without a test of their own: the proof re-check in the
reply's write (§22.5.4; only a registration racing the reply reaches
it), the automatic set-purge paths and the purge rounds' guard (R10),
and the `canReplace` re-check inside the confirm's write (below).

| # | Finding | Fix | Test (mutant killed) |
|---|---|---|---|
| R1 | A merge wrote the friend's objects straight into the live local repository with no `restic check`: an index naming a pack the friend lost, or a hash-named junk index, broke the repository and spread to the other friends | `mirror.Merge`: staging clone of hard links, `restic check` on it, then rename into place (§22.8.2); `mirror.Fetch` stops before the next type after a damaged object (§22.8.1) | `internal/mirror` `TestMergeVerified`, `TestMergeMissingPack`, `TestMergeDamagedPack` (404 and flipped byte; no index or snapshot is requested after the damaged pack), `TestMergeJunkIndex` (a round to an honest friend stays clean) (verify skipped; stop removed) |
| R2 | The first fetch's work directory was per set: one friend's junk counted as present for another, and a failed check left it for ever | `repo.fetch-<pairing id>`, removed on a failed check or a changed config, the others removed when done; a `repo` left by a crash is checked and adopted (§22.8.1) | `TestAdoptFetchMerge` (no removal on check failure; no removal of the others; no crash adoption: the review's separate finding on the crash between the rename and the state write) |
| R3 | The grace-end deletion with a replace candidate waiting renamed the area, then its write failed `Validate`: the data was gone, `deleted_at` never recorded, and a confirm could resume over an empty area; "delete now" answered `500` | The deletion's write comes first and re-checks `due`; a waiting candidate or a pending replace invite defers a grace-end deletion; "delete now" drops them in its approving write; the area is removed after the write, finished at start or by the hold loop after a crash (§22.3.5) | `TestDeletionWaitsForReplacement`, `TestGraceRule` rows, `TestDeleteNowEndsReplaceAndUndo/replacement`, `TestReconcileDeletions` (deferral, invite check, re-check under the write, drop in delete now, start-up removal) |
| R4 | An undo pending while the partner was away survived the deletion; when the partner came back, both boxes resumed over the deleted area | A pending undo defers the grace-end deletion; the deletion (also "delete now") ends the undo with `cancel_error`; resuming refuses a pairing with `deleted_at` or `approved_at`; no cancel is sent for one (§22.3.7) | `TestGraceRule` row, `TestDeleteNowEndsReplaceAndUndo/undo`, `TestResumeRefusedAfterDeletion` |
| R5 | `unpair.at` had no clock floor: a clock that was behind when the unpair was recorded made the deletion due at once when corrected | `at` ≥ `created_at` and `health.last_seen_at` when recorded; `grace()` counts from ≥ `created_at` (§22.3.1, §22.3.5) | `TestUnpairClockFloor`, `TestGraceRule` row |
| R6 | A proof-less candidate could be confirmed after the partner registered an identity | Proof re-checked in the confirm (before and inside the write) and in the reply's write; a registration drops such a candidate (§22.4.2, §22.5.5); `canReplace` re-checked inside the confirm's write | `TestConfirmReplaceChecks`, `TestIdentityDropsProoflessCandidate` |
| R7 | A status answer to a request sent before a resume could unpair the pairing again on one side only | Report generation counter: a dropped report's answer is not stored, and an unpair from a report dropped meanwhile is not written; an active box that sees `unpair.by = "owner"` asks the partner to resume (§22.3.3) | `TestStaleReportDiscarded`, `TestResyncAfterStaleUnpair`, `TestResyncRefused` |
| R8 | An unpair from the partner sent a "cleared" notice for `replace_waiting` while the candidate still waited | Kept (§22.3.1 step 5) | `TestPartnerUnpairKeepsReplaceWaiting` |
| R9 | `deleted_bytes` counted held files twice | The area's `UsedBytes` alone | `TestUnpairFlow` (with a held file) |
| R10 | A set purge could be created for, and run against, an unpaired friend | Skipped or refused (§22.3.4 Mirror row) | `TestSetPurgeNotToEndedPairing` (explicit friend; the automatic paths and the purge rounds are guarded but have no test of their own) |
| T1 | No test that the old box is no WireGuard peer after a confirmed replacement (§22.5.7) | — | `TestReplaceFlow`: `PeerStats(old key)` is `ErrUnknownPeer`, also after a restart (`RemovePeer` skipped) |
| T2 | No test that `bwf replace FRIEND --confirm` asks | — | `cmd/bwf` `TestReplaceConfirmAsks` (prompt skipped) |
| T3 | No test of the expiry check in the confirm itself | — | `TestConfirmReplaceChecks` (expiry check removed) |
| T4 | No test that an unpair cancels the mirror round in flight | — | `TestUnpairCancelsMirrorRound` (`stopMirrors` removed) |
| T5 | No test that a deleted area stops being served | — | `TestUnpairFlow`, `TestDeleteNowEndsReplaceAndUndo`: `storage.Repo` is nil after the deletion (both `Remove` calls removed) |
| F1 | `internal/state` `TestSecretsRedacted` failed when the log line's time contained "0100" (pre-existing) | The test's handler drops the time | — |
| F2 | `test/e2e` `TestMirrorQuota` failed under load: a round of the still empty repository (config and key only, between the init and the backup's first pack) completes, so `last_complete_at` is set | The test asserts that no snapshot reached the friend instead (root cause from reading the code, not reproduced) | — |

Rejected or not changed: the review's equivalent mutants (a defensive
proof branch in the reply that only a state with a proof-required
invite and no identity could reach; `applyPolicy` called twice; the
single `Remove` of T5, the second one covering it). A
`canReplace` re-check inside the confirm's write cannot be reached in a
test (`Validate` forbids a candidate on a deleted or approved pairing),
so its mutant survives by construction.

---

## 23. Owner follow-ups after M7

Owner decisions that bind this section: `DECISIONS.md` "Owner decisions
after M7 (2026-12-06)", including the answers (c) and (d) given that day.
It covers exactly five items:

1. a storing box's owner can **always** remove a friend's data from their
   own box, with a warning and a typed confirmation, and the friend is
   told (§23.2);
2. the burst alert gains a fixed-amount trigger and a 7-day window
   (§23.3);
3. the **first** hold value learned from a friend applies at once
   (§23.4);
4. the storing friend sets how many backup sets it accepts per friend,
   default 64 (§23.5);
5. the forwarder base port and the remaining fixed alert threshold
   become configurable, also through `bwfd` flags (§23.6).

**What changes in plan §15: only §15.5, as the owner decided** (amended
text in §23.16.1). The storing box's owner can now remove data over a
freeze and before a hold or grace period ends. **The protection against a
compromised *source* box is unchanged.** The source box still cannot
shorten, approve or bypass a hold. The one narrow exception, decided as
item 3, is its *first* hold value, which applies at once and only down to
the storer's own setting (§23.4, §23.17). No control call can remove anything on
the box that answers it. Every removal in §23.2 is a local action by the
storing box's own owner, through the local API (CLI or web UI). No other
item of §15 changes. §15.4 (isolation) and §15.6 (quota) hold as before.

**Owner of the work:** the builder (`internal/state` (schema v7),
`internal/storage`, `internal/control`, `internal/daemon`,
`internal/localapi`, `internal/alert`, `internal/web`, `cmd/bwf`,
`cmd/bwfd`). End-to-end tests: `test/e2e/followups_*` (another engineer),
plus the updates of existing tests listed in §23.15.

**Out of scope:** the bwf app and roaming laptops (next milestone),
packaging (M8), household key rotation, Let's Encrypt exposure (shelved),
any change to the rendezvous server or its API, and a per-friend override
of the set limit (§23.17).

**Dependencies.** No new Go module and no new standard-library package.

**Import rules (§0.2):** unchanged. `internal/control` and
`internal/storage` still import no bwf package. Constants that must agree
across packages are copied, with a test that compares them (as
`state.MaxSetsPerPartner` was).

**Compatibility.** Every wire change is additive (§23.7). The pairing
protocol, the control API and the rendezvous API all stay at version 1.
No existing JSON field changes meaning. **No new enum value appears in a
field an M7 box validates.** An M7 client refuses an unknown
`unpair.by`, `unpair.reason` or blob `retired` value, a status listing
more than 16 repositories, and a status body over 64 KiB
(`control.checkRepositories`, `maxStatusBody`), and §23 never sends it
any of these. Behaviour against an M7 partner is defined per item:
§23.2.7, §23.3.5, §23.4, §23.5.6 and §23.6.

### 23.1 Names

| Name | Meaning |
|---|---|
| **removal** | An action by the storing box's owner that removes a friend's data from this box before bwf's own rules would: (a) **held purge**, (b) **delete now** of an ended pairing, (c) **end and delete** of an active pairing (§23.2) |
| **override** | Explicit consent, given with a removal, to go ahead although the area is frozen (by either flag). Sent as `override_freeze: true`. Without it a frozen area answers `409` as before |
| **removal record** | What the storer keeps about one removal so that it can tell the friend: `pairings[].removals[]` (§23.2.5) |
| **removal notice** | The storer's message to the friend's box about a removal: `POST /v1/removal`, also repeated in the status report (§23.2.5) |
| **partner removal** | The friend side's record of the newest removal notice it got: `pairings[].partner_removal` (§23.2.5) |
| **notice** (alert) | A one-off alert notification. Unlike an alert condition it has no on/off state and is sent exactly once: `event: "notice"` (§23.12) |
| **set limit** | How many backup set repositories a storing box accepts for one friend: the setting `max_sets_per_friend`, default 64 (§23.5) |
| **effective set limit** (L) | What a storer applies to one friend's area: the smaller of the set limit and what that friend's software can see in a status answer (§23.5.2) |
| **week window** | The second burst window, 7 days (`Timing.HoldBurstWeekWindow`, §23.3) |

### 23.2 The storing box's owner removes a friend's data (item 1)

The owner's rule (DECISIONS 2026-12-06): *A storing box's owner can
always remove a friend's data from their own box, with a warning, and the
friend is alerted. This overrides freezes and holds on the storing side.
Data must never be stranded on someone else's box in a way that needs
manual work outside bwf.* The storer could always delete files on its own
disk, so this gives the storer's owner no capability beyond what disk
access already gives. It makes that capability visible, confirmed and
reported to the friend, and it turns a freeze from "the storer cannot"
into "the storer is warned and the friend is told".

#### 23.2.1 The three removals

| | What goes | Pairing | Overrides | Route (local API) |
|---|---|---|---|---|
| (a) **held purge** | the friend's held files, those held at or before `through` | active or unpaired | the hold period, "until approved", either freeze flag (with `override_freeze`) | `POST /v1/partners/{ref}/hold/approve` (§21.5.2) gains `override_freeze` |
| (b) **delete now** | the whole area (served files, `sets/`, `.bwf-hold/`) | unpaired, not deleted | the grace period, the hold, "until approved", a pending replace or undo (as in M7), and either freeze flag (with `override_freeze`) | `POST /v1/partners/{ref}/unpair/delete` (§22.3.5) gains `override_freeze` |
| (c) **end and delete** | the whole area, and the pairing ends | active | as (b), with no grace at all | the same route on an **active** pairing: it unpairs (§22.3.1) and deletes in one request |

Every removal:

- is started only through the local API by the storer's owner. **No
  control endpoint can start one** (§21.3.4 "Trust" and §22.7.4 "Trust"
  are unchanged);
- needs the burst confirmation while `hold_burst_their_data` is on for
  the pairing (`confirm_burst: true`, otherwise `409`, as §21.5.2), the
  admin password in the web UI, and the typed confirmation of §23.2.8 in
  the CLI and the web UI wherever this table says so;
- writes a removal record and tells the friend (§23.2.5);
- is an event (`hold` for (a), `unpair` for (b) and (c)) on both boxes.

**Approval without a freeze** (§21.5.2, also "delete held files now" in
days mode) needs no override, but it is a removal like the others: it
writes a removal record, tells the friend (§23.2.5 explains why every
removal is reported), and now needs the typed name in the CLI and the
web UI. This replaces M7's `[y/N]` prompt and `--yes` for `bwf hold
FRIEND approve` (scripts use `--confirm-name`).

#### 23.2.2 (a) Held purge, also over a freeze

`POST /v1/partners/{ref}/hold/approve`. The body is `HoldApprove`
(§21.10.1) plus `"override_freeze": bool` (default false).

1. `through` is required, as before (`400` without it). It is clamped to
   now: `approved_through = max(approved_through, min(through, now))`.
2. If the area is frozen (`frozen_here_at` or `frozen_by_partner_at`)
   and `override_freeze` is false, the answer is `409 conflict`, as
   today. The message now names the way out: "Bob froze his data on this
   box (since DATE). You can still delete the held files: bwf hold Bob
   approve --override-freeze. Bob's box will be told." or "You froze it
   (since DATE); unfreeze it, or delete anyway with --override-freeze."
3. While the burst alert is on, `confirm_burst` is required (`409`), as
   today, with or without the override.
4. In one `store.Update`, the approval writes what it writes today: it
   sets `approved_through` and completes the pending changes that wait
   for an approval and were recorded at or before it (§21.2). **An
   override approval is an approval in every respect.** The freeze flags
   are **not** cleared. They keep stopping every automatic purge, every
   later release and the owner's own deletes, so that files deleted later
   stay held.
5. The purge:
   - **Not frozen:** as today, `SetHoldRule` and then `Repo.Purge(now)`.
     The rule releases every file held at or before `approved_through`.
   - **Frozen, with the override:** the new
     `Repo.PurgeHeld(ctx, through)` (§23.2.6). It removes every held file
     whose held-since time is at or before `through`. The rule is not
     consulted: frozen, "until approved", the hold period and the clock
     floor of §21.4.4 do not apply. `.pending` files are left alone, for
     crash recovery to finish.
   The purge runs on the daemon's own context with a timeout of 30
   minutes (`approvalPurgeTimeout`), **not on the request's**: a web
   page that times out, a CLI interrupted with Ctrl-C or a client that
   goes away does not cut it short once the approving write is stored.
6. When step 5 removed at least one file, a second `store.Update`
   appends the removal record (§23.2.5) with the real counts.
   **Approved files the approval's own purge did not remove** (the
   daemon stopped or the timeout ended it, a storage error, a crash
   after step 4, or the hold pass purged them first) are still
   reported: the hold pass's rule includes `approved_through`, and
   `Repo.Purge` counts in `PurgeResult.ByApproval` the files it removed
   only because of it (held "until approved", or not yet due by the hold
   period). The hold pass appends a removal record for them (`overrode`:
   `hold` in days mode, nothing "until approved"; a frozen rule purges
   nothing). A file purged by the hold period alone is an automatic
   purge and is not reported. So the friend may get two notices for one
   approval (the request's part and the hold pass's part), never none.
   A crash between a purge and its record still loses that record (a
   known gap, §23.17).
7. The answer is `HoldActionResult` with the real counts, as today, plus
   `overrode` (§23.2.5) and a message such as "Deleted 12 held files
   (48 MB) of Bob's data on this box now, although Bob had frozen it.
   Bob's box is being told."

**The storage purge rule does not change** (§21.5.1: nothing is purged
while frozen). The override never goes through the rule: it is a
separate, explicit storage call, so `TestApprovalWhileFrozen` and every
other §21 guarantee about the rule keep holding for automatic purges.

**Slot release (§21.6.1) is unchanged:** no set is released while the
area is frozen, also after a held purge. A set whose last held files went
keeps its slot, its `config` and its empty directories until the freeze
ends. The release check then runs as usual. They cost one 4 KiB unit and
one slot.

#### 23.2.3 (b) Delete now of an ended pairing, also over a freeze

`POST /v1/partners/{ref}/unpair/delete`. The body is
`DeleteNowRequest{through, confirm_burst}` (§22.11) plus
`"override_freeze": bool`.

- **Unpaired, not deleted:** as §22.3.5, except for the freeze. While
  frozen and without the override, the answer is `409`, and the message
  names `--override-freeze` as in §23.2.2 step 2. With the override,
  the approving write sets `unpair.approved_at = now` **and
  `unpair.override_freeze = true`** (persisted, §23.8). `through` is
  checked as in M7 (`409` "changed since you looked" when it is before
  `unpair.at`), and so is `confirm_burst`.
- **Already deleted:** `409`, as today.

**The grace rule (§22.3.5) becomes:**

```
due(t) = ( unpair.approved_at is set and (unpair.override_freeze or not frozen) )
         or ( not frozen and eff(t) is days E and t >= a + max(G, E) * HoldDay and not deferred )
```

`delete_at(t)` does not change. It is still null while frozen, in
`until_approved` and after the deletion, because it describes the
automatic deletion only. The approving write already drops a waiting
candidate and a pending replace invite and ends a pending undo (§22.3.5
review round). That is unchanged.

**Builder note (a trap in the M7 code):** `daemon.grace()` returns early
when the area is frozen, before it looks at `ApprovedAt`. With the
override, the frozen check must come after the approval check, so that
`deleteArea`'s re-check under the write (§22.3.5 step 1) and the
start-up reconciliation (step 4) see `due`. A freeze that arrives
between the approving write and the deletion's write does **not** stop
an override deletion. Without the override it still does (`errNotDue`,
answered `409` "frozen meanwhile; look again", as today).

**Crash safety:** `override_freeze` is persisted in the approving write.
A crash between that write and the deletion's write therefore ends with
the area deleted at the next start or hold pass (§22.3.5 step 4), never
with an approved area that a freeze keeps for ever.

**The removal record** for (b) and (c) is appended in the deletion's own
write (§22.3.5 step 1) whenever `unpair.approved_at` is set, with the
size and file count read before that write (as `deleteArea` already
reads the size) and `overrode` computed from the flags at that moment.
So a deletion that a crash delays still gets its record. The automatic
grace-end deletion (`approved_at` zero) writes none.

#### 23.2.4 (c) End and delete an active pairing

The same route on an **active** pairing. Until now it answered `409`
("the pairing with Bob is active; end it first"). Emptying an active
area would only make the friend upload everything again, so the one
removal that makes sense for an active pairing is to end it and delete at
once, with no grace period.

Body: as (b). `through` is required (for the shape of the request), but
it is **not** checked against held files. The removal takes the whole
area whatever it holds, so there is no subset for the binding to protect.
The burst rule applies (`confirm_burst`), and so does the override when
frozen.

In **one** `store.Update`:

1. Everything §22.3.1 writes for a local unpair (steps 1 to 5: `status
   = unpaired`, `by = me`, the sets drop the friend, set purges dropped,
   replace invite and candidate dropped, alerts cleared, `unpaired`
   started), with the same clock floor.
2. The approving write of (b): `approved_at = now`, `override_freeze`
   when the request carried it, and the drops of §22.3.5.

Then, as for (b): `deleteArea` (its re-check under the write sees `due`
by the rule above; its write appends the removal record with `kind:
"area"`, `pairing_ended: true`), the answer `{"deleted_bytes",
"partner"}`, events.
Then the normal unpair aftermath: `POST /v1/unpair` to the partner
(§22.3.2) and the removal notice (§23.2.5). The two are independent and
either may arrive first.

- **A pairing that never connected and stores nothing** is removed at
  once without grace, as §22.3.8. The route then answers `204`, writes
  no removal record and sends no notice (nothing was stored).
- **Undo is impossible** afterwards: `approved_at` is set (§22.3.7).
- **It ends the pairing both ways.** The storer's own sets stop going to
  that friend (set warning `no_offsite` where it applies). The storer's
  data on the friend's box stays there under the friend's grace period
  and hold, on the friend's clock: the friend decides about it, as after
  any unpair. The warning page and the CLI prompt say so (§23.2.8).
- A **blocked** pairing (§22.5.9) can be ended and deleted like any
  other active pairing.

#### 23.2.5 Telling the friend

**Every removal is reported**: (a) with or without an override, (b), and
(c). Automatic purges at the end of a hold, and the grace-end deletion,
are not reported: they are what the friend's own settings asked for, and
M7 already reports the deletion (`unpair.deleted`). Even an approval in
`until_approved` mode is reported. The friend chose to have the storer
approve, but an approval releases files that the friend's own box
deleted, and if that box was compromised, the friend must learn that
those files are gone.

**Removal record (storer, persisted, schema v7).** The storer appends
one record per removal to `pairings[].removals` (at most
`MaxRemovalRecords`, 8, newest last; the oldest is dropped when a ninth
arrives, with a Warn log if it had not been delivered):

```json
{"id": 3, "at": "2027-01-10T09:00:00Z", "kind": "held", "files": 12, "bytes": 48000000,
 "overrode": ["owner_freeze", "hold"], "pairing_ended": false,
 "notified_at": null, "notify": ""}
```

- `id`: `pairings[].removal_seq + 1`, and `removal_seq` is updated in
  the same write. Ids are strictly increasing per pairing and never
  reused, also after a record is dropped.
- `kind`: `"held"` for (a), `"area"` for (b) and (c).
- `files`, `bytes`: what was removed (for an area, its `UsedBytes`,
  held files counted once, §22.18 R9; `files` is the area's file count).
- `overrode`: the protections the removal went past, in this order, each
  at most once: `"owner_freeze"` (`frozen_by_partner_at` was set),
  `"storer_freeze"` (`frozen_here_at` was set), `"hold"` (some removed
  files were not yet due under the effective hold; for (a) in days mode
  this is always the case; in `until_approved` mode it is absent),
  `"grace"` (an area deleted before its `delete_at`, which is every (b)
  and (c)).
- `pairing_ended`: the pairing was unpaired when the record was written
  (true for every (b) and (c)).
- `notified_at`, `notify` (`""` | `"unsupported"`): the delivery state.
- A **delivered** record (`notified_at` set, or `notify`
  `"unsupported"`) is dropped 30 `HoldDay`s after its `at`. **An
  undelivered record is kept however old it is**, so that a friend
  whose box is offline or broken for longer than that is still told
  when it comes back (which is when the off-site copy matters most). It
  goes only when it is delivered, when a ninth record pushes it out
  (`MaxRemovalRecords`, with the Warn log), or with the pairing. While
  a record is undelivered the storer's page shows `removal_not_told`:
  "bwf keeps trying" on an active pairing; on a **blocked** pairing,
  that the friend cannot be told while blocked (the push skips a blocked
  pairing and a blocked box cannot fetch the report: unblock it, or
  tell the friend yourself); on an ended pairing whose area is deleted,
  the date the pairing's record is removed (the 30-day linger below).
  The automatic removal of an ended pairing's record because the partner
  said its data is gone (§22.3.6, first rule) waits while a removal
  record is still undelivered (`notified_at` zero, `notify` `""`), at
  most until the 30-day linger. `bwf unpair FRIEND --forget` and the web
  "Forget" then say "Bob has not been told yet that you removed his
  data" and go ahead when confirmed.

**Push: `POST /v1/removal` (storer → friend, control API version 1,
new).** While a record has `notified_at` zero and `notify` `""`, and the
partner is connected, the storer's manager sends each such record, oldest
first, **stopping at the first failure**, so that a higher id never
arrives before a lower one (which the friend would then ignore). It
sends at once after the write, on every connect, and after a
failure every `Timing.UnpairRetry` (30 s), doubling up to
`Timing.StatusPoll`. The body is the record without `notified_at` and
`notify` (at most 4 KiB). Answers:

- `200 {"id": n}`: `notified_at = now`.
- `404 unknown_api`, `405`, `501` (an M7 or older box): `notify =
  "unsupported"`. That record is not sent again. Later records are tried
  once each, so a friend that updates is told about later removals.
- anything else (`429 too_many` included), or no answer: retried.

The call is made while the pairing is active **and while it is
unpaired**, until the record is removed. The friend's control server
serves `/v1/removal` for unpaired pairings too.

**Fallback: the status report.** The storer's `GET /v1/status` answer to
that friend carries the current records, newest last:
`"removals": [ {id, at, kind, files, bytes, overrode, pairing_ended}, ... ]`
(at most 8; omitted when there are none). A friend whose push failed
learns about the removal from its next report. The report keeps carrying
a record after delivery, until the record is dropped, and the friend
ignores ids it has already seen. After a (b) or (c) deletion the status
answer is the M7 one (`repositories: []`, `unpair.deleted: true`) plus
`removals`.

**On the friend (the data owner).** One handler serves both the push and
the report, `receiveRemoval(pairingID, notice)`:

1. Validate. `id` must be from 1 to 2^53−1. `kind` must be `held` or
   `area`; an entry with another kind is ignored (a later version may add
   kinds). `files` and `bytes` must be ≥ 0. `overrode` entries that are
   not one of the four known values are dropped (never a refusal of the
   whole report). The push answers `400 bad_request` for a malformed
   body. The status client refuses a report with more than 8 entries
   (`ResponseError`, like the other bounds of §18.1).
2. If `partner_removal` exists with `id ≥ notice.id`: nothing changes.
   The push answers `200 {"id"}` (idempotent).
3. Otherwise, in one `store.Update`: `partner_removal = {id, at (the
   storer's, for display only), learned_at: now (this box's clock),
   kind, files, bytes, overrode, pairing_ended, dismissed_at: null}`.
   The same write queues **one notice** (`removed_my_data`, §23.12) for
   every configured destination in `alert_outbox`, and records the event
   (`hold` for kind `held`, `unpair` for `area`). **No other state
   changes.** The notice never unpairs, never marks data deleted, never
   starts or stops a mirror, and never enters a hold, grace or deletion
   rule. Those follow the M7 paths only (`POST /v1/unpair`, the report's
   `unpair`, a retired blob). (G5: no time sent by the partner enters
   any rule; `at` is only shown.)
4. The message is worded **by this box** from the fields. The storer
   sends no free text. Examples: "Bob removed 12 files (48 MB) of your
   data that Bob's box was holding after your box deleted them, although
   you had frozen it and before the hold ended. They cannot be put back."
   and "Bob removed all of your data from Bob's box (12.3 GB) and ended
   the pairing on DATE: your backup sets no longer have a copy there."
   Bob's name is this box's alias or display name for the pairing.
5. The friend's page shows the warning `removed_by_partner` (§23.12)
   until the user dismisses it (`POST
   /v1/partners/{ref}/removal/dismiss`, which sets `dismissed_at`), or 30
   `HoldDay`s after `learned_at`, or until the pairing is removed.

**Rate bound.** The friend accepts at most `MaxRemovalNoticesPerDay`
(4) new ids per pairing per `HoldDay` (counted in memory from the
`learned_at` of the ids accepted, so a restart can only let a few more
through). Beyond it a push answers `429 too_many` and changes nothing;
the sender retries it as any failure. A report's excess entries are
ignored, and the next report still carries them. So a partner can cause
at most 4 state writes and 4 notifications a day, and an honest storer's
notices (one per human action) are delayed, never lost while the record
lives.

A later notice with a higher id replaces `partner_removal` and sends its
own notice, so two removals are always two notifications. Only the
newest removal is kept on the friend. Earlier ones are in the event log
and in the notifications already sent.

**Trust.** The caller of `POST /v1/removal` is identified by its tunnel
address, as for every control call. It can only make claims about its
own storage of the answering box's data, and nothing it claims changes
any rule. A lying partner can cause a false notice and nothing more. A
partner that sends many notices sends at most one notification per id,
and the ids only grow, so each new notification needs a new id; the
rate bound above caps them at 4 a day per pairing. A storer
rolled back to older state may reuse lower ids; the friend ignores them
(a known gap, §23.17).

#### 23.2.6 Storage API

```go
package storage

// PurgeHeld removes, under holdMu and in batches, every held file of the
// area (every repository, .pending files excepted) whose held-since time
// is at or before through, whatever the HoldRule says (frozen, until
// approved, the hold period, the clock floor). It is the storer owner's
// explicit removal (contracts §23.2.2); the rule-based Purge is
// unchanged. The ledger subtracts each file whose remove succeeded; empty
// type and fan-out directories go as in Purge; the slot release check
// then runs with its own rules (no release while frozen).
func (r *Repo) PurgeHeld(ctx context.Context, through time.Time) (PurgeResult, error)
```

`PurgeResult` is the existing type (`Purged`, `PurgedBytes`, `Released`;
`NextPurgeAt` zero), plus (review round) `ByApproval` and
`ByApprovalBytes`: of `Purged`, the files a rule-based `Purge` removed
only because of the rule's `ApprovedThrough` (held "until approved", or
not yet due by the hold period). The hold pass reports them as a removal
(§23.2.2 step 6). They are zero for `PurgeHeld`. The area deletions (b) and (c) use the existing
daemon procedure (§22.3.5 steps 2 to 4). Storage gains nothing for them.

#### 23.2.7 Against an M7 partner

The removal itself is local, so all three work with an M7 friend. Only
the reporting differs.

| Removal | What an M7 friend learns |
|---|---|
| (a) held purge | nothing explicit. Its `POST /v1/removal` answers `404`, so `notify = "unsupported"`, and it ignores `removals` in the report. Its view of the hold shows fewer held files. The storer's page says "Bob's bwf cannot be told (older version); tell Bob yourself" |
| (b) delete now | as in M7: the report's `unpair.deleted: true` (shown as "your data on Bob's box was deleted") |
| (c) end and delete | as in M7 for an unpair followed by a deletion: `POST /v1/unpair` (its `unpaired` alert) and then `unpair.deleted: true` |

An M7 storer cannot override anything. A friend running this version
against an M7 storer sees M7 behaviour.

#### 23.2.8 Warnings and typed confirmation

**Typed confirmation** is the friend's name as this box shows it (the
alias, or else the display name), compared after trimming spaces at both
ends and ignoring case. It is required:

| Removal | Web UI | CLI |
|---|---|---|
| (a) without a freeze | admin password and typed name | typed name |
| (a) over a freeze | password, typed name and the ticked override box | typed name and `--override-freeze` |
| (b) | password and typed name (as M7), plus the override box when frozen | typed name; `--override-freeze` when frozen |
| (c) | password, typed name, and the override box when frozen | typed name; `--override-freeze` when frozen |

In the CLI the typed name is read from stdin after the prompt "Type
FRIEND's name to confirm:" (on stderr), or given with `--confirm-name
NAME`. `--yes` never replaces it; it remains accepted and skips nothing
else. A wrong name exits 1 ("not confirmed"). **While the burst alert is
on, `--confirm-name` is refused** (exit 1: "run bwf hold Bob approve
without --confirm-name to see the warning and type the name"), as M7
refused `--yes` then: a script must not pass the burst warning unseen.
The name typed at the prompt, after the warning was printed, confirms
the burst too (`confirm_burst: true`). The web page and the local API
are unchanged.

The local API takes no name. The typed name is a UI safeguard. The API's
own guards are `through`, `confirm_burst` and `override_freeze`.

**Warning texts** (web page and CLI prompt; they name the real values):

- Always, (a): "This deletes N held files (SIZE) of Bob's data on this
  box now. Bob's box deleted them earlier, perhaps deliberately, perhaps
  not. Once deleted they cannot be put back. Bob's box will be told."
- (b) and (c): "This deletes all of Bob's data on this box now (SIZE).
  Bob loses this off-site copy of his backups. If his own box fails
  before he makes another copy, his data may be lost. Bob's box will be
  told."
- (c) adds: "This also ends the pairing. Your backup sets stop going to
  Bob (list; sets left with no friend are named). Your data on Bob's box
  is kept or deleted by Bob's box under its own grace period. This
  cannot be undone."
- Over Bob's freeze: "Bob froze his data on this box on DATE. People do
  this when they think their own box was attacked. Make sure Bob agrees,
  or that Bob is gone for good."
- Over your own freeze: "You froze Bob's data on this box on DATE."
- While the burst alert is on: the M7 burst text with its checkbox
  (unchanged).

#### 23.2.9 Never stranded: every case

| Situation on the storer | The way out in bwf |
|---|---|
| active, frozen by the friend, friend gone | (a) for held files; (c) for everything |
| active, friend gone, not frozen | held files purge by the rule; (a) at once; (c) for everything |
| active, `until_approved` | approval (M7), or (a); (c) |
| ended, frozen by either side | (b) with the override |
| ended, `until_approved` | (b) (M7) |
| ended, replace candidate or invite, or an undo pending | (b): the approving write drops them (M7) |
| orphan sets of an active friend (definitions deleted, never purged) | (c) only. A per-set removal is an owner question (§23.17) |
| sets above a lowered set limit | kept and served (§23.5.3); (c) |
| set directories above `MaxSetsCeiling` (only a hand edit makes them) | not served; removed with the area by (b) or (c) |
| a crash during a deletion (`.deleting-*`, an approved area) | start-up reconciliation (§22.3.5 step 4), now including `override_freeze` |
| a pairing that never connected, area empty | removed at once (§22.3.8) |

Data on the **owner's** own box (`<data>/sets/<id>/repo`, `repo.fetch-*`)
is the owner's data on its own disk, not data on someone else's box, so
this rule does not cover it. It is unchanged.

### 23.3 Burst alert: a fixed amount and a 7-day window (item 2)

#### 23.3.1 Settings (all per box, 0 turns each off)

| Setting (`settings.alerts.*`) | Default | Range | Window | Applies to |
|---|---|---|---|---|
| `hold_burst_percent` (exists) | 20 | 0..100 | 24 h | each repository and the area |
| `hold_burst_bytes` (new) | 10 GiB (10 737 418 240) | 0, or 1 MiB..2^53−1 | 24 h | each repository and the area |
| `hold_burst_snapshots` (new) | 100 | 0..1 000 000 | 24 h | each repository only |
| `hold_burst_week_percent` (new) | 20 | 0..100 | 7 days | each repository and the area, **bytes only** |

The floors are unchanged (`holdBurstMinBytes` 16 MiB,
`holdBurstMinSnapshots` 3) and apply to both percentage rules.

#### 23.3.2 Condition

For a repository r, or for the area (sums over its repositories), with
this box's settings p (percent), B (bytes), S (snapshots) and w (week
percent):

```
24 h window (Timing.HoldBurstWindow):       mb, ms, mk = bytes, snapshot files, key files moved
                                            sb, ss     = served bytes, served snapshot files now
  pct24   = p > 0 and ( (mb >= 16 MiB and mb*100 > p*(sb+mb)) or (ms >= 3 and ms*100 > p*(ss+ms)) )
  bytes24 = B > 0 and mb >= B
  snaps24 = S > 0 and ms >= S                                     (repositories only, never the area)
  keys24  = (p > 0 or B > 0 or S > 0 or w > 0) and mk >= 1
7-day window (Timing.HoldBurstWeekWindow):  wb = bytes moved
  pct7    = w > 0 and wb >= 16 MiB and wb*100 > w*(sb+wb)

on = pct24 or bytes24 or snaps24 or keys24 or pct7
```

- **Same conditions, same edges.** `hold_burst_their_data` (storer, its
  own counts) and `hold_burst_my_data` (owner, the report's counts with
  **the owner's own** settings) stay the only two conditions, keyed by
  (condition, repository) as before. A burst found by any criterion
  turns the same alert on, and it clears only when no criterion holds. So
  each alert is started once and cleared once (§18.5), and everything
  that reads them is unchanged: `burst_here`, the approval's and the
  removals' `confirm_burst`, `burstActive`, the unpair rule that keeps
  them (§22.3.1 step 5).
- **The key-file rule** stays on while **any** burst setting is above 0.
  All four at 0 turns every burst alert off, as `hold_burst_percent` 0
  did. (Before, the key rule followed only `p`. A user who turns the
  percentage off because of false alarms keeps key detection.)
- **Messages** name the first criterion that holds, in the order keys,
  pct24, bytes24, snaps24, pct7: the M7 texts for keys and pct24; "Bob's
  box deleted 12.4 GB of backup set 0d3c5e7a on this box within 24 hours
  (the alert amount is 10 GiB)."; "... 140 snapshot files of backup set
  0d3c5e7a within 24 hours (the alert count is 100)."; "... 23 % of its
  data on this box within 7 days (6.1 GB)." Each continues with the M7
  sentence about how long the files are held and how to freeze. The
  owner's texts follow §21.7 the same way.

#### 23.3.3 Why the 7-day window counts bytes only (decision; for the owner)

With bwf's default retention (`keep-daily 7, weekly 4, monthly 12,
yearly 3`) and a daily backup, about 6 or 7 snapshot files are forgotten
every week while about 22 to 25 are kept. That is 6/29 to 7/31, so 21 %
to 24 % of the snapshot files leave within any 7 days in normal use,
above the 20 % default (and above the floor of 3). A snapshot criterion
on the week window would therefore be on **all the time** on a default
box. The week window counts **bytes** only: a weekly prune removes only
data that no kept snapshot references, normally a small share. Snapshot
deletion is still covered within 24 hours (pct24, snaps24) and by the
key rule. If the owner wants a week snapshot criterion, it needs its own
percentage (50 % or more) and is an additive change (§23.17).

The 24-hour `hold_burst_snapshots` default of 100 stays above what bwf's
own retention forgets in a day. An hourly schedule with `keep-daily`
forgets about 23 snapshots per set per day. It counts **per repository
only**: an area with five hourly sets forgets over 100 a day in normal
use. A bring-your-own repository with its own frequent schedule can
exceed 100 a day; the user then raises or turns off the setting
(§23.17).

#### 23.3.4 Storer counts and the report

- The storer keeps a second set of window counters per repository for
  `Timing.HoldBurstWeekWindow` (7 days): bytes only, 24 buckets of
  window/24 (7 h in production). They are rebuilt at `Add` from the held
  files' times, like the 24-hour window (§21.7). Files purged or put
  back within the window drop out (a smaller count, never a false
  alert). `storage.HoldRule` gains `WeekWindow time.Duration`.
  `storage.RepoStatus` and `AreaStatus` gain `WeekMovedBytes int64`.
- `GET /v1/status`: `hold` gains `"week_window_s": 604800,
  "week_moved_bytes": n`, and each `repositories[]` entry gains
  `"week_moved_bytes": n`. **A `week_window_s` above 0 is the
  capability.**
- The absolute triggers (bytes24, snaps24) need only fields that M5b
  slice 3 already reports (`moved_bytes`, `moved_snapshots`).

#### 23.3.5 Against an M7 partner

- **M7 storer, new owner:** the report has no `week_window_s`, so the
  owner does not evaluate pct7 for that partner. The other criteria use
  the M7 fields. Nothing is "unknown" that M7 knew, and no alert clears
  because of the missing field.
- **New storer, M7 owner:** the M7 owner ignores the new fields and
  evaluates its own 24-hour percentage as before.

#### 23.3.6 Known gaps after this change (replaces §21.7's paragraph)

The fixed amount closes most of the dilution gap. Junk objects can
inflate the base of a percentage, but not lower a fixed amount: deleting
more than 10 GiB, or more than 100 snapshot files of one repository,
within a day alerts whatever the base. The week window closes most of
the pacing gap: deleting a little every day adds up within 7 days. What
is left: deleting less than the fixed amounts per day **and** less than
the week percentage of an inflated base per week; deleting snapshot files
slowly (fewer than 3 a day, or below the 24-hour percentage, and below
100 a day). The hold itself still holds in every case.

### 23.4 The first hold value learned applies at once (item 3)

> **Superseded by §25.6:** `Learn` is removed; the first-data window replaces this rule.

**Rule.** For the `theirs` record only (the partner's setting as learned
on this box, §21.2):

```
learn(theirs, v, t):            # replaces change(theirs, v, t) for POST /v1/hold
  if not theirs.known:          # the first value this box ever learned from the partner
      theirs.value, theirs.since, theirs.pending, theirs.known = v, t, null, true
  else:
      change(theirs, v, t)      # C1..C3 as before
```

- The first value applies at once, whether it is shorter, longer, equal
  or `until_approved`. The effective hold is still `longer(mine,
  theirs)`, so the storer's own setting stays the floor.
- **Migrated pairings: no change.** A record with `known: true` (learned
  under S3 or M7), including one with a pending shortening from its
  first push, keeps that pending change and its date. A record with
  `known: false` (the partner never pushed: a partner older than S3, or
  a pairing that has not connected since S3) gets the new rule at its
  first push.
- **`known` is never reset.** A confirmed replace keeps `hold` whole
  (§22.5.5), and an unpair, an undo, a resume, a block or a migration do
  not touch it. So a replacement box, or a box that comes back, can never
  get a second "first" value that applies at once. A new pairing (after
  removal) starts with `known: false`, as any new pairing does.
- **Alice's replacement box** (§22.5.6) has a new pairing record whose
  `theirs` is unknown, so the friend's first push applies there at once.
  That record is about the friend's data on the new box, which starts
  empty.
- The event says "Bob's box asks to hold deletes for 7 days; this applies
  here now (the first value it sent)." No `hold_shortening` alert starts
  for a first value.
- Go: `(*state.HoldRecord).Learn(v HoldValue, t, approvedAt time.Time,
  day time.Duration) bool` (true when something changed); the daemon's
  `POST /v1/hold` handler calls it instead of `Change`. `Change` itself
  is unchanged and still used for `mine`.
- No wire change. Against an M7 partner: the rule is purely local. An M7
  storer applies its own (delayed) rule to our first value. A new storer
  applies this rule to an M7 owner's first push.

**G2 (§21.2) gains one exception:** "... no single compromised box can
shorten what the other box applies faster than that, **except** that the
first value a box learns from its partner replaces the assumed default
(30 days) at once (§23.4). The applying box's own setting still bounds
the effective hold from below."

**Not solved by this rule (for the owner, §23.17):** a new pairing where
**both** users pick 7 days still applies 30 days for 30 days. Each box's
own `mine` starts at 30 when the pairing is stored, and the user's change
to 7 is a shortening of `mine`, delayed by C3 on the box that applies it.
The effective hold is the longer of the two, so it stays 30 until that
delay ends.

**When the rule takes effect in practice (review finding; for the owner,
§23.17).** Each box pushes its own `mine` to the partner at the first
report after connecting (§21.3.4), and `mine` starts at the default 30
days. So on a pairing made between two current boxes, the first value
the storer learns is that **untouched default**, pushed within seconds
of the first connection, before either user can choose anything. The
user's first real choice is then a later change and follows C1..C3: a
first choice of 14 days waits 30 days. The rule changes the outcome
only when the first push carries a chosen value, which happens when:

- the partner could not take a push before (a box older than S3 that
  is updated, as in `TestFirstHoldValueAfterUpgrade`, or a pairing
  migrated with `known: false`);
- the owner's box changes its setting before the pairing first
  connects (Bob's box offline after pairing);
- Alice's replacement box (above).

Making the user's first *choice* count (for example, not setting `known`
from a push of the untouched default, or marking `mine` as chosen on the
wire) would leave an at-once shortening open to the source box for as
long as its user has not chosen, possibly for ever; that weakens "the
source box still cannot shorten a hold" beyond the first-value exception
as approved, and needs a state field and a wire flag. It is not built.
E2E scenario 7 (§23.15) therefore checks only a lengthening and the M7
storer; the daemon test `TestFirstHoldValueAfterUpgrade` checks a first
value of 7 days that applies at once (and fails with `Change`).

### 23.5 Set limit per friend (item 4)

#### 23.5.1 Values

| Name | Value | Meaning |
|---|---|---|
| `settings.max_sets_per_friend` | default 64, range 1..1024 | the most set repositories this box accepts **per friend** (the `default` repository is extra) |
| `storage.MaxSetsCeiling` (copied as `state.MaxSetsPerFriendCeiling`, `control.MaxRepositoriesCeiling` = 1 + it) | 1024 | hard bound: no area serves more set repositories, and no status answer lists more than 1025 entries |
| `storage.LegacyMaxSets` (copied as `state.LegacySetsPerFriend`) | 15 | what an M5b..M7 box accepts and can see |
| `control.LegacyMaxRepositories` | 16 | what an M5..M7 status client accepts |
| `state.MaxSets` | 64 (unchanged) | the most sets one box defines |

`state.MaxSetsPerPartner` and `storage.MaxSetsPerPartner` (15) are
deleted. Their uses move to the names above.

#### 23.5.2 The storer: capability and effective limit

The storer must never let an area grow past what its owner's software
can see in a status answer: an M7 client refuses the **whole** answer
above 16 entries or 64 KiB. So the caller says what it can see.

- **Request:** a new client always calls `GET /v1/status?max_repositories=1025`.
  An M5..M7 server ignores the query (it routes on the path only), so
  this is additive.
- **Storer:** per pairing, in memory, `callerMax` = the value of the last
  status request from that partner, clamped to 16..1025. Absent,
  malformed or not yet seen in this run: 16. It is updated on **every**
  status request, so a partner that goes back to an older version is
  treated as older from its next poll.
- **Effective set limit** for the partner's area:
  `L = min(settings.max_sets_per_friend, callerMax − 1)`. So an M7 owner
  gets at most 15, whatever the setting.
- **Status answer:** `max_sets: L` (the existing field, meaning
  unchanged: how many set repositories the answering box stores for the
  caller). The listing has `default` first, then the served sets sorted
  by id, **at most `callerMax` entries**. Entries cut from a listing can
  only exist after a rollback (§23.8.3) or a partner downgrade; they are
  logged at Warn once per run.
- **Size:** the worst-case entry (every field at its maximum, 16 corrupt
  object names) is about 1.9 KB. 16 entries are about 30 KB, inside M7's
  64 KiB. 65 entries are about 125 KB, which is **more than M7's
  64 KiB**. 1025 entries are about 1.9 MiB. The new client accepts up to
  **4 MiB** (`maxStatusBody = 4 << 20`) and up to 1025 entries. A unit
  test builds the worst-case answer for 1025 entries and checks that it
  fits.
- **Storage:** `storage.Policy` gains `MaxSets int`: the area may
  **create** a new set while it has fewer than `MaxSets` (0 means
  `LegacyMaxSets`). The daemon sets it to L with `SetPolicy`, at `Add`
  and whenever L changes (a setting change, or a status request with
  another `callerMax`). The `403` text becomes "bwf: this box already
  stores N backup sets for you, the most it accepts" with N = L.

#### 23.5.3 The limit gates creation only

- `Add` serves every valid set directory up to `MaxSetsCeiling`
  (§19.5.3 with 1024 instead of 15; any beyond it, which only a hand edit
  can make, are logged and not served). Lowering the setting, or an
  older caller, never stops serving a set that exists, so lowering
  strands nothing.
- An area with more sets than L keeps all of them. It accepts no new set
  until it has fewer than L. Its `max_sets` (L) is then below the number
  of sets listed, and both boxes show the `sets_over_limit` warning
  (§23.12).
- A change of the setting applies at once (`SetPolicy` on every area).
  The partner learns the new `max_sets` at its next poll.

#### 23.5.4 The owner: per-friend check

The owner's `state.Validate` cannot see a report, so it enforces only
bounds: `len(SetsFor(p)) ≤ MaxSets` (64, always true) and no longer a
per-friend 15. The rule "at most 15 `all_friends` sets" is deleted:
`all_friends` sets are bounded by `MaxSets`. Everything that depends on
the friend is the daemon's check on set create, edit and adopt
(`checkPerFriendCap`, §19.5.3), with the friend's limit taken from:

1. the friend's last report in memory: `max_sets` (an M7 friend sends
   15; a friend older than M5b sends none and stores no sets, as since
   M5b);
2. otherwise `pairings[].partner_max_sets`, the last `max_sets` this box
   saw, persisted whenever a report changes it (schema v7);
3. otherwise 15 (`state.LegacySetsPerFriend`), what every box since M5b
   accepts.

For a friend named in `destinations`: `|SetsFor ∪ reported| ≤ limit`,
as in M5b. For an `all_friends` set the check is **advisory only**: the
set is accepted, and a friend over its limit refuses it (`403`) and shows
`set_limit` on that destination alone (S2's behaviour, unchanged). That
also covers friends paired later. Messages: "Bob's box accepts at most N
of your backup sets and already holds M (a deleted set counts until its
copy there is purged: bwf set purge)". The mirror may skip creating a set
on a friend whose report shows it at its limit, and show `set_limit`
without trying. The storer's `403` stays the final word.

**The task's "an M7 partner that does not advertise it is treated as
15":** an M7 partner does advertise it. `max_sets` exists since M5b, and
M7 sends 15 (`daemon/health.go`). A report **without** `max_sets` comes
from a box older than M5b, which stores no sets. That meaning is kept;
reading a missing field as 15 would send sets to a box that cannot store
them. Rule 3 above applies 15 only when nothing is known (§23.17).

#### 23.5.5 Bounds that were sized for 16 repositories

Re-derived from the ceiling (their_data side: up to 1 + 1024 repositories
per pairing; my_data side: up to 1 + 64):

| Constant | Was | Becomes |
|---|---|---|
| `control.MaxRepositories` (client check) | 16 | `MaxRepositoriesCeiling` 1025; `LegacyMaxRepositories` 16 stays for the storer's listing to an older caller |
| `control.maxStatusBody` | 64 KiB | 4 MiB |
| put-back `repositories` list (control `POST /v1/hold/put-back`, 4 KiB body) | ≤ `MaxRepositories` (16) | `control.MaxPutBackRepositories` = 16 (unchanged in effect). The owner's daemon sends a longer selection in batches of 16; an empty list still means all |
| `state.MaxScrubRecords` | 16 | 1025 |
| `state.MaxInitializedSeen` | 32 | 1090 (1025 + 65) |
| `state.MaxActiveAlerts` | 64 | 4457 = 4 × 1025 (their_data conditions per repository: quota, not_initialized, scrub_corrupt, hold_burst) + 5 × 65 (my_data: snapshot_old, quota, not_initialized, scrub_corrupt, hold_burst) + 32 (pairing-wide). The builder recounts the per-repository conditions in `internal/alert` and sets the constant from the count, with a test that derives it the same way |
| `state.MaxSetPurgesPerPairing` | 16 | 1024 |
| scrub corrupt names kept per pairing | 64 per repository (no pairing bound) | 64 per repository **and at most 1024 per pairing** (new `state.MaxScrubCorruptObjectsPerPairing`); the names are kept in repository order (the area's order: "default", then the sets by id) up to the bound, and beyond it a record keeps its counts only (`recordScrub` cuts both the stored records and the in-memory ones the same way, so an unchanged pass is not written again). `last_pass_at` is not cleared for the cut (that would make scrub pass the same repositories again and again); §21.8.4's reset when a listed name is repaired and the list empties applies as before. Without this bound one pairing's scrub records could reach about 5 MB of `state.json` |

Other places that assume 15 or 16, which the builder updates (`grep -rn
'MaxSetsPerPartner\|MaxRepositories\|\b15\b\|\b16\b'`):
`daemon/sets.go` (`checkPerFriendCap` and its messages),
`daemon/alerts.go` (comments "at most 16"), `daemon/health.go`
(`MaxSets: storage.MaxSetsPerPartner`), `storage/storage.go`,
`storage/repo.go` (the cap at `Add`, `addSet`, the `403` text),
`storage/ledger.go` (comment), `control/status.go`, `control/hold.go`
(put-back check), `state/sets.go`, `state/runs.go`, the `set_limit` and
`set_limit_reached` texts ("until deletion is supported" is out of date
since S3), web templates and CLI usage text that say 15, and the tests
listed in §23.15.

#### 23.5.6 Against an M7 partner

| Storer | Owner | Result |
|---|---|---|
| new | M7 | the owner sends no `max_repositories`, so L ≤ 15, `max_sets` ≤ 15 and at most 16 entries (the body stays under 64 KiB). The M7 owner's own cap is 15 anyway |
| M7 | new | the storer ignores the query and reports `max_sets: 15` with at most 16 entries. The new owner uses 15 for it |
| new | new | L = min(setting, 1024); up to 1025 entries, up to 4 MiB |

### 23.6 Configurable forwarder base port and alert thresholds (item 5)

#### 23.6.1 What the code had (finding, for the owner)

- The plan §10 thresholds **are already settings**:
  `settings.alerts.unreachable_after_s` (default 3 days) and
  `snapshot_max_age_s` (default 7 days, also used by the per-set
  `backup_old` alert). They have been in the local API, `bwf settings
  --alert-unreachable` / `--alert-snapshot-age` and the web UI's alert
  form since M5/M6. What is missing is only a `bwfd` flag and environment
  variable.
- The one **fixed** 7-day alert threshold in the code is the grace-ending
  lead, `graceLeadDays = 7` (`daemon/lifecycle.go`, §22.2): the
  `grace_ending_*` alerts start that long before an ended pairing's data
  is deleted. It becomes the setting `alerts.grace_ending_lead_days`.
  (`lingerDays` 30 and `replaced_recently` 30 days are not alert
  thresholds and stay fixed.)
- The forwarder base port is the constant `state.FirstForwarderPort =
  8431`, used only by `State.NextForwarderPort` when a pairing is made.

#### 23.6.2 Settings

| Setting | Default | Range | Effect |
|---|---|---|---|
| `forwarder_first_port` (new, top level) | 8431 | 1024..65535 | the lowest port tried for a **new** pairing's forwarder. Existing pairings keep their persisted `forwarder_port`, so their repository URLs (`rest:http://127.0.0.1:8431/`) stay valid. `NextForwarderPort(base, skip)` returns the smallest free port ≥ base that no pairing uses and that is not the web UI's TCP listen port (whatever its address: `:8420` covers loopback). If none is free up to 65535: `409` "no free forwarder port from N; choose a lower first port" |
| `alerts.unreachable_after_s` (exists) | 259200 (3 d) | as §18.4 | unchanged |
| `alerts.snapshot_max_age_s` (exists) | 604800 (7 d) | as §18.4 | unchanged |
| `alerts.grace_ending_lead_days` (new) | 7 | 1..365 | the `grace_ending_*` lead, in `HoldDay` units. It cannot be 0: the grace alerts cannot be turned off (§22.9) |
| `max_sets_per_friend` (new, top level) | 64 | 1..1024 | §23.5 |
| `alerts.hold_burst_bytes`, `_snapshots`, `_week_percent` (new) | | | §23.3.1 |

#### 23.6.3 `bwfd` flags and environment variables

The precedence of §11.1 holds: a flag wins over its variable, which wins
over the stored setting, which wins over the default. **Flags and
variables never change `state.json`.**

| Flag | Variable | Value | Overrides |
|---|---|---|---|
| `--forwarder-port N` | `BWF_FORWARDER_PORT` | 1024..65535 | `forwarder_first_port` |
| `--alert-unreachable D` | `BWF_ALERT_UNREACHABLE` | a duration as the CLI's (`3d`, `36h`, `0` = off) | `alerts.unreachable_after_s` |
| `--alert-snapshot-age D` | `BWF_ALERT_SNAPSHOT_AGE` | as above | `alerts.snapshot_max_age_s` |
| `--alert-grace-lead DAYS` | `BWF_ALERT_GRACE_LEAD` | 1..365 | `alerts.grace_ending_lead_days` |

- An invalid value is a usage error (exit 2, naming the flag or variable
  and the range), checked through `daemon` helpers as the ACME flags are
  (§21.16 item 20).
- `daemon.Config` gains `ForwarderFirstPort *uint16`, `AlertOverrides
  struct{ UnreachableAfter, SnapshotMaxAge *time.Duration; GraceLeadDays
  *int }` and their sources (`"flag"` | `"env"`). The daemon reads every
  threshold through one function (`d.alertSettings()`) that applies the
  overrides to the stored settings.
- **A port chosen while `--forwarder-port` is set is persisted with its
  pairing** (it is that pairing's port), so it stays after the flag is
  removed. The flag changes only where the search for new pairings
  starts in this run.
- `GET /v1/settings` answers the **values in force** and a GET-only
  `"overridden": ["forwarder_first_port", "alerts.unreachable_after_s",
  ...]` (the JSON paths set by a flag or a variable in this run, as
  `ACMESettings.Overridden`). A `PUT` of an overridden field stores the
  value and answers `200`; the value in force is still the override, and
  the answer lists the field in `overridden`. `bwf settings` then prints
  "stored; bwfd's --alert-unreachable applies until it is removed". The
  web form shows the same note under the field.
- No flags are added for the burst settings or the set limit. They are
  settings with CLI and web fields, as the decision asks.

#### 23.6.4 Against an M7 partner

These settings are local. No wire change.

### 23.7 Wire changes (all additive; control API version 1)

| Where | Change | Older reader |
|---|---|---|
| `GET /v1/status` request | query `max_repositories=1025` (§23.5.2) | ignored by M5..M7 |
| `GET /v1/status` answer | `max_sets` is now the effective limit L (meaning unchanged); up to 1025 entries for a caller that asked; top level `removals` (≤ 8, §23.2.5); `hold.week_window_s`, `hold.week_moved_bytes`; per entry `week_moved_bytes` (§23.3.4) | ignores the new fields; never gets more than 16 entries |
| `POST /v1/removal` (new) | storer → friend; body the record of §23.2.5; `200 {"id"}`, `400 bad_request`, `403 unknown_peer`, `405`, `413`, `503 unavailable` (state not written); served for active and unpaired pairings | `404 unknown_api` (sender: `notify = "unsupported"`) |
| Pairing message, endpoint blob, rendezvous | none | — |

```go
package control

const (
    LegacyMaxRepositories  = 16
    MaxRepositoriesCeiling = 1025 // 1 + storage.MaxSetsCeiling (copied; a test compares)
    MaxPutBackRepositories = 16
    MaxRemovals            = 8
    RemovalHeld, RemovalArea = "held", "area"
    OverrodeOwnerFreeze, OverrodeStorerFreeze, OverrodeHold, OverrodeGrace =
        "owner_freeze", "storer_freeze", "hold", "grace"
)
type RemovalNotice struct {
    ID           int64     `json:"id"`
    At           time.Time `json:"at"`       // the storer's clock; display only
    Kind         string    `json:"kind"`
    Files        int64     `json:"files"`
    Bytes        int64     `json:"bytes"`
    Overrode     []string  `json:"overrode"` // unknown values dropped by the reader
    PairingEnded bool      `json:"pairing_ended"`
}
// StatusResponse gains  Removals []RemovalNotice `json:"removals,omitempty"`
// HoldReport gains      WeekWindowS, WeekMovedBytes int64 (json week_window_s, week_moved_bytes; omitempty)
// RepoStatus gains      WeekMovedBytes int64 `json:"week_moved_bytes,omitempty"`
// ServerConfig.Status becomes  func(pairingID string, maxRepositories int) (StatusResponse, error)
// ServerConfig gains    Removal func(pairingID string, n RemovalNotice) error   // nil: 404 unknown_api
func (c *Client) Removal(ctx context.Context, partner netip.Addr, version int, n RemovalNotice) error
// Client.Status sends ?max_repositories=MaxRepositoriesCeiling and accepts up to 4 MiB and 1025 entries.
```

The client refuses a status with more than `MaxRemovals` removals, a
removal with a negative count or an id outside 1..2^53−1, or a negative
`week_*` field (`ResponseError`). It drops entries of unknown `kind` and
unknown `overrode` values. The server answers `400` to a push with any
of these faults, an unknown `kind` included (a push names one removal),
and drops unknown `overrode` values.

### 23.8 State schema v7

**Decision: this work takes v7.** v7 grows additively only within this
work and its review, and is frozen when it is done.

#### 23.8.1 New fields

```jsonc
"settings": {
  "max_sets_per_friend": 64,                  // 1..1024
  "forwarder_first_port": 8431,               // 1024..65535
  "alerts": { "...": "as v6",
    "hold_burst_bytes": 10737418240,          // 0, or 1 MiB..2^53-1
    "hold_burst_snapshots": 100,              // 0..1000000
    "hold_burst_week_percent": 20,            // 0..100
    "grace_ending_lead_days": 7 }             // 1..365
},
"pairings": [{ "...": "as v6",
  "partner_max_sets": 0,                      // owner side: last max_sets in the partner's report; 0 = never seen
  "removal_seq": 0,                           // storer side: last removal id used
  "removals": [],                             // storer side, at most 8 (§23.2.5)
  "partner_removal": null,                    // owner side: the newest notice learned (§23.2.5)
  "unpair": { "...": "as v6", "override_freeze": false }
}]
```

`partner_removal`: `{"id", "at", "learned_at", "kind", "files", "bytes",
"overrode": [], "pairing_ended", "dismissed_at"}` (`dismissed_at`
omitted while zero).

Go: `Settings.MaxSetsPerFriend int`, `Settings.ForwarderFirstPort
uint16`; `AlertSettings.HoldBurstBytes, HoldBurstSnapshots int64`,
`HoldBurstWeekPercent, GraceEndingLeadDays int`. In a state built in
code, 0 means the default for `MaxSetsPerFriend`, `ForwarderFirstPort`
and `GraceEndingLeadDays`, which cannot be 0 on disk (as
`UnpairGraceDays` does); for the burst settings 0 means off, as for
`HoldBurstPercent`. `Pairing.PartnerMaxSets int`,
`Pairing.RemovalSeq int64`, `Pairing.Removals []Removal`,
`Pairing.PartnerRemoval *PartnerRemoval`; `Unpair.OverrideFreeze bool`.
`Clone` copies the new slice and pointer.

Constants: `SchemaVersion = 7`, `DefaultMaxSetsPerFriend = 64`,
`MaxSetsPerFriendCeiling = 1024`, `LegacySetsPerFriend = 15`,
`DefaultHoldBurstBytes = 10 << 30`, `MinHoldBurstBytes = 1 << 20`,
`DefaultHoldBurstSnapshots = 100`, `MaxHoldBurstSnapshots = 1_000_000`,
`DefaultHoldBurstWeekPercent = 20`, `DefaultGraceEndingLeadDays = 7`,
`MaxRemovalRecords = 8`, `MaxScrubCorruptObjectsPerPairing = 1024`, and
the bounds of §23.5.5. `FirstForwarderPort` is renamed
`DefaultForwarderFirstPort` (8431).

#### 23.8.2 `Validate` adds

- The ranges of §23.6.2 and §23.3.1.
- `removals`: at most 8; ids strictly increasing and each ≤
  `removal_seq`; `kind` and `overrode` from their sets (`overrode`
  without duplicates); counts ≥ 0; `at` set.
- `partner_removal`: id ≥ 1, `kind` and `overrode` as above (it only
  ever holds known values: the reader drops the others),
  `learned_at` set.
- `unpair.override_freeze` only together with `unpair.approved_at`.
- `partner_max_sets` 0..1024.
- The per-friend rules of §23.5.4 (the 15s are gone).
- The new bounds of §23.5.5.

#### 23.8.3 Migration v6→v7, rollback, fixture

- `migrations[5] = migrateV6toV7`. Settings get the defaults above,
  except that a file with `hold_burst_percent: 0` (the user turned burst
  alerts off) gets `hold_burst_bytes`, `hold_burst_snapshots` and
  `hold_burst_week_percent` 0 too, so that neither the new triggers nor
  the key rule come back on.
  Every pairing gets `partner_max_sets: 0`, `removal_seq: 0`,
  `removals: []` and `partner_removal: null`. Every `unpair` gets
  `override_freeze: false`. **Hold records are not touched** (§23.4:
  `known: true` records keep their value and pending change). Nothing
  else changes. The store keeps `state.json.v6.bak` (written atomically,
  never replaced, as §9.4). Older files migrate through every step and
  keep only the backup of their own version.
- **Rollback to M7:** put `state.json.v6.bak` back. What is lost: the new
  settings (the M7 defaults apply again: 15 sets per friend, 8431, the
  fixed 7-day lead, burst at 20 %/24 h only), removal records and
  partner removals, and `override_freeze`. An approved area that was
  frozen is then kept until the freeze ends, as in M7; do the removal
  again after updating. **M7 serves at most 15 set repositories per
  area** (it logs the rest and does not serve them). Sets above 15 then
  stay on disk unserved, still count against the quota, and the owner's
  mirror to them gets `404`/`403`. Remove those friends' extra sets
  before rolling back, or do not roll back a storer with more than 15
  sets per friend. An M7 owner box refuses a status above 16 entries,
  but a new storer never sends it one (§23.5.2).
- **Fixture from a real M7 bwfd:** build `bwfd`, `bwf` and
  `bwf-rendezvous` from commit `9ad306d` (M7 and its review, before any
  §23 code) in a temporary `git worktree` outside the repository. Run a
  loopback rendezvous and **three** daemons A, B and C (own `--data`
  under `/tmp/bwf-fixture/`, fixed UDP ports `--udp-port 47011`, `47012`
  and `47013`, each with `bwf settings --manual-endpoint LAN_IP:PORT`
  (the machine's own LAN address) while pairing and cleared again before
  stopping, `BWF_TEST_FAST_TIMERS=1`
  and **no** `BWF_TEST_HOLD_DAY` (a short day would promote the pending
  shortening and end C's grace before the copy), `--web 127.0.0.1:0` on A, `BWF_RESTIC`, and
  the environment `USER=bwf`, `HOME=/tmp/bwf-fixture/home`; display
  names set explicitly to "Box A", "Box B" and "Box C" before pairing,
  because the default display name contains the host name). Pair A–B and
  A–C. On A: create the household key and a set going to B, and run a
  backup with restic 0.18.0 so that `sets[].run` and `run.mirrors` are
  written. Have B set its hold for A to 14 days and A set 60 days (so
  that one side has `known: true` with a pending shortening). Freeze A's
  data on B from A. Set an alert webhook on `example.invalid` and an
  SMTP password, and the web admin password. Unpair C from A (an
  `unpair` record within grace). Stop everything. Copy A's `state.json`
  to `internal/state/testdata/state-v6-m7.json` and B's to
  `state-v6-m7-storer.json`. Grep both for the development machine's
  host name, user name and home path (none may appear). Remove the
  worktree and stop every process started. Restic repositories are not
  committed. If any ever are, their key files carry a host and user name
  in plain text, so they need `restic --host box-a` and `USER=bwf`.
  *(Builder's fix: the recipe first said `--udp-port 0`. Through a
  loopback rendezvous the daemons observe only 127.0.0.1, which a
  production `bwfd` refuses as a peer address, so nothing connected (and
  C was removed as never connected). Fixed ports with a manual endpoint
  on the LAN address connect; the endpoint is a setting in
  `state.json`, so it is cleared before the copy.)*
  `TestV6StateFileMigrates`: loads as v7; the `.v6.bak` equals the input
  byte for byte (0600); keys, pairings, sets, runs, mirrors, the
  household key, the web admin hash, both alert secrets (compared with
  `Reveal`), the hold records (value, since, pending, known) and the
  unpair record are unchanged; the new fields have the defaults; it is
  written back as v7; a second open makes no new backup. The older
  fixture tests now expect v7. The §9.4 framework test pretends schema
  8.

### 23.9 Local API

#### 23.9.1 Types (`internal/localapi`)

```go
// Settings gains (PUT: nil = unchanged; GET: the values in force)
MaxSetsPerFriend   *int     `json:"max_sets_per_friend,omitempty"`
ForwarderFirstPort *uint16  `json:"forwarder_first_port,omitempty"`
Overridden         []string `json:"overridden,omitempty"` // GET only (§23.6.3)
// AlertSettings gains
HoldBurstBytes       *int64 `json:"hold_burst_bytes,omitempty"`
HoldBurstSnapshots   *int64 `json:"hold_burst_snapshots,omitempty"`
HoldBurstWeekPercent *int   `json:"hold_burst_week_percent,omitempty"`
GraceEndingLeadDays  *int   `json:"grace_ending_lead_days,omitempty"`

// HoldApprove and DeleteNowRequest gain
OverrideFreeze bool `json:"override_freeze,omitempty"`

type RemovalView struct {           // one removal record, storer side
    ID           int64     `json:"id"`
    At           time.Time `json:"at"`
    Kind         string    `json:"kind"`     // "held" | "area"
    Files        int64     `json:"files"`
    Bytes        int64     `json:"bytes"`
    Overrode     []string  `json:"overrode"` // never null
    PairingEnded bool      `json:"pairing_ended"`
    Notified     string    `json:"notified"` // "yes" | "pending" | "unsupported"
}
type PartnerRemovalView struct {    // friend side: what the partner removed of ours
    ID, Kind, Files, Bytes, Overrode, PairingEnded  // as above
    At          time.Time `json:"at"`         // the partner's clock, display only
    LearnedAt   time.Time `json:"learned_at"`
    DismissedAt time.Time `json:"dismissed_at,omitzero"`
    Message     string    `json:"message"`    // worded by this box (§23.2.5 step 4)
}
// Partner gains
Removals         []RemovalView       `json:"removals"`                     // never null
RemovedByPartner *PartnerRemovalView `json:"removed_by_partner,omitempty"`
// HoldActionResult and DeleteNowResult gain
Overrode []string `json:"overrode,omitempty"`
// HoldArea gains WeekMovedBytes, WeekWindowS int64 (json week_moved_bytes, week_window_s)
// RepoStatus (both sides) gains week_moved_bytes
// their_data gains max_sets (L) and max_sets_reason ("" | "older_partner": L is 15 because the partner's bwf is older)
// UnpairView.CanDeleteNow: true whenever unpaired and not deleted (also while frozen: the UI then asks for the override)
```

No new top-level `Partner` key contains `liveness`, `my_data` or
`their_data` (the §18.4 invariant holds).

#### 23.9.2 Routes

| Method and path | Body | Answer | Notes |
|---|---|---|---|
| `POST /v1/partners/{ref}/hold/approve` | `HoldApprove` + `override_freeze` | `HoldActionResult` | §23.2.2; `409` frozen without the override; `409` burst without `confirm_burst` |
| `POST /v1/partners/{ref}/unpair/delete` | `DeleteNowRequest` + `override_freeze` | `DeleteNowResult`; `204` when (c) removed a never-connected empty pairing | §23.2.3 (unpaired), §23.2.4 (**active: ends and deletes**); was `409` on an active pairing |
| `POST /v1/partners/{ref}/removal/dismiss` | `{}` | `Partner` | friend side; `404` when there is no partner removal |
| `GET`/`PUT /v1/settings` | the fields of §23.9.1 | `Settings` | `400` out of range, naming the field and the range |

Unknown keys in these bodies are refused (`400`), as the hold and
lifecycle bodies are. `localapi.Client`: `ApproveHold` and `DeleteNow`
take the new field; new `DismissRemoval(ref)`.

### 23.10 CLI (`cmd/bwf`)

| Command | Behaviour |
|---|---|
| `bwf hold FRIEND approve [--override-freeze] [--confirm-name NAME]` | prints what is released and §23.2.8's warnings (the burst warning too, if on), then asks for the typed name (§23.2.8). Frozen without `--override-freeze`: exit 1 with §23.2.2's message. `--confirm-name` while the burst alert is on: exit 1 (§23.2.8) |
| `bwf unpair FRIEND --delete-now [--override-freeze] [--confirm-name NAME]` | unpaired: as M7 (size, "cannot be undone"), then the typed name; `--override-freeze` when frozen. **Active:** ends the pairing and deletes (§23.2.4): prints what happens (sets that lose FRIEND, your data there kept by FRIEND's box, this cannot be undone), then the typed name. `--confirm-name` while the burst alert is on: exit 1 (§23.2.8) |
| `bwf partner FRIEND dismiss-removal` | `POST .../removal/dismiss` |
| `bwf settings --sets-per-friend N` | 1..1024 |
| `bwf settings --forwarder-port N` | 1024..65535; prints "new friends get ports from N; existing friends keep theirs" |
| `bwf settings --alert-hold-burst-size SIZE` | the CLI's size syntax (`10GiB`, `0` = off) |
| `bwf settings --alert-hold-burst-snapshots N` | 0 = off |
| `bwf settings --alert-hold-burst-week N` | percent, 0 = off |
| `bwf settings --alert-grace-lead DAYS` | 1..365 |

`bwf settings` (no flags) prints the new values, each with "(set by
bwfd's --flag)" when overridden. `bwf partner FRIEND` and `bwf status`
show one line for a partner removal ("Bob removed your data held there
on DATE (12 files, 48 MB), although you had frozen it") and, on the
storer, for a removal not yet delivered ("Bob has not been told yet" /
"Bob's bwf cannot be told (older version)"). `bwf hold FRIEND` shows
"week: 6.1 GB deleted within 7 days". Usage text and `bwfd --help` list
the new flags. Exit codes as before (0, 1, 2 for usage).

`bwfd`: the flags of §23.6.3, documented in the `cmd/bwfd` package
comment beside the others.

### 23.11 Web UI

The rules of §20.8 apply: POST/redirect/GET, CSRF on every POST, ids are
32 hex, and GET handlers call only GET endpoints.

| Method | Path | Auth | Calls | Result |
|---|---|---|---|---|
| GET | `/friends/{id}/hold/approve` | admin | `Partner` | `hold_approve.html` gains the field `confirm_name` and §23.2.8's warnings; while frozen, also who froze it and when and the checkbox `override_freeze` ("Delete anyway, although the data is frozen") |
| POST | `/friends/{id}/hold/approve` | admin+pw | `ApproveHold` | `confirm_name` must match, and while frozen `override_freeze` must be ticked (otherwise the page is shown again with the error and **no API call is made**) |
| GET | `/friends/{id}/unpair/delete` | admin | `Partner` | `unpair_delete.html` for an active pairing too: title "Remove Bob's data from this box", (c)'s warnings, the sets that lose Bob; the override block when frozen |
| POST | `/friends/{id}/unpair/delete` | admin+pw | `DeleteNow` | typed name always; `override_freeze` when frozen; as above |
| POST | `/friends/{id}/removal/dismiss` | admin | `DismissRemoval` | → `/friends/{id}` |
| POST | `/settings/alerts` | admin | adds the burst fields and the grace lead | as §20.8 |
| POST | `/settings/forwarder` | admin | adds `forwarder_first_port` | → `/settings#h-fwd` |
| POST | `/settings/storing` (new) | admin | `max_sets_per_friend` | → `/settings#h-storing` |

Pages:

- **Friend page, "Delete protection" (`#hold`):** "Delete held files
  now" is also shown while frozen (it leads to the approve page with the
  override). "Held for you there" shows "Bob removed ... on DATE" from
  `removed_by_partner`, with a Dismiss button.
- **Friend page, "Lifecycle":** an active pairing gains "Remove Bob's
  data from this box…" (a danger button, beside "End the pairing…"). An
  unpaired pairing's "Delete now" is also shown while frozen. The storer
  sees its removal records ("You removed ... on DATE; Bob was told /
  Bob has not been told yet / Bob's bwf cannot be told (older version)").
- **Home:** a partner removal appears through the existing warning
  partial until dismissed.
- **Settings:** the alert form gains "Also alert when more than [10 GiB]
  is deleted within a day (0 turns it off)", "…when more than [100]
  snapshot files of one backup are deleted within a day", "…when more
  than [20] % of a backup's data is deleted within 7 days", and "Warn
  [7] days before an ended pairing's data is deleted". Forwarder address
  gains "First port for new friends [8431]" with "Existing friends keep
  their ports." A new section "Storing for friends" (`id="h-storing"`)
  has "Backup sets you accept per friend [64]" with "Lowering it keeps
  the sets already here; it only refuses new ones. A friend running an
  older bwf can use at most 15." An overridden field shows "Set by
  bwfd's --flag for this run; the value you save here applies when it is
  removed."

No secret is involved in any of these forms.

### 23.12 Alerts, warnings, events

**Alert conditions:** no new condition. `hold_burst_their_data` and
`hold_burst_my_data` follow §23.3.2. `grace_ending_*` use
`grace_ending_lead_days`.

**Notice (new):** `alert.EventNotice = "notice"`. An outbox notification
with `event: "notice"`, `state: "notice"`, `condition:
"removed_my_data"`, `repository: ""`, and the message of §23.2.5 step 4.
It is queued in the same write that records the partner removal, once
per removal id, for every destination configured then, and delivered
and retried like alert edges (§18.5). It is also an event of kind
`alert`. It has no active state, so nothing clears it. Webhook receivers
see one more `event` value (schema 1, additive). The notice cannot be
turned off by a setting (it is rare and each one needs a decision, like
the M7 alerts).

**Warnings** (`Partner.Warnings`, repository ""):

| `code` | side | Shown when |
|---|---|---|
| `removed_by_partner` | my_data | a partner removal is not dismissed and is less than 30 `HoldDay`s old: the §23.2.5 message, "Dismiss" |
| `removal_not_told` | their_data | a removal record with `notified_at` zero and `notify` `""` ("Bob has not been told yet that you removed his data; bwf keeps trying"; on a blocked pairing "... and cannot be while Bob's box is blocked: unblock it, or tell Bob yourself"; on an ended pairing whose area is deleted, "bwf keeps trying until DATE, when this ended pairing is removed") |
| `removal_unsupported` | their_data | a record with `notify = "unsupported"`, for 30 days ("Bob's bwf cannot be told (older version); tell Bob yourself") |
| `sets_over_limit` | both | my_data: the partner holds more of our set ids than its `max_sets` ("Bob's box now accepts at most N of your backup sets and keeps the M already there; no new set can go there"); their_data: the area has more sets than L ("Bob has M backup sets here; you accept N: they are kept, new ones are refused") |
| `sets_limit_older_partner` | their_data | `max_sets_per_friend` > 15 and `callerMax` is 16 in this run, after the partner's first status request ("Bob's bwf is older: this box accepts at most 15 of Bob's backup sets until Bob updates") |

The `set_limit_reached` (my_data) and `set_limit` (set) texts lose "until
deletion is supported" and name the friend's limit.

**Events:** storer, kind `hold`: "You deleted 12 held files (48 MB) of
Bob's data on this box now, although Bob had frozen it. Bob's box is
being told."; "Bob's box was told that you deleted his held files." /
"Bob's bwf cannot be told (older version)." Storer, kind `unpair`: "You
ended the pairing with Bob and deleted his data on this box (12.3 GB),
although Bob had frozen it." Friend, kinds `hold` / `unpair`: the §23.2.5
message. Every event holds only what Info logs hold (§0.5).

### 23.13 Threat analysis update (item 1; replaces the affected parts of §22.6)

**Assets** are unchanged: the owner's off-site copies (ciphertext), the
control over them, the household key, and the availability of the
pairing.

**What changes.** Before, a freeze by the owner bound the storer's own
software: the storer's owner could not purge held files or delete an
ended pairing's area while the owner had frozen it, short of deleting
files by hand. Now the storer's owner can, through bwf, with a warning,
a typed confirmation and a report to the owner. A box's disk was always
under its owner's control, so the storer gains no capability it did not
have. It gains a supported, visible way to use it, and the owner learns
that it was used.

**A compromised source box (ransomware on Alice's box): unchanged.** It
can delete into the hold and unpair, as in M7. It cannot approve or
purge (every removal of §23.2 is a local action on the storer), cannot
shorten the hold faster than §21.2 allows except for a first value
(below), and cannot clear the storer's freeze. The new endpoint
`POST /v1/removal` only carries a claim **about the caller's own storage**
of the answering box's data. Alice's compromised box can use it to send
Bob false notices about Bob's data on Alice's box: a false alarm,
nothing more (§23.2.5 Trust). `max_repositories` lets a caller raise its
own area's set limit up to the storer's setting, never beyond it.

**First hold value at once (§23.4).** A source box whose first push is
`days 7` gets 7 applied on the storer at once, instead of after 30 days,
but only down to the storer's own setting (the effective hold is the
longer of the two). The window exists only before the first push: a new
pairing, or a pairing whose partner never pushed (older than S3) and
updates while compromised. After that, every later change follows C1 to
C3. `known` is never reset (§23.4), so neither a replacement nor a
stolen old box gets a second first value. Each box pushes its untouched
default (30 days) at the first connection, so on a new pairing between
current boxes the window closes within seconds of that connection
(§23.4).

**A compromised old box that is then replaced** cannot mute the notices
of its replacement: the last removal id learned (`partner_removal`) and
the set limit are reset with the confirmed replace (§22.5.5), so the new
box's ids, from 1, are learned. Before this fix, an old box that sent
id 2^53−1 made every later notice of the pairing look already learned.

**A compromised or careless storer (Bob's box, or someone with Bob's
web password).** With the admin password and the friend's name it can
now remove Alice's data at once, also over Alice's freeze: before, that
needed shell access to Bob's box. Mitigations: the web UI listens on the
home network by default (Let's Encrypt exposure is shelved), and every
removal needs the password again, the typed name, the override box when
frozen and the burst confirmation while the burst alert is on. Alice's
box is told at once over the tunnel, or from the next status report,
and raises a notice by webhook or e-mail, so Alice knows that this
off-site copy is gone and can make another (her local repository and
her other friends' copies are untouched). A storer that also suppresses
the notice (a modified bwf) could always delete without telling. The
removal record is a courtesy of honest software, not a proof.

**Social engineering.** Someone who convinces Bob that he is Alice and
asks Bob to "delete my data, my box is broken" can now get Alice's data
removed over her freeze. Bob's page names the freeze ("Alice froze her
data on this box on DATE. People do this when they think their own box
was attacked") and warns that Alice may lose her copy. Alice is told at
once. The owner accepted this trade-off: no data stranded on a friend's
box outweighs a freeze that binds the friend (DECISIONS 2026-12-06).

**A malicious friend (Bob)** was always able to delete or withhold
Alice's data. Nothing changes except that bwf now tells Alice when Bob
does it through bwf.

**A malicious rendezvous, a network observer:** nothing new. The notice
travels inside WireGuard, and the status query is inside WireGuard too.

### 23.14 Test hooks

| Hook | Effect |
|---|---|
| `Timing.HoldBurstWeekWindow` (default 7 d, FastTiming 7 d; `BWF_TEST_HOLD_WEEK_WINDOW`) | the week window |
| `Timing.HoldDay` (exists) | also the unit of the removal records' 30 days, the `removed_by_partner` 30 days and `grace_ending_lead_days` |
| `Timing.UnpairRetry` (exists) | also the first retry of `POST /v1/removal` |
| `daemon.Config.M7Wire` (tests only) | the box behaves as an M7 box on the wire: its control server answers `/v1/removal` `404 unknown_api`; its status ignores `max_repositories` (callerMax 16, `max_sets` ≤ 15, ≤ 16 entries), omits `removals` and the `week_*` fields; its client sends no `max_repositories` and treats `max_sets` as M7 did (its own cap 15); it ignores `removals` in reports and never pushes a notice; `POST /v1/hold` uses `Change` for the first value (M7's delayed rule). With `LifecycleUnsupported` and `HoldUnsupported` it plays older boxes, as before |
| `daemon.Config.ForwarderFirstPort`, `AlertOverrides` | §23.6.3 (also used by in-process tests) |
| `daemon.Config.hooks.refuseRemovalPush` (tests in the package only) | the box answers every `POST /v1/removal` with `503`, so that a test sees the notice arrive through the status report (§23.2.5) |
| `storage.MaxSetsCeiling` | a variable that tests may lower (for example to 20) to test the ceiling without 1024 directories, set before any area is added, never while a box runs (as `storage.MinPurgeHold`) |

No hook skips the typed confirmation in the web UI or the CLI, and no
hook lets a control call start a removal.

### 23.15 Tests (definition of done)

Each unit test must fail when the rule it names is broken (apply the
mutant once, as in earlier reviews).

- **`internal/state`:** `Learn` as a table (first value shorter, longer,
  equal, `until_approved` at once; second value through C1 to C3; a
  migrated `known: true` record with a pending shortening keeps it;
  `known` survives Clone and a round trip). Mutant: `Learn` delegating to
  `Change`. Also: every new `Validate` rule; `TestV6StateFileMigrates`
  with both fixtures; `NextForwarderPort(base, skip)` (base, skip of the
  web port, used ports, exhaustion); the §23.5.5 bounds derived as
  stated.
- **`internal/storage`:** `PurgeHeld` removes exactly the files held at
  or before `through`, in a frozen area, in `until_approved`, with a
  hold of 365 days and below the clock floor; it skips `.pending` files;
  the ledger is exact; no slot is released while frozen (mutant:
  `PurgeHeld` consulting the rule). Also: `Policy.MaxSets` gates
  creation only (lowering keeps every existing set served and refuses
  the next one with N in the text; `MaxSets` 0 is 15); `Add` serves up
  to `MaxSetsCeiling` (lowered) and not beyond; the week window counts
  bytes and is rebuilt at `Add`.
- **`internal/control`:** the `max_repositories` query (absent, bad,
  below 16, above 1025, clamped); the listing truncated to it, `default`
  first; the client sends it and accepts 1025 entries and 4 MiB but not
  1026 or more. The worst-case 1025-entry answer fits 4 MiB and the
  16-entry one fits 64 KiB. Also: `POST /v1/removal` (validation, `404`
  when `Removal` is nil, `403` unknown peer); the status `removals`
  checks (9 entries refused, unknown kind and overrode dropped); the
  `week_*` fields' format; the copied constants equal their sources.
- **`internal/daemon`** (two daemons, short `HoldDay`):
  - (a) refused while frozen without the override (each flag), allowed
    with it, removing only files held ≤ `through`; `approved_through`
    set and approval-waiting changes completed; the freeze stays and a
    later delete stays held; `confirm_burst` still required. Mutant: the
    freeze check dropped without the override.
  - (b) over a freeze, including a crash between the approving write and
    the deletion's write (the area is deleted at the next start: mutant
    `override_freeze` not persisted or `grace()` checking frozen first).
  - (c) on an active pairing: sets drop the friend, the partner learns
    the unpair, the area is gone at once, undo is refused, `204` for a
    never-connected empty pairing.
  - The notice: pushed and recorded once; a second push of the same id
    is a no-op; after a failed push, learned from the report; with
    `M7Wire` on the friend: `notify = "unsupported"`, nothing alerted
    there, and its view after (b) and (c) as in M7; dismiss; the notice
    in the outbox exactly once across a restart.
  - Burst: `TestBurstOn` extended with each criterion alone, each
    setting 0, the key rule off only when all four are 0, the week rule
    bytes only, snapshot count per repository only; started and cleared
    once when criteria change places; an M7 storer's report (no
    `week_window_s`) not evaluated for pct7.
  - The set limit: L for a capable and an older caller, lowering, the
    owner's pre-check from the report, from `partner_max_sets`, and with
    nothing known; `all_friends` advisory.
  - Overrides: flag over env over setting; `GET /v1/settings`
    `overridden`; a port allocated under a flag persists.
- **`internal/web`:** each §23.11 route (CSRF; password; a wrong or
  missing typed name or override box gives **no API call**; GET handlers
  call only GET endpoints); the friend page in each state (frozen,
  active, unpaired, removal records, partner removal); settings fields
  and override notes; templates parse.
- **`cmd/bwf`, `cmd/bwfd`:** argument parsing; the typed-name prompt
  (stdin, `--confirm-name`, wrong name, `--yes` not enough, for every
  removal); the new
  `settings` flags; `bwfd` flags and variables with their ranges and
  precedence.
- **End to end** (`test/e2e/followups_*`, real bwfd processes, local
  rendezvous, restic, short `HoldDay` and windows) *(builder's note: the
  daemons run inside the test process, as in every other e2e test of
  `test/e2e` (§14.6), with the same `daemon.Config` and timers that
  `bwfd` builds; `cmd/bwfd`'s flags are covered by its own tests)*:
  1. Alice's box deletes much of its data (burst); Alice freezes there;
     Bob deletes the held files over the freeze; Alice's fake webhook
     gets the notice once; `restic check` of what is left on Bob's box
     still runs (deleted held files were not served).
  2. Alice unpairs and freezes; Bob deletes now with the override; the
     area is gone; Alice gets the notice and sees `unpair.deleted`.
  3. Bob ends and deletes an active pairing; both sides as §23.2.4.
  4. 1 to 3 with `M7Wire` on Alice: nothing breaks; `notify =
     "unsupported"`; M7 views.
  5. Set limit 3 on Bob: Alice's fourth set is refused (`set_limit`),
     then accepted after Bob raises it to 5; lowering to 2 keeps 4; with
     `M7Wire` on Alice the limit shown is min(setting, 15).
  6. Burst by fixed amount and by week window (short windows) on both
     boxes; webhooks started and cleared once.
  7. First hold value: on a new pairing Alice's first push of 90 days
     applies on Bob's box at once (effective 90); her next push of 14 is
     pending for 90 days (§21.2 C3). With `M7Wire` on Bob, a first push
     of 7 days is pending for 30 days as in M7. *(Builder's fix: the
     text said "the same first push", but 90 days is a lengthening, which
     applies at once in M7 too; and a box pushes its own 30 days on
     connect, so the deterministic check of `Learn` is the daemon test
     `TestFirstHoldValue`, which calls the control handler while the
     partner's record is still unknown.)*
- **Existing tests to update** (contract changes, not regressions):
  tests that assert 15 sets per friend or 16 repositories
  (`test/e2e/sets_storage_test.go`, `sets_api_test.go`, the storage and
  control unit tests of the cap, the §21.14 "a 16th set is accepted
  afterwards" test, which now uses a lowered limit); tests that expect
  `409` from `unpair/delete` on an active pairing; the state tests'
  schema number (v7) and the older fixture tests; `cmd/bwfd`'s flag
  tests; the `TestBurstOn` table (the key rule now also follows the
  other settings).
- **Review regression tests** (in `internal/daemon`:
  `replace_removal_test.go`, `approval_purge_test.go`,
  `removal_expiry_test.go`, `scrub_bound_test.go` and
  `followups_gaps_test.go`, unless another package is named; each fails
  on the mutant named):
  `TestReplaceForgetsPartnerRemoval` (a confirmed replace keeps
  `partner_removal`, `partner_max_sets` or the rate-bound slots);
  `TestApprovalOutlivesRequest` (the approval's purge on the request's
  context); `TestHoldPassReportsApprovedFiles` (the hold pass ignores
  `ByApproval`); storage `TestPurgeCountsApprovals` (`ByApproval` counts
  files due by time, or counts in `PurgeHeld`); `TestUndeliveredRemovalKept`
  and state `TestRemovalRecords` (undelivered records expire; the blocked
  wording); `TestFirstHoldValueAfterUpgrade` (`Learn` replaced by
  `Change`); `TestGraceLeadMovesAlert` (a fixed 7-day lead);
  `TestUnreachableOverride` (`observe` reads the stored settings, not
  the overrides); `TestAcceptForwarderPort` (the accepting box ignores
  its setting); `TestAreaRemovalFromReport` (no `removals` in the
  deleted area's report); `TestScrubNamesBoundPerPairing` (no cut, so
  the write is refused); `TestBurstStartsAndClearsOnce` (a criterion
  change starts a new alert); `cmd/bwf` `TestCLIApproveBound` and
  `TestDeleteNowTypedName` (`--confirm-name` passes a burst).

### 23.16 Superseded text and replacement texts

This section wins over earlier text. The builder updates the sources in
the same change.

#### 23.16.1 Plan §15.5 (the text of §21.15, amended)

"A partner's deletes on storage go to a holding area. Nothing a partner
deletes is removed before the effective hold period has passed (the
longer of both sides' settings, at least 7 days, or until the storing
box's owner approves), and nothing is removed while either side has
frozen it. **The one exception is the storing box's own owner, who can
always remove a friend's data from their own box, also over a freeze
and before a hold or grace period ends, after a warning and a typed
confirmation; the friend's box is told.** A partner can never delete a
repository's config."

§21.15's §16 policy-test line gains: "the storing owner's removal works
over a freeze and reports to the friend; no control call can remove
anything".

#### 23.16.2 Contracts

- §21.2 G1 ("unless the storer's owner approves") → "unless the storer's
  owner approves or removes it (§23.2)". G2 gains the first-value
  exception (§23.4). The bullet "the first value learned is an ordinary
  `change` ... applies on this box 30 days after it was first learned"
  → §23.4.
- §21.5.2 "Refused while frozen" → "refused while frozen unless
  `override_freeze` (§23.2.2)"; "No control endpoint can approve"
  stays.
- §21.5.3 "An owner that froze and then vanished leaves its held files on
  the friend ... until the owner unfreezes it; an ended pairing does not
  lift it" → the storer's owner can remove them (§23.2.2, §23.2.3); the
  freeze still binds every automatic purge.
- §21.7: the settings line (three more settings), the condition
  (§23.3.2), the known-gaps paragraph (§23.3.6), and "A threshold of 0
  clears active burst alerts" → "all four burst settings at 0 clear
  them".
- §21.13 / §21.14 constants and the "16th set" test: §23.5, §23.15.
- §21.16 item 5 (unknown counts as 30, first value a normal change) →
  §23.4; item 9 ("an owner's freeze can be lifted only by the owner")
  stays true for the flag, and the storer's removal goes past it
  (§23.2); item 10 (burst) → §23.3.
- §22 intro ("What changes in plan §15: nothing ... item 1 ... is not
  built") → §23 intro; §22.17 item 1 is **decided**: §23.2 replaces
  option (a).
- §22.2 table "grace-ending lead 7 days" → `grace_ending_lead_days`
  (default 7).
- §22.3.5: the `due` rule (§23.2.3); "Frozen: never deleted while either
  flag is set" → "... unless the storer's owner deletes now with the
  override"; "Delete now ... allowed only while unpaired and not frozen"
  → §23.2.3 and §23.2.4; "No override of the partner's freeze in M7:
  §22.17 item 1" → deleted.
- §22.3.4 "New invites" message ("delete it first (bwf unpair Bob
  --delete-now ...)") stays. Its Replace row stays (an approval, now
  also an override one, refuses replace).
- §22.6: the parts of §23.13 replace the matching paragraphs ("A
  malicious friend", "A compromised owner box") and add the storer and
  social-engineering paragraphs.
- §22.9: `grace_ending_*` "within 7 days" → the setting; the notice and
  warnings of §23.12 are added.
- §22.11: the `unpair/delete` row (also active; `override_freeze`).
  §22.12: `--delete-now` (also active), `--override-freeze`,
  `--confirm-name`. §22.13: the delete-now page (also active).
- §18.1 / §19.6 "at most 16 entries", "`max_sets` ... (15)", §19.3.2
  `MaxSetsPerPartner`, §19.5.3 "Cap" and its messages, §19.4.1 "Bob
  already holds 15 ...", §21.3.1 "16 entries ... inside the 64 KiB
  limit", §18.5 and §19.3.2 bounds `MaxInitializedSeen`,
  `MaxActiveAlerts`, `MaxScrubRecords`, §21.9 `MaxSetPurgesPerPairing`
  → §23.5.
- §11.1 (bwfd configuration) and §18.8 ("No new bwfd flags") gain the
  flags of §23.6.3. §1 (constants table) and §9.3's `FirstForwarderPort` → §23.6.2.
- §22.10.4 and §21.9: "M7 uses v6" stays; **this work uses v7** (§23.8).

#### 23.16.3 `docs/protocol.md`

- §9.1, the status paragraph: "`max_sets` is how many set repositories
  the answering box stores per partner (15)" → "...stores for the
  caller: the storing owner's setting (64 by default), but at most 15
  for a caller that does not say it can see more (the query
  `max_repositories=1025`)"; "A reply listing more than 16 repositories
  ... is refused" → "more than the asking box said it can see (16 for
  older boxes, 1025 now)". Add a bullet for `removals`, `week_window_s`
  and `week_moved_bytes`, and the new endpoint: "`POST /v1/removal`: the
  storing box tells the partner that its owner removed some of the
  partner's data (held files, or everything when ending the pairing),
  with counts and what it went past (a freeze, the hold, the grace
  period). The partner raises a notice. A box that does not know the
  endpoint answers 404, and the storing box then stops trying."
- §9.2, "Deletes are held": after "never while either side has frozen
  the area" add "— except that the storing box's own owner can always
  remove a partner's data from that box, also over a freeze, and the
  partner's box is told (section 11.1)".
- §11.1: add "The storing box's owner can also delete an ended pairing's
  data at once, over a freeze, or end an active pairing and delete its
  data at once. The other box is told." and change "never while either
  side has frozen the area" accordingly.
- §12.3, "Storage abuse": "...from where they are deleted after the hold
  period, or by the storing box's owner's approval or removal (also over
  a freeze, reported to the partner), and never while frozen otherwise. A
  partner that deletes a large share of its data within 24 hours (more
  than 20 % by default, more than 10 GiB, more than 100 snapshot files
  of one backup, or any key file), or more than 20 % of its data within
  7 days, raises an alert on both boxes."

#### 23.16.4 `docs/design/product-model.md` §11.2

Append to the "As built" bullet: "**Follow-ups after M7 (contracts
§23):** the storing box's owner can always remove a friend's data from
their own box (held files now, or everything, ending the pairing if it is
active), also over a freeze and before the hold or grace period ends,
after a warning and a typed confirmation; the friend's box is told and
raises a notice. The first hold value a box learns from a friend applies
at once; later shortenings wait as before. The burst alert also fires
above a fixed amount (10 GiB or 100 snapshot files of one backup within
a day) and above 20 % of a backup's data within 7 days, each
configurable."

#### 23.16.5 `DECISIONS.md`

One entry "Owner follow-ups after M7 (built)": items 1 to 5 as built,
with the decisions of §23.17 marked for the owner. The 2026-12-06 lines
"Not built yet" and "are not configurable yet" point to §23. §22.17
item 1 is marked decided.

### 23.17 For the owner

> **Answered (2026-12-07), see §25:** item 2 by §25.6; `--confirm-burst` is not added.

Decisions taken in this contract that the owner may want to change. Each
is a contract edit, not a §15 change. The first five matter most.

1. **The 7-day window counts bytes only** (§23.3.3), although the
   decision says "default 20 %, plus the same floors". With the default
   retention about 21 % to 24 % of the snapshot files leave within any 7
   days, so a snapshot criterion at 20 % would be on all the time. A week
   snapshot criterion would need its own threshold (50 % or more).
2. **Item 3 is a narrow exception to "the source box cannot shorten a
   hold".** A source box's first push applies at once, floored by the
   storer's own setting. Before, it waited 30 days. The exception is
   written into G2 (§21.2, §23.4) and §23.13, not into plan §15.5,
   whose amendment covers only the storer's removal as decided. Also,
   **"both pick 7 days" still applies 30 days for 30 days**, because
   item 3 covers the friend's value only. Options: let a box set its own
   value at once while the pairing is new (before its first connection,
   or at invite and accept time), or accept it. **And in practice the
   first value learned is the untouched default** (§23.4 "When the rule
   takes effect in practice"): each box pushes its default 30 days at
   the first connection, so a user's first choice is a later change.
   Should the first value be the first one the friend's *user* chose?
   That keeps an at-once shortening open to the source box until its
   user chooses (possibly for ever) and needs a state field and a wire
   flag; or limit it to a window (the pairing's first N days).
3. **`max_sets` already exists, and M7 sends 15** (§23.5.4). A report
   without it comes from a box older than M5b, which stores no sets, so
   a missing field is not read as 15. "An M7 partner is treated as 15"
   holds anyway. The new part is the storer learning, through
   `?max_repositories=`, that the caller can see more than 16 entries.
4. **Item 5 finding:** the 3-day and 7-day thresholds were already
   settings, with CLI and web fields. This work adds `bwfd` flags for
   them, and makes the one truly fixed alert threshold, the 7-day
   grace-ending lead, a setting (1..365, never 0).
5. **Ceiling 1024 sets per friend:** in the worst case a 1.9 MiB status
   answer at every poll, and (with the new per-pairing bound) about 80 KB
   of scrub names per pairing in `state.json`. A ceiling of 256 would
   quarter the status size, if the owner prefers.
6. **Every storer-initiated removal is reported**, also an approval in
   `until_approved` mode, which is what the friend asked for (§23.2.5).
   Notices are capped at 4 per pairing per day (later ones are delayed).
7. **Every removal needs the typed name**, also an ordinary approval
   (§23.2.8). This replaces M7's `--yes` for `bwf hold FRIEND approve`.
   While the burst alert is on, `--confirm-name` is refused, as M7
   refused `--yes`: the name must be typed after the warning. Should
   scripts get an explicit `--confirm-burst` instead?
8. **(c) ends the pairing both ways.** Emptying an active area without
   ending the pairing is not offered, because the friend would upload it
   again. **No per-set removal**: orphan sets of an active friend
   (deleted there, never purged) can go only with (c).
9. **`hold_burst_snapshots` is 100 per repository per day**. A
   bring-your-own repository backed up every few minutes can exceed it.
10. **The set limit is one value per box, applied to each friend.**
    There is no per-friend override (the quota is per friend already).
    It is easy to add later.
11. **A v6 box with burst alerts turned off keeps them off** (the new
    triggers migrate to 0, §23.8.3).
12. **Known gaps:**
    - An M7 friend is not told about a held purge. It is told only about
      deletions, as in M7.
    - A crash between a held purge and its record's write loses the
      report of that purge (§23.2.2 step 6). An approval whose own purge
      did not finish is reported by the hold pass instead (possibly as
      two notices), so only the crash window between a purge and its
      record remains.
    - An undelivered record is kept until it is delivered, but it goes
      with the pairing: a removal on an ended pairing whose friend's box
      does not come back within the 30-day linger (§22.3.6), or on a
      pairing the storer forgets, is never told (an area removal is
      still told by M7's `unpair.deleted` if the friend connects
      before). Nine or more undelivered removals drop the oldest
      (`MaxRemovalRecords`). While a pairing is blocked nothing can be
      told; the storer's page says so.
    - A storer whose `state.json` was rolled back may reuse removal ids,
      which the friend ignores.
    - A notice is a courtesy of honest software: a modified storer could
      delete without sending one.

## 24. Laptop app, slice 1: device mode

Owner decisions that bind this section: `docs/design/product-model.md`
§11.3 and §12; `DECISIONS.md` "Owner decisions after M6 (2026-12-05)"
(laptops may connect to the home box away from home, which reverses the
plan §2 non-goal "No travelling-laptop support") and "Owner decisions
after M7 (2026-12-06)" item (a): the laptop app is **`bwfd` in device
mode plus the `bwf` CLI**, pure Go on every platform, and later a
separate `bwf-tray` manager that talks only to the local daemon.

Slice 1 builds:

1. a **role** for each `bwfd` data directory, `box` or `device`, and
   device mode itself (§24.2);
2. **enrolment**: the box makes a short code; the device uses it; both
   users compare six words; the box records the device and gives it its
   set's password only inside the tunnel (§24.3);
3. the device as a **WireGuard peer of its home box**, found through the
   rendezvous like a friend, directly on the home LAN, with quick
   reconnects after sleep, wake and network changes (§24.4, §24.5);
4. a **device set** per device on the box, written by the device's own
   restic over the tunnel, **append-only** for the device and gated by
   sessions, mirrored to friends by the box like any set (§24.6 to
   §24.8);
5. the device's **schedule, folders, history, snapshots and restore**
   (§24.9), and **retention on the box** that client-supplied snapshot
   times cannot steer (§24.10);
6. local API, CLI and web UI for both roles, schema v8, alerts and
   events, and the documentation (§24.11 to §24.20).

**What changes in plan §15: nothing.** Item by item: §15.1, the
rendezvous never receives the enrolment code, the enrolment root, the
device secret, a WireGuard private key or a set password (§24.3.3,
§24.4). §15.2: enrolment messages and device-link endpoint blobs are
AEAD-sealed, with the §5.3 counter rule. §15.3: every device peer has a
preshared key derived from its device secret. §15.4: a device reaches
only the box's storage and control ports, and on them only its own set
and the device routes (§24.6, §24.7, isolation tests in §24.19). §15.5:
the device's storage is append-only. It is stricter than a friend's area,
because nothing but lock files can ever be deleted; friends' delete holds
are unchanged. §15.6: device storage has its own accounting and optional
caps (§24.7.5). §15.7: codes are single-use and expire after 15 minutes.
§15.8: a revoke removes the peer at once. §15.9: the device's web UI
listens on loopback by default. §15.10: no secret is logged (§24.18).
§15.11 and §15.12: unchanged (no new primitive: Argon2id, HKDF, X25519
and XChaCha20-Poly1305 from the standard library and
`golang.org/x/crypto`).

**Plan items that change, all approved by the owner:** plan §2 "No
travelling-laptop support" (reversed 2026-12-05) and "No backup engine"
(reversed 2026-12-04; bwf now also runs restic on laptops, product-model
§11.1). **Not changed:** plan §6.1, the invite string between boxes
(enrolment codes are a separate format, used only between a box and its
own devices, §24.3.2); plan §14's "short spoken pairing codes using a
PAKE" (not built: the enrolment code is protected by Argon2id, its short
lifetime and the blocking words instead, and it never pairs two boxes;
§24.22 item 1).

**Owner of the work:** the builder (`internal/pairing`,
`internal/state` (schema v8), `internal/tunnel` (one function,
§24.5.6), `internal/storage`, `internal/control`, `internal/forwarder`,
`internal/retention` (new), `internal/daemon`, `internal/localapi`,
`internal/web`, `cmd/bwf`, `cmd/bwfd`), and the documentation of
§24.20. End-to-end tests: `test/e2e/device_*`; network simulation:
`test/netsim` (the roaming scenario of §24.19).

**Out of scope:** the `bwf-tray` manager (slice 2; it will use only the
local API of §24.11), OS service installers and packaging (M8),
household key rotation, any change to the rendezvous server or its API,
battery and metered-network awareness, Windows volume shadow copies, a
device with more than one set or more than one box, and a device talking
to another device.

**Dependencies.** No new Go module. `internal/pairing` imports
`golang.org/x/crypto/argon2`, a package of the existing module
`golang.org/x/crypto` (version unchanged; `internal/web` already uses it
for the admin password). `cmd/bwfd` and `cmd/bwf` build with
`CGO_ENABLED=0` for linux, darwin and windows on amd64 and arm64.

**Import rules (§0.2):** unchanged, plus one row:

| Package | May import (internal) |
|---|---|
| `internal/retention` (new: box-time retention planning, §24.10) | none |

`internal/daemon` imports it. `internal/storage` and `internal/control`
still import no bwf package; constants they share are copied with a test
that compares them.

**Compatibility.** Nothing new reaches a friend (§24.17): device sets are
ordinary sets to friends, pairing messages and pairing blobs are
unchanged, and the control routes a partner may call are unchanged. The
two new enum values, the candidate source `local` and the retired value
`revoked`, are written and accepted **only in the blobs of a device
link**, whose two ends both run this version or later (§24.5.3). The
pairing protocol, the control API and the rendezvous API stay at
version 1. Enrolment has its own version list (`[1]`, §24.3.4).

### 24.1 Names

| Name | Meaning |
|---|---|
| **role** | What a `bwfd` data directory is: `box` (as before) or `device`. Stored in `state.json` (§24.2) |
| **box** | In this section, the device's **home box**: the box the device is enrolled with. A device has exactly one |
| **device** | A laptop (or any computer) running `bwfd` with role `device`. It backs up to its box, has no friends and no backup sets of its own |
| **device link** | The relationship between one box and one device: a WireGuard peer on each side, a device secret, a rendezvous slot pair, a device set. On the box: `devices[]`; on the device: `device_link` (§24.14) |
| **enrolment** | Making a device link: a code, one mailbox exchange, two confirmations (§24.3) |
| **enrolment code** | The short secret the box shows and the device's user types: 10 characters, plus `@host[:port]` when the box does not use the default rendezvous (§24.3.2) |
| **enrolment root** | Argon2id of the code: the key material the mailbox id and the message key come from (§24.3.3) |
| **device secret** | The device link's 32-byte root secret, made by an X25519 exchange during enrolment. It plays the role of a pairing's `pair_secret` (§24.3.3) |
| **device set** | The backup set on the box that holds one device's backups: `sets[].source = "device"` (§24.8). Its restic password is derived from the household key on the box, as for every set |
| **session** | A lease on the box that lets a device's restic use its set, `backup` or `read` (§24.7.4). The set password reaches the device only in a session answer |
| **arrival time** | When a snapshot file reached the box: its modification time on the box's disk, set by the box's file system, never by the device (§24.10) |
| **local candidate** | An address on the writer's own LAN or interfaces, published only to the other end of a device link (§24.5.3) |
| **network event** | On the device: an interface address change, or a wake from sleep (§24.5.5) |

### 24.2 Roles and device mode

#### 24.2.1 Choosing the role

- `state.json` gains `role`: `"box"` or `"device"` (§24.14). It is
  written when the state file is first created and **never changes
  afterwards**, with one exception below.
- `bwfd --mode box|device`, variable `BWF_MODE`. A flag wins over the
  variable.
  - **No `state.json` yet:** the flag, else the variable, else `box`
    (every existing installation and the Docker image stay boxes).
  - **`state.json` exists:** its `role` decides. A flag or variable
    that names the other role is refused at start (exit status 1):
    "this data directory belongs to a box (or: a device); use another
    --data directory". **Exception:** `--mode device` on a box state that
    is *empty* (no pairings, pending invites, sets, devices or pending
    enrolments, and no household key) converts it: `role` becomes
    `device`, the box-only settings are reset to their device defaults
    (§24.14), an Info log line and an event (kind `device`) say so. This
    covers a laptop on which `bwfd` was first started without the flag.
    Nothing converts a device back to a box (start a new data directory).
- `GET /v1/status` answers `role` (§24.11). An older daemon has no
  `role`: the CLI then treats it as a box.
- On the device the data directory default is the same per-OS directory
  as a box's (§11.1, `localapi.DefaultDataDir`). `bwfd` runs as the
  user whose files it backs up (it must be able to read them); running
  it as a service is M8.

#### 24.2.2 What each role runs

| Part | Box | Device |
|---|---|---|
| Tunnel, shared UDP socket, discovery (echo probes) | yes | yes (from the device link's rendezvous) |
| Storage service, `[tunnel]:8000` | partners' areas and enrolled devices' sets | none |
| Control service, `[tunnel]:8001` | partners, and devices (§24.6) | none |
| Anything listening inside the tunnel | 8000 and 8001 | **nothing**: the device's netstack has no listener, so neither its box nor anything else can open a connection into the device |
| Restic forwarders | one per partner (§17.3) | one per session, on `127.0.0.1`, token-protected (§24.5.2) |
| restic | box-run sets (§19.9), device sets' init, retention and checks (§24.10) | the device's own backups, listings and restores (§24.9) |
| Mirror, scrub, hold, unpair, replace | yes | no |
| Alert outbox (webhook, e-mail) | yes, also for devices (§24.15) | no: warnings and events only (the tray of slice 2 will show them) |
| Web UI, local API, CLI | yes | yes, with the device's own routes (§24.11 to §24.13) |

#### 24.2.3 Routes refused per role

- **On a device**, every local API route that only makes sense on a box
  answers `409 wrong_role`: invites, accept, partners and everything
  under them (hold, unpair, replace, block, removal), sets, recovery
  (sheet, challenge, confirm, import, adopt, remote sets), devices and
  enrolments of the box, `POST /v1/sets/{ref}/run`, and the settings
  `forwarder_bind`, `forwarder_first_port`, `manual_endpoint`,
  `local_endpoint`, `rendezvous`, `max_sets_per_friend`,
  `unpair_grace_days`, the alert destinations and thresholds. Message:
  "This is a device: it backs up to its home box and has no friends or
  backup sets of its own." A device therefore never creates a household
  key.
- **On a box**, the device-role routes (`/v1/enrol...`, `/v1/device...`,
  `/v1/device/snapshots...` and the device restore of §24.11.3) answer
  `409 wrong_role`: "This is a box. Run this on the device."
- The web UI builds only its own role's routes (§24.13); the other
  role's paths are `404`.

#### 24.2.4 Caps

> **Superseded in part by §25.4:** `MaxDevices` (32) is removed; device sets are bounded by `MaxDeviceSets` (1024), and `MaxSets` counts box sets only.

`state.MaxDevices = 32` enrolled devices per box;
`state.MaxPendingEnrolments = 4` enrolments waiting at once; enrolled
plus pending at most 32. Device sets count towards `state.MaxSets` (64)
and towards each friend's set limit like every set (§23.5).

### 24.3 Enrolment

#### 24.3.1 Flow

```
Box (slot a)                                Rendezvous                    Device (slot b)
------------                                ----------                    ---------------
"Add a device" NAME: code, root = Argon2id(code),
mailbox_id, enrol_key; share_a; seal A
persist pending enrolment (sealed A)
PUT mailbox/a ────────────────────────────▶ store a
show the code ─ ─ ─ ─ ─ ─ ─ (the user types it on the laptop) ─ ─ ─ ─ ─ ─ ─ ─▶ bwf enrol CODE
GET mailbox/b?wait=60 (loop) ─────────────▶ parked              ◀─────────── GET mailbox/a (wait=0)
                                                                            root = Argon2id(code); open A;
                                                                            check role, kind, versions
                                                                            share_b; seal B; device secret;
                                                                            persist link (confirm_needed)
                                            store b             ◀─────────── PUT mailbox/b
                    ◀────────────────────── 200 body b                       show box name, device name, WORDS
open B, checks, device secret,                                               "Do these words match the box? [y/N]"
store CANDIDATE, DELETE mailbox                                              y: waiting_box (nothing sent before)
show WORDS: "Confirm" (admin password,      ◀ ─ the user compares the two screens ─ ▶
 "the words on the laptop match")
ONE WRITE: device set, device record;
AddPeer(device), storage, manager;
publish blob (local + observed + manual) ─▶ endpoints/{pair_id}/a
                                                                            AddPeer(box); publish blob b;
                                            endpoints/{pair_id}/b ◀──────── fetch a every 2 s; install; handshake
                    ◀═══════════════════ WireGuard ═══════════════════════▶ POST /v1/hello; GET /v1/device/config
                                                                            link active: set id, names;
                                                                            first backup when folders are set
```

**Order is load-bearing**, as in §12.1: the device reads slot a before it
writes slot b, and only the box deletes the mailbox. In addition:

- **The set password never travels in a mailbox message.** The device
  receives it only in a session answer over WireGuard (§24.6), so it
  needs both confirmations and a working tunnel with the right keys.
- **The device sends nothing but slot b before its own user confirms**:
  no endpoint blob, no WireGuard packet, no backup data. Slot b holds
  only public values (§24.3.4).
- **The box adds the peer and publishes its blob only after its admin
  confirms.** Until then the device cannot complete a handshake.

The two confirmations may happen in either order.

#### 24.3.2 The enrolment code

- **Value:** 50 random bits from `crypto/rand`, written as 10
  characters of the alphabet `0123456789abcdefghjkmnpqrstvwxyz`
  (Crockford's base32: no `i`, `l`, `o`, `u`), first character most
  significant. 5 bits per character, no check character.
- **Shown** lowercase in two groups of five, `k7qpm-x2rta`, followed by
  `@host[:port]` when the box's effective rendezvous (§11.1) is not
  `pairing.DefaultRendezvousHost` on port 443, for example
  `k7qpm-x2rta@rv.example.org`. The host part follows §3.1 (grammar)
  and §3.3 (scheme): the device uses `http://` only if its own
  configured rendezvous (`--rendezvous`, `BWF_RENDEZVOUS`; a device has
  no rendezvous setting) is exactly `http://<same host>:<same port>`
  (tests).
- **Parsing** (`pairing.ParseEnrolCode`), lenient with typing and strict
  otherwise: remove every `unicode.IsSpace` rune, `-`, and the
  zero-width runes of §3.2 step 1; split at the first `@` (host as §3.2
  steps 5 and 6); ASCII-lowercase the code part; map `i` and `l` to `1`
  and `o` to `0`; then it must be exactly 10 characters of the alphabet.
  Errors name no character and never contain the input
  (`ErrNotEnrolCode`, "this is not a device code: it has 10 letters and
  digits, like k7qpm-x2rta"). A string starting `bwf1:` (any case) gives
  `ErrIsInvite`: "this is an invite for pairing two boxes, not a device
  code. Enter it on a box (bwf accept), or ask your box for a device code
  (Devices, Add a device)". On the box, `pairing.ParseInvite` of a
  device code returns `ErrNotInvite` as today, and the box's accept
  message adds: "A device code is entered on the device (bwf enrol)."
- **Canonical form** for the key schedule: the 10 lowercase characters,
  ASCII, no group separator.
- **Single use and lifetime:** the code is valid while its pending
  enrolment waits for slot b, at most `Timing.EnrolCode` (15 min) from
  its creation. The box DELETEs the mailbox when the reply has been read,
  on cancel and on expiry (tombstone, §6.2), so a second use gets `410`.
- **Secret:** `pairing.EnrolCode` follows §0.3 (placeholder
  `"(enrolment code)"`, explicit `SecretString()`). The code appears only
  in the answer of `POST /v1/devices` and on the page that shows it
  (§24.13). It is not stored: the pending enrolment keeps the enrolment
  root instead (§24.14). A lost code means cancel and add again.

**Strength.** An online guess must find a mailbox that exists at the
rendezvous, which takes one rate-limited request per guess (§6.7: 5 per
second per address) against 2^50 values within 15 minutes. An offline
guess, by a rendezvous operator who sees `mailbox_id` and the sealed
slot a, costs one Argon2id evaluation with 64 MiB of memory per guess
(§24.3.3), about 2^50 such evaluations for the whole space. That is
millions of CPU-years, and the memory cost limits GPUs. And even a
correct guess does not complete an attack: the attacker must then win
the race to slot b and also match the six words on both screens
(§24.3.7). The plan's rule that the rendezvous never receives the
invite secret (plan §15.1) holds for the code: the rendezvous receives
only an id derived from the stretched code. §24.22 item 1 gives the
fallback (an invite-strength code) if the owner prefers no stretching.

#### 24.3.3 Key schedule

| Output | Input | Function and parameters | Length | Leaves the box or device |
|---|---|---|---|---|
| enrolment root | the canonical code, 10 ASCII bytes | Argon2id (`argon2.IDKey`), salt `bwf-enrol-salt-v1` (17 ASCII bytes), time 3, memory 65536 KiB, threads 4 | 32 | never |
| `mailbox_id` | enrolment root | HKDF-SHA256 as §2.1 (no salt), info `bwf-enrol-mailbox-id-v1` | 32 | hex, in rendezvous paths |
| `enrol_key` | enrolment root | HKDF-SHA256, info `bwf-enrol-key-v1` | 32 | never |
| device secret | `X25519(own share, other key_share) \|\| key_share_a \|\| key_share_b` (96) | HKDF-SHA256, info `bwf-device-v1` | 32 | never |
| `pair_id`, `endpoint_key_a_to_b`, `endpoint_key_b_to_a`, `wg_psk` | device secret | exactly §2.1's rows (`pairing.DerivePairKeys`), with the device secret in place of `pair_secret` | 32 each | as §2.1 |
| verification words | the two WireGuard public keys | §2.2 unchanged (`pairing.VerificationPhrase`) | 6 words | shown to the users |

- The Argon2id parameters are **part of the protocol** (both ends must
  derive the same root). They equal `internal/web`'s `DefaultKDF`
  (64 MiB, 3 passes, 4 lanes); about 0.1 to 1 s on a laptop or a
  Raspberry Pi 4. The result does not depend on the number of CPUs.
  Tests may pass lighter parameters to both ends (§24.18), never in
  production. The salt is fixed: there is nothing per-code both ends
  know except the code, and a precomputed table over 2^50 Argon2id
  evaluations is not a practical threat.
- The box is slot a and the device slot b, in the exchange and for the
  endpoint blobs (box seals with `endpoint_key_a_to_b`).
- Reusing §2.1's infos for the per-link keys is safe because their root
  differs: a device secret comes from `bwf-device-v1`, a pair secret from
  `bwf-pair-v1`, so no pairing and device link share a key even with the
  same key shares. It lets the daemon's publish, fetch and install code
  serve device links unchanged.
- An all-zero X25519 output fails as in §2.1 (`ErrInvalidMessage`).
- Go (`internal/pairing`): `EnrolCode`, `ParseEnrolCode(s string)
  (EnrolCode, host string, port uint16, err error)`, `NewEnrolCode()
  (EnrolCode, error)`, `(EnrolCode) Display(host string, port uint16)
  string`, `EnrolRoot` (secret, §0.3), `StretchEnrolCode(c EnrolCode, p
  EnrolKDFParams) EnrolRoot`, `DefaultEnrolKDF`, `DeriveEnrolKeys(r
  EnrolRoot) (MailboxID, PairingKey)`, `DeriveDeviceSecret(own
  SecretShare, ownSlot Slot, other KeyShare) (PairSecret, error)`.
  Vectors in §24.19.4.

#### 24.3.4 Enrolment messages

**Envelope:** as §4.1 (format byte `0x01`, XChaCha20-Poly1305 with
`enrol_key`, random nonce, sealed size at most 4096), with its own
associated data, 48 bytes:

```
ad = "bwf-enrol-msg"   (13 ASCII bytes)
  || 0x00
  || format            (0x01)
  || slot              ('a' or 'b')
  || mailbox_id        (32 raw bytes)
```

The label keeps enrolment messages apart from pairing messages
(`bwf-pairing-msg`) and endpoint blobs: a pairing message never opens as
an enrolment message under any key, and the reverse (test). Opening
errors are §4.1's, worded for a device code.

**Plaintext:** a UTF-8 JSON object, fields in this order; unknown fields
are ignored (later versions add fields that way).

| Field | Slot | Rules |
|---|---|---|
| `kind` | both | `"enrol"` |
| `role` | both | `"box"` in slot a, `"device"` in slot b; any other combination is `ErrInvalidMessage` |
| `wg_public_key` | both | as §4.2 |
| `display_name` | a only | the box's display name (§4.2 rules) |
| `device_name` | a only | the name the box gave this device (§4.2 display-name rules, also a valid set label, §19.3.2) |
| `proto_versions` | both | the **enrolment protocol** versions, 1 to 16 integers; this version sends `[1]` (`pairing.EnrolProtoVersions`). Version 1 fixes this section's key schedule, messages and the device-link control routes of §24.6 |
| `key_share` | both | as §4.2 |
| `software` | both | as §4.2 |
| `os` | b only | `runtime.GOOS` of the device, `[a-z0-9_]{1,16}` |
| `arch` | b only | `runtime.GOARCH`, `[a-z0-9_]{1,16}` |

A field in the wrong slot, or a missing required field, is
`ErrInvalidMessage` naming the field. Nothing else is sent: no quota,
no host name, no user name, no path. Go: `pairing.EnrolMessage`,
`SealEnrolMessage(key PairingKey, mailbox MailboxID, slot Slot, m
EnrolMessage) ([]byte, error)`, `OpenEnrolMessage(...)
(EnrolMessage, error)`.

**Version negotiation:** as §4.3 with `NegotiateVersion` and the
protocol name "enrolment protocol". The device that finds no common
version still posts slot b (so the box can show the same error) and
then fails without storing anything.

#### 24.3.5 The box: add, reply, confirm, cancel

> **Superseded in part by §25.3 and §25.2:** step 4's default is home only (not every friend), and the add resolves the new device's storage limit.

**Add** (`POST /v1/devices`, §24.11.2; web "Add a device"; CLI `bwf
device add NAME`). Request `{"name", "set", "all_friends",
"destinations", "home_only"}`. In order, `4xx` with the message on the
first failure:

1. Role `box`. `name`: the §19.3.2 label rule, trimmed; unique,
   case-insensitively, among the enrolled devices, the pending
   enrolments and the set labels (`409`), except the label of the set
   named in `set`.
2. Caps (§24.2.4, `409`). A new set also needs room under
   `state.MaxSets` (`409`).
3. `set` (optional, a set ref): **reattach** to an existing device set
   that has no device (revoked, or adopted from a friend, §24.8.6). Not
   `fetch_needed` (`409` "bring this set's copy home first", §22.8).
   With `set`, `all_friends`, `destinations` and `home_only` are refused
   (`400`): the set keeps its destinations.
4. Destinations of a new set: `all_friends` (default **true** when none
   of the three is given, like the wizard's set, §20.7 W2),
   `destinations` (partner refs, §19.4.1 rules), or `home_only: true`.
   Combinations are `400`. The per-friend checks of §19.4.1 and §23.5
   apply.
5. No household key yet: one is generated in the enrolment's write (as
   the first `POST /v1/sets` does, event `recovery`); the recovery
   warning (§19.2.4) then applies.
6. The effective rendezvous (§11.1); `GET /v1/info` and `CheckVersion`
   (`502 rendezvous_error`, `422`).
7. `NewEnrolCode`; `StretchEnrolCode` (outside every lock); keys;
   `share_a`; seal slot a.
8. `store.Update`: append the pending enrolment (§24.14) with
   `expires_at = now + Timing.EnrolCode`.
9. `PUT mailbox/a`; on failure remove the pending enrolment and answer
   `502`.
10. Start the enrolment worker. Answer `Enrolment` with the code
    (§24.11.2). Event `devices`: "A device code for NAME was made; it
    is valid until TIME."

**Worker:** as §12.2's inviter worker (re-PUT slot a, long poll slot b
with backoff, never past `expires_at`). On slot b:

- `OpenEnrolMessage`. Undecryptable: fail ("the reply to this device
  code could not be read"). Then: `role` `device`; the key is not this
  box's, not a partner's, not an enrolled device's, not another pending
  candidate's (`"this device is already enrolled as NAME"` when it is an
  enrolled device's); `NegotiateVersion`; `DeriveDeviceSecret`.
- `store.Update` (under the enrolment lock): store the **candidate**
  in the pending enrolment: `public_key`, `device_secret`,
  `proto_version`, `software`, `os`, `arch`, `received_at`; state
  `confirm_needed`; `expires_at = received_at + Timing.EnrolConfirm`
  (15 min). `DELETE mailbox` (3 tries). Event `devices`: "A device
  answered the code for NAME. Compare the six words on both screens and
  confirm on this box."
- Any failure: `DELETE mailbox`, remove the pending enrolment, record
  outcome `failed` with the message (in memory, 24 h, as invites).

**Confirm** (`POST /v1/devices/enrolments/{id}/confirm`, body
`{"public_key": "<base64>", "words_match": true}`; both required,
`400` otherwise). `409` when there is no candidate, it has expired, or
`public_key` differs from the candidate (an older page cannot confirm a
newer reply). The web form needs the admin password and the ticked box
"The six words on the device match these" (§24.13); `bwf device confirm`
prints the words and asks `[y/N]` on stdin (no `--yes`). Then, in
**one** `store.Update`, after checking again the caps, the name's
uniqueness, the key's uniqueness and (for `set`) that the set still has
no device:

- a new device set (§24.8.1), or the reattached set gets `device_id`
  and loses `device_revoked_at`;
- the device record (§24.14): new local id (`state.NewID`), name,
  public key, device secret, rendezvous (the enrolment's), proto
  version, software, os, arch, set id, `created_at`, `enrolled_at`;
- the pending enrolment removed; outcome `done`.

Then `AddPeer` (no address, keepalive off), `storage.AddDevice`, start
the device manager (§24.5.1; it publishes at once), and in the
background `restic init` of the set's repository if it has none and
restic is usable (otherwise the first session does it, §24.7.4). Event
`devices`: "NAME was added as a device. Its backups go to the set NAME
(to every friend | to Bob, Carol | on this box only)."

**Cancel or decline** (`DELETE /v1/devices/enrolments/{id}`): removes
the pending enrolment; if still `waiting`, `DELETE mailbox` first (an
enrol that starts later gets `410`). Outcome `cancelled` (waiting) or
`declined` (candidate). Nothing reaches the device: it sees only that
the box never answers (§24.3.6).

**Expiry:** a `waiting` enrolment at `expires_at`: removed, `DELETE
mailbox`, outcome `expired`. A candidate at its `expires_at`: removed,
outcome `expired`, event. Requests that notice an expiry record it
first, as §12.2.

**Restart:** pending enrolments and candidates are persisted; the worker
resumes for `waiting` ones (§12.6 inviter rows).

#### 24.3.6 The device: enrol, confirm, connect

**Enrol** (`POST /v1/enrol {"code"}`; CLI `bwf enrol CODE`; web
`/welcome/enrol` or Settings). Role `device`; `409` when a device link
exists that is not `revoked` ("this device is already enrolled with
BOX; run bwf enrol --forget first"). Then:

1. `ParseEnrolCode` (`422` with its message).
2. The rendezvous from the code (§24.3.2); `GET /v1/info`,
   `CheckVersion`.
3. `StretchEnrolCode`, keys. `GET mailbox/a?wait=0`. `404`: "device code
   not found: it may have expired (codes last 15 minutes) or been
   cancelled; make a new one on the box". `410`: "this device code has
   already been used, cancelled or has expired".
4. `OpenEnrolMessage`; failure: "could not read the box's message; check
   the code". `role` `box`; the key is not our own.
5. `NegotiateVersion`; none: `PUT mailbox/b` best effort, `422`.
6. `share_b`, seal slot b, `DeriveDeviceSecret` (failure: "the box's
   message is invalid").
7. `store.Update`: `device_link` = `{state: "confirm_needed", box key,
   box name, device name (slot a's), device secret, rendezvous,
   proto_version, created_at, expires_at = now + Timing.EnrolConfirm,
   setup: {message_b}}`. Persisted before the PUT, as §12.3 step 8.
8. `PUT mailbox/b`: `200`/`201` clears `setup`; `409` or `410` removes
   the link and answers `422` "this device code has already been used";
   a network error, `429` or `503` keeps it and retries in the
   background (30 s doubling to 5 min, honouring `Retry-After`) until
   `expires_at`, and answers `502` "saved; bwfd keeps trying to reach the
   rendezvous".
9. Answer `DeviceEnrolment` (§24.11.3) with `box_name`, `device_name`,
   `box_public_key`, `words`, `expires_at`. Event `device`.

**Confirm** (`POST /v1/enrol/confirm {"box_public_key", "words_match":
true}`, both required): `409` unless the link is `confirm_needed`, not
expired, with that box key. `store.Update`: state `waiting_box`,
`confirmed_at`. Then `AddPeer(box key, wg_psk)` with no address, start
the device-side manager: publish the device's blob (§24.5.3), fetch the
box's slot every `Timing.FetchChecking` (2 s) while `waiting_box`, and
install and run the connectivity check as §12.5 once a blob arrives.

**Connected:** after the first successful `POST /v1/hello`, the device
calls `GET /v1/device/config` (§24.6) and in one write stores `set_id`,
the names, `first_connected_at`, state `active`. Event `device`: "This
device is now backed up by BOX." If folders are set, a run starts at once
(§24.9.4); otherwise status shows `no_sources`.

**Cancel** (`POST /v1/enrol/cancel`, before `active`): removes the link
and the peer. The box's candidate, if any, expires there.

**Timeouts:** a `confirm_needed` link is removed at `expires_at` (event:
"The enrolment was not confirmed on this device in time"); a
`waiting_box` link that has not connected `Timing.EnrolWait` (1 h) after
`created_at` is removed (event: "BOX did not confirm this device within
an hour; make a new code on the box").

**Forget** (`POST /v1/enrol/forget`, an `active` or `revoked` link; CLI
`bwf enrol --forget` asks `[y/N]`): removes the link and the peer and
keeps the device's folders, schedule and history, so a new enrolment
(for example with a new box after a disaster, §24.16.8) continues with
the same settings. It does not tell the box; the box's owner revokes
there.

#### 24.3.7 What the users compare, and why both sides block

The six words are `pairing.VerificationPhrase(box key, device key)`
(§2.2): the same function, word list and order-independence as pairing.
The box shows them as soon as the candidate exists; the device shows them
right after its slot b is posted (it knows both keys then). The texts:

- device: "Your box BOX_NAME shows six words. They must be exactly
  these: WORDS. Do they match? [y/N]" (web: a "They match" and a "They
  do not match" button; "do not match" cancels);
- box: "A device answered the code for NAME (OS/ARCH, SOFTWARE). Check
  that the device shows exactly these six words: WORDS. Confirm only if
  they match and you are enrolling this device yourself."

| Attack | Stopped by |
|---|---|
| Someone who saw the code enrols their own computer first | the box's confirmation: the admin sees words that the real laptop does not show (and the real laptop's enrol fails with "already used", a second warning) |
| A malicious rendezvous that also guessed the code (§24.3.2) plays the device towards the box and the box towards the device | both confirmations: each side's words come from different key pairs. The attacker moves last towards the box (as §2.2), so it needs a second preimage over 48 bits within 15 minutes, *after* breaking the code |
| A laptop enrolled with the wrong box (a man in the middle) would hand that box its files, readable with a password the attacker controls | the device's confirmation, which is blocking for this reason: the device's stakes are higher than the box's, because a device backs up everything in its folders |

Neither confirmation can be skipped by a flag or a hook. Like pairing,
the words raise an attack's cost; they are not a proof (§2.2).

### 24.4 Rendezvous use

> **Amended by §25.4:** the box's device links share one token bucket for rendezvous requests (2 per second, burst 20); the "32 devices" budget no longer applies.

The rendezvous server and API v1 do not change, and the public server is
not touched. A device link uses three things the API already has:

| Use | When | Bearer id |
|---|---|---|
| Mailbox (§6.2) | one per enrolment, slot a by the box, slot b by the device, deleted by the box | `mailbox_id` from the enrolment root |
| Endpoints (§6.3) | for the life of the device link: slot a written by the box, slot b by the device | `pair_id` from the device secret |
| UDP echo (§5.1) | the device's own discovery probes, from the shared socket | none |

**Request rates per device link** (all intervals are `Timing` fields,
§24.18; ±10 % jitter on the slow ones, as §12.5):

| Who | Request | Interval |
|---|---|---|
| box | publish its slot a | `Publish` (10 min) and when its candidates change (local addresses are re-read every `LocalAddrWatch`, 60 s) |
| box | fetch the device's slot b while the device is **not connected** | `DeviceFetchDown` (30 s) for `LongDownAfter` (1 h) after the device was last seen, then `DeviceFetchLongDown` (60 s), never slower |
| box | fetch slot b while connected | `FetchUp` (10 min), counter only (§5.3) |
| device | publish its slot b | `Publish` and at every network event (§24.5.5), at most once per 30 s |
| device | fetch the box's slot a | §12.5's schedule (2 s during a check, 30 s while down, 5 min after an hour down), and at once at every network event |
| device | echo probes | §13's schedule, and at once at every network event (at most once per 10 s) |

A box with 32 devices that are all away fetches about 32 slots a
minute (0.53 requests per second) plus its publishes: well below §6.7's
5 requests per second per address (burst 60). Each device link adds two
endpoint entries at the rendezvous. An endpoint entry lives 30 days
(`EndpointTTL`): a device switched off for longer has no blob until it
starts again, which is when it publishes.

The box's fetch interval of a device's slot is the floor of the
reconnect time when both sides are behind NAT (§24.5.5), because
endpoints have no long poll. A faster path would need a rendezvous
change ("doorbell"), which is out of scope (§24.22 item 5).

At revoke the box publishes a retired blob `{"retired": "revoked",
"candidates": []}` in its slot a through the `retired_blobs` outbox
(§22.7.2 mechanism), then stops publishing and fetching for that
`pair_id`.

### 24.5 Tunnel and peers

#### 24.5.1 On the box

- Each enrolled device is one WireGuard peer: its public key, the
  link's `wg_psk`, `AllowedIPs` = the device's derived `/128` (plan §4).
  Added at confirmation and at every start (no address, keepalive off,
  as §11.2 starts partners), removed at revoke.
- **Identification.** The storage and control services map a source
  address to a device id through a map of their own, separate from the
  pairings' (§24.6, §24.7). A device's address never identifies a
  pairing and a pairing's never identifies a device (test).
- **The box never dials a device.** It sends no hello, no liveness ping
  and no status poll to a device. A device is **connected** while its
  last handshake is within `TunnelUpWindow` (180 s, measured with the
  manager's monotonic `handshakeClock`, §12.5) or its last control
  request is less than 60 s old. `last_seen_at` is the latest of the
  two; it is persisted at most every 10 minutes, at revoke and at stop.
- **Device manager** (one per device, the §12.5 manager with these
  differences): publish as §12.5 (candidates per §24.5.3); fetch as
  §24.4; install the device's candidates (order: the endpoint in use
  if the device is connected, else the last confirmed endpoint; the
  device's local candidates, IPv6, IPv4; at most 8) when a blob with a
  **newer** counter arrives, **unless** the device's control requests
  reached the box within `LivenessInterval` + 5 s **and** its current
  endpoint is one of the blob's candidates; and once at start from the
  device's last accepted blob if it is less than
  `DeviceKeepaliveWindow` old; no connectivity check, no hello, no
  first-install yield (§24.5.4). The counter is stored only when the
  blob is installed, so a skipped blob is still newer at the next
  fetch. The fetch cadence is `FetchUp` only while those control
  requests are fresh, otherwise `DeviceFetchDown` /
  `DeviceFetchLongDown`. *(Builder's correction: the earlier text
  installed only "while the device is not connected", but a laptop
  that left its network stays "connected" for `TunnelUpWindow` after
  its last handshake and was fetched only every `FetchUp`, so the
  punch of the third row of §24.5.5 waited minutes; netsim
  `TestDeviceRoaming` found it.)*
- **No packets to stale addresses.** The box's persistent keepalive for
  a device peer is **on only** while the device is connected, and for
  `DeviceKeepaliveWindow` (10 min) after the box installed candidates
  from a newer blob. Otherwise it is off (`tunnel.SetPeerKeepalive(pub,
  0)`, §24.5.6), so a laptop that left a hotel network does not get
  handshake initiations sent to that network's addresses for ever. Within
  a window the box sends at most one initiation per 5 s
  (`RekeyTimeout`) to at most 8 addresses (148 bytes each).
- When the box accepts a newer device blob while that device is not
  connected, it also wakes its discovery loop (probe now, republish if
  its observed addresses changed), so its own published address is fresh
  for the punch. Devices do **not** count for the 25 s `ProbeDown`
  cadence of §13 (laptops are away or asleep most of the time; counting
  them would keep every box at the fast probe rate).

#### 24.5.2 On the device

- One peer, the box: its key, `wg_psk`, `AllowedIPs` = the box's derived
  `/128`. Keepalive as §12.5 (off until an address is known, then the
  default 25 s).
- **Nothing listens in the device's netstack.** The device only dials
  `[box]:8000` and `[box]:8001`.
- **UDP port:** `--udp-port` / `BWF_UDP_PORT` / the setting, default
  41820 as on a box; `0` picks a random port at each start (allowed, but
  a fixed port keeps NAT mappings stable across restarts).
- **Rendezvous:** the one stored in the device link (from the code).
  The device's discovery probes ask that rendezvous's echo.
- **Session forwarder.** For each session (§24.7.4) the device opens a
  forwarder (§17.3) on `127.0.0.1:0` to `[box]:8000`, which lives only as
  long as the session. It requires a token: the first HTTP request on
  each accepted connection must carry `Authorization: Basic
  base64("bwf:" + token)` (token: 32 bytes from `crypto/rand`, base64url
  without padding, new per session). The forwarder reads that request's
  head (at most 8 KiB, 5 s), compares the token in constant time, and on
  a match forwards the bytes already read and splices the rest of the
  connection as today; otherwise it answers `401` (minimal response, as
  the forwarder's own errors) and closes. One check per connection is
  enough: an HTTP/1.1 connection belongs to one client process. restic
  gets the token in its repository URL `rest:http://bwf:TOKEN@127.0.0.1:PORT/`,
  passed through the child's environment (`RESTIC_REPOSITORY`), never in
  argv, so another local user cannot read it from the process list. A
  test checks that the token never appears in a log, an event, `last_error`
  or argv (restic prints such URLs with the password replaced; the
  builder checks it with 0.18.0 and redacts in bwf as well).
  `forwarder.Config` gains `Token string` ("" = no check, the partner
  forwarders as today).

#### 24.5.3 Endpoint blobs on a device link

- Format, envelope and counter rule: §5 unchanged. Keys from
  `DerivePairKeys(device secret)`; the box writes slot a, the device
  slot b.
- **New candidate source `"local"`**: an address of one of the writer's
  own interfaces (or the box's `local_endpoint` setting), as an IP
  literal `host:port`, unmapped, passing `discovery.Usable`, not
  loopback (a test hook admits loopback, §24.18).
- **Only on device links.** `pairing.OpenEndpointBlob` gains an options
  argument (`pairing.BlobOptions{DeviceLink bool}`); with `DeviceLink`
  false, `local` and the retired value `revoked` stay `ErrInvalidMessage`
  exactly as today. The daemon passes `DeviceLink: true` only for device
  links, and never writes either value into a pairing's blob (tests: a
  pairing blob with a `local` candidate is refused; the box's pairing
  blobs never contain one, also while devices are enrolled).
- **What each side publishes**, at most 8 (`MaxCandidates`):
  - box: its manual endpoint, its observed addresses (at most 4), its
    local candidates (at most 3);
  - device: its observed addresses, its local candidates (at most 3).
    Devices have no manual endpoint.
- **Local candidates:** the box's `settings.local_endpoint` (an IP
  literal `host:port`, box only, for Docker bridge networking or a box
  with many interfaces) replaces the automatic list. Otherwise: up to
  two IPv4 private (RFC 1918) addresses, then one IPv6 address (unique
  local or global unicast), from interfaces that are up, not loopback,
  not point-to-point, and whose name does not start with `docker`,
  `br-`, `veth`, `virbr`, `vmnet`, `vboxnet`, `utun`, `tun`, `tap`,
  `wg`, `tailscale` or `zt`, in interface index order, with the port the
  shared socket is bound to. Re-read every `LocalAddrWatch` (box) or
  `NetWatch` (device); a change republishes.
- **Retired value `"revoked"`**: written by the box at revoke (§24.4).
  A device that accepts it (counter rule first) sets its link to
  `revoked`, removes the peer, stops its manager and schedule, and shows
  "BOX removed this device. Its backups stay on BOX. To back up again,
  ask for a new device code and run bwf enrol --forget, then bwf enrol
  CODE." Event `device`.
- §13.3's rule "a box never publishes its LAN or interface addresses"
  stays for pairings. A device link's blob is read only by the
  household's own device, and the rendezvous sees ciphertext only.

#### 24.5.4 Candidates on the device, and the LAN without a rendezvous

- The device persists, in `device_link`, the candidates of the box's
  last accepted blob (`box_candidates`, at most 8, with their sources)
  and the last endpoint that authenticated (`confirmed_endpoint`).
- **At start**, before any rendezvous answer, the device installs the
  persisted set at once. So on the home LAN the device reaches its box
  even when the internet or the rendezvous is down, as long as the box's
  LAN address has not changed. (A box whose LAN address changed while
  the rendezvous was unreachable cannot be found: §24.22 known gaps.)
- **Order:** the confirmed endpoint, the box's local candidates, its
  IPv6, its IPv4 candidates (observed and manual, names resolved as
  §5.1); at most 8.
- **When to install:** §13.3's rule (while the tunnel is down), and in
  addition at every network event even while it looks up (§24.5.5): after
  a network change, the confirmed endpoint may be unreachable from the
  new network. Installing makes WireGuard send to every candidate until
  one authenticates, which costs a few packets on a path that still
  works.
- The device does not wait a first-install yield: the box adds no
  address of its own for a device until a device blob arrives, so their
  initiations rarely cross; the box's install after a newer device blob
  is what punches when both are behind NAT.

#### 24.5.5 Liveness, network events and reconnect times

**The device's net watch** runs every `Timing.NetWatch` (5 s):

- **Interface change:** the sorted list of (interface name, usable
  unicast addresses) of the up interfaces differs from the last tick.
- **Wake:** with `w` the wall-clock difference since the last tick
  (both readings taken with `time.Now().Round(0)`, which strips the
  monotonic reading) and `m` the monotonic difference, a wake is
  `w − m > Timing.WakeGap` (10 s; on Linux and Windows the monotonic
  clock stops during suspend) or `m > NetWatch + WakeGap` (the process
  was stopped, or the platform's monotonic clock counts suspend). A
  step of the system clock (NTP) also looks like a wake; that costs one
  needless recheck.
- Both are **network events**, coalesced to at most one per tick.
  Handling an event may take seconds (step 3 may resolve host names);
  that time is no sleep, so both readings for the next tick move on by
  it, measured on the monotonic clock. Without an event each tick's
  readings are the next tick's baseline, so no step is lost between
  ticks.
- **The net watch handles the event itself** (steps 1 and 3 and the
  fast window, and step 5), then nudges the fetch loop (step 2) and the
  hello loop (step 4) through **one channel each** (capacity 1, a
  non-blocking send). As first built, both loops read one shared
  channel of capacity 2 and the hello loop ran steps 1, 3 and 5: while
  the hello loop waited on a hello to the dead path (up to 10 s, which
  is likely right after a change or a wake), the fetch loop could take
  both tokens, and the event was lost; netsim measured 39 s and 69 s
  instead of about 1 s for the cases that need the reinstall (review of
  slice 1). Unit tests: the wake rule (`isWake`) with stepped wall and
  monotonic clocks, the net watch with a fake clock and fake interfaces
  (exactly one token per loop), and an event handled while a hello
  hangs.

**On a network event** the device:

1. re-reads its local candidates and wakes discovery (an echo probe at
   once); either change republishes its blob;
2. fetches the box's slot at once;
3. installs the candidate set (§24.5.4), also while the tunnel looks up;
4. sends one `POST /v1/hello` with `Timing.EventHelloTimeout` (3 s). An
   answer ends it. No answer marks the tunnel down at once, as three
   liveness misses would (§18.2), and starts the down path: the
   connectivity check (hello every `HelloInterval`, 5 s) and box-slot
   fetches every `FetchChecking` (2 s) for `Timing.EventFastWindow`
   (2 min), then §12.5's schedule;
5. after a wake, runs the schedule's catch-up rule (§24.9.4).

A run in progress is not stopped by a network event; restic's requests
fail through the forwarder (`503 bwf tunnel to the box is down`) only
while the tunnel is down, and restic retries them (§24.7.6).

**Liveness:** the device pings the box with `POST /v1/hello` as §18.2
(25 s, 3 misses). The box has no liveness loop for devices (§24.5.1).

**Reconnect targets** (the tests of §24.19 check them). `E ≤ NetWatch`
is the time to notice the change or wake (5 s); `R` is WireGuard's
`RekeyTimeout` (5 s), the most a handshake waits for its next attempt.

| Situation | Worst case | Typical |
|---|---|---|
| Home LAN, the box's local candidate right | `E + EventHelloTimeout + R` ≈ 13 s | 1 to 6 s |
| Away; the box reachable directly (public IPv4, a port forward, or IPv6 that the box's firewall admits) | as above ≈ 13 s (the persisted set holds the box's observed and manual addresses) | 1 to 6 s |
| Away; both behind ordinary NAT (a punch is needed) | `E + 5 s` (probe and publish) `+ DeviceFetchLongDown` (60 s) `+ 2R` ≈ 80 s; with the device seen within the last hour, `DeviceFetchDown` (30 s) instead: ≈ 50 s. A laptop that moves **while connected** (home to hotel): the box notices its pings stopped after at most `LivenessInterval + 5 s` (30 s) and fetches at the next `UpPoll` (5 s), or a slow-cadence fetch just before the new blob delays it by `DeviceFetchDown`: ≈ 55 s (builder's correction, §24.5.1; netsim measured 46 s and 54 s against its 60 s bound, a thin margin) | 20 to 45 s |
| Both behind restrictive or carrier-grade NAT with no IPv6 | not supported (plan §7.5); `bwf status` and `bwf diagnose` give §13.4's explanation naming the box | — |
| Home LAN, internet and rendezvous down | the persisted candidates: as the first row | 1 to 6 s |

#### 24.5.6 `internal/tunnel`: one addition

```go
// SetPeerKeepalive sets a known peer's persistent keepalive: 0 turns it
// off. It returns ErrUnknownPeer for an unknown peer (checked first, as
// SetPeerCandidates does, because update_only is silently a no-op).
func (t *Tunnel) SetPeerKeepalive(pub PublicKey, d time.Duration) error
```

UAPI `public_key=…`, `update_only=true`,
`persistent_keepalive_interval=<whole seconds>`. Turning it on from 0
makes wireguard-go send a keepalive at once (`pkaOn`, §13.2), which
starts a handshake to the installed candidates. Nothing else in the
tunnel changes; the bind, the probe magic and the netstack isolation are
as built.

### 24.6 Control API for devices (the box answers; control version 1)

**Identity.** `control.ServerConfig` gains:

```go
// IdentifyDevice maps a caller's tunnel address to an enrolled device's
// local id (contracts §24.6). nil: no device is served (404 unknown_api
// on every device route).
IdentifyDevice func(remote netip.Addr) (deviceID string, ok bool)
// Device handlers; each answers only callers that IdentifyDevice knows.
DeviceConfig  func(deviceID string) (DeviceConfig, error)
DeviceStatus  func(deviceID string) (DeviceStatus, error)
DeviceSession func(deviceID string, req DeviceSessionRequest) (DeviceSession, error)
DeviceRenew   func(deviceID, sessionID string) (DeviceRenewal, error)
DeviceEnd     func(deviceID, sessionID string, req DeviceSessionEnd) error
OnDeviceHello func(deviceID string, req HelloRequest, agreed int)
```

- `POST /v1/hello` answers a device exactly as it answers a partner
  (version negotiation, §10); `OnDeviceHello` records the device's
  software (written as §18.2's "never waits for the store") and its
  `last_seen_at`.
- **Every partner route** (`/v1/status`, `/v1/hold...`, `/v1/unpair...`,
  `/v1/recovery-identity`, `/v1/removal`) answers a device caller `403
  unknown_peer`, as for an address that is no partner. **Every device
  route** answers a partner caller `403 unknown_peer`. `Identify` and
  `IdentifyDevice` never both know an address (test).
- Request bodies at most 8 KiB (`413`). Errors are §10's JSON
  `{"error", "message"}`.

| Method and path | Request | Answer |
|---|---|---|
| `GET /v1/device/config` | none | `200 DeviceConfig` |
| `GET /v1/device/status` | none | `200 DeviceStatus` |
| `POST /v1/device/session` | `DeviceSessionRequest` | `200 DeviceSession`; `409 busy` (with `retry_after_s`); `409 paused`; `503 unavailable` (the box cannot run restic and the repository has no config yet) |
| `POST /v1/device/session/{id}/renew` | `{}` | `200 DeviceRenewal`; `404 not_found` (unknown or expired: the session is over) |
| `POST /v1/device/session/{id}/end` | `DeviceSessionEnd` | `204`; `404 not_found` |

```go
package control

type DeviceConfig struct {
    DeviceID      string `json:"device_id"`       // the box's local id for this device
    Name          string `json:"name"`            // as recorded on the box (renames show here)
    BoxName       string `json:"box_name"`
    SetID         string `json:"set_id"`
    BackupOldDays int    `json:"backup_old_days"` // in force for this device (0: off)
    Paused        bool   `json:"paused"`          // the box's owner paused the device set
}
type DeviceStatus struct {
    SetID                 string        `json:"set_id"`
    Snapshots             int           `json:"snapshots"`
    SizeBytes             uint64        `json:"size_bytes"`
    LastSnapshotArrivedAt time.Time     `json:"last_snapshot_arrived_at,omitzero"` // §24.10
    LastPruneAt           time.Time     `json:"last_prune_at,omitzero"`
    Copies                []DeviceCopy  `json:"copies"`   // one per destination; never null
    Warnings              []string      `json:"warnings"` // codes of §24.15 the box shows for this set; never null
}
type DeviceCopy struct {
    Friend                   string    `json:"friend"` // the friend's name on the box (household-internal)
    State                    string    `json:"state"`  // the mirror state of §19.10.1
    NewestSnapshotMirroredAt time.Time `json:"newest_snapshot_mirrored_at,omitzero"`
    LastCompleteAt           time.Time `json:"last_complete_at,omitzero"`
}
type DeviceSessionRequest struct {
    Kind string `json:"kind"` // "backup" | "read"
}
type DeviceSession struct {
    ID        string       `json:"session"`   // 32 hex, random
    Kind      string       `json:"kind"`
    Password  SecretString `json:"password"`  // the set's restic password (§19.2.2); see below
    Label     string       `json:"label"`     // the set label = the device name, for the bwf-label tag
    SetID     string       `json:"set_id"`
    ExpiresAt time.Time    `json:"expires_at"`
    RenewS    int64        `json:"renew_s"`   // renew at least this often (SessionRenew)
}
type DeviceRenewal struct {
    ExpiresAt time.Time `json:"expires_at"`
}
type DeviceSessionEnd struct {
    Result       string    `json:"result"`   // "ok" | "warning" | "failed" | "cancelled"
    Snapshot     string    `json:"snapshot"` // 64 hex, or "" (none written)
    StartedAt    time.Time `json:"started_at"`
    Error        string    `json:"error"`    // ≤ 2000 bytes, sanitized by the box
    Warning      string    `json:"warning"`  // ≤ 2000 bytes, sanitized by the box
    FilesNew     int64     `json:"files_new"`
    FilesChanged int64     `json:"files_changed"`
    BytesAdded   int64     `json:"bytes_added"`
}
```

- **The password.** `control` imports no bwf package (§0.2), so it has
  its own `SecretString` with the §0.3 pattern; its JSON encoding is the
  only place the real value is written (an explicit
  `MarshalJSON`, used by this one answer, with a comment and a test that
  no other type embeds it). The client decodes it into the same type.
  The password is never logged, never in an event, an error, argv or
  the environment (§19.9); on the device it lives in memory for the
  run and is written to restic's stdin (§24.9.1).
- **Strings from the device** (`error`, `warning`) are untrusted: the
  box keeps at most 2000 bytes, drops invalid UTF-8, control
  characters and the bidirectional runes of §4.2, and shows them as
  text only (templates escape anyway). Counts must be ≥ 0 (`400`
  otherwise); `snapshot` is "" or 64 lowercase hex (`400`).
- A client (`control.Client`) gains `DeviceConfig`, `DeviceStatus`,
  `DeviceSession`, `DeviceRenew`, `DeviceEnd`, each with a 10 s timeout
  and a 64 KiB answer limit. A `404 unknown_api` on a device route means
  the box's bwf is older than this slice (§24.17): the device shows
  `box_unsupported`.

### 24.7 The device's repository on the box

#### 24.7.1 Where and how it is served

- The device set's repository is the ordinary local repository of a set,
  `<data>/sets/<set_id>/repo` (§19.9), so the box's restic (init,
  retention, checks, restore), the mirror engine and fetch (§22.8) work
  on it unchanged.
- The storage service on `[box tunnel]:8000` serves it **to that device
  only**, at the root `/` (the device has one repository; there is no
  `/sets/` for a device). The caller is identified by its source
  address, as for partners (§17.2): a device's address maps to its
  device id, never to a partner's area, and a partner's address never
  reaches a device's repository.
- It is served by rest-server's `repo` handler (`repo.New(<repo dir>,
  repo.Options{AppendOnly: true, BlobMetricFunc: ...})`, as §17.1),
  behind a bwf wrapper that applies the policy below **before** the
  handler sees the request. rest-server's append-only mode refuses
  overwriting an existing object (`403`) and every delete outside
  `locks/`; it writes uploads to a temporary file and renames it, and
  checks each upload's SHA-256 against its name.

```go
package storage

// DeviceAccess is what a device may do right now, from its sessions.
type DeviceAccess int
const (
    DeviceNone   DeviceAccess = iota // no session: everything 403
    DeviceRead                        // a read session
    DeviceBackup                      // a backup session (read rights included)
)
type DevicePolicy struct {
    QuotaBytes uint64 // this device's quota; 0 = none (§24.7.5)
}
// AddDevice serves repoDir to the device whose tunnel address is device.
// access is called on every request (cheap, no I/O); cap reports the
// room left under the box-wide device cap (§24.7.5), math.MaxUint64 when
// there is none.
func (s *Service) AddDevice(ctx context.Context, id string, device netip.Addr, repoDir string,
    p DevicePolicy, access func() DeviceAccess, cap func() uint64) (*DeviceRepo, error)
func (s *Service) RemoveDevice(id string)        // unserves; closes the device's open connections
func (d *DeviceRepo) CloseConns()                // closes the device's open storage connections
func (d *DeviceRepo) Usage() (used uint64, files int64)
func (d *DeviceRepo) Rescan() error
func (d *DeviceRepo) SetPolicy(p DevicePolicy)
```

#### 24.7.2 Policy (the append-only device REST policy)

| Request (path relative to the repository) | `DeviceBackup` | `DeviceRead` | `DeviceNone` |
|---|---|---|---|
| `GET`/`HEAD /config` | yes | yes | `403` |
| `GET /{data,index,keys,locks,snapshots}/` (listing, v1 and v2) | yes | yes | `403` |
| `GET`/`HEAD` an object | yes | yes | `403` |
| `POST /data/{id}`, `/index/{id}`, `/snapshots/{id}` (a new object) | yes: hash checked, quota and cap (`507`) | `403` | `403` |
| the same for an object that exists | `403` (append-only) | `403` | `403` |
| `POST /locks/{id}`, `DELETE /locks/{id}` | yes | yes | `403` |
| `POST /keys/{id}` | `403` | `403` | `403` |
| `POST /?create=true`, `POST /config` (init) | `403` | `403` | `403` |
| `DELETE` of anything outside `locks/` | `403` | `403` | `403` |
| `/sets/...`, any other path, any other method | `404` / `405` | `404` / `405` | `403` |

- Refusals are `text/plain` with a sentence restic prints:
  `403` "bwf: no backup session is open for this device" (no session),
  "bwf: a device cannot delete or overwrite backups on its box"
  (deletes, overwrites), "bwf: a device cannot change its repository's
  keys or config" (keys, config).
- **Why `keys/` and `config` are closed:** the box initialises the
  repository itself (§24.8.2) and the device never needs another key.
  A device that could add a key could hand out its own password scheme;
  one that could write `config` could not, but there is nothing it
  needs to write there.
- **Isolation (plan §4, §15.4):** a device reaches `[box]:8000` and
  `[box]:8001` only (the box's netstack forwards nothing between peers,
  as for partners), on 8000 only its own set's repository, and on 8001
  only `hello` and the device routes. Tests in §24.19.

#### 24.7.3 Locks

restic's lock files are **not** a boundary: a device may delete lock
files (it must, to remove its own), so it could delete the box's lock
too. The boundary is the **session gate** in the wrapper (§24.7.4): while
the box holds the set's exclusive operation (retention, a check, a fetch
merge, §19.9.1 and §22.8), no session exists and every device request
is `403`. Before such an operation, with no session active, the box runs
`restic unlock --remove-all` on the device set (any lock there belongs to
a device run that is gone, or to an earlier box run that was killed).

#### 24.7.4 Sessions

- **Kinds:** `backup` (one at a time per device) and `read` (at most 2 at
  once per device, for listings and restores). A backup session gives
  `DeviceBackup` access, a read session `DeviceRead`; the access is the
  highest of the device's live sessions.
- **Start** (`POST /v1/device/session`): refused with `409 paused` when
  the box's owner paused the device set ("BOX's owner paused this
  device's backups"); with `409 busy` and `retry_after_s` when the box
  holds the set's exclusive operation or a session of that kind is at
  its limit (reason in the message: "the box is tidying this device's
  backups (retention)", "a backup is already running"); with `503
  unavailable` when the repository has no `config` and the box cannot
  run restic. Otherwise: if the repository has no `config`, the box runs
  `restic init` first (box-side, derived password on stdin, under the
  set's operation lock), then takes the set's **shared** operation (the
  lock mirror rounds take, §19.10), creates the session (random 32-hex
  id, `expires_at = now + Timing.SessionLease`, 10 min) and answers
  with the password (§24.6).
- **Renew** every `Timing.SessionRenew` (2 min) by the device; each
  renewal moves `expires_at` to `now + SessionLease`.
- **End** (`POST .../end`): the box releases the shared operation and
  records the run (§24.8.3). If no session of the device is left, it
  closes the device's open storage connections (`CloseConns`).
- **Expiry:** a session not renewed by `expires_at` ends as `failed`
  ("the device stopped renewing its session; it may have gone to sleep or
  lost its connection") with the same release and connection close. A
  laptop that slept in the middle of a backup and wakes later finds its
  requests refused with `403`, its renewal `404`, and starts a new
  session (§24.9.4); restic's uploads before the sleep are kept and reused
  where restic had indexed them.
- **Exclusive operations wait for sessions.** Retention and checks on a
  device set start only when no session is active. If a session stays
  active for 2 minutes after one is due, it is postponed to the next
  session end (the §19.9.1 rule and its `retention_postponed` warning
  after 24 h apply).
- **Revoke** ends every session of the device at once (`failed`,
  "revoked").
- Sessions live in memory; a box restart ends them (the device's next
  request is refused and it starts again).

#### 24.7.5 Accounting and caps

> **Amended by §25.2:** a box default limit for new devices, and `quota_bytes`, `used_bytes`, `store_full` in the device status.

Product-model §6 gives the box's store for devices its own accounting and
an optional overall cap:

- **Accounting:** one ledger per device repository, the §17.2/§19.5.4
  ledger (charge per file, reservations, `MaxFiles` not applied), fed by
  rest-server's blob metric for device uploads, rebuilt by a scan at
  `AddDevice`, after every box operation that writes or deletes in the
  repository (init, retention, fetch, merge) and in the daily
  `RescanAll`. Box-side writes are not gated.
- **Per-device quota:** `devices[].quota_bytes`, default **0 = none**.
  An upload that would pass it answers `507` ("bwf: this device's space
  on the box is full (N GB)").
- **Box-wide cap:** `settings.device_store_cap_bytes`, default **0 =
  none**: the sum of every device repository's usage. An upload that would
  pass it answers `507` ("bwf: the box's space for devices is full").
- Both defaults are "none" because product-model §6 calls the cap
  optional; §24.22 item 3 asks the owner. Until a revoke, a stolen
  laptop can fill the box's disk with appended junk (§24.16.4); a cap
  bounds that.
- Status: `Device.SizeBytes` (the ledger's usage), the set's
  `run.size_bytes` (§19.9) and the cap in force.

#### 24.7.6 What the device's restic sees

| Situation | Device side |
|---|---|
| The box is tidying the set (`409 busy`) | bwfd does not start restic; it retries after `retry_after_s` (at most 5 min apart) for up to 30 minutes, then leaves the run to the next slot (§24.9.4) |
| The session expired while the laptop slept | restic's requests get `403` "no backup session"; restic fails; bwfd ends the run as `failed` and starts a new session (§24.9.4) |
| The tunnel went down during a run | the forwarder answers `503 bwf tunnel to the box is down`; restic retries its requests for a while (its own backoff), then fails; bwfd keeps the session renewed while it can and retries the run after reconnecting |
| Quota or cap reached | `507`; restic fails; the run fails with "the box has no more space for this device" |
| A delete, an overwrite, a key or config write | `403` with the sentences above; an honest restic never sends these during `backup`, `snapshots`, `ls` or `restore` |
| The box's owner paused the device set | `409 paused`; no run; status shows `box_paused` |

### 24.8 Device sets on the box

#### 24.8.1 Definition

`BackupSet` (§19.3.2) gains three fields (schema v8, §24.14):

```go
Source          string    // "box" (as before) | "device"
DeviceID        string    // the enrolled device that writes it; "" when none (revoked, adopted)
DeviceRevokedAt time.Time // zero unless the set's device was revoked
```

A device set at creation (§24.3.5 confirm): a new id; label = the device
name; `sources` and `excludes` empty; destinations from the enrolment
request; `schedule` the §19.4.1 defaults (kept so the type stays one
shape, **not used for backups**: the device has its own schedule,
§24.9.3); `retention` `DefaultRetention()`; `paused` false.

`Validate`: a `box` set has 1..32 sources as before; a `device` set has
none, no excludes, and `device_id` either empty or naming an existing
device whose `set_id` is this set (one set per device, one device per
set). `device_revoked_at` only on a device set whose `device_id` is
empty (a reattach clears it).

#### 24.8.2 Rules that differ from a box set

- **Label = device name.** A rename of the device (§24.11.2) renames the
  set in the same write. `PUT /v1/sets/{ref}` with `label` on a set that
  has a device is `400` "rename the device instead"; after a revoke the
  label is the set's own and can be edited.
- `sources`, `excludes` and `schedule` in `PUT /v1/sets/{ref}` of a
  device set are `400` ("set on the device: its folders and schedule are
  chosen there"). `destinations`, `all_friends`, `retention` and `paused`
  work as for any set. `paused: true` refuses the device's sessions
  (`409 paused`, §24.7.4); retention and mirroring go on.
- **The runner never runs `backup` for a device set.** The scheduler
  skips it; `POST /v1/sets/{ref}/run` answers `409` "this set is backed up
  by NAME; start a backup on that device". The per-set `backup_old`
  alert is replaced by `device_backup_old` for device sets (§24.15).
  The checks (`check` weekly, `check --read-data-subset=5%` monthly) and
  `check_failed`, `local_corrupt` work as for any set.
- **Init:** the box initialises the repository (`restic init`, format 2,
  derived password on stdin) in the background after the confirmation,
  or at the first session (§24.7.4). The device never initialises it.
- **Mirroring** is unchanged (§19.10, §21.8): rounds after each session
  that ended with a new snapshot, after retention, on connect and
  hourly. "Ended with a new snapshot" means the device reported one that
  the box has, **or** the session left more snapshot files on the box's
  disk than before, whatever the device reported: the box goes by its
  own disk (a thief's restic reports nothing). The listing order (snapshots, index, data) already copes with a
  repository being appended to while a round runs.
- **Restore on the box** (`bwf restore SET`, the web restore page) works
  for a device set as for any set: the box owner can bring a laptop's
  files back onto the box, from local or from a friend.
- **`DELETE /v1/sets/{ref}`** on a set with a device is `409` "revoke the
  device NAME first". After a revoke it is an ordinary set delete
  (§19.4.1, §21.6).

#### 24.8.3 What the box records from a session

At each session end (and at expiry, as `failed`), in one state write:

- `run.last_run_at` = the session's start (box clock);
- for `result` `ok` or `warning` with a `snapshot` that **exists** in
  the repository's `snapshots/` directory: `run.last_success_at` = the
  end (box clock), `run.last_error` cleared, `run.warning` = the
  sanitized warning (or cleared); otherwise `run.last_error` = the
  sanitized error, or "the device reported snapshot X, which the box does
  not have" when it named one that is not there;
- `run.snapshots` (count of 64-hex names in `snapshots/`) and
  `run.size_bytes` (§24.7.5);
- the device's `runs` (at most 10, newest first, §24.14): start, end,
  kind, result, snapshot, counts, error or warning;
- `last_seen_at`.

Then, for a success: the retention rule (§24.10), the mirror rounds,
and the `device_backup_old` alert evaluation (§24.15). Event `devices`
for each run that failed, and for the first success after a failure
("NAME backed up again"); successes are otherwise not events (they would
fill the 200-event ring), they are in the device's `runs`.

`run.operation` is `"device_backup"` while a backup session is active,
so the set page and status show "NAME is backing up now".

#### 24.8.4 Revoke

`POST /v1/devices/{ref}/revoke` (§24.11.2; web: admin password and the
device name typed; CLI `bwf device revoke REF` asks for the name, or
`--confirm-name NAME`). In order:

1. Seal the retired blob `{"retired": "revoked", "candidates": []}` for
   the device link's `pair_id`, slot a (`NextCounter` of the link's
   `our_blob_counter`), before the write.
2. **One `store.Update`:** remove the device record; the set gets
   `device_id: ""` and `device_revoked_at: now`; the retired blob goes
   into `retired_blobs` (§22.10.1); the `device_backup_old` alert of the
   set clears ("Resolved: NAME was removed from this box") in the same
   write.
3. End every session of the device (§24.7.4); `RemovePeer(device key)`;
   `storage.RemoveDevice` (closes its connections); stop its manager.
   From here the device's key cannot complete a handshake (plan §15.8).
4. Publish the retired blob (outbox: retried until published, as M7).
   Event `devices`: "NAME was removed. Its backups stay on this box as the
   set NAME (copied to …); delete the set if you no longer need them."

The set is kept, keeps its destinations, retention and mirrors, and can
be restored from, renamed, deleted, or reattached. No session ends on
it any more, so **the box's runner runs its maintenance** on the set's
schedule (never a backup): the retention of §24.10, over arrival
times, once per local day, and the periodic checks of §19.9.1, under
the set's operation, then the mirror rounds. The same holds for a
device set adopted in recovery and not reattached (§24.8.6), once its
copy is home. A set whose device never backed up has no repository and
is skipped. (As first built, the runner skipped every device set, so a
revoked device's set was never pruned or checked again; review of
slice 1.) The retention's event is recorded only when it removed
snapshots.

#### 24.8.5 Rename and settings per device

`PUT /v1/devices/{ref}` with `name` (the §24.3.5 uniqueness rules; the
set label follows in the same write; event), `backup_old_days` (0 = the
box setting, 1..365, or `-1` = off for this device) and `quota_bytes`
(0 = none). The device learns a new name from `GET /v1/device/config` at
its next connection and before each run (its snapshots carry the new
`bwf-label` tag from then on, as a box set's rename does, §19.10).

#### 24.8.6 Reattach, and devices after a disaster

- **Reattach** (`POST /v1/devices` with `set`, §24.3.5 step 3): a device
  set without a device gets a new device. The set id, and so the
  password, stay the same; the history continues. Use: a reinstalled
  laptop, or a laptop that was revoked by mistake.
- **Recovery onto a new box** (§19.12, §22.8): `remote-sets` and `adopt`
  recognise a device set by the tag `bwf-device` on **any** of its
  snapshots (only a device's restic writes it, and a device writes only
  into its own set). Not the newest snapshot alone: a stolen laptop can
  write, before its revoke, one snapshot without the tag and dated in
  the future, which the old box keeps (excluded, §24.10) and mirrors;
  read from the newest snapshot, the set would be adopted as a box set
  with the thief's paths as sources and restic's claimed-time retention
  (review of slice 1). The adopted set gets `source: "device"`, no
  device, `device_revoked_at` = the adoption time, the label from
  `bwf-label` of the newest snapshot that carries `bwf-device`, no
  sources; `fetch_needed` as M7 (its copy must come home before a
  device can write to it). After the fetch, the laptop enrols again with
  `bwf device add NAME --set REF` on the new box, and `bwf enrol --forget`
  then `bwf enrol CODE` on the laptop.
- **Arrival times after a fetch or merge:** a snapshot file that the box
  itself writes into a device set (fetch, merge) gets its modification
  time set to the snapshot's claimed time when that is earlier than now
  (`os.Chtimes`, after reading the time with the derived password). Such
  files did not come from the device at this box, and without this every
  old snapshot would look like it arrived at the fetch and retention
  would keep them all (§24.10).

### 24.9 The device: runs, schedule, snapshots and restore

#### 24.9.1 restic on the device

- Found as on a box (§19.9.1): `bwfd --restic PATH`, else `BWF_RESTIC`,
  else `restic` on `PATH` (`restic.exe` on Windows); `restic version` at
  least 0.18.0 (`restic.MinVersion`). Missing or too old: status
  `restic_unavailable` with the reason, no runs, event `device`.
- **Environment built from scratch** as §19.9 (`PATH`, `HOME`,
  `TMPDIR`, `RESTIC_CACHE_DIR=<data>/cache/restic`), plus
  `RESTIC_REPOSITORY` with the session forwarder's URL and token
  (§24.5.2). On Windows also `SystemRoot`, `USERPROFILE`, `LOCALAPPDATA`,
  `TEMP` and `TMP` from bwfd's own environment (Go programs need
  `SystemRoot` on Windows; the builder verifies the list with restic
  0.18.0 on Windows if a machine is available, §24.22 known gaps). No
  `RESTIC_*` variable of bwfd's own environment is passed on.
- **Password** on standard input, as §19.9: from the session answer,
  held in memory for that run only, never written to a file, argv, the
  environment, a log or an event. The device does **not** store the set
  password (product-model §4 said "each laptop stores only its own set's
  password"; this departs from it, §24.22 item 4): its repository is
  reachable only through the box anyway, so a stored copy would add a
  secret at rest on the laptop and no ability.
- **Stopping restic:** on Unix as §19.9.1 (SIGINT, then SIGKILL after
  `restic.StopGrace`, 10 s). On Windows a child cannot be sent an
  interrupt: it is killed at once. A killed restic leaves a lock; the
  next run starts with `restic unlock` (stale locks only), and the box
  clears what is left before its own exclusive operations (§24.7.3).
- **The data directory is never backed up** (it holds the device's
  WireGuard key and device secret): the §19.9.1 marker file
  `.bwf-data-directory`, `--exclude-if-present` and `--exclude=<data>`,
  exactly as on a box.

#### 24.9.2 A backup run

1. `POST /v1/device/session {"kind": "backup"}` (§24.6); `409 busy`:
   §24.7.6; success: the password, label and set id.
2. Open the session forwarder (§24.5.2). Start renewing every
   `renew_s`.
3. `restic unlock` (stale locks only).
4. `restic backup --json --host bwf-device --tag bwf-set --tag
   bwf-device --tag bwf-label:<base64url(label), no padding>
   --exclude-if-present=.bwf-data-directory:bwf data directory: never
   backed up --exclude=<data dir> [--exclude=<pattern>]... -- <sources...>`.
   `--host` is fixed (a renamed or reinstalled laptop continues the same
   parent snapshots; the device's host name never enters the
   repository). Exit 0: `ok`; exit 3 (some files unreadable, snapshot
   written): `warning`; any other: `failed`. The summary line gives
   `snapshot_id`, `files_new`, `files_changed`, `data_added`. Missing
   sources and unreadable files as §19.9.1 (`warning`,
   `missing_sources`).
5. `POST .../end` with the result; close the forwarder; record the run
   in the device's own `history` (§24.14) and `run`.

A run that cannot reach the box at its start waits (§24.9.4); a run
whose session ends under it (§24.7.6) is `failed` and retried.

#### 24.9.3 The device's settings

> **Amended by §25.5:** a device's window (`jitter_s`) may be up to 12 hours.

Local to the device (the box cannot see or change them: a compromised box
must not be able to choose which files a laptop sends it):

- `sources`: 1..32 absolute paths, the §19.4.1 and §19.9.1 checks
  (exists, not a symbolic link, not the data directory or inside it);
- `excludes`: at most 64 restic patterns (§19.3.2 limits). The web
  form offers a per-OS list of cache and trash folders as one checkbox
  ("Skip caches and the trash"), added to `excludes` as ordinary
  patterns: Linux `~/.cache`, `~/.local/share/Trash`; macOS
  `~/Library/Caches`, `~/.Trash`; Windows `%LOCALAPPDATA%\Temp`,
  `%LOCALAPPDATA%\Microsoft\Windows\INetCache`, written with the paths
  expanded;
- `schedule`: the §19.3.2 `Schedule` type and validation. Default:
  every 24 h, `at` a random minute between 10:00 and 15:59 local time
  chosen when the folders are first saved (laptops are usually on in the
  day), jitter 1 h;
- `paused`.

#### 24.9.4 Schedule

- **Slots** as §19.9 (whole-hour intervals within a day, or every n-th
  day), with the delay in `[0, jitter)` derived from SHA-256 of the
  device's public key and the slot (stable over restarts).
- **Catch-up:** at start, at every wake (§24.5.5) and when the link
  becomes `active`, a run starts if the last success is older than the
  interval (or there is none) and the device is not paused. One run, no
  burst of missed slots.
- **Box unreachable** at a slot: the run is `waiting` ("waiting for
  BOX") and starts as soon as the box is connected, until the next slot
  replaces it.
- **Retries:** a failed run is retried after `Timing.DeviceRunRetry`
  (30 min), at most 3 times per slot; `409 busy` as §24.7.6.
- **Back up now** (`POST /v1/device/run`): starts a run at once (`200`
  with the run); `202` with the run `waiting` when the box is not
  connected; `409` while a run is in progress. Also when paused (the user
  asked), as §19.9.1.
- One run at a time. Stopping `bwfd` stops restic (§24.9.1) and ends the
  session as `cancelled` when the box is reachable.

#### 24.9.5 History

The device keeps its last 50 runs (`device.history`, §24.14): `id`,
`kind` (`scheduled`, `catch_up`, `now`, `retry`), `started_at`,
`ended_at`, `result` (`ok`, `warning`, `failed`, `cancelled`),
`snapshot`, `files_new`, `files_changed`, `bytes_added`, `error` (≤ 2000
bytes), `warning` (≤ 2000 bytes). `run` holds `state` (`idle`,
`waiting`, `running`, `paused`, `unavailable`), `next_run_at`,
`last_run_at`, `last_success_at`, `last_error`, `warning`,
`missing_sources`.

#### 24.9.6 Snapshots, browsing, restore

All three use a **read** session and `--no-lock` (nothing is written on
the box, and they work while a backup runs). They do not pass
`--no-cache`: the device's restic cache belongs to this one repository.

- **Snapshots** (`GET /v1/device/snapshots`): `restic snapshots --json
  --no-lock`, answered as §19.12's list (`id`, `time`, `paths`, the
  label), newest first by claimed time, with `warnings` as §19.12.
- **Browse** (`GET /v1/device/snapshots/{id}/ls?path=/abs/dir`): `restic
  ls --json --no-lock <id> <dir>`, the directory's direct entries only
  (`name`, `type`, `size`, `mtime`), at most 5000 entries
  (`truncated: true` beyond). The builder checks with 0.18.0 that a
  directory argument lists one level without `--recursive`; otherwise
  bwf filters by depth.
- **Restore** (`POST /v1/device/restore {"snapshot": "latest"|<id>,
  "target": "/abs/dir", "include": ["/path"]}`): §19.12's rules (target
  absolute, missing or an empty directory, not inside the data directory;
  include paths absolute, matched literally), `RestoreJob` and its
  routes (`GET /v1/restores/{id}`, cancel) as on a box; one restore at a
  time. The target is a native absolute path (`filepath.IsAbs`).
- **Paths inside a snapshot** (`ls`'s `path` and restore's `include`)
  are in restic's snapshot form on every OS: rooted at `/`, forward
  slashes, a Windows drive as the first element (`/C/Users/a`), which
  is what restic lists and the web UI sends back. On Windows a native
  path (`C:\Users\a`) is also accepted and converted to that form.
  An include becomes a literal `--include` pattern for the device's OS:
  elsewhere a backslash escapes `* ? [ ] \`; on Windows, where a
  backslash is a separator and not an escape, `[` is written as the
  class `[[]` (`*` and `?` cannot occur in a Windows name). As first
  built, restore required `filepath.IsAbs` for includes, which is false
  on Windows for `/C/...`, so restoring chosen files from the web UI
  could never work there (review of slice 1; checked in source only:
  device mode is tested on Linux, §24.22).

### 24.10 Retention on the box for device sets

**The problem.** restic's `forget --keep-*` chooses what to keep by each
snapshot's own time, which the writer chooses: restic's documentation
for `forget` warns about this for append-only repositories. A device (or
a thief with a laptop) could write snapshots dated in the future, or
back-dated into earlier days, weeks, months and years, so that the
buckets of `--keep-daily` and the others are filled by fakes and every
genuine snapshot is forgotten. The box's own prune would then delete the
data: "a device cannot delete" would not hold. For a home-only set the
loss would be immediate (holds exist only on friends' mirrors).

**The rule.** The box plans retention for a device set itself, over
times it can trust, and tells restic exactly which snapshots to forget:

1. **When:** after a session that ended with a new snapshot (as
   defined under Mirroring, §24.8.2), if the
   set's last retention (`latest(last_prune_at, created_at)`) is on an
   earlier local day: §19.9.1's rule, triggered by a session end
   instead of a box backup. Under the set's **exclusive** operation, so
   with no session active (§24.7.4); new sessions get `409 busy` until
   it is done.
2. `restic unlock --remove-all` (§24.7.3).
3. List: `restic snapshots --json --no-lock` (id, claimed time `C`) and,
   for each id, the **arrival time** `A` = the modification time of
   `snapshots/<id>` on the box's disk (rest-server writes the file when
   the upload arrives; the device cannot set it).
4. **Consistent** snapshots: `A − Timing.DeviceSnapshotLag ≤ C ≤ A +
   Timing.DeviceClockSkew` (24 h and 10 min). restic's snapshot time is
   when the backup started, so a backup that ran for less than a day
   arrives within the lag. A snapshot outside the window is
   **excluded**: kept, never forgotten by retention, and not counted in
   any bucket, so it cannot push a genuine one out. The set shows the
   warning `device_snapshot_time` with the count, and an event is
   recorded when the count grows ("N snapshots of NAME carry a time that
   does not match when they reached the box; they are kept. Check the
   laptop's clock. If the laptop was stolen, revoke it.").
5. **Plan** with `retention.Plan` over the consistent snapshots (below),
   each bucketed by its **arrival time `A`**, never by its claimed time
   `C`, in the box's local time zone, with the set's `retention`. The
   claimed time only decides consistency (step 4): bucketed by `C`, a
   snapshot back-dated within the lag (a thief's, claiming yesterday
   23:59 and arriving today) would become yesterday's newest and push
   the genuine snapshot of yesterday out of every bucket, and the box's
   own prune would delete it (review of slice 1). Snapshots the box
   wrote itself (a fetch or a merge, §24.8.6) arrive at their claimed
   time, so they keep their days.
6. `restic forget <id>...` with the ids to forget (at most 100 per
   call), then `restic prune` (default options), both with the derived
   password on stdin. A snapshot list that changed between step 3 and
   step 6 cannot happen: no session is active and the box holds the
   exclusive operation.
7. Rescan the ledger (§24.7.5); `last_prune_at`; mirror rounds (their
   deletes propagate to friends under the friends' holds, §21.8,
   unchanged). The checks of §19.9.1 follow when due.

```go
package retention

type Snapshot struct {
    ID   string
    Time time.Time
}

// Policy mirrors state.Retention (§19.3.2: KeepDaily, KeepWeekly,
// KeepMonthly, KeepYearly, each 0..1000, at least one > 0; there is no
// keep-last, hourly or within). The daemon copies the four fields;
// internal/retention does not import internal/state.
type Policy struct{ Daily, Weekly, Monthly, Yearly int }

// Plan returns which snapshots to keep and which to forget. It follows
// restic 0.18's forget for --keep-daily/weekly/monthly/yearly with
// --group-by '' on the same times: newest first (ties by id); for each
// rule with N > 0, keep the newest snapshot of each of the newest N
// distinct buckets (day, ISO week, month, year, in loc); when a rule
// finds fewer than N buckets, also keep the oldest snapshot. Every
// snapshot is in exactly one of keep and forget. An empty input gives
// two empty lists; Plan never forgets every snapshot.
func Plan(snaps []Snapshot, p Policy, loc *time.Location) (keep, forget []string)
```

`retention.Plan` is tested against restic itself: a test makes a
repository with snapshots at chosen times (`restic backup --time`),
runs `restic forget --dry-run --json --group-by '' --keep-...` and
compares the two keep lists on several tables (gaps, ties, year and ISO
week boundaries, fewer buckets than N). **restic 0.18.0's output wins
over the description in the comment above**, including the clause about
keeping the oldest snapshot when a rule finds fewer buckets than N: if
they differ, the builder makes `Plan` match restic and corrects this
comment.

**Box sets keep `forget --prune --keep-*`** (§19.9): their snapshots
are written by the box's own restic.

**What is left (residual, §24.16.4):** a device that keeps backing up
while not revoked moves its own older snapshots out of the daily, weekly
and monthly buckets **only as fast as real time passes**, like any new
backups do: one day of retention per day. A snapshot that arrives
today, forged or not, is today's newest and so takes today's place in
each bucket from a genuine snapshot that arrived earlier the same day
(as any later genuine backup of the day would); the genuine snapshots
of earlier days keep their buckets. Snapshots older than its
activity stay in their buckets. What retention deletes stays on every
friend's mirror for the friend's hold (at least 7 days, default 30,
§21.2), and a large deletion raises the burst alert there (§23.3).

**Two limits of arrival times:**

- **Recovery launders forged times.** Arrival times exist only on the
  box that received the uploads. After a fetch or merge (§24.8.6) a
  snapshot's arrival is set to its claimed time, so a back-dated forgery
  that a stolen laptop wrote before its revoke, and that was mirrored to
  a friend, is consistent on a recovered box and takes part in its
  retention. The old box flagged it (`device_snapshot_time`, an event)
  while it existed; deletions by the new box's prune still reach
  friends only under their holds. Closing this (for example treating
  every fetched snapshot as excluded) would stop retention on recovered
  device sets until new backups replace the history, keeping all of it on
  disk; not done (§24.22 item 2).
- **Copied data directories lose arrival times.** A box data directory
  copied or restored without preserving modification times (`cp -r`
  rather than `cp -a` or `rsync -a`) makes every existing device
  snapshot arrive "now", so all of them are excluded: nothing is
  forgotten by mistake (it fails safe), but old snapshots are kept until
  deleted by hand, `device_snapshot_time` shows the count, and
  `device_backup_old` counts from the next backup. The docs say to keep
  times when moving a box.

**`device_backup_old`** uses the arrival time of the newest
**consistent** snapshot (`last_snapshot_arrived_at`), never a claimed
time (§24.15).

### 24.11 Local API

#### 24.11.1 Both roles

- `Status` (§11.3) gains `role` (`"box"` | `"device"`; absent from an
  older daemon means box). Box: `devices` (never null) and
  `pending_enrolments` (never null). Device: `device` (a `DeviceSelf`,
  §24.11.3). In device role `partners`, `pending_invites` and `sets` are
  `[]` and `recovery` is the zero value; `box` (`BoxStatus`) describes
  this machine in both roles.
- New error code `409 wrong_role` (§24.2.3).
- Event kinds gain `devices` (box) and `device` (device).
- `Settings` (§11.3, §23.9) gains, box role: `local_endpoint` (string,
  `""` or an IP literal `host:port`), `device_store_cap_bytes`
  (uint64), `alerts.device_backup_old_days` (0 = off, 1..365); both
  roles: none new. `web.listen`'s default depends on the role (§24.13).

#### 24.11.2 Box role

> **Superseded in part by §25.3:** `DeviceAddRequest.all_friends` no longer defaults to true; without destinations the set is home only.

| Method and path | Request | Response |
|---|---|---|
| `GET /v1/devices` | none | `DeviceList{devices, pending_enrolments}` |
| `POST /v1/devices` | `DeviceAddRequest` | `Enrolment` **with `code`** (the only answer that has it); errors §24.3.5 |
| `GET /v1/devices/enrolments/{id}` | none | `Enrolment` (no code); `404` after the outcome is forgotten (24 h) |
| `POST /v1/devices/enrolments/{id}/confirm` | `{"public_key", "words_match": true}` | `Device`; `400`, `409` (§24.3.5) |
| `DELETE /v1/devices/enrolments/{id}` | none | `Enrolment` (`cancelled` or `declined`) |
| `GET /v1/devices/{ref}` | none | `Device` |
| `PUT /v1/devices/{ref}` | `DeviceUpdate` (absent = unchanged) | `Device`; unknown keys `400` |
| `POST /v1/devices/{ref}/revoke` | `{"confirm_name": "NAME"}` (the device's name, case-insensitive after trimming; `400` if it differs) | `RevokeResult{device, set}` |

`{ref}` for a device: its local id, a unique id prefix of at least 4 hex
characters, or its name (case-insensitive); ambiguous `409` as §11.3.
`{id}` of an enrolment: 32 hex.

```go
package localapi

const (
    EnrolWaiting       = "waiting"        // slot a posted, no reply yet
    EnrolConfirmNeeded = "confirm_needed" // a device answered: compare the words
    EnrolDone          = "done"
    EnrolExpired       = "expired"
    EnrolCancelled     = "cancelled"
    EnrolDeclined      = "declined"
    EnrolFailed        = "failed"
)
type DeviceAddRequest struct {
    Name         string    `json:"name"`
    Set          string    `json:"set,omitempty"`          // reattach: a device set ref
    AllFriends   *bool     `json:"all_friends,omitempty"`  // default true (§24.3.5 step 4)
    Destinations *[]string `json:"destinations,omitempty"` // partner refs
    HomeOnly     bool      `json:"home_only,omitempty"`
}
type Enrolment struct {
    ID           string    `json:"id"`
    Name         string    `json:"name"`
    SetID        string    `json:"set_id,omitempty"`        // reattach only
    State        string    `json:"state"`
    Code         string    `json:"code,omitempty"`          // POST /v1/devices only; display form (§24.3.2)
    ExpiresAt    time.Time `json:"expires_at"`
    CreatedAt    time.Time `json:"created_at"`
    // A candidate (confirm_needed):
    PublicKey    string    `json:"public_key,omitempty"`
    Words        string    `json:"words,omitempty"`
    OS           string    `json:"os,omitempty"`
    Arch         string    `json:"arch,omitempty"`
    Software     string    `json:"software,omitempty"`
    ReceivedAt   time.Time `json:"received_at,omitzero"`
    Error        string    `json:"error,omitempty"`         // failed
    DeviceID     string    `json:"device_id,omitempty"`     // done
}
type Device struct {
    ID                    string        `json:"id"`
    Name                  string        `json:"name"`
    PublicKey             string        `json:"public_key"`
    TunnelAddress         string        `json:"tunnel_address"`
    SetID                 string        `json:"set_id"`
    OS                    string        `json:"os"`
    Arch                  string        `json:"arch"`
    Software              string        `json:"software"`
    EnrolledAt            time.Time     `json:"enrolled_at"`
    Connection            string        `json:"connection"` // "connected" | "offline" | "never_connected"
    Endpoint              string        `json:"endpoint,omitempty"`
    LastSeenAt            time.Time     `json:"last_seen_at,omitzero"`
    LastBackupAt          time.Time     `json:"last_backup_at,omitzero"`          // run.last_success_at of its set
    LastSnapshotArrivedAt time.Time     `json:"last_snapshot_arrived_at,omitzero"`
    LastError             string        `json:"last_error,omitempty"`
    Running               bool          `json:"running"`                          // a backup session is active
    SizeBytes             uint64        `json:"size_bytes"`
    QuotaBytes            uint64        `json:"quota_bytes"`
    BackupOldDays         int           `json:"backup_old_days"`                  // as stored: 0 box setting, -1 off
    BackupOldDaysInForce  int           `json:"backup_old_days_in_force"`         // 0 = off
    Runs                  []DeviceRun   `json:"runs"`                             // ≤ 10, newest first; never null
    Warnings              []Warning     `json:"warnings"`                         // §24.15; never null
}
type DeviceRun struct {
    StartedAt    time.Time `json:"started_at"`
    EndedAt      time.Time `json:"ended_at,omitzero"`
    Kind         string    `json:"kind"`   // "backup" | "read"
    Result       string    `json:"result"` // "ok" | "warning" | "failed" | "cancelled" (an expired session is "failed", §24.7.4)
    Snapshot     string    `json:"snapshot,omitempty"`
    FilesNew     int64     `json:"files_new"`
    FilesChanged int64     `json:"files_changed"`
    BytesAdded   int64     `json:"bytes_added"`
    Error        string    `json:"error,omitempty"`
    Warning      string    `json:"warning,omitempty"`
}
type DeviceUpdate struct {
    Name          *string `json:"name,omitempty"`
    BackupOldDays *int    `json:"backup_old_days,omitempty"` // -1, 0, 1..365
    QuotaBytes    *uint64 `json:"quota_bytes,omitempty"`
}
type DeviceList struct {
    Devices           []Device    `json:"devices"`
    PendingEnrolments []Enrolment `json:"pending_enrolments"`
}
type RevokeResult struct {
    Device Device `json:"device"` // as it was
    Set    Set    `json:"set"`    // the kept set
}
```

`Set` (§19.4.1) gains `source` (`"box"` | `"device"`), `device_id`,
`device` (the device's name, or ""), `device_revoked_at`, and for a
device set `time_mismatch` (the count of §24.10 step 4) and
`last_snapshot_arrived_at`. `GET /v1/sets/{ref}/snapshots` of a device
set adds `arrived_at` and `consistent` to each entry. `Client` gains
`Devices`, `AddDevice`, `Enrolment`, `ConfirmEnrolment`,
`CancelEnrolment`, `Device`, `UpdateDevice`, `RevokeDevice`.

#### 24.11.3 Device role

| Method and path | Request | Response |
|---|---|---|
| `POST /v1/enrol` | `{"code"}` | `DeviceEnrolment` (§24.3.6); `409`; `422` (code invalid, unknown, used or expired: the rendezvous's `404` and `410` become `422` with §24.3.6's texts); `502` |
| `GET /v1/enrol` | none | `DeviceEnrolment`; `404` when there is no link |
| `POST /v1/enrol/confirm` | `{"box_public_key", "words_match": true}` | `DeviceEnrolment` |
| `POST /v1/enrol/cancel` | `{}` | `204`; `409` once `active` |
| `POST /v1/enrol/forget` | `{}` | `204`; `409` unless `active` or `revoked` |
| `GET /v1/device` | none | `DeviceSelf` |
| `PUT /v1/device` | `DeviceSettingsRequest` (absent = unchanged; unknown keys `400`) | `DeviceSelf` |
| `POST /v1/device/run` | `{}` | `200 DeviceRunInfo` started, `202` waiting for the box, `409` running |
| `GET /v1/device/history` | none | `{"runs": [...]}` (≤ 50, newest first) |
| `GET /v1/device/snapshots` | none | §19.12's `{"from": "box", "snapshots", "warnings"}`; `409` when the box is not connected |
| `GET /v1/device/snapshots/{id}/ls?path=` | none | `{"path", "entries": [...], "truncated"}`; `409` as above |
| `POST /v1/device/restore` | `{"snapshot", "target", "include"}` | `RestoreJob` (§19.12) |
| `GET /v1/restores/{id}`, `POST /v1/restores/{id}/cancel` | as §19.12 | as §19.12 |

The words and the box key are in `DeviceEnrolment` only while
`confirm_needed`; the set password is in no local API answer.

```go
package localapi

const (
    LinkConfirmNeeded = "confirm_needed"
    LinkWaitingBox    = "waiting_box"
    LinkActive        = "active"
    LinkRevoked       = "revoked"
)
type DeviceEnrolment struct {
    State        string    `json:"state"` // the link states, or "none"
    BoxName      string    `json:"box_name,omitempty"`
    BoxPublicKey string    `json:"box_public_key,omitempty"`
    DeviceName   string    `json:"device_name,omitempty"`
    Words        string    `json:"words,omitempty"`      // confirm_needed only
    ExpiresAt    time.Time `json:"expires_at,omitzero"`
    Rendezvous   string    `json:"rendezvous,omitempty"`
}
type DeviceSelf struct {
    Link        DeviceEnrolment `json:"link"`
    SetID       string          `json:"set_id,omitempty"`
    Box         DeviceBox       `json:"box"`
    Sources     []string        `json:"sources"`  // never null
    Excludes    []string        `json:"excludes"` // never null
    Schedule    SetSchedule     `json:"schedule"`
    Paused      bool            `json:"paused"`
    Run         DeviceRunInfo   `json:"run"`
    BoxView     *DeviceBoxView  `json:"box_view,omitempty"` // the last GET /v1/device/status, with its time
    Restic      ResticStatus    `json:"restic"`
    Warnings    []Warning       `json:"warnings"` // §24.15; never null
}
type DeviceBox struct {
    Name          string    `json:"name"`
    PublicKey     string    `json:"public_key"`
    TunnelAddress string    `json:"tunnel_address"`
    Connection    string    `json:"connection"` // "connected" | "connecting" | "disconnected"
    Endpoint      string    `json:"endpoint,omitempty"`
    LastSeenAt    time.Time `json:"last_seen_at,omitzero"`
    LastError     string    `json:"last_error,omitempty"` // §13.4's explanation, naming the box
    Software      string    `json:"software,omitempty"`
}
type DeviceRunInfo struct {
    State          string    `json:"state"` // "idle" | "waiting" | "running" | "paused" | "unavailable"
    Operation      string    `json:"operation,omitempty"`
    NextRunAt      time.Time `json:"next_run_at,omitzero"`
    LastRunAt      time.Time `json:"last_run_at,omitzero"`
    LastSuccessAt  time.Time `json:"last_success_at,omitzero"`
    LastError      string    `json:"last_error,omitempty"`
    Warning        string    `json:"warning,omitempty"`
    MissingSources []string  `json:"missing_sources,omitempty"`
}
type DeviceBoxView struct {
    FetchedAt time.Time `json:"fetched_at"`
    // the fields of control.DeviceStatus, copied
}
type DeviceSettingsRequest struct {
    Sources  *[]string           `json:"sources,omitempty"`
    Excludes *[]string           `json:"excludes,omitempty"`
    Schedule *SetScheduleRequest `json:"schedule,omitempty"`
    Paused   *bool               `json:"paused,omitempty"`
}
```

The device fetches `GET /v1/device/status` from the box after each run
and at most every 15 minutes while connected, and keeps the answer in
memory (`box_view`; lost on restart). `Client` gains `Enrol`,
`EnrolStatus`, `EnrolConfirm`, `EnrolCancel`, `EnrolForget`,
`DeviceSelf`, `UpdateDeviceSettings`, `DeviceRunNow`, `DeviceHistory`,
`DeviceSnapshots`, `DeviceLs`, `DeviceRestore`. This is also the API the
`bwf-tray` manager of slice 2 will use: `GET /v1/status`, `POST
/v1/device/run`, `GET /v1/web` (the URL to open).

### 24.12 CLI (`cmd/bwf`)

**Box role:**

| Command | Behaviour |
|---|---|
| `bwf device add NAME [--to FRIEND]... [--all-friends] [--home-only] [--set REF] [--no-wait] [--json]` | prints the code, its expiry and "On the laptop, run: bwf enrol CODE" with the code itself in place of CODE. Without `--no-wait` it then polls the enrolment every 2 s; when a device answers it prints the device's OS, arch and software and the words and asks "Does the device show exactly these six words? [y/N]" (stdin); `y` confirms, anything else declines. With `--no-wait` it returns after the code |
| `bwf device confirm REF` | for a `confirm_needed` enrolment (by id or name): prints and asks as above |
| `bwf device cancel REF` | cancels or declines a pending enrolment |
| `bwf device list [--json]` (`bwf devices`, `device ls`) | columns `NAME`, `CONNECTION`, `LAST BACKUP`, `LAST SEEN`, `SIZE`, `SET`; then pending enrolments with their state and expiry |
| `bwf device show REF [--json]` | every field, the last runs, the set's destinations and mirror state |
| `bwf device rename REF NEW_NAME` | `PUT name` |
| `bwf device edit REF [--backup-old-days N\|off\|default] [--quota SIZE\|none]` | `PUT` |
| `bwf device revoke REF [--confirm-name NAME]` | prints what happens (the peer is removed now; the backups stay as the set NAME) and asks for the name typed on stdin; `--confirm-name` for scripts (there is no `--yes`) |

`bwf status` adds "Devices: N (M backed up within their alert period)"
and a line per device not seen or not backed up within its period.
`bwf settings` gains `--local-endpoint ADDR|none`, `--device-cap
SIZE|none` and `--alert-device-backup-old D|off`. `bwf set show` of a
device set says "Backed up by the device NAME" (or "its device was
removed on DATE") instead of sources, and its snapshots list shows the
arrival time and marks excluded snapshots (§24.10).

**Device role:**

| Command | Behaviour |
|---|---|
| `bwf enrol CODE` | §24.3.6; prints the box name, the device name and the words, asks "Does your box show exactly these six words? [y/N]" (stdin, no `--yes`); `y` confirms and waits (until connected or `EnrolWait`) printing "Now confirm on the box: Devices, NAME, Confirm (or bwf device confirm NAME on the box)", then the result; anything else cancels |
| `bwf enrol status [--json]` | `GET /v1/enrol` |
| `bwf enrol --cancel` / `bwf enrol --forget` | §24.3.6; `--forget` asks `[y/N]` |
| `bwf backup [show] [--json]` | the device's settings, run state, next run, last success, the box's view (size, copies on friends) and warnings |
| `bwf backup now [--wait]` | `POST /v1/device/run`; `--wait` follows the run and exits 1 on failure |
| `bwf backup edit [--source P]... [--exclude PAT]... [--no-excludes] [--every D] [--at HH:MM] [--jitter D] [--pause] [--resume]` | `PUT /v1/device`; repeated flags replace their lists; relative paths are made absolute (as `bwf set create`) |
| `bwf backup history [--json]` | the last 50 runs |
| `bwf snapshots [--json]` | the device's snapshots (a SET argument is refused: "a device has one backup set") |
| `bwf ls SNAPSHOT [PATH] [--json]` | one directory level |
| `bwf restore [--snapshot ID] --target DIR [--include PATH]... [--wait]` and `bwf restore --cancel JOB` | the device restore (no SET argument) |

`bwf status` and `bwf diagnose` show the device's view in device role:
the box and its connection (with §13.4's explanation), the run state,
warnings, and the network classification. Every box-only command gets
the daemon's `wrong_role` message, and every device-only command on a
box likewise. The CLI decides nothing by role itself, except that
`bwf snapshots` and `bwf restore` without a SET argument call the device
routes.

### 24.13 Web UI

#### 24.13.1 Listening and security

> **Superseded by §25.1:** a device bound to loopback serves plain HTTP with the `bwf_session` cookie; a non-loopback device address needs `--web-allow-remote` and then uses HTTPS.

- `settings.web.listen` default by role: box `:8420` (as §20.3),
  device **`127.0.0.1:8420`**. A new device state stores
  `127.0.0.1:8420`; a box converted to a device (§24.2.1) gets it too.
  `--web` and `BWF_WEB` work as §20.3. Plan §15.9 ("binds only where
  configured") holds.
- **HTTPS with the self-signed certificate on both roles**, as §20.2
  (which decided: HTTPS everywhere, loopback included). The cost on a
  laptop is one browser warning at the first visit. §24.22 item 6 asks
  the owner whether a device bound to loopback only should serve plain
  HTTP instead.
- The admin password, setup token, sessions, CSRF, Host allow-list and
  rate limits of §20.4 to §20.7 apply unchanged in device role: on a
  computer with several accounts, another account must not reach the
  restore page (which writes the owner's files where it is told).
- The box's routes are not registered in device role, and the device's
  routes not in box role (`404`). In particular the box wizard's W2
  (which creates a household key) cannot be reached on a device.

#### 24.13.2 Device role: first run and routes

First run: S0 `/setup` (setup token and admin password, §20.7), then the
device wizard, derived from the device's state:

| Step | Page | Done when |
|---|---|---|
| D1 enrol | `/welcome/enrol` | the link is `active` |
| D2 folders | `/welcome/folders` | `sources` is not empty |

| Method | Path | Auth | Calls | Result |
|---|---|---|---|---|
| GET | `/welcome` | admin | `Status` | → the step not done, or `/` |
| GET | `/welcome/enrol` | admin | `EnrolStatus` | `device_enrol.html`: the code form; with a link `confirm_needed`, the box name, the device name, the words, "They match" and "They do not match"; `waiting_box`: "Now confirm on the box" with meta refresh |
| POST | `/welcome/enrol` | admin | `Enrol(code)` | `device_enrol.html` (200) with the words; the code is never re-filled |
| POST | `/welcome/enrol/confirm` | admin | `EnrolConfirm(box key)` | → `/welcome/enrol` |
| POST | `/welcome/enrol/cancel` | admin | `EnrolCancel` | → `/welcome/enrol` |
| GET | `/welcome/folders` | admin | `DeviceSelf` | `device_folders.html` (folders one per line, "Skip caches and the trash" checked by default, the schedule's defaults stated) |
| POST | `/welcome/folders` | admin | `UpdateDeviceSettings`, then `DeviceRunNow` (error ignored) | → `/` |
| GET | `/{$}` | admin | `Status` | `device_home.html`: the box and its connection, last backup, next run, "Back up now", warnings, the box's view (size, "copied to Bob as of …") |
| POST | `/backup/now` | admin | `DeviceRunNow` | → `/` (202 and 409 shown as flash) |
| GET | `/backup` | admin | `DeviceSelf` | `device_backup.html`: folders, excludes, schedule, pause |
| POST | `/backup` | admin | `UpdateDeviceSettings` | → `/backup` |
| GET | `/history` | admin | `DeviceHistory` | `device_history.html` |
| GET | `/snapshots` | admin | `DeviceSnapshots` | `device_snapshots.html` |
| GET | `/snapshots/{id}?path=` | admin | `DeviceLs` | `device_browse.html` (one directory, links down and up, checkboxes for restore) |
| GET | `/restore?snapshot=…&include=…` | admin | `DeviceSelf` | `device_restore.html` (query only pre-fills) |
| POST | `/restore` | admin | `DeviceRestore` | → `/restores/{id}` |
| GET | `/restores/{id}`, POST `/restores/{id}/cancel` | admin | as §20.8 | as §20.8 |
| GET | `/settings` | admin | `Settings`, `Status`, web `Info` | `device_settings.html`: the box (name, key, words are not shown again), "Forget this box", UDP port, web, password |
| POST | `/settings/forget` | admin+pw | `EnrolForget` | → `/welcome` |
| POST | `/settings/network`, `/settings/web`, `/settings/password` | as §20.8 | as §20.8 (device fields only) | → `/settings` |
| GET | `/diagnostics` | admin | `Diagnose`, `Events` | `diagnostics.html` |
| POST | `/setup`, `/login`, `/logout`, GET `/static/*` | as §20.8 | | |

`{id}` of a snapshot: `[0-9a-f]{8,64}`; `path` and `include` are
absolute paths (validated; never a secret). No secret is ever in a URL.

#### 24.13.3 Box role: routes added

> **Superseded in part by §25.3:** `/devices/new` ticks no friend and no "every friend" by default.

| Method | Path | Auth | Calls | Result |
|---|---|---|---|---|
| GET | `/devices` | admin | `Devices` | `devices.html`: each device's connection, last backup, last seen, size, warnings; pending enrolments |
| GET | `/devices/new` | admin | `Status` | `device_new.html`: name, "Copy this device's backups to every friend" (checked by default) or chosen friends or "this box only", and "continue an earlier device's backups" (a select of device sets without a device) |
| POST | `/devices/new` | admin | `AddDevice` | ⚑ `device_code.html` (200, `no-store`): the code in large type, its expiry, the command for the laptop, and a link to `/devices/enrolments/{id}` |
| GET | `/devices/enrolments/{id}` | admin | `Enrolment` | `device_enrolment.html`: waiting (meta refresh every 3 s; the code is **not** shown again); `confirm_needed`: OS, arch, software, the words, the confirm form (password field and the box "The six words on the device match these") and "Decline" |
| POST | `/devices/enrolments/{id}/confirm` | admin+pw | `ConfirmEnrolment` | → `/devices/{device id}`; without the ticked box `400`, no call |
| POST | `/devices/enrolments/{id}/cancel` | admin | `CancelEnrolment` | → `/devices` |
| GET | `/devices/{id}` | admin | `Device`, `Set` | `device.html`: status, runs, the set link, rename, alert days, quota, revoke |
| POST | `/devices/{id}/edit` | admin | `UpdateDevice` | → `/devices/{id}` |
| GET | `/devices/{id}/revoke` | admin | `Device` | `device_revoke.html`: what happens, the name to type, the password |
| POST | `/devices/{id}/revoke` | admin+pw | `RevokeDevice(confirm_name)` | → `/sets/{set id}` (flash) |

The nav gains "Devices". Home lists devices with a warning. The Devices
page and the code page show the recovery warning (§19.2.4) while it is
set (the first device can create the household key, §24.3.5 step 5). The set
pages of a device set show "Backed up by NAME", no folder or schedule
fields and no "Back up now", and the snapshot list shows arrival times
and excluded snapshots. The Settings page gains the local endpoint, the
device cap and the device alert days. The ⚑ rule of §20.8 (one-time
secrets rendered directly, never re-filled) applies to the code.

**As built (integration, round 1).** `web.Config.Role` chooses one
route table per role. Two routes are added: `POST /settings/devices`
(box; the local endpoint, the device cap and the device alert days of
the Settings page) and `GET /devices/{a}/{b}`, the single ServeMux
pattern behind `GET /devices/enrolments/{id}` and `GET
/devices/{id}/revoke` (the two overlap as patterns). The device's
enrolment page reads `GET /v1/enrol`'s `404` as the state `none`. A
device serves no Let's Encrypt. With an empty stored listen address a
device falls back to `127.0.0.1:8420`, a box to `:8420`.

### 24.14 State schema v8

**Decision: this work takes v8.** v8 grows additively only within this
work and its review, and is frozen when it is done.

#### 24.14.1 New fields

> **Superseded in part by §25.4 and §25.8:** no "enrolled plus pending at most 32"; schema v9 adds the fields of §25.8.

```jsonc
"role": "box",                                   // "box" | "device" (§24.2.1)
"settings": { "...": "as v7",
  "local_endpoint": "",                          // box: "" or IP literal host:port (§24.5.3)
  "device_store_cap_bytes": 0,                   // box: 0 = none (§24.7.5)
  "alerts": { "...": "as v7", "device_backup_old_days": 7 }   // box: 0 = off, 1..365
},
"sets": [{ "...": "as v7",
  "source": "box",                               // "box" | "device"
  "device_id": "",                               // device sets: the enrolled device, or ""
  "device_revoked_at": null                      // omitted while zero
}],
"devices": [{                                    // box role, at most 32 (§24.2.4)
  "id": "<32 hex>",
  "name": "Laptop A",
  "public_key": "<base64>",
  "device_secret": "<base64 of 32 bytes>",       // secret (§0.3), as pair_secret
  "rendezvous": "rv.backupwithfriends.com",      // host[:port] or http://host:port (§3.3)
  "proto_version": 1,                            // the enrolment protocol agreed
  "set_id": "<32 hex>",
  "software": "bwf/0.1.0", "os": "linux", "arch": "amd64",
  "created_at": "...", "enrolled_at": "...",
  "first_connected_at": null, "last_seen_at": null,
  "confirmed_endpoint": "",                      // last authenticated address, "" if none
  "our_blob_counter": 0, "partner_blob_counter": 0,
  "backup_old_days": 0,                          // -1 off, 0 box setting, 1..365
  "quota_bytes": 0,                              // 0 = none
  "runs": []                                     // ≤ 10, newest first (§24.8.3)
}],
"pending_enrolments": [{                         // box role, at most 4
  "id": "<32 hex>", "name": "Laptop A",
  "set_id": "",                                  // reattach target, or ""
  "all_friends": true, "destinations": [],       // pairing ids, for a new set
  "enrol_root": "<base64>",                      // secret: the Argon2id output, not the code
  "share_a": "<base64>",                         // secret: X25519 private share
  "message_a": "<base64 of the sealed slot a>",
  "rendezvous": "...", "created_at": "...", "expires_at": "...",
  "candidate": null                              // or {public_key, device_secret (secret), proto_version,
                                                 //     software, os, arch, received_at}
}],
"device_link": null,                             // device role (below)
"device": null                                   // device role (below)
```

Device role (`role: "device"`): `pairings`, `pending_invites`, `sets`,
`devices`, `pending_enrolments`, `set_purges`, `alert_outbox` are `[]`
and `recovery.household_key` is empty. `retired_blobs` stays `[]` on a
device. `web_admin` is used as on a box.

```jsonc
"device_link": {                                 // null when not enrolled
  "state": "active",                             // confirm_needed | waiting_box | active | revoked
  "box_public_key": "<base64>", "box_name": "Box A",
  "device_name": "Laptop A",                     // as the box last said (slot a, then device/config)
  "device_secret": "<base64>",                   // secret
  "rendezvous": "rv.backupwithfriends.com",
  "proto_version": 1,
  "set_id": "",                                  // from device/config; "" until active
  "created_at": "...", "expires_at": "...",      // expires_at: confirm_needed only
  "confirmed_at": null, "first_connected_at": null, "last_seen_at": null, "revoked_at": null,
  "our_blob_counter": 0, "partner_blob_counter": 0,
  "box_candidates": [{"addr": "192.168.1.10:41820", "source": "local"}],   // ≤ 8 (§24.5.4)
  "confirmed_endpoint": "",
  "setup": null                                  // {"message_b": "<base64>"} until slot b is posted
},
"device": {                                      // null until the first settings are saved
  "sources": [], "excludes": [],
  "schedule": {"interval_s": 86400, "at": "11:23", "jitter_s": 3600},
  "paused": false,
  "run": {"last_run_at": null, "last_success_at": null, "last_error": "", "warning": "",
          "missing_sources": []},
  "history": []                                  // ≤ 50, newest first (§24.9.5)
}
```

Go (`internal/state`): `State.Role string`, `State.Devices []Device`,
`State.PendingEnrolments []PendingEnrolment`, `State.DeviceLink
*DeviceLink`, `State.Device *DeviceConfig`; `Settings.LocalEndpoint
string`, `Settings.DeviceStoreCapBytes uint64`;
`AlertSettings.DeviceBackupOldDays int`; `BackupSet.Source`, `DeviceID`,
`DeviceRevokedAt` (§24.8.1). Secrets use `state.PairSecret` (device
secrets), `state.SecretShare` (`share_a`) and a new `state.EnrolRoot`
(`[32]byte`, §0.3 pattern; mirror of `pairing.EnrolRoot`). `Clone`
copies the new slices and pointers. `RemovePairing` also strips the
pairing from `pending_enrolments[].destinations`. A new
`State.RemoveDevice(id)` clears the set's `device_id` and sets
`device_revoked_at` in the same change (every path that removes a device
uses it, as §19.3.2 requires for `RemovePairing`).

Constants: `SchemaVersion = 8`, `RoleBox = "box"`, `RoleDevice =
"device"`, `MaxDevices = 32`, `MaxPendingEnrolments = 4`,
`MaxDeviceRuns = 10`, `MaxDeviceHistory = 50`, `MaxBoxCandidates = 8`,
`DefaultDeviceBackupOldDays = 7`, `SetSourceBox = "box"`,
`SetSourceDevice = "device"`.

#### 24.14.2 `Validate` adds

- `role` is `box` or `device`; the device-role emptiness rules above;
  `device_link` and `device` are null in box role; `devices` and
  `pending_enrolments` are empty in device role.
- Devices: at most 32 plus pending at most 32 in all; ids valid and
  unique; names valid (§19.3.2 label rule), unique case-insensitively
  among devices and pending enrolments; public keys valid, unique, and
  different from this box's key and every partner's key; device secrets
  32 bytes and not zero; each `set_id` names a set with `source: device`
  and `device_id` equal to the device's id; `backup_old_days` in -1..365;
  `runs` at most 10 with known `kind` and `result`; counters as §9.2.
- Pending enrolments: at most 4; ids unique; names as above; `set_id`
  empty or a device set without a device; destinations existing pairing
  ids, empty with `all_friends`; `enrol_root` and `share_a` 32 bytes;
  `message_a` 41..4096 bytes; `expires_at` after `created_at`; a
  candidate's key valid and not any device's, partner's or this box's.
- Sets: `source` `box` or `device`; the §24.8.1 rules.
- Device link: `state` known; keys valid; `device_secret` 32 bytes;
  `expires_at` set exactly in `confirm_needed`; `set_id` set exactly in
  `active` (and kept in `revoked`); `box_candidates` at most 8, each a
  valid §5.1 candidate (with `local`); `setup` only in `confirm_needed`.
- Device: sources, excludes and schedule as §19.3.2 for a box set
  (`sources` may be empty: not configured yet); history at most 50.
- Settings: `local_endpoint` "" or an IP literal with a port (no name);
  `device_backup_old_days` 0..365.

#### 24.14.3 Migration v7→v8, rollback, fixture

- `migrations[6] = migrateV7toV8`: `role: "box"`; `devices: []`,
  `pending_enrolments: []`, `device_link: null`, `device: null`; every
  set gets `source: "box"`, `device_id: ""`; settings get
  `local_endpoint: ""`, `device_store_cap_bytes: 0`,
  `alerts.device_backup_old_days: 7`. Nothing else changes. The store
  keeps `state.json.v7.bak` (written atomically, never replaced, §9.4).
  Older files migrate through every step and keep only the backup of
  their own version.
- **Rollback to the follow-ups' bwfd (v7):** put `state.json.v7.bak` back.
  Lost: every device and pending enrolment (the device peers are gone;
  the laptops then see their box as unreachable and must enrol again
  after the update), and **the definitions of the device sets created
  since**: their repositories stay under `<data>/sets/<id>/repo` and
  their copies on friends, but the v7 box has no definition for them
  (they can be adopted back after updating again only from a friend's
  copy, §19.12). Note their set ids before rolling back, or do not roll
  back a box with devices. A v7 bwfd refuses a v8 file ("written by a
  newer bwf"). **A device-role data directory cannot be rolled back**:
  bwf before v8 has no device mode.
- **The §9.4 framework test** that pretends a newer schema now pretends
  schema 9.
- **Fixture from a real bwfd at HEAD before this work:** build `bwfd`,
  `bwf` and `bwf-rendezvous` from commit `ac332e7` in a temporary `git
  worktree` outside the repository. Run a loopback rendezvous and two
  daemons A and B (own `--data` under `/tmp/bwf-fixture/`, fixed UDP
  ports `--udp-port 47011` and `47012`, each with `bwf settings
  --manual-endpoint LAN_IP:PORT` (the machine's own LAN address) while
  pairing and cleared again before stopping, `BWF_TEST_FAST_TIMERS=1`,
  `--web 127.0.0.1:0` on A, `BWF_RESTIC`, and the environment
  `USER=bwf`, `HOME=/tmp/bwf-fixture/home`; display names set to "Box A"
  and "Box B" before pairing, because the default contains the host
  name). Pair A–B. On A: create the household key and a set going to B
  and run a backup with restic 0.18.0 (so `sets[].run` and `run.mirrors`
  are written); set B's hold for A to 14 days; set an alert webhook on
  `example.invalid`, an SMTP password and the web admin password. Stop
  everything. Copy A's `state.json` to
  `internal/state/testdata/state-v7-followups.json`. Grep it for the
  development machine's host name, user name and home path (none may
  appear). Remove the worktree and stop every process started. Restic
  repositories are not committed; if any ever are, their key files carry
  a host and user name in plain text, so they need `restic --host
  laptop-a` (or `box-a`) and `USER=bwf`.
  `TestV7StateFileMigrates`: loads as v8 with `role: "box"`; the
  `.v7.bak` equals the input byte for byte (0600); keys, pairings, sets
  (now `source: "box"`), runs, mirrors, the household key, the web admin
  hash, both alert secrets (compared with `Reveal`), hold records and
  the new defaults are as stated; it is written back as v8; a second
  open makes no new backup. The older fixture tests now expect v8.

### 24.15 Alerts, warnings, events

**Alert condition (box):** `device_backup_old`, per device set
(`repository` = the set id, `partner_id` ""), through the existing
outbox (webhook, e-mail), started and cleared once (§18.5):

- **on** when the device's period `P` is not off and `now −
  last_snapshot_arrived_at` (the newest consistent snapshot's arrival,
  §24.10; without one, the device's `enrolled_at`) ≥ `P` days. `P` is
  the device's `backup_old_days` when that is 1..365; when it is 0, the
  box setting `alerts.device_backup_old_days` (off when that is 0); when
  it is -1, off. A day is `Timing.HoldDay` (tests shorten it).
- message: "NAME has not backed up to this box for N days (last backup
  DATE; last seen DATE). LAST_ERROR". Without any backup: "NAME has not
  made its first backup yet (added DATE)."
- **cleared** by a new consistent snapshot, a revoke, the set's
  deletion, or the period turned off ("Resolved: …").
- A laptop whose clock is more than `DeviceClockSkew` (10 min) fast, or
  whose backups start more than 24 h before they finish, makes only
  excluded snapshots, so the alert fires although backups succeed;
  `time_mismatch` on the device and `device_snapshot_time` on the box
  explain why.
- The existing per-set `backup_old` is not evaluated for device sets.
  `check_failed`, `local_corrupt` and the mirror alerts apply to device
  sets as to every set.

**Warnings (box):**

| `code` | on | Shown when |
|---|---|---|
| `device_never_connected` | device | enrolled more than 1 hour ago and never connected ("check that bwf runs on NAME") |
| `device_snapshot_time` | device set | §24.10 step 4 found excluded snapshots (the count) |
| `device_store_full` | device | its quota or the box cap refused an upload in the last 24 h |
| `device_revoked` | device set | informational, after a revoke: "Its device was removed on DATE; nothing new is added" |

**Warnings (device)**, in `DeviceSelf.warnings`:

| `code` | Shown when |
|---|---|
| `not_enrolled` | no link: "This device is not connected to a box yet. Ask your box for a device code." |
| `enrol_pending` | `confirm_needed` or `waiting_box`, with the next step |
| `no_sources` | active and no folders chosen |
| `box_unreachable` | active and not connected for more than 24 hours (§13.4's explanation) |
| `backup_old` | no success for the period the box reports (`backup_old_days`), or 7 days without a report |
| `box_paused` | the box's owner paused the device set |
| `box_unsupported` | the box answers `404 unknown_api` on a device route (§24.17) |
| `revoked` | the link is `revoked` (§24.5.3 text) |
| `restic_unavailable`, `source_missing`, `backup_partial` | as on a box (§19.9.1) |
| `time_mismatch` | the box's view reports `device_snapshot_time`: "this laptop's clock seems wrong; check its date and time" |

**Events.** Box, kind `devices`: code made, device answered, confirmed,
declined, cancelled, expired, first connection ("NAME connected for the
first time"), a run that failed, the first success after a failure,
retention done or postponed, excluded snapshots found, renamed, edited,
revoked, the retired blob published. Device, kind `device`: role
converted, enrolment steps, connected and disconnected (with the
reason), each run started and ended, restores, revoked, forgotten.
Events hold only what Info logs may hold (§0.5): never a code, an
enrolment root, a device secret, a password, a token, a mailbox id or a
`pair_id`.

### 24.16 Threat analysis

**Assets:** the laptop's files and their history (the device set), the
household key (only on the box and the sheet), the device's key and
device secret (on the laptop), the box's disk and its friends' data on
it, and the off-site copies.

#### 24.16.1 Someone who sees the code (and nothing else)

Within 15 minutes they can try to enrol their own computer first. The
box then shows a candidate whose words the real laptop does not show,
and the real laptop's own attempt fails with "already used"; the admin
declines (§24.3.7). Without the box admin's confirmation (admin
password in the web UI, a typed `y` in the CLI) nothing is stored and no
peer is added. After the reply was read, or after 15 minutes, the code
is dead (mailbox tombstone, §6.2).

#### 24.16.2 A malicious rendezvous

It sees `mailbox_id`, the sealed messages, `pair_id`s, sealed blobs, and
the addresses of the box and the laptop that contact it (it could see
these before). It can withhold, delay or replay what it stores, which
affects availability only (§5.3). To read or change an enrolment it
must find the code: one Argon2id evaluation with 64 MiB per guess over
2^50 values (§24.3.2). With the code it must still beat both blocking
confirmations: a second preimage over 48 bits within 15 minutes towards
the box (§2.2's commit order) and a matching phrase towards the device.
It never sees the device secret, the set password (in-tunnel only) or a
WireGuard key. It learns that a household has devices, how many, and
roughly when they are online (fetch and publish patterns).

#### 24.16.3 A network observer, other people on the same LAN

Everything between device and box is WireGuard with a preshared key, or
sealed blobs at the rendezvous. On the home LAN a neighbour sees UDP
between the laptop and the box. The box's local candidates are sent
only to its own devices and only sealed. A hotel network that reuses
the box's private LAN address receives at most a few WireGuard
initiations from the laptop (opaque, 148 bytes) while the laptop tries
every candidate.

#### 24.16.4 A stolen laptop, until it is revoked

The thief has the device's key and device secret (in `state.json`,
0600) if they can read the laptop's disk; full-disk encryption on the
laptop prevents that, and the laptop docs page recommends it
(§24.20). The set password is not on the disk (§24.9.1). Until the box's
owner revokes the device, the thief can:

- start sessions and receive the set password, and so read the device
  set's history, **including files deleted from the laptop before the
  theft** (honest statement for the docs page);
- append junk to the device set, bounded by the device's quota and the
  box's device cap (§24.7.5; both off by default, §24.22 item 3), and
  use the box's bandwidth;
- by backing up junk, move the device set's older snapshots out of
  retention's buckets at the pace of real time (§24.10, residual).
  Retention cannot be steered with forged snapshot times: snapshots
  outside the window are excluded, kept and flagged (§24.10 step 4),
  and the others are bucketed by when they arrived, not by the time
  they claim (§24.10 step 5), so a back-dated snapshot cannot take an
  earlier day's place; the thief's newest snapshot of the theft day
  does take that day's place from a genuine one of the same day;
- in theory, write well-formed but misleading repository files (it has
  the password), for example an index that claims a blob is stored in a
  junk pack, hoping that the box's next prune keeps the junk copy and
  deletes the real one. This needs deep knowledge of restic's prune, and
  is a known gap (§24.22 item 2): what any prune deletes stays on
  every friend's mirror for the friend's hold, and the weekly `check`
  and monthly read check report damage.

The thief **cannot**: delete or overwrite anything in the set (append
only, §24.7.2; config and keys closed); reach the box's other sets, its
partners' areas, its web UI or local API (isolation, §24.7.2); reach
any friend (the box forwards nothing between peers; friends never
learn the device); read any other set (each set's password is derived
from the household key, which never leaves the box); get the household
key; open a connection into anything on the box but ports 8000 and 8001.

**After the revoke** the device's key cannot complete a handshake (peer
removed, plan §15.8), every session ends, every storage connection is
closed, and the device learns it from the retired blob. The set password
the thief may have seen opens only the device set, whose ciphertext the
thief can no longer reach: on the box only through the tunnel, and on
friends' boxes not at all. A later reattach of the same set keeps that
password (§24.8.6); §24.22 item 7.

#### 24.16.5 Malware on an enrolled laptop

As §24.16.4, and in addition it can read the laptop's files directly,
which is the larger loss. It cannot use the device link to reach
anything beyond the device set (same limits).

#### 24.16.6 Other accounts on the same laptop

They cannot read `state.json` or the socket (the data directory is
0700 in the user's home, and on Windows the per-user `%LocalAppData%`
ACL protects it, §11.1). The web UI on `127.0.0.1:8420` needs the admin
password (§24.13.1). A session forwarder is open only during a run and
needs its per-session token, which is in the restic child's environment
(readable only by the same user and administrators) and never in argv.

#### 24.16.7 A compromised box, towards its devices

The box can always read its household's backups (household key,
product-model §4). It can feed a device wrong answers: a wrong password
(the device then backs up under a password the box knows anyway), false
status, refused sessions. It **cannot** make a laptop send any file the
laptop's user did not choose (folders, excludes and schedule are
device-local, §24.9.3), cannot start a run, and cannot open a
connection to the laptop (nothing listens in the device's netstack,
§24.2.2). A restore writes into a missing or empty folder the user
chose; the snapshot contents come from the box, and their file names are
handled by restic's restore (bwf relies on restic not to write outside
the target, as it does for restores from friends).

#### 24.16.8 A lost or destroyed box

The laptop keeps its own files and keeps trying the box; after its
period it warns (`backup_old`, `box_unreachable`). The device set's
history survives as the copies on the set's destination friends (if it
had any) and is recovered with the household sheet onto a new box
(§19.12, §22.5, §22.8), adopted as a device set without a device
(§24.8.6) and continued by enrolling the laptop again (`--set`). A
home-only device set is lost with the box, like any home-only set; the
"Add a device" page says so when "this box only" is chosen.

#### 24.16.9 A friend

Unchanged. A friend stores a device set as one more set id: no label,
no hint that it is a laptop's, no device key, no way to reach a device.

### 24.17 Behaviour with older friends and mixed versions

- **Friends (every version):** nothing changes on the wire. Device sets
  are mirrored as sets (§19.10): set ids only, labels never (§19.8),
  counted against each friend's set limit (§23.5; an M7 friend accepts
  15). A friend older than M5b stores no sets and the destination shows
  `sets_unsupported` as today. Pairing messages, pairing blobs (no
  `local`, no `revoked`, §24.5.3) and the partner control routes are
  unchanged; the device routes are never called on a partner. A friend
  running this version sees no difference either.
- **A box older than this slice** has no `POST /v1/devices`, so no
  device can enrol with it (`bwf device add` says the daemon does not
  know the route; the web UI has no Devices page). A box that is rolled
  back after enrolments loses its devices (§24.14.3); its laptops then
  see `box_unreachable`, or `box_unsupported` if the box still answers
  hello but not the device routes.
- **A device and a box on different later versions:** enrolment
  negotiates `proto_versions` (§24.3.4); the device-link control routes
  are additive within control version 1 (unknown JSON fields are
  ignored both ways).
- **Older CLI against a newer daemon:** unchanged commands work; the
  new fields are ignored. **Newer CLI against an older daemon:** no
  `role` means box; device commands get `404` from the daemon, reported
  as "this bwfd does not support devices (update it)".

### 24.18 Configuration, constants, test hooks

**bwfd:** `--mode box|device` / `BWF_MODE` (§24.2.1). In device role
`--rendezvous` / `BWF_RENDEZVOUS` matters only for §24.3.2's `http://`
rule (the link's rendezvous comes from the code); `--forwarder-port`
and the alert flags are refused at start in device role ("not used on a
device"). Other flags as before. `daemon.Config` gains `Mode string`
("" = from the state, else box).

**Constants:** `pairing.EnrolCodeChars` 10, `pairing.EnrolAlphabet`,
`pairing.EnrolProtoVersions` `[1]`, `pairing.DefaultEnrolKDF` (time 3,
65536 KiB, 4 threads), the salt and infos of §24.3.3;
`state.MaxDevices` 32, `state.MaxPendingEnrolments` 4,
`state.DefaultDeviceBackupOldDays` 7 and the others of §24.14.1;
`storage` device sessions: one backup and two reads per device (copied
as unexported constants in `internal/daemon`); request body 8 KiB on
the device control routes; device error strings 2000 bytes; `ls` 5000
entries; device-side busy retry 30 min; at most 3 retries per slot.

**`daemon.Timing` gains** (defaults; `FastTiming` in brackets):

| Field | Default | Fast | Use |
|---|---|---|---|
| `EnrolCode` | 15 min | 15 min | a code's life (§24.3.2) |
| `EnrolConfirm` | 15 min | 15 min | a candidate's and a `confirm_needed` link's life |
| `EnrolWait` | 1 h | 1 h | a `waiting_box` link's life |
| `NetWatch` | 5 s | 1 s | the device's net watch tick |
| `WakeGap` | 10 s | 10 s | the wake rule (§24.5.5) |
| `EventHelloTimeout` | 3 s | 3 s | the hello after a network event |
| `EventFastWindow` | 2 min | 30 s | fast fetches after an event |
| `LocalAddrWatch` | 60 s | 5 s | the box re-reads its local candidates |
| `DeviceFetchDown` | 30 s | 3 s | the box fetches a device's slot |
| `DeviceFetchLongDown` | 60 s | 6 s | the same, after `LongDownAfter` |
| `DeviceKeepaliveWindow` | 10 min | 1 min | the box's keepalive after a newer blob |
| `SessionLease` | 10 min | 1 min | a session's lease |
| `SessionRenew` | 2 min | 10 s | the device renews |
| `DeviceRunRetry` | 30 min | 1 min | a failed run's retry |
| `DeviceSnapshotLag` | 24 h | 24 h | §24.10 step 4 |
| `DeviceClockSkew` | 10 min | 10 min | §24.10 step 4 |

`HoldDay` (exists) is also the day of `device_backup_old`.
`TunnelUpWindow` and the liveness values stay at production in
`FastTiming`, as before.

**Test hooks:**

| Hook | Effect |
|---|---|
| `daemon.Config.EnrolKDF *pairing.EnrolKDFParams` | lighter Argon2id parameters for in-process tests; both ends must set the same. Never set by a flag or variable; `bwfd` always uses the default |
| `daemon.Config.AcceptLoopbackPeers` (exists) | also admits loopback **local** candidates (sent and received), so several daemons on one host can use the local path |
| `daemon.Config.hooks.interfaces func() ([]net.Interface, map[string][]netip.Prefix, error)` (package tests only) | fakes the interface list for local candidates and the net watch |
| `daemon.Config.hooks.clock` (package tests only) | a fake clock with separate wall and monotonic readings: the wake rule, and §24.10's trigger day and arrival comparison (tests set snapshot files' modification times with `os.Chtimes` to match) |
| `daemon.Config.OldBoxWire` | the box behaves as a box older than this slice towards devices: the device handlers are nil (`404 unknown_api` on device routes), for the `box_unsupported` test. `IdentifyDevice` stays set, so the device's `hello` is still answered (an older box that knew the peer would answer it too) |
| `BWF_TEST_FAST_TIMERS=1` (exists) | also the fast device column above |

No hook skips a confirmation, the session gate, the append-only policy
or §24.10's guard.

**Logging (§0.5) adds** to "never logged": the enrolment code, the
enrolment root, the device secret, `share_a`/`share_b`, the set password,
the session forwarder's token and URL, `mailbox_id` and `pair_id` of a
device link. Allowed in the user's own logs: device names, device and
box public keys, tunnel addresses, UDP endpoint addresses, set ids.

### 24.19 Tests (definition of done)

Each unit test must fail when the rule it names is broken (apply the
mutant once, as in earlier reviews; the mutation scripts are not
committed).

#### 24.19.1 Unit tests per package

- **`internal/pairing`:** the vectors of §24.19.4; `ParseEnrolCode`
  (groups, spaces, zero-width runes, case, `i`/`l`/`o` mapping, `u`
  refused, 9 and 11 characters, a host with and without port, an IPv6
  host, `bwf1:` → `ErrIsInvite`, no input in any error); round trip
  `Display` → parse; enrolment messages: fields per slot, wrong slot,
  missing fields, `role` per slot, size limit, **a pairing message does
  not open as an enrolment message and the reverse** (labels); blobs:
  `local` and `revoked` refused without `DeviceLink`, accepted with it;
  secrets print placeholders (`EnrolCode`, `EnrolRoot`).
- **`internal/retention`:** `Plan` tables (gaps, ties, ISO week and year
  boundaries, fewer buckets than N, a single snapshot, only one rule),
  and the comparison against restic 0.18.0 (`backup --time`, `forget
  --dry-run --json --group-by ''`), skipped when `BWF_RESTIC` is unset.
  Mutant: buckets in UTC instead of `loc`.
- **`internal/state`:** every new `Validate` rule; role emptiness;
  `RemoveDevice` and `RemovePairing` on pending enrolments;
  `TestV7StateFileMigrates` (§24.14.3); Clone and round trip of every new
  field with secrets compared by `Reveal`; the framework test at schema
  9.
- **`internal/storage`:** the §24.7.2 table, row by row, for each access
  level (a real rest-server handler on a temporary repository);
  isolation: a device address never reaches a partner area and a partner
  address never reaches a device repository (also with crafted paths
  `/sets/<id>/`, `/../`); quota and cap `507`; `CloseConns` cuts an
  open upload; the ledger after a rescan.
- **`internal/control`:** device routes for a device caller; every
  partner route answers a device caller `403 unknown_peer` and every
  device route answers a partner `403`; `Identify` and `IdentifyDevice`
  disjoint; `DeviceSessionEnd` validation (sizes, hex, negatives); the
  password appears only in the session answer's JSON (a test marshals
  every other type with a secret set); `404 unknown_api` with
  `IdentifyDevice` nil.
- **`internal/forwarder`:** the token check (right, wrong, missing, a
  second request on the same connection passes, the head larger than 8
  KiB, a 5 s stall), and that a partner forwarder without a token is
  unchanged.
- **`internal/tunnel`:** `SetPeerKeepalive` on a known and an unknown
  peer; turning it on starts a handshake (two tunnels on loopback).
- **`internal/daemon`** (in-process boxes and devices on an echo
  rendezvous, `EnrolKDF` light):
  - enrolment: both confirmations in either order; the device declines
    (words do not match); the box declines; code expiry; candidate
    expiry; a second use of the code (the rendezvous answers `410`, the
    device's local API `422`); a rogue device that wins the
    race (the box sees other words, the real device gets "already used");
    restart of the box with a pending enrolment and with a candidate;
    restart of the device in `confirm_needed` and `waiting_box`; **no
    packet from the device and no blob before its confirmation** (count
    UDP at the box's socket and rendezvous PUTs); the password is in no
    mailbox message (decrypt both slots in the test and search);
  - roles: every §24.2.3 route answers `wrong_role`; `--mode` conflicts
    and the empty-box conversion;
  - sessions: lease expiry ends the session and closes connections;
    renewal; the busy answer while retention runs; retention waits for an
    active session and postpones after 2 minutes; revoke ends sessions;
  - retention: genuine snapshots on several days are made with
    `restic backup --time` through a session, and their arrival times
    are set with `os.Chtimes` on the box's `snapshots/` files to match;
    the fake clock (§24.18) moves the box across local days, so the
    trigger fires and the plan forgets and prunes as `retention.Plan`
    says. Future-dated and back-dated snapshots (forged with the
    password and uploaded through the device handler, arrival = now) are
    excluded and kept; a home-only device set keeps every genuine
    snapshot under such an attack; `device_backup_old` follows arrival,
    not claimed time. Mutant: claimed time used for arrival;
  - candidates: the box's device blob carries `local` candidates; **its
    pairing blobs never do** (with devices enrolled); `local_endpoint`
    replaces the automatic list; the box's keepalive for a device turns
    off after `DeviceKeepaliveWindow` without a handshake;
  - network events with the fake clock and interface hooks: a wake and an
    interface change each reinstall, refetch and send the event hello;
    an unanswered hello marks the tunnel down at once; the wake rule with
    a stepped wall clock and a jumped monotonic clock;
  - persisted candidates: a device restarted with the rendezvous stopped
    reaches the box through its `local` candidate;
  - revoke: the peer is gone, the retired blob is published and the
    device goes to `revoked`; rename reaches the device's next snapshot
    tag; reattach keeps the set id; delete of a set with a device is
    `409`; the session end records and the run history bounds.
- **`internal/web`:** both roles' route tables (each role `404`s the
  other's paths, W2 unreachable on a device); the code page is ⚑
  `no-store` and the code is not on the enrolment page; the confirm form
  needs the password and the ticked box; revoke needs the password and
  the typed name; the device enrol page's two buttons; the device's
  default listen `127.0.0.1:8420`.
- **`cmd/bwf`:** every new command against a fake socket; `bwf enrol`
  and `bwf device confirm` read `y` from stdin and stop on anything else;
  `bwf device revoke` refuses a wrong typed name; no command takes a
  code, a password or a token from anything but its argument or stdin.
- **`cmd/bwfd`:** `--mode` and `BWF_MODE` precedence and the refusals of
  §24.18.

#### 24.19.2 End to end (`test/e2e/device_*`, real processes, restic 0.18.0 from `BWF_RESTIC`)

1. **Enrol and back up:** a rendezvous, box A, and a device D (own
   `--data`, `--mode device`, `USER=bwf`, a temporary `HOME`). `bwf
   device add "Laptop A" --no-wait` on A; `bwf enrol CODE` on D with `y`;
   `bwf device confirm` on A with `y`; D becomes `active`; `bwf backup
   edit --source DIR` and `bwf backup now --wait`; A's set has one
   snapshot, A's `bwf device list` shows the last backup; `bwf
   snapshots`, `bwf ls`, `bwf restore --target` on D give back the files
   byte for byte.
2. **Mirroring:** a friend box B paired with A; the device set goes to
   B; after D's backup, B holds the set (ids only; A's label is not on
   B's disk or in B's state, §19.8 harness).
3. **Append-only from the device:** D is stopped; the test reads D's
   key and device secret from D's `state.json` and brings up an
   in-process tunnel with them (`internal/tunnel`, as the M4 isolation
   tests do), opens a backup session and tries DELETE of a snapshot and
   of a pack, an overwrite, a key upload and a config upload: all
   `403`, files unchanged on A; without a session every request is
   `403`.
4. **Forged snapshot times:** with the same in-process stand-in for D,
   sessions run `restic backup --time` through a forwarder to write one
   snapshot dated a year back and one dated a week ahead, then a normal
   one. A's `GET /v1/sets/{ref}/snapshots` lists the two forged ones
   with `consistent: false` and their arrival times, the normal one with
   `consistent: true`; `device_backup_old` does not fire. Then D is
   started again and backs up normally. Real processes have no clock
   hook, so the retention path over several days (the trigger, forget by
   plan, prune, forged snapshots kept and flagged) is tested in process
   (§24.19.1, `internal/daemon`), not here.
5. **Revoke:** `bwf device revoke` on A; D shows `revoked` within a
   fetch interval; D's next run fails; A keeps the set; reattach with a
   new enrolment of D (`--set`) continues the history.
6. **Restart and the LAN without the rendezvous:** stop the rendezvous;
   restart D; D reconnects to A through its persisted `local` candidate
   and backs up.
7. **Web UI** (both roles, `internal/web/webtest`): the device wizard (setup,
   enrol, words, folders, first backup) and the box's Devices pages (add,
   code, confirm, rename, revoke).

#### 24.19.3 Network simulation and builds

- **`test/netsim` device roaming** (rootless namespaces as the M3 suite):
  a home with box A and a LAN, a second NATed "hotel" network, and the
  device D moving between them (moving its veth). Measured against
  §24.5.5's table: on the home LAN, away with A port-forwarded, and away
  with both behind ordinary NAT; also a simulated wake (`SIGSTOP` and
  `SIGCONT` of D for longer than `WakeGap`). Each case passes within its
  worst case plus 10 s of slack.
- `CGO_ENABLED=0 go build ./cmd/bwfd ./cmd/bwf` for linux, darwin and
  windows on amd64 and arm64; `go vet`, `gofmt`, `go mod tidy -diff`
  (empty), `go test -race -count=2 ./...`, the netsim suite. `go list
  -deps ./cmd/bwfd` shows no new module.
- `git grep` for the development machine's host name, user name and home
  path over the change: none.

#### 24.19.4 Test vectors

Computed with a stand-alone program from §24.3.3 (`golang.org/x/crypto`
v0.59.0 `argon2.IDKey`, stdlib `crypto/hkdf`, `crypto/sha256`,
`crypto/ecdh`). If an implementation disagrees, stop and report rather
than change the vectors.

```
code (display k7qpm-x2rta; also typed as "K7QPM X2RTA", "k7qpm-x2rta@rv.backupwithfriends.com")
canonical          k7qpmx2rta
enrolment root     d521b14dd86ed02805f3bee3d48cce842221eba785fa2f056fa33bd17daf0254
mailbox_id         16ec50d341736179db319be733550e021509b94bc8e5c696dc0ee8a75400fa54
enrol_key          b9f1b17b2d3c175395c26090f87adda03224bc75095f9863879cc3e3178e37f2
ad (slot a)        48 bytes: 6277662d656e726f6c2d6d7367 00 01 61 || mailbox_id
code 00000000zz    root 18bf0a655e05a62118c9bdc81a5329d7cf59b6454c4bb7c736c495bdbd6b8ea8
```

Key shares from X25519 private keys 0x60..0x7f (slot a, the box) and
0xa0..0xbf (slot b, the device):

```
key_share_a        675dd574ed7789310b3d2e7681f3790b466c773b1521fecf36577958371ea52f
key_share_b        605a725d2a4adfeeb1a29e17edd621c1b7593ee8cdbc44ac6c4ab6e2f805d23c
device secret      0cac9036aa7b5609e6210b98af2517d52b0fd1eb17a1a42adff6e8de30b9775a
pair_id            7b2615789e115f368e5c9c0ca999e097574581814b85239253a0e635a9b6a941
endpoint a->b      58bdffd3781a426add00301a50454e59ee01ce5c4bbb7fead6fd41d717f91615
endpoint b->a      40e92654a86894651d0737eedf55ea647c593840adf5c66695aec9eb049fd10b
wg_psk             4be194c40d57d6a769a5a842b4edf1ea73044886ca633ea7223137b81b93ec57
(pair_secret of the same shares under bwf-pair-v1, for contrast:
                   3a4161116446ac40e4da1442f2547babc9ca387cb4800aa7b18927318aaaa51b)
```

The six words use §2.2 unchanged; its vectors (§16) cover them.

### 24.20 Documentation (part of the work)

- **`docs/protocol.md`**: a new section "Devices (laptops)" after
  section 11, from this contract: roles; the enrolment code, key
  schedule and messages (with the vectors' inputs); what the users
  compare; device links at the rendezvous (`local`, `revoked`); the
  device routes and sessions; the append-only device policy;
  retention's guard. Section 12 ("Security properties and limits")
  gains the device cases of §24.16. Section 13 lists the enrolment
  protocol version.
- **`docs/laptops.md`** (new, user-facing): what the laptop app does
  and does not do; installing `bwfd` and `bwf` and starting
  `bwfd --mode device` by hand on Linux, macOS and Windows until M8;
  restic on the laptop (`BWF_RESTIC` or `PATH`, at least 0.18.0); "Add a
  device" on the box and `bwf enrol` (or the web page) on the laptop;
  **comparing the six words on both screens, and why**; choosing
  folders and the schedule; backing up from away (and the port forward
  that makes it instant, §24.5.5); restoring files; what to do when a
  laptop is lost or stolen (revoke at once; full-disk encryption
  recommended; a thief can read the laptop's backup history until the
  revoke, including deleted files; cannot delete it); moving to a new
  box (copy a box data directory with its file times, `cp -a` or
  `rsync -a`, §24.10). Neutral names only ("Laptop A", "Box A").
- **`docs/design/product-model.md`** §11.3 and §12: an "As built
  (slice 1, contracts §24)" note, as §11.2 has.
- **`DECISIONS.md`**: a milestone record "Laptop app, slice 1" with the
  lines of §24.22, written by the builder (this contract does not edit
  it).

### 24.21 Superseded text

This section wins over earlier text. The builder updates the sources in
the same change.

- **Plan §2**, non-goal "No travelling-laptop support": reversed by the
  owner (2026-12-05); the plan file itself is unchanged, as for earlier
  reversals (§21.15, §23.16).
- **Product-model** §2 ("a device (a laptop) that backs up to the box
  over the LAN"), §3 scenario B and §7 option 2 ("could later reach the
  box from outside"): devices back up from anywhere (§24.5). §4's table
  row "Back up a laptop | laptop | yes (that laptop's set only)" holds;
  §4's "each laptop stores only its own set's password" becomes
  "receives it for each run and does not store it" (§24.9.1, owner item
  4). §6's "the box's local store for devices has its own disk
  accounting and an optional overall cap": built as §24.7.5. §12's open
  questions: answered by DECISIONS 2026-12-06 (a) and this section.
- **§5.1** candidate sources: `local` is added **for device links only**
  (§24.5.3). **§22.7.2** retired values: `revoked` is added **for device
  links only**.
- **§13.3** "A box never publishes its LAN or interface addresses":
  stays for pairings; device-link blobs carry local candidates (§24.5.3).
  "Install candidates only while the tunnel is down": a device also
  installs at every network event (§24.5.4).
- **§12.5** schedules: device links use §24.4's fetch intervals on the
  box; the box runs no connectivity check, hello or liveness towards a
  device (§24.5.1). **§18.2** liveness is unchanged for pairings; a
  device adds the network-event hello (§24.5.5).
- **§17.2 / §19.5** "the caller is identified by its source address and
  served its area": a device's address is served its device set
  (§24.7). **§17.3** forwarder: gains the token option (§24.5.2).
- **§19** "Out of scope for all of M5b: devices and the bwf app (and the
  box's local store for devices)": built here. **§19.3.2**
  `BackupSet` gains `Source`, `DeviceID`, `DeviceRevokedAt`; "Sources:
  1..`MaxSetSources`" applies to box sets. **§19.9** the runner never
  backs up a device set, and device sets use §24.10's retention instead
  of `forget --keep-*`; `backup_old` is not evaluated for device sets.
  **§19.12** adopt recognises `bwf-device` (§24.8.6).
- **§20.3** `settings.web.listen` default `:8420`: in device role
  `127.0.0.1:8420`. **§20.8** "deletion hold, freeze, devices, accounts
  | not in M6": devices are in §24.13.
- **§22.8** fetch and merge: snapshot files written into a device set
  get their modification time set as §24.8.6.
- **§9.4** framework test: pretends schema 9.
- **§11.1** `bwfd` flags gain `--mode` / `BWF_MODE`.
- **Contracts header**: the Status paragraph for this section.

### 24.22 For the owner, DECISIONS lines, known gaps

> **Answered (2026-12-07), see §25:** items 1, 3, 4, 6, 8 and 12.

**For the owner.** Decisions taken in this contract that the owner may
want to change. Each is a contract edit; none changes plan §15. The
first four matter most.

1. **The short code is not a PAKE** (plan §14 names "short spoken pairing
   codes using a PAKE" as later work). It is 50 random bits stretched
   with Argon2id (64 MiB), valid 15 minutes, single use, and both sides
   must confirm six words. Offline guessing by the rendezvous costs
   about 2^50 Argon2id evaluations. Alternatives: an invite-strength
   code (the 26-character secret of `bwf1:`, no stretching, harder to
   type), or a PAKE later.
2. **Retention on device sets is planned by the box over arrival
   times** (§24.10), with snapshots whose claimed time is far from their
   arrival kept and flagged. Without it a device, or a thief with a
   laptop, could make the box's own prune delete the set's genuine
   history immediately on a home-only set. **Residual:** misleading
   repository files written with the password could still bait a prune
   (§24.16.4); the friends' holds keep what any prune deletes. A
   stronger option is a local holding area for prune deletions on device
   sets (like §21.4 on friends' boxes), at the cost of disk space for
   the hold period. Not built. A snapshot is bucketed by when it
   arrived, so a thief's newest snapshot of the theft day takes that
   day's place from a genuine one of the same day (as a later genuine
   backup would); earlier days keep theirs. Two further limits (§24.10): a recovered
   box trusts claimed times of fetched snapshots, so back-dated
   forgeries made before a revoke survive into recovery as consistent;
   and a box data directory copied without its modification times keeps
   every old device snapshot (fails safe, uses disk).
3. **Device storage caps default to none** (per-device quota and the
   box-wide device cap, §24.7.5), because product-model §6 calls the cap
   optional. Until a revoke, a stolen laptop can fill the box's disk.
   A default (for example a box-wide cap at a share of the disk) can be
   set if the owner wants.
4. **The laptop does not store its set's password** (§24.9.1), departing
   from product-model §4. The device fetches it for each run, inside the
   tunnel. Nothing is lost (the repository is reachable only through the
   box) and a powered-off laptop holds no backup password.
5. **Reconnect from away when both sides are behind NAT takes up to
   about 50 to 80 s** (§24.5.5): the box polls each device's slot every
   30 s, then 60 s, because the rendezvous has no long poll for endpoints.
   Instant reconnects need a port forward on the home router (the docs
   say so) or a rendezvous "doorbell" (a rendezvous change, out of
   scope).
6. **The device's web UI is HTTPS with a self-signed certificate on
   loopback too** (§24.13.1, following §20.2's decision), so a browser
   warns once. Plain HTTP on a loopback-only device would remove the
   warning; it reverses §20.2 for that case.
7. **Reattaching a laptop to its old set keeps the same password**
   (the password depends only on the household key and the set id). A
   thief who saw it before the revoke cannot reach the ciphertext any
   more, so this was judged acceptable; a new set instead would split
   the laptop's history.
8. **Device sets go to every friend by default** (§24.3.5), like the
   wizard's first set; "this box only" is one click away and warns that
   the laptop's backups are then lost with the box.
9. **The box tells its devices its LAN addresses** (sealed, in the
   device-link blob only, §24.5.3), the exception to §13.3 for pairings.
10. **A thief can read the laptop's backup history until the revoke**,
    including files deleted from the laptop; the docs page says so and
    recommends full-disk encryption.
11. **Adding the first device can create the household key**
    (§24.3.5 step 5), outside the wizard's W2 page, exactly as the first
    `POST /v1/sets` already does (§19.2.4): event `recovery`, and the
    recovery warning ("print your recovery sheet") shows on home, status
    and the Devices page until the sheet is confirmed. The owner may
    prefer refusing `POST /v1/devices` until a household key exists and
    sending the user through W2 first.
12. **Defaults to confirm:** 32 devices per box, 4 pending enrolments,
    `device_backup_old_days` 7, codes and candidates 15 minutes, a
    session lease of 10 minutes, the device's default schedule (daily,
    10:00 to 15:59, jitter 1 h), the 24 h snapshot lag and 10 min clock
    skew of §24.10.

**DECISIONS lines** (for the builder's milestone record):

- **Laptop app, slice 1** (contracts §24): `bwfd --mode device` with a
  stored `role`; enrolment by a 10-character code (50 bits, Argon2id,
  15 min) over the pairing mailbox, X25519 device secret, six words
  confirmed on both sides; the set password only inside the tunnel, per
  run, never stored on the laptop; devices are WireGuard peers of their
  box through the rendezvous, with local candidates on device links
  only, persisted candidates for the LAN without a rendezvous, and
  network-event rechecks; device sets append-only for the device and
  gated by sessions; box-planned retention over arrival times.
- **Plan §15 unchanged.** Plan §2 "No travelling-laptop support"
  reversed (owner, 2026-12-05). Product-model §4 "the laptop stores its
  password": departed from (item 4).
- **No new Go module.** `internal/pairing` imports
  `golang.org/x/crypto/argon2` (existing module, v0.59.0). New package
  `internal/retention`.
- **Schema v8** (migration keeps `state.json.v7.bak`; fixture
  `internal/state/testdata/state-v7-followups.json` from a real bwfd built
  from `ac332e7`, neutral names).
- **Wire:** additive. Friends see nothing new. `local` and `revoked`
  only on device links. Control version 1 gains device routes answered
  only to device peers. Rendezvous unchanged.

**Known gaps:**

- macOS and Windows: `bwfd` and `bwf` build for them, but device mode
  runs only on Linux in this slice's tests (no machines here). The local
  API's Unix socket on Windows (AF_UNIX, Windows 10 1803 and later), the
  restic environment on Windows (§24.9.1) and the wake rule's clocks on
  macOS are unverified until tested there.
- A box whose LAN address changed while the rendezvous is unreachable
  cannot be found from the LAN (§24.5.4). There is no LAN broadcast
  discovery.
- In Docker bridge networking the box's automatic local candidates are
  the container's addresses; set `local_endpoint`.
- No battery, metered-network or "only on these Wi-Fi networks" rules;
  no Windows volume shadow copies (open files may be unreadable:
  `backup_partial`).
- The device has no webhook or e-mail; it shows warnings (the tray of
  slice 2 will notify).
- A backup that takes longer than 24 h (a large first backup over a slow
  uplink) gives one snapshot that §24.10 excludes; it is kept, and the
  warning says so.
- A laptop that sleeps in the middle of a backup loses its session
  after 10 minutes; restic re-uploads what it had not indexed yet.
- Arrival times: laundering through recovery and lost modification
  times after a careless copy (§24.10).
- A device link's endpoint entry expires at the rendezvous after 30 days
  without a publish; a laptop switched off that long publishes again at
  start.
- A device set **with** a device that stops backing up gets no periodic
  `check` until its next session ends (its retention needs no run: no
  snapshot arrives); `device_backup_old` reports the silence. A set
  without a device is maintained by the runner (§24.8.4).
- Snapshot paths on Windows (`/C/...` and native `C:\...`, and `[` as
  `[[]` in restic's include patterns, §24.9) are checked in source and by
  a table test on Linux only.

**Review of slice 1** (findings fixed, each with a regression test that
fails on the code as first built):

- Retention bucketed consistent snapshots by their claimed time: a
  snapshot back-dated within the 24 h lag pushed yesterday's genuine
  snapshot out of every bucket. Now by arrival time (§24.10 step 5).
- Recovery classified a set by its newest snapshot's tags: one untagged
  future-dated forgery turned a device set into a box set. Now any
  `bwf-device` snapshot decides (§24.8.6).
- The runner skipped every device set, so a revoked device's set was
  never pruned or checked again. The runner now maintains device sets
  without a device (§24.8.4).
- The net watch's two tokens shared one channel, so the fetch loop could
  take both while a hello hung, and the reinstall of the box's
  candidates was lost. The net watch now runs onNetEvent itself and
  nudges each loop on its own channel (§24.5.5).
- Restore refused `/C/...` includes on Windows (§24.9).
- `files_changed` was never read from restic's summary (§24.9.2).
- Tests added where mutants survived: the device's confirm without
  `words_match` or with another box key, retention against open
  sessions (both directions), and the wake rule.

## 25. Owner follow-ups after laptop app slice 1

Owner decisions that bind this section: `DECISIONS.md` "Owner decisions
after laptop app slice 1 (2026-12-07)". The owner's answers to §24.22:
item 1 (the code is not a PAKE) accepted; item 3 (device caps) "configurable";
item 4 (the laptop does not store its password) accepted; item 6 (plain
HTTP on loopback) "this is fine"; item 8 (device sets to every friend)
replaced by "destinations assigned like any set"; item 12: no practical
limit of laptops per box, the backup times configurable, the 7-day alert
confirmed. The open items of §23.17: item 2 (the first hold value) is
answered by §25.6; `--confirm-burst` is **not** added (a person types the
friend's name at the prompt while a burst alert is on, as built).

This section builds:

1. the device's web UI over **plain HTTP on loopback** (§25.1);
2. a **default storage limit for new devices** on the box, besides the
   per-device limit that exists (§25.2);
3. **device sets get destinations like any set**: home only until the
   owner picks friends (§25.3);
4. **no device cap** beyond a technical ceiling, with the box's
   rendezvous requests for devices paced (§25.4);
5. a configurable **backup window** on the device (§25.5);
6. **hold changes at once until the storing box has the pairing's first
   data** (§25.6).

**What changes in plan §15.** §15.9 ("the web UI binds only where
configured; HTTPS") changes for a device bound to loopback only: plain
HTTP there, as the owner approved (2026-12-07); a box, and a device whose
owner forces another address, keep HTTPS (§25.1). §15.5 (delete
protection) as amended by §21.15 and §23.16.1 gains the window of §25.6,
as the owner approved: while a storing box holds none of a partner's data,
either side's hold setting applies there at once. Nothing else in §15
changes: §15.1 to §15.4, §15.6 to §15.8 and §15.10 to §15.12 are not
touched (no new message, key, route reachable by a friend, or secret).

**Owner of the work:** the builder (`internal/state` (schema v9),
`internal/storage`, `internal/control`, `internal/daemon`,
`internal/localapi`, `internal/web` and `internal/web/webtest`,
`cmd/bwf`, `cmd/bwfd`), and the documentation of §25.11. End-to-end
tests: `test/e2e/appfollowups_*_test.go`.

**Out of scope:** `bwf-tray` (slice 2), packaging (M8), the WireGuard
netstack shutdown race (the owner: not patched; it stays a known gap), a
box-side schedule for devices (§25.5), any rendezvous change.

**Dependencies:** no new Go module. **Wire:** additive only (§25.7).
**State:** schema v9 (§25.8).

### 25.1 Device web UI: plain HTTP on loopback

#### 25.1.1 Listening

- On a **device**, `settings.web.listen` is `""` (the default
  `127.0.0.1:8420`), `off`, or a **loopback** IP literal with a port:
  an address in `127.0.0.0/8` or `::1` (`[::1]:8420`). Anything else is
  refused: `PUT /v1/settings` answers `400` "A device's web UI listens
  on this computer only: give 127.0.0.1:PORT or [::1]:PORT (or off).",
  and `Validate` refuses it in a device state (§25.8). The web form and
  `bwf settings --web-listen` show the daemon's message.
- `--web` / `BWF_WEB` on a device with a non-loopback address (an empty
  host such as `:8420` included) stops `bwfd` at start, exit status 1:
  "a device's web UI listens on this computer only (127.0.0.1 or ::1);
  to serve it on the network anyway, add --web-allow-remote (it then
  uses HTTPS with a self-signed certificate)".
- **`--web-allow-remote`** (`BWF_WEB_ALLOW_REMOTE=1`; never stored):
  only with `--web`/`BWF_WEB` naming a non-loopback address on a
  device. The device then serves its pages as a box does: HTTPS with the
  self-signed certificate (§20.2), the `__Host-` cookie, the box's Host
  allow-list (§20.4). `bwfd` logs a Warn line at every start ("the
  device's web UI is reachable from the network on ADDR because of
  --web-allow-remote") and records an event `web` with the same text;
  `GET /v1/web` reports `allow_remote: true`. With a loopback address
  (or none) the flag changes nothing: the device serves plain HTTP, logs
  no warning and reports `allow_remote: false`, which describes what is
  served, not the flag (review of §25). The flag on a box is
  refused at start ("--web-allow-remote is for a device; a box's web UI
  already listens where --web says"). The address itself is checked by
  `checkWebAddr` as before.
- A device listens on **one** address: `127.0.0.1:8420` by default.
  Listening on `::1` as well is not built (one listener, one URL to
  give; `localhost` reaches `127.0.0.1` in every current browser's
  fallback); `[::1]:8420` can be chosen instead.
- **Plain mode** = the role is `device` and the resolved address is a
  loopback literal. In plain mode the server creates and loads **no
  certificate** (nothing is written under `<data>/web`), serves no Let's
  Encrypt, and serves HTTP/1.1 only. The connection limits of §20.4
  (`maxConns`, per source) stay; a connection is not sniffed for TLS (a
  TLS client gets `400`). A box, and a device with `--web-allow-remote`,
  are unchanged (HTTPS, plain HTTP answered with a redirect).
- `GET /v1/web` (§20.11) gains `scheme` (`"http"` in plain mode,
  `"https"` otherwise) and `allow_remote` (bool); in plain mode
  `cert_sha256` is `""`, `cert_not_after` absent and `urls` are
  `http://127.0.0.1:8420/`. `bwf web` prints the URL and, in plain mode,
  "(plain HTTP on this computer only; no certificate)". The setup token's
  log line names the `http://` URL.

#### 25.1.2 Cookie, Host, origin

- **Cookie in plain mode:** `bwf_session`, `HttpOnly`,
  `SameSite=Strict`, `Path=/`, host-only (no `Domain`), no `Expires`,
  **not** `Secure` (a browser drops a `Secure` or `__Host-` cookie set
  over HTTP). Over HTTPS: `__Host-bwf_session` as §20.6. The server reads
  only its own mode's name, so a cookie of the other name is ignored.
- **Host allow-list in plain mode:** `localhost` and loopback IP
  literals (`127.0.0.0/8`, `::1`, bracketed), each with or without a
  port; the port is not compared (§20.4). Any other name or address,
  `settings.web.allowed_hosts` and the machine's host name included, gets
  the `host_refused` page. A DNS-rebinding page sends its own name, never
  one of these. (A forced remote device uses the box's list.)
- **Origin:** the CSRF token, Go's `http.CrossOriginProtection` and
  bwf's own Origin/Referer check (§20.4) stay; the own check compares
  with `http://HOST` in plain mode and `https://HOST` otherwise.
- Everything else of §20.4 to §20.7 is unchanged: admin password, setup
  token, sessions (30 min idle, 12 h), rate limits, security headers (no
  HSTS).

#### 25.1.3 Threats (adds to §24.16.6)

- Loopback traffic is not visible to other unprivileged accounts on the
  operating systems bwf supports; the password crosses loopback in plain
  text, readable only with administrator rights, which can read the
  data directory anyway.
- Cookies are not isolated by port: the browser also sends
  `bwf_session` to any other server on `localhost`/`127.0.0.1` that the
  user visits in the same browser. A local program that runs such a
  server (under any account) and is visited could replay the cookie to
  port 8420 while the session lives (30 min idle, 12 h at most). This is
  the cost of plain HTTP; `__Host-` cannot be used without HTTPS.
  Mitigations kept: the session ends at "Sign out", at a password change
  and at a restart; restoring files still needs the admin session, and
  "Forget this box" the password. For the owner (§25.12 item 1).

### 25.2 Per-device storage limit

- `devices[].quota_bytes` (exists, §24.7.5; 0 = none) stays the
  per-device limit, settable on the device's page, with `bwf device edit
  REF --quota SIZE|none` and `PUT /v1/devices/{ref}`.
- **New box setting** `settings.device_default_quota_bytes` (0 = none,
  the default; at most `localapi.MaxQuota` = `state.MaxQuotaBytes` =
  2^53 − 1, larger values `400`): the limit a **new**
  device gets. `PUT /v1/settings` `device_default_quota_bytes`; `bwf
  settings --device-default-quota SIZE|none`; web Settings, Devices part.
  Refused on a device (`409 wrong_role`, §24.2.3).
- **At add** (`POST /v1/devices`): `DeviceAddRequest.quota_bytes`
  (`*uint64`, optional). Absent: the box setting at that moment. The
  resolved value is stored in the pending enrolment
  (`pending_enrolments[].quota_bytes`) and written to the new device
  record at the confirm. A later change of the default changes no
  existing device. A **reattach** gets a limit the same way; the set's
  existing backups count against it at once (the add page and `bwf
  device add --set` print the set's size). The web add form has
  "Storage limit" pre-filled with the default (empty = none); `bwf
  device add --quota SIZE|none`. A size the web UI puts into a form
  field (this one, the device page's limit, and Settings' cap and
  default) is printed by `localapi.QuotaField`, exact text that
  `ParseQuota` reads back to the same byte count ("1 GiB", "1.25 TB",
  else bytes), because the form posts it back: `FormatQuota` rounds down
  ("1 GB" for 1 GiB) and a form saved unchanged would lower the limit
  (review of §25). Text that is only shown keeps `FormatQuota`.
- **Enforcement** is §24.7.5's (`507`). **Clear errors to the device:**
  `control.DeviceStatus` gains `quota_bytes` (the device's limit, 0 =
  none), `used_bytes` (what its backups take on the box) and `store_full`
  (`"quota"` or `"cap"`: the box refused an upload of this device for its
  limit or for the box's cap within the last 24 h; omitted otherwise).
  The box clears it when a backup session of the device **opens** or
  ends successfully, when the device's limit changes, and (for every
  device) when the box's cap changes. restic retries a `507` with
  back-off for many minutes, so while a backup runs the device asks
  `GET /v1/device/status` every 10 s (`deviceFullPoll`); when
  `store_full` is set (which, after the clear at the open, is about this
  backup) it stops restic and the run fails at once. The device's run
  fails with "BOX has no
  more space for this laptop: its storage limit there is 50 GB and
  49.9 GB is used. Ask BOX's owner to raise it." (sizes as
  `localapi.FormatQuota`: "100 KB", "1.5 TB"; with the box cap instead:
  "BOX's space for laptops is full. Ask BOX's owner to make room or raise
  the limit."; when the box did not say why, as an older box: "BOX has no
  more space for this laptop. Ask BOX's owner to make room."), using the
  box's view (polled during the run, or fetched after a failure whose
  text names 507); after the poll's stop the sentence ends "(the backup
  was stopped when the box refused an upload: 507 Insufficient
  Storage)", otherwise restic's own text follows after "restic:". The device warning `box_full` (new, §24.15 table) shows the
  same sentence while the box's view says `store_full`; the device's
  `box_view` carries `quota_bytes`, `used_bytes` and `store_full`.
- The box's device page and `bwf device show` show "Storage limit: 50 GB
  (49.9 GB used)" or "no limit"; `bwf device list` has a `LIMIT` column
  ("none" or the size) and a pending enrolment's line "limit: SIZE".

### 25.3 Device sets' destinations

- **`POST /v1/devices` without `all_friends`, `destinations` and
  `home_only` makes a home-only set** (no destinations, `all_friends`
  false). Replaces §24.3.5 step 4's default `true`. The three fields keep
  their meaning; `all_friends: true` is still possible when asked for.
- **Web** `/devices/new`: a checkbox per friend, **none ticked**, and
  "Every friend, present and future" unticked; with nothing ticked the
  page says: "Nothing ticked: this laptop's backups stay on this box only
  until you choose friends (they are lost with the box). You can add
  friends later on the set's page." `POST /devices/new` sends
  `destinations` with the ticked friends, `all_friends` when that box is
  ticked (and no friend), else `home_only`. Both ticked: `400` with the
  form again, "Tick either "Every friend" or some friends, not both."
  (nothing is created).
- **CLI** `bwf device add NAME`: with none of `--to`, `--all-friends`,
  `--home-only` and `--set`, when stdin is a terminal and the box has
  friends, it lists them and asks "Copy this laptop's backups to which
  friends? Names separated by commas, \"all\" for every friend, or Enter
  for this box only: " (an unknown name repeats the question). Otherwise
  the set is home only. The command prints "Copies: home only." (or
  "every friend", or the names) and, when home only, "Its backups stay on
  this box only. To copy them to friends: bwf set edit "NAME" --to
  FRIEND". The box's confirm event of a home-only device adds " To copy
  them to friends: bwf set edit LABEL --to FRIEND." when the box has
  friends.
- **Listing:** `localapi.Device` gains `destinations` (friend names,
  never null), `all_friends` and `home_only` (no destination and not
  `all_friends`). `bwf device list` gains the column `COPIES` ("home
  only", "every friend", or the names); `bwf device show` and the web
  Devices list and device page show the same ("Home only" in the list).
  The pending enrolment's choice shows as well.
- Existing device sets and persisted pending enrolments keep their
  destinations (no migration: un-assigning a friend would propagate
  deletes, §21.8).

### 25.4 No device cap; the technical ceiling

- `state.MaxDevices` (32) is removed, and with it "enrolled plus pending
  at most 32". **`state.MaxDeviceSets = 1024`**: the device sets of a
  box (with or without a device) are at most 1024, which bounds enrolled
  devices too (one set each). `POST /v1/devices` for a new set needs
  device sets plus pending enrolments for new sets below 1024 (`409`
  "This box already keeps 1024 laptops' backup sets, the most it
  handles. Delete the set of a laptop you removed first."). Adopting a
  device set in recovery counts the same way. `MaxPendingEnrolments`
  (4) stays.
- **`state.MaxSets` (64) counts box sets only** (`source: box`). Device
  sets still count towards each friend's set limit (§23.5) when they go
  to that friend.
- Bounds derived from `MaxSets` (§23.5.5), as built: a pairing has up to
  `1 + MaxSetsPerFriendCeiling` repositories of the friend here and
  `1 + MaxSets + MaxDeviceSets` of this box there (an `all_friends` set
  is not capped on the owner's side), so `MaxInitializedSeen = (1 +
  1024) + (1 + 64 + 1024) = 2114` and `MaxActiveAlerts = 4 × 1025 + 5 ×
  1089 + 32 = 9577`; a replace's dropped sets at most `MaxSets +
  MaxDeviceSets`. The daemon keys health only by repositories it knows,
  so these bounds are never reached in normal operation.
- **Pacing the rendezvous** (§24.4): §24.4's budget assumed 32 devices.
  The box's device links now share **one token bucket** for their
  rendezvous requests (publishing slot a, fetching slot b): **2 requests
  per second, burst 20** (`deviceRVRate`, `deviceRVBurst` in
  `internal/daemon`). A request waits for a token (bounded by its
  context); partners' requests are not counted. At the ceiling with every
  device away, each device's slot is fetched about every 8.5 minutes in
  the worst case, so a reconnect from away with both sides behind NAT
  can take that long (§24.22 item 5; with a port forward on the home
  router the device reaches the box directly, unchanged). Below about 60
  away devices nothing changes.
- Other per-device costs: one WireGuard peer, one link manager (two
  goroutines), at most about 25 KB of `state.json` (10 runs with their
  texts), one endpoint entry pair at the rendezvous.
- **Local API answers** (integration fix): `GET /v1/status`, `/v1/sets`
  and `/v1/devices` grow with the device sets; near the ceiling, with
  each set's warnings, they pass 1 MiB (about 1.3 MB measured with 1088
  sets each warning `restic_unavailable`). `localapi.Client` read at most
  1 MiB and reported the cut answer as "malformed JSON", so `bwf` and the
  web UI failed on such a box. It now reads up to **64 MiB**
  (`maxResponse`) and names a larger answer as too large. The daemon is
  the owner's own on an owner-only socket; the bound only guards memory.

### 25.5 The device's backup window

- The device's `schedule` keeps the §19.3.2 shape: `at` is the start of
  the **window** and `jitter_s` its length. Each slot's run starts at a
  time in `[slot, slot + jitter)` derived from SHA-256 of the device's
  key and the slot (§24.9.4, unchanged).
- On a device, `jitter_s` may be up to **12 hours**
  (`state.MaxDeviceWindow`), and less than the interval; box sets keep
  the 1-hour maximum (§19.3.2).
- **The default is unchanged** (the owner confirmed it): daily, `at` a
  random minute from 10:00 to 15:59 chosen when the device's settings
  are made, window 1 hour.
- **Device** local API: `PUT /v1/device` `schedule.jitter_s` up to
  43200 (`400` beyond, with the message). **CLI:** `bwf backup edit
  --window HH:MM-HH:MM` sets `at` and the length (the end may be past
  midnight; length 0 to 12 hours, less than the interval); `--at` and
  `--jitter` stay. `bwf backup show` prints "every day, starting between
  10:23 and 11:23" (or "at 10:23" with no window). **Web** `/backup` and
  `/welcome/folders`: "Start between [HH:MM] and [HH:MM] (this
  computer's time)" replaces "Random delay, in minutes".
- Catch-up runs (at start, at a wake, when the link becomes active) and
  "Back up now" are not bound to the window (unchanged): a laptop that is
  only on in the evening still backs up once a day.
- **No box-side schedule** (decision): the device's settings stay local
  (§24.9.3: the box cannot see or change them). A per-device window from
  the box would need a new control route and a rule for a local edit
  that conflicts; the owner asked for it only "if that fits the design".
  For the owner (§25.12 item 3).

### 25.6 Hold changes at once until the first data

#### 25.6.1 First data

The **first data** of a pairing on a **storing box S** is the first
moment S's area for the partner (§19.1: `repos/<pairing_id>/`, the
`default` repository and every set, served or held) holds a regular file
of **non-zero size** under `data/`, `index/` or `snapshots/`. The
config, key files and lock files do not count: `restic init` writes a
config and a key, and every command writes a lock, but none of them is
backup data.

S records it in `pairings[].hold.first_data_at` (S's clock). It is set
once and **never cleared**: not by deletes, the hold, purges, approvals,
put back, a set's slot release, a storer removal of held files, unpair
and its undo, block, resume, a replace (`swapPairing` keeps `hold`
whole, §22.5.5) or a migration. A new pairing starts without it.
Deleting data, or emptying the area, therefore never reopens the window
of §25.6.2. On the replacement box of §22.5.6 the new pairing record is
about the friend's data on the new box, which starts empty, so that
record starts without it.

**When it is set:**

1. **At the upload:** storage reports the first committed upload of such
   a file in an area (rest-server's blob metric, object type `data`,
   `index` or `snapshots`, size > 0) through `Hooks.OnFirstData`, once
   per area, synchronously, before the upload is answered. The daemon
   writes `first_data_at` in one `store.Update` (no-op when set) and
   records an event. So the partner's restic never sees its first data
   accepted before the flag is on disk.
2. **At start:** the area's scan (`storage.Add`) also reports whether
   such a file exists, served or held (`Repo.HasData`); the daemon sets
   a missing `first_data_at` (this covers the migration and a crash).
3. **At a hold change on S:** the handler reads `Repo.HasData` too,
   **inside** its `store.Update` (under the store lock), and sets a
   missing `first_data_at` in the same write before applying the rule.
   Storage sets `HasData` (a compare-and-swap) when rest-server reports
   the stored object, before `OnFirstData` persists the flag (which waits
   for the store lock) and before the upload is answered. So a hold
   change either sees the data, or is decided before an upload that has
   not been answered yet: an upload counts from the moment its object is
   reported stored, not earlier (an upload whose file is renamed into
   place but not yet reported counts as not stored). Both handlers
   (`PUT /v1/partners/{ref}/hold` and the control `POST /v1/hold`) read
   it this way (review of §25: they read it before the write, so a
   change that took the lock after the upload's flag was set but before
   it was persisted applied at once).

**Fail closed.** "S holds none of the partner's data" means
`first_data_at` is not set **and** S's area for the partner is
registered with storage and has no data (`Repo.HasData` false). When
S's storage cannot tell (the area is not registered: storage not
started, the pairing's repositories not served), the change follows
C1..C3. Go: `Hold.Apply(rec, v, t, day, areaEmpty)` and
`Hold.ChangesAtOnce(areaEmpty)`; the report's `changes_at_once` uses
the same test.

#### 25.6.2 The rule

On S, for **both** records of the pairing (§21.2): `mine` (S's own
setting, which S applies as the floor to the partner's data here; changed
by S's user with `PUT /v1/partners/{ref}/hold`) and `theirs` (the
partner's setting, learned by `POST /v1/hold`):

```
apply(rec, v, t):                         # replaces change(...) and learn(...) on S
  if first_data_at is not set (and storage has no data here):
      set_at_once(rec, v, t)
  else:
      change(rec, v, t)                   # C1..C3 of §21.2

set_at_once(rec, v, t):
  promote(rec, t)
  if v == rec.value and rec.pending == null:  return      # a re-send changes nothing
  rec.value, rec.since, rec.pending = v, t, null           # shorter, longer, to or from
                                                          # until_approved: all at once
```

- `theirs.known` becomes true at the first push, as before.
- **This replaces §23.4's first-value rule** (`Learn`). Before the first
  data every value applies at once anyway; after it, the first value
  learned from a partner that never pushed (an older partner updated
  later, a pairing migrated with `known: false`) follows C1..C3 like any
  other value, as "after that, the shortening delay applies" says. A
  pending change recorded before this version keeps its date.
- **Each box applies the rule to its own area for the partner.** A box's
  `mine` is also pushed to the partner (target only, §21.3.4), where the
  partner's own area decides. Example: boxes A and B, freshly paired, no
  set yet. A's user picks 7 days: on A, `mine` is 7 at once (A stores
  nothing of B); pushed to B, B's `theirs` is 7 at once (B stores
  nothing of A). B's user picks 7: the same the other way. The effective
  hold is 7 on both boxes at once. After A's first backup reaches B,
  B's `first_data_at` is set and a shortening of either side for A's data
  on B waits for the old period there; A's area for B is still empty, so
  changes for B's data on A still apply at once until B's first data
  reaches A.
- **The window closes quickly once a set goes to the friend:** a set
  that already lists the friend is mirrored within seconds of the first
  connection (§19.10). To choose the holds first, choose them before
  adding the friend to a set (the docs say so).
- **Events:** at the first data: "NAME's first data arrived on this box.
  From now on a shorter delete hold for NAME's data takes effect only
  after the old period." (kind `hold`). An at-once change of `mine`:
  "Your delete hold for NAME is 7 days now (NAME has stored nothing here
  yet, so it applies at once)."; of `theirs`: "NAME's box asks to hold
  deletes for 7 days; this applies here now (NAME has stored nothing
  here yet)." No `hold_shortening` alert for an at-once change (nothing
  is pending).
- `daemon.Config.M7Wire` keeps M7's rule (every change through C1..C3).

#### 25.6.3 Reporting

- The storer's `hold` object (§21.3.1) gains, about the caller's area on
  the answering box: `"first_data_at"` (time or `null`) and
  `"changes_at_once"` (bool: `first_data_at` is not set). An older
  storer has neither (the owner then reads "the delay applies there").
- The owner **never uses** these values in a rule: they are shown only.
- Local API: `HoldArea` (§21.10.1) gains `first_data_at` (omitted while
  zero) and `changes_at_once` for `here` (this box's own record) and
  `there` (the report). `bwf hold FRIEND` prints, under "their data
  here" and "your data there", a line "first data: none yet: a change of
  either setting applies at once" or "first data: TIME; a shorter
  setting waits for the old period". The web hold part of the friend
  page says "NAME has stored nothing here yet: a change of either
  setting applies here at once." / "NAME's first data arrived TIME: a
  shorter setting now waits for the old period." and, for the other
  side, "You have stored nothing there yet: ..." / "Your first data
  arrived there TIME: ...".

#### 25.6.4 Guarantees and threats

- **G2 (§21.2) is amended:** "... no single compromised box can shorten
  what the other box applies faster than that, **except while the
  applying box holds none of the partner's data** (§25.6): then a value
  applies there at once. The applying box's own setting bounds the
  effective hold from below." The §23.4 exception is replaced by this one.
- A compromised **source** box that deletes all its data cannot reopen
  the window (`first_data_at` never resets). Before its first upload it
  can set 7 days at once, so its later data is held for the longer of 7
  days and the storer's own setting: what its user could have chosen at
  pairing. G1 (at least 7 days) holds.
- A compromised **storing** box could always delete anyway (§23.2).
- **Migration:** v8→v9 cannot see the disk and sets nothing; the first
  start's scan sets `first_data_at` for every area holding such a file,
  served or held. **Residual:** an area whose every data file was deleted
  *and purged* (after its hold ran out) before the update counts as never
  having held data, until its next upload.

### 25.7 Wire changes (all additive; control API version 1)

- Control `GET /v1/status` `hold` (storer → owner): `first_data_at`,
  `changes_at_once` (§25.6.3). Older readers ignore them.
- Control `GET /v1/device/status` (box → device, §24.6): `quota_bytes`,
  `store_full` (§25.2). An older box has neither: the device words the
  error from restic's text as slice 1 did.
- Local API: `HoldArea.first_data_at`, `changes_at_once`;
  `Device.destinations`, `all_friends`, `home_only`;
  `Enrolment.destinations`, `all_friends`, `home_only`, `quota_bytes`;
  `DeviceAddRequest.quota_bytes`; `Settings.device_default_quota_bytes`;
  `WebStatus.scheme`, `allow_remote`; device warning code `box_full`.
- Pairing messages, endpoint blobs, enrolment messages and the
  rendezvous API: unchanged.

### 25.8 State schema v9

**Decision: this work takes v9**, because §25.6 must persist a flag.
v9 grows additively only within this work and its review, then is frozen.

```jsonc
"settings": { "...": "as v8",
  "device_default_quota_bytes": 0                // box: 0 = none (§25.2)
},
"pairings": [{ "...": "as v8",
  "hold": { "...": "as v8",
    "first_data_at": "..."                       // omitted while not set (§25.6.1)
  }
}],
"pending_enrolments": [{ "...": "as v8",
  "quota_bytes": 0                               // the new device's limit, resolved at add (§25.2)
}]
```

Go: `Hold.FirstDataAt time.Time`, `Settings.DeviceDefaultQuotaBytes
uint64`, `PendingEnrolment.QuotaBytes uint64`; `HoldRecord.SetAtOnce(v,
t, approvedAt) bool`, `Hold.Apply(rec, v, t, day, areaEmpty) bool`,
`Hold.HoldsData()`, `Hold.ChangesAtOnce(areaEmpty)`; `HoldRecord.Learn`
is removed (§25.6.2). Constants: `MaxDeviceSets = 1024`,
`MaxDeviceWindow = 12 * time.Hour`, `MaxQuotaBytes = 1<<53 − 1`;
`MaxDevices` removed; `SchemaVersion = 9`.

**`Validate` adds or changes:** device sets at most `MaxDeviceSets`,
box sets at most `MaxSets`; no "devices plus pending at most 32";
`device_default_quota_bytes` and `pending_enrolments[].quota_bytes` at
most the largest quota (`1<<53 − 1`); in device role, `web.listen` is
`""`, `off` or a loopback IP literal with a port (§25.1.1); a device's
schedule may have `jitter` up to `MaxDeviceWindow` (less than the
interval); `first_data_at`, when set, is a valid time.

**Migration v8→v9** (`migrations[7] = migrateV8toV9`): settings get
`device_default_quota_bytes: 0`; every pending enrolment gets
`quota_bytes: 0`; in device role a stored `web.listen` that is not
`""`, `off` or a loopback literal becomes `127.0.0.1:8420` (a v8 device
could store `:8420`; it would be refused now). Holds are not touched
(§25.6.4). The store keeps `state.json.v8.bak` (atomic, never
replaced). **Rollback to slice 1's bwfd (v8):** put `state.json.v8.bak`
back; lost: `first_data_at` (v8 applies its §23.4 rule), the default
device limit and a pending enrolment's limit; devices enrolled since
keep working, with a v8 limit of whatever the device record holds.

**Fixtures** from a real `bwfd` built from **2a0ac02** in a temporary
worktree outside the repository, as §24.14.3 (fixed UDP ports, manual
endpoints cleared before the copy, `USER=bwf`, a temporary `HOME`,
display names "Box A", "Box B", device name "Laptop A", `restic --host`
never used with the machine's name). As built, the three daemons, the
rendezvous (`bwf-rendezvous --http 127.0.0.1:47080`) and restic ran in
an unprivileged network and UTS namespace (`unshare -rnu`) with only
loopback and a dummy interface at `10.10.0.2/24` and the host name
`fixture`, so no address or name of the development machine can reach
the files (the device's default display name is "bwf on fixture"). The
content: box A paired with box B, a box set
to B backed up once with restic 0.18.0 (so A's area on B holds data),
a device D enrolled on A with the v8 default (its set goes to every
friend), one backup of D, a pending enrolment "Laptop B" left waiting;
D's `bwf settings --web-listen :8420`. Copied: A's
`state.json` to `internal/state/testdata/state-v8-laptop.json`, B's to
`state-v8-laptop-friend.json`, D's to `state-v8-device.json`. Grep all
three for the development machine's host name, user name and home path.
`TestV8StateFileMigrates`: each loads as v9 with the stated defaults,
keeps `.v8.bak` byte for byte (0600), keeps every v8 field (the device
set's `all_friends: true` included), D's `web.listen` becomes
`127.0.0.1:8420`, B's `hold.first_data_at` is not set by the migration
and is set by a daemon started on the migrated copy (its area for A
holds data). The §9.4 framework test pretends schema 10.

### 25.9 Tests (definition of done)

Each unit test fails when the rule it names is broken (mutation check, as
in earlier reviews).

- **`internal/state`:** v9 validation (device sets 1024 and 1025, box
  sets 64 and 65 next to many device sets, device listen loopback and
  not, device window 12 h and 12 h 1 s, a box set's jitter still 1 h,
  `first_data_at`); `SetAtOnce` (shorter, longer, from and to
  `until_approved`, a re-send, cancels a pending change); migration from
  the three fixtures; `Clone` copies `FirstDataAt`.
- **`internal/storage`:** `HasData` false for an area with only config,
  keys and locks (and a zero-size data file); true after a data, index
  or snapshots upload, also into a set; `OnFirstData` once per area,
  before the upload's answer; true at `Add` for a held-only file; stays
  true after every file is deleted into the hold and purged.
- **`internal/control`:** the new report fields round-trip; absent from
  an older storer.
- **`internal/daemon`** (real daemons over loopback): both boxes choose 7
  days before any data and both effective holds are 7 at once (and
  `changes_at_once` in both views); after the first upload a shortening
  waits on the storer, for `theirs` and for `mine`; deleting everything
  and purging does not reopen it; a replace keeps it; a restart over an
  area with held-only data sets it; `M7Wire` keeps C1..C3. Device add
  without destinations is home only; the default quota is copied at add
  and the confirm, and a change of the default does not touch an
  existing device; device sets beyond 64 (with `MaxSets` box sets) are
  allowed; the 1025th device set is refused; the rendezvous bucket paces
  (unit test of the bucket).
- **`internal/web`:** plain mode: no certificate files, the
  `bwf_session` cookie without `Secure`, the Host list (loopback
  accepted; the host name, `allowed_hosts`, a LAN address and a rebinding
  name refused), Origin `http://` accepted and `https://` refused for a
  POST; the box (TLS) unchanged; the device add form with no friend
  ticked; the device backup form's window.
- **`cmd/bwf`, `cmd/bwfd`:** `--window`, `--device-default-quota`,
  `device add --quota`, `COPIES`; `bwfd --mode device --web :8420`
  exits 1, with `--web-allow-remote` it starts (HTTPS); the flag on a
  box exits 1.
- **E2E** (`test/e2e/appfollowups_*_test.go`, real daemons and restic):
  (1) two fresh boxes both choose 7 days before any upload and get 7 at
  once on both sides; after the first upload to the friend (as built:
  bring-your-own restic through the forwarder, which reaches the same
  storage path as a set's mirror), a shortening waits; (2) a device's web UI over plain HTTP through the
  `webtest` browser: setup, sign-in, the cookie, the Host refusal, the
  window; (3) "add a device" on the box's web pages with no friend
  ticked gives a home-only set, shown as such; the default quota
  applies, an upload over it fails on the device with the clear text;
  (4) `bwf device add` without flags is home only.
- Gates as §24.19.3 (builds for every platform, vet, gofmt, `go mod
  tidy -diff` empty, `go test -race -count=2 ./...`, netsim).

### 25.10 Superseded text

This section wins over earlier text; the in-place notes point here.

- **§20.2, §20.6, §24.13.1:** HTTPS and `__Host-` on a device bound to
  loopback: plain HTTP and `bwf_session` (§25.1). §24.22 item 6:
  decided.
- **§21.2 G2, §23.4:** the first-value exception is replaced by §25.6.
- **§24.2.4, §24.14.1/§24.14.2:** `MaxDevices` 32 and "enrolled plus
  pending at most 32": `MaxDeviceSets` 1024; `MaxSets` counts box sets
  (§25.4). §24.4's "32 devices" budget: paced (§25.4).
- **§24.3.5 step 4, §24.11.2 (`DeviceAddRequest.AllFriends` "default
  true"), §24.13.3 (`/devices/new` "checked by default"), §24.22 item
  8:** home only until destinations are picked (§25.3).
- **§24.7.5, §24.22 item 3:** the default limit for new devices (§25.2).
- **§24.9.3:** the window may be up to 12 hours (§25.5).
- **§24.22 item 12:** answered (§25 introduction).
- **§23.17 item 2 and item 7:** answered (§25 introduction, §25.6).

### 25.11 Documentation (part of the work)

- `docs/laptops.md`: the device's web address (`http://127.0.0.1:8420/`,
  no certificate warning), `--web-allow-remote`; the backup window;
  "add a device" asks for destinations (home only otherwise); the
  storage limit and what the laptop shows when it is full.
- `docs/protocol.md`: the hold section gains the first-data window;
  section 12 the cookie residual.
- `docs/design/product-model.md` §11.2 and §11.3 "as built" notes.
- `DECISIONS.md`: a milestone record "Owner follow-ups after laptop app
  slice 1", written by the builder.

### 25.12 For the owner, known gaps

**For the owner** (decisions taken here; each is a contract edit, none
goes beyond the 2026-12-07 decisions):

1. **The plain-HTTP cookie reaches other local servers** (§25.1.3). The
   alternative is HTTPS on loopback (one browser warning), as before.
2. **A forced non-loopback device UI uses HTTPS**, not plain HTTP
   (§25.1.1), so the password never crosses a network in clear.
3. **No box-side backup window** for devices (§25.5).
4. **§23.4's first-value rule is replaced** by the first-data window
   (§25.6.2): after the first data, even the first value a never-pushing
   partner sends waits. Before, it applied at once.
5. **"First data" counts `data/`, `index/` and `snapshots/` files only**,
   in any repository of the area, served or held (§25.6.1); and the
   migration relies on the first start's scan (residual in §25.6.4).
6. **The default storage limit is copied at add**: changing it later
   changes no existing laptop (§25.2).
7. **The ceiling is 1024 device sets**, and the box's device rendezvous
   requests are paced at 2 per second (§25.4).
8. **The device listens on 127.0.0.1 only**, not also on ::1 (§25.1.1).
9. **`store_full` clears when a backup session opens** or ends
   successfully, and when a limit changes (§25.2): the "box full"
   warning goes away when the next backup starts, and comes back at once
   if that backup is refused too.
10. **Box sets still start with "Every friend" ticked** on the web (the
    new-set form and the wizard's folders step). The decision of
    2026-12-07 is applied to device sets (§25.3); whether a box set
    should also start with no destination is the owner's call.

**Known gaps:**

- The WireGuard netstack shutdown race stays (owner: not patched).
- The CLI's destination question needs a terminal; scripts get home only
  unless they pass `--to`, `--all-friends` or `--home-only`.
- A reconnect from away can take up to about 8.5 minutes at the device
  ceiling (§25.4).
- The local API hold handler's read of the area (§25.6.1 rule 3) has no
  test that fails with the old order: its first `Store.Get` already
  waits for the store lock, so a test holding the lock cannot place the
  upload between the read and the write. The control handler's order is
  tested (`TestHoldChangeRacesFirstUpload`).
