# Running your own meeting point

The meeting point helps servers find each other; the public one is
`rv.backupwithfriends.com`. You can run your own: it is one small binary,
`bwf-rendezvous`, that keeps everything in memory.

## What it does and what it sees

- **UDP address echo** on two ports (default 41821 and 41822). A server sends a
  small probe and learns the public address and port it appears as. Two
  ports let it detect NATs that hole punching cannot get through. A reply
  is never larger than the probe, so it cannot be used to amplify attacks.
- **HTTP API**: write-once pairing mailboxes (4 KB, 24 hours) and encrypted
  endpoint blobs (1 KB, 30 days). Every body is encrypted by the servers; the
  meeting point cannot read it. See `docs/protocol.md` for what the meeting
  point can and cannot learn.
- **Nothing is persisted.** A restart forgets everything. Servers publish
  their endpoints again within minutes; a pairing that was in progress
  needs a new invite.
- **Logs** contain startup settings, shutdown, and one line per hour of
  aggregate counts. They never contain request paths (which contain the
  IDs that act as passwords), client IP addresses, or bodies. There is no
  option to turn path logging on.

## Firewall

Open the two UDP echo ports, and TCP 443 (or whatever your HTTPS port is).

## Option A: behind a reverse proxy (recommended)

Let your existing web server terminate TLS and forward to plain HTTP:

```sh
bwf-rendezvous --http 127.0.0.1:8080 --trusted-proxies 127.0.0.1/32
```

`--trusted-proxies` lists the addresses of your proxy. Only requests coming
from those addresses have their `X-Forwarded-For` header used, and only to
tell clients apart for rate limiting. Without it, every request seems to
come from the proxy and all clients share one rate-limit bucket.

Caddy example:

```
rv.example.org {
    reverse_proxy 127.0.0.1:8080
}
```

nginx: `proxy_pass http://127.0.0.1:8080;` with
`proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;` and
`proxy_read_timeout 75s;` (long polls last up to 60 seconds). Make sure the
proxy does not log request paths either: in nginx use a `log_format` without
`$request`, or `access_log off;` for this site.

**Connection limits behind a proxy.** `bwf-rendezvous` limits open
connections per client address, but behind a proxy every connection comes
from the proxy, so it can only apply its total limit (below). Slow or idle
clients are then the proxy's job. Give the proxy a per-client connection
limit (nginx: `limit_conn_zone $binary_remote_addr zone=bwf:10m;` and
`limit_conn bwf 64;`), short header and idle timeouts
(`client_header_timeout 10s; keepalive_timeout 30s;`), and keep its total
connection count within what the machine can hold (each open connection
costs tens of kilobytes in the proxy and in `bwf-rendezvous`).

## Option B: built-in automatic certificates

```sh
bwf-rendezvous --acme-domain rv.example.org --acme-email you@example.org \
    --acme-cache /var/lib/bwf-rendezvous/acme
```

It listens on `:443` (`--https` to change) and obtains a certificate from
Let's Encrypt with the TLS-ALPN-01 challenge, so port 80 is not needed but
port 443 must be reachable from the internet. Keep the cache directory: it
holds the account key and certificates (created with mode 0700).

Automatic certificates are built into every binary. They have not yet been
tested against a real certificate authority; until they are, running behind
a TLS-terminating reverse proxy is the safer choice.

## Option C: the Docker image

The release also builds an image, `bwf-rendezvous`, for amd64 and arm64
(see `docs/building.md`; no image is published yet). Load the file for
your machine (`VERSION` and `ARCH` as in the file name); `docker load`
prints the image name, which is `IMAGE` below. `podman` works in place of
`docker`.

```sh
docker load -i bwf-rendezvous-VERSION-linux-ARCH.docker.tar
```

The image runs as a non-root user (65532), contains only the binary, and
starts `bwf-rendezvous --http :8080`: plain HTTP on port 8080, for use
behind a TLS-terminating reverse proxy (Option A). Its volume `/data` is
used only by the certificate cache of Option B. It exposes TCP 8080 and
UDP 41821 and 41822.

**Use host networking** on Linux. The UDP echo must see each server's real
source address and port; with a published port, Docker's userland proxy
rewrites them, and servers would learn wrong addresses. Behind a proxy on the
same machine, listen on loopback only:

```sh
docker run -d --name bwf-rendezvous --network host --restart unless-stopped IMAGE --http 127.0.0.1:8080 --trusted-proxies 127.0.0.1/32
```

With a bridge network the echo ports can be published, but the addresses
the echo reports are then those of the port proxy, not of the servers. If
you do this anyway (for a test or a trusted LAN), name the published
ports with `--advertise-echo-ports` if they differ from the container's,
and read `--trusted-proxies` as the proxy's address as the container sees
it:

