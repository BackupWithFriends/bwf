# Deploying backupwithfriends.com

The public site has two parts on one host:

| Name | What | Served by |
|---|---|---|
| `backupwithfriends.com` | static website (`deploy/site`) | nginx |
| `www.backupwithfriends.com` | redirect to the apex | nginx |
| `rv.backupwithfriends.com` | rendezvous HTTPS API | nginx → `bwf-rendezvous` on `127.0.0.1:8421` |
| `rv.backupwithfriends.com` UDP 41821, 41822 | address echo | `bwf-rendezvous` directly |

The host today is `backupwithfriends.com` (Ubuntu 24.04, nginx 1.24 laid out by
nginxconfig.io, certbot with webroot `/var/www/_letsencrypt`). Other sites
on that host are not touched.

## Files

- `systemd/bwf-rendezvous.service`: runs as a throwaway user
  (`DynamicUser`) with a read-only system view, `--max-memory 64MiB` and
  `MemoryMax=192M` (the host has 1 GB of RAM).
- `nginx/backupwithfriends.com.conf`: the full TLS site. Access logs are
  off: rendezvous paths contain the IDs that act as passwords. The proxy
  overwrites `X-Forwarded-For` with the client address and limits each
  client to 64 connections.
- `nginx/backupwithfriends.com.bootstrap.conf`: port 80 only, used until
  the first certificate exists.
- `site/`: the website. No external resources, no tracking. The only
  script is the invite page's own, `site/i/invite.js` (contracts §34): the
  page `https://backupwithfriends.com/i#INVITE` reads the invite after the
  `#` in the browser and sends it nowhere. The nginx config gives `/i` and
  `/i/` their own headers (the site's CSP plus `script-src 'self'`,
  `Referrer-Policy: no-referrer`); `install.sh` installs that config with
  the site, so deploy both together.
- `../website/`: the docs pages, `https://backupwithfriends.com/docs/`.
  Hugo makes them from `docs/` (not `docs/dev` or `docs/design`, whose
  links go to the repository), with the site's own `style.css` and no
  other resources. `website/build.sh OUT` builds the whole site (this
  folder's `site/` plus the docs pages) and fails on a broken link;
  `website/build.sh --serve` previews it at `http://127.0.0.1:1313/docs/`.
- `install.sh`: builds and installs everything (below), the website from
  the same revision as the rendezvous. It needs Hugo of the version
  `website/build.sh` names.

## DNS (Porkbun)

All three names point at the host, IPv4 and IPv6. IPv6 is required:
boxes discover their IPv6 path through the AAAA record of
`rv.backupwithfriends.com`.

| Name | A | AAAA |
|---|---|---|
| `backupwithfriends.com` | 192.241.147.94 | 2604:a880:400:d0::c4a:1001 |
| `www` | 192.241.147.94 | 2604:a880:400:d0::c4a:1001 |
| `rv` | 192.241.147.94 | 2604:a880:400:d0::c4a:1001 |

Remove Porkbun's parking and URL-forwarding records for these names.

## Install or update

```sh
deploy/install.sh backupwithfriends.com [--rev <commit-or-tag>] [--cert-email you@example.org]
```

The SSH user needs passwordless sudo. The script builds `bwf-rendezvous`
from a committed revision (`--rev`, default `HEAD`; uncommitted changes are
never deployed), copies it and these files to the host and installs them.
Pin `--rev` to a tested commit or tag: `main` moves. The build is
reproducible, so the service is restarted only when the binary or the unit
changed; a restart drops the mailboxes and endpoint blobs held in memory
(boxes republish within minutes; a pairing in progress needs a new invite). On the first
run it installs the bootstrap site, checks that all three names have exactly the host's
A and AAAA addresses, and runs `certbot certonly --webroot` for one certificate
named `backupwithfriends.com`. If DNS is not ready it stops with exit code
3; run it again later. Renewal uses the host's existing certbot timer and
its nginx reload hook.

Every nginx change is checked with `nginx -t` first; if the check fails
the site is removed again so the host's other sites keep working.

## Check

```sh
curl -s https://rv.backupwithfriends.com/v1/info
curl -sI https://backupwithfriends.com/
ssh backupwithfriends.com 'systemctl status bwf-rendezvous; journalctl -u bwf-rendezvous -n 20'
```

The UDP echo can be checked from any box with `bwf diagnose`.

## Firewall

The host has no firewall of its own (iptables `INPUT` policy `ACCEPT`), and
no cloud firewall blocks UDP 41821/41822 (checked on 2026-12-04 over IPv4
and IPv6). If one is added later, it must allow TCP 80 and 443 and UDP
41821 and 41822.

## backupwithfriends.cloud (redirect only)

`backupwithfriends.cloud` and `www.backupwithfriends.cloud` 301-redirect to
the same path on `https://backupwithfriends.com`. There is no `rv` name on
.cloud.

DNS (Porkbun): A 192.241.147.94 and AAAA 2604:a880:400:d0::c4a:1001 for the
apex and `www`.

Files: `nginx/backupwithfriends.cloud.conf` (full config, installed as
`/etc/nginx/sites-available/backupwithfriends.cloud.conf` and symlinked into
`sites-enabled`) and `nginx/backupwithfriends.cloud.bootstrap.conf` (port 80
only, used until the certificate exists).

First certificate, with the bootstrap installed and nginx reloaded:

    sudo certbot certonly --webroot -w /var/www/_letsencrypt \
      --cert-name backupwithfriends.cloud --non-interactive --agree-tos \
      -d backupwithfriends.cloud -d www.backupwithfriends.cloud

Then replace the bootstrap with the full config, `nginx -t`, reload.