```sh
docker run -d --name bwf-rendezvous -p 8080:8080 -p 41821:41821/udp -p 41822:41822/udp --restart unless-stopped IMAGE
```

For built-in certificates (Option B) replace the command's arguments and
keep the cache in the volume. The container listens on 8443; publish public
443 to it (port 443 must reach the container from the internet):

```sh
docker run -d --name bwf-rendezvous --network host -v bwf-rendezvous-data:/data --restart unless-stopped IMAGE --acme-domain rv.example.org --acme-email you@example.org --https :8443
```

(With host networking the container uses the host's port 8443 directly;
forward public 443 to it on your router or with a firewall rule.) The
flags and variables of the table below apply unchanged; pass variables
with `-e`. Logs: `docker logs bwf-rendezvous` (the same hourly counts,
never paths or addresses).

## Release archives

`scripts/release.sh` also makes `bwf-rendezvous-VERSION-linux-ARCH.tar.gz`
(amd64 and arm64): the static binary, `LICENSE`, a short `README.md` and
`THIRD_PARTY_LICENSES.txt`, with the checksums in `SHA256SUMS`. Unpack it
where you want the binary (for example `/usr/local/bin`) and run it as in
Options A and B. The `Building` section below still works for building by
hand.

## Flags

Every flag has an environment variable; a flag wins over its variable.

| Flag | Variable | Default | Meaning |
|---|---|---|---|
| `--http` | `BWF_RV_HTTP` | | plain-HTTP listen address |
| `--acme-domain` | `BWF_RV_ACME_DOMAIN` | | domain for built-in HTTPS |
| `--https` | `BWF_RV_HTTPS` | `:443` | HTTPS listen address |
| `--acme-cache` | `BWF_RV_ACME_CACHE` | `./acme-cache` | certificate cache directory |
| `--acme-email` | `BWF_RV_ACME_EMAIL` | | contact address for the CA |
| `--echo-ports` | `BWF_RV_ECHO_PORTS` | `41821,41822` | the two UDP echo ports |
| `--advertise-echo-ports` | `BWF_RV_ADVERTISE_ECHO_PORTS` | | ports to announce, if mapped (Docker) |
| `--trusted-proxies` | `BWF_RV_TRUSTED_PROXIES` | | comma-separated CIDRs |
| `--max-memory` | `BWF_RV_MAX_MEMORY` | `256MiB` | memory cap (`G` = 10^9, `GiB` = 2^30) |
| `--rate` / `--burst` | `BWF_RV_RATE` / `BWF_RV_BURST` | 5 / 60 | HTTP requests per second and burst, per IPv4 address or IPv6 /64 |

At least one of `--http` and `--acme-domain` is required. When the memory
cap is reached, new writes get "try again later" (503) while reads keep
working; stored data expires on its own.

Built-in limits, not configurable by flag (the defaults suit a small VPS
with the default 256 MiB cap):

- **Connections:** at most 64 open per client (IPv4 address or IPv6 /64)
  and 20000 in total; a connection over the limit is closed at once. Idle
  connections close after 30 seconds, and a client has 10 seconds to send
  its request headers. Requests from `--trusted-proxies` count towards the
  total only. Make sure the process may open enough files (`ulimit -n`,
  or `LimitNOFILE=` in a systemd unit) for 20000 connections plus a few
  hundred; otherwise accepting fails before the limit is reached.
- **Storage per client:** 4 MiB of stored mailboxes and endpoint entries
  per IPv4 address or IPv6 /48 (thousands of pairings' worth). Endpoint
  entries, which last 30 days, may fill at most three quarters of the
  memory cap, so pairing keeps working even if someone fills the rest.
- **Long polls:** 16 at once per IPv4 address or IPv6 /64, 64 per IPv6
  /48, 10000 in total, and only on mailboxes that exist.
- **Rate-limit tables** hold up to 100000 clients each (HTTP and echo,
  about 8 MiB each). When a table is full, new clients share one large
  bucket until old entries can be dropped, so a flood of addresses slows
  new clients down instead of locking them out.

The memory cap covers stored data and parked long polls. Open connections
and the rate-limit tables come on top: plan on roughly the cap plus 16 MiB
plus about 20 KB per open connection.

## Pointing servers at it

On each server, set the meeting point to your host (`bwfd --rendezvous
rv.example.org`, or `bwf settings --rendezvous rv.example.org`). Invites
made by that server carry the host, so a friend who uses another meeting
point still meets you at yours. A plain `http://host:port` meeting point is
only for tests and trusted LANs: a server uses plain HTTP only if it is
itself configured with exactly that `http://` URL.

## Building

```sh
CGO_ENABLED=0 go build -ldflags "-X github.com/backupwithfriends/bwf/internal/version.Version=1.2.3" ./cmd/bwf-rendezvous
```

Built-in automatic certificates need no extra build flags.
