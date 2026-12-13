#!/usr/bin/env bash
# Deploy the backupwithfriends.com website and the rv rendezvous to a host
# that already runs nginx (nginxconfig.io layout) and certbot.
#
# Usage: deploy/install.sh <ssh-host> [--rev <git-rev>] [--cert-email you@example.org]
#
# Run from the repository on a machine with Go and Hugo (website/build.sh
# names the version). It builds bwf-rendezvous and the website
# from a committed revision (--rev, default HEAD; never the working tree),
# copies it and the files
# in deploy/ to the host, and installs them with sudo:
#
#   /usr/local/bin/bwf-rendezvous
#   /etc/systemd/system/bwf-rendezvous.service
#   /var/www/backupwithfriends.com/public/        (deploy/site and the docs
#                                                  pages, website/build.sh)
#   /etc/nginx/sites-available/backupwithfriends.com.conf  (+ sites-enabled link)
#
# The first run installs an HTTP-only nginx site and asks certbot for one
# certificate (apex, www, rv) through the webroot, then switches to the
# full TLS site. That step needs public DNS for all three names to point
# at the host already; until then the script stops after the bootstrap
# and says so. Running it again is safe.
set -euo pipefail

HOST=${1:?usage: install.sh <ssh-host> [--rev REV] [--cert-email EMAIL]}
shift
CERT_EMAIL=""
GITREV=HEAD
while [ $# -gt 0 ]; do
  case $1 in
    --rev) GITREV=${2:?}; shift 2 ;;
    --cert-email) CERT_EMAIL=${2:?}; shift 2 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

DOMAIN=backupwithfriends.com
NAMES=("$DOMAIN" "www.$DOMAIN" "rv.$DOMAIN")
REPO=$(git -C "$(dirname "$0")" rev-parse --show-toplevel)
DEPLOY=$REPO/deploy
WORK=$(mktemp -d)
trap 'git -C "$REPO" worktree remove --force "$WORK/src" 2>/dev/null || true; rm -rf "$WORK"' EXIT

say() { printf '\033[1m[deploy]\033[0m %s\n' "$*"; }

# --- build from the chosen revision -----------------------------------------------------
REV=$(git -C "$REPO" rev-parse --short "$GITREV^{commit}")
ARCH=$(ssh "$HOST" uname -m)
case $ARCH in
  x86_64) GOARCH=amd64 ;;
  aarch64) GOARCH=arm64 ;;
  *) echo "unsupported architecture $ARCH" >&2; exit 1 ;;
esac
# The version as scripts/release.sh names it: the tag's version when the
# revision is a release tag, else BASE+dev.N.gCOMMIT12.
COMMIT=$(git -C "$REPO" rev-parse "$GITREV^{commit}")
if TAG=$(git -C "$REPO" describe --tags --exact-match --match 'v[0-9]*.[0-9]*.[0-9]*' "$COMMIT" 2>/dev/null); then
  VERSION=${TAG#v}
else
  BASE_TAG=$(git -C "$REPO" describe --tags --abbrev=0 --match 'v[0-9]*.[0-9]*.[0-9]*' "$COMMIT" 2>/dev/null || true)
  if [ -n "$BASE_TAG" ]; then
    VERSION="${BASE_TAG#v}+dev.$(git -C "$REPO" rev-list --count "$BASE_TAG..$COMMIT").g${COMMIT:0:12}"
  else
    VERSION="0.0.0+dev.$(git -C "$REPO" rev-list --count "$COMMIT").g${COMMIT:0:12}"
  fi
fi
say "building bwf-rendezvous $VERSION for linux/$GOARCH"
git -C "$REPO" worktree add --detach -q "$WORK/src" "$REV"
(cd "$WORK/src" && CGO_ENABLED=0 GOOS=linux GOARCH=$GOARCH go build -trimpath \
  -ldflags "-s -w -X github.com/backupwithfriends/bwf/internal/version.Version=$VERSION -X github.com/backupwithfriends/bwf/internal/version.Commit=$COMMIT" \
  -o "$WORK/bwf-rendezvous" ./cmd/bwf-rendezvous)
say "building the website at $REV (deploy/site and the docs pages)"
"$WORK/src/website/build.sh" "$WORK/site"

# --- copy ----------------------------------------------------------------
STAGE=bwf-deploy-staging
say "copying to $HOST:~/$STAGE"
ssh "$HOST" "rm -rf ~/$STAGE && mkdir -p ~/$STAGE"
scp -q "$WORK/bwf-rendezvous" "$DEPLOY/systemd/bwf-rendezvous.service" \
  "$DEPLOY/nginx/$DOMAIN.conf" "$DEPLOY/nginx/$DOMAIN.bootstrap.conf" "$HOST:$STAGE/"
scp -q -r "$WORK/site" "$HOST:$STAGE/site"

# --- install on the host -------------------------------------------------
say "installing on $HOST"
# ssh joins its arguments into one shell command line, so quote each one
# (an empty --cert-email would otherwise vanish and shift the rest).
ssh "$HOST" "bash -s -- $(printf '%q ' "$STAGE" "$DOMAIN" "$CERT_EMAIL" "${NAMES[@]}")" <<'REMOTE'
set -euo pipefail
STAGE=$HOME/$1; DOMAIN=$2; CERT_EMAIL=$3; shift 3; NAMES=("$@")
[ ${#NAMES[@]} -eq 3 ] || { echo "internal error: expected 3 names, got ${#NAMES[@]}" >&2; exit 1; }
say() { printf '\033[1m[%s]\033[0m %s\n' "$(hostname)" "$*"; }

# Rendezvous binary and service.
# A restart forgets every mailbox and endpoint blob held in memory (boxes
# republish within minutes; pairings in progress need a new invite), so
# restart only when the binary or the unit actually changed.
changed=0
if ! sudo cmp -s "$STAGE/bwf-rendezvous" /usr/local/bin/bwf-rendezvous; then
  sudo install -m 0755 -o root -g root "$STAGE/bwf-rendezvous" /usr/local/bin/bwf-rendezvous.new
  sudo mv -f /usr/local/bin/bwf-rendezvous.new /usr/local/bin/bwf-rendezvous
  changed=1
fi
if ! sudo cmp -s "$STAGE/bwf-rendezvous.service" /etc/systemd/system/bwf-rendezvous.service; then
  sudo install -m 0644 -o root -g root "$STAGE/bwf-rendezvous.service" /etc/systemd/system/bwf-rendezvous.service
  sudo systemctl daemon-reload
  changed=1
fi
sudo systemctl enable -q bwf-rendezvous
if [ $changed = 1 ] || ! systemctl is-active -q bwf-rendezvous; then
  say "restarting bwf-rendezvous (in-memory mailboxes and blobs are dropped)"
  sudo systemctl restart bwf-rendezvous
  sleep 1
else
  say "bwf-rendezvous unchanged; not restarted"
fi
systemctl is-active -q bwf-rendezvous || { sudo journalctl -u bwf-rendezvous -n 30 --no-pager; exit 1; }
say "bwf-rendezvous running"

# Website.
sudo mkdir -p "/var/www/$DOMAIN/public"
sudo rsync -a --delete --chown=root:root --chmod=D0755,F0644 "$STAGE/site/" "/var/www/$DOMAIN/public/"

# nginx: bootstrap until the certificate exists, then the full site.
install_site() {
  conf=/etc/nginx/sites-available/$DOMAIN.conf
  had_old=0
  if sudo test -f "$conf"; then
    sudo cp -p "$conf" "$conf.previous"
    had_old=1
  fi
  sudo install -m 0644 -o root -g root "$1" "$conf"
  sudo ln -sfn "$conf" "/etc/nginx/sites-enabled/$DOMAIN.conf"
  if ! sudo nginx -t -q; then
    if [ $had_old = 1 ]; then
      say "nginx -t failed; putting the previous $DOMAIN.conf back (nginx was not reloaded)"
      sudo mv -f "$conf.previous" "$conf"
    else
      say "nginx -t failed; removing $DOMAIN.conf so the other sites keep working"
      sudo rm -f "/etc/nginx/sites-enabled/$DOMAIN.conf"
    fi
    sudo nginx -t -q && sudo systemctl reload nginx
    exit 1
  fi
  sudo rm -f "$conf.previous"
  sudo systemctl reload nginx
}
CERT=/etc/letsencrypt/live/$DOMAIN/fullchain.pem
if ! sudo test -f "$CERT"; then
  install_site "$STAGE/$DOMAIN.bootstrap.conf"
  say "no certificate yet; HTTP-only bootstrap site installed"
  # Every name must resolve here, or certbot fails (and counts against the
  # Let's Encrypt failure limit).
  # The host must have its public addresses on its interface. AAAA is
  # required too: boxes find their IPv6 path through rv's AAAA record, and
  # Let's Encrypt prefers IPv6 when an AAAA record exists.
  MINE4=$(ip -4 -o route get 1.1.1.1 | sed -n 's/.* src \([0-9.]*\).*/\1/p')
  MINE6=$(ip -6 -o route get 2606:4700:4700::1111 | sed -n 's/.* src \([0-9a-f:]*\).*/\1/p')
  for n in "${NAMES[@]}"; do
    a=$(getent ahostsv4 "$n" | awk '{print $1}' | sort -u | tr '\n' ' ')
    aaaa=$(getent ahostsv6 "$n" | awk '$1 !~ /^::ffff:/ {print $1}' | sort -u | tr '\n' ' ')
    if [ -z "$MINE4" ] || [ "$a" != "$MINE4 " ]; then
      say "A for $n is '${a:-none}', want exactly $MINE4; fix DNS and run again"
      exit 3
    fi
    if [ -z "$MINE6" ] || [ "$aaaa" != "$MINE6 " ]; then
      say "AAAA for $n is '${aaaa:-none}', want exactly $MINE6; fix DNS and run again"
      exit 3
    fi
  done
  args=(certonly --webroot -w /var/www/_letsencrypt --cert-name "$DOMAIN" --non-interactive --agree-tos)
  if [ -n "$CERT_EMAIL" ]; then args+=(--email "$CERT_EMAIL"); fi
  for n in "${NAMES[@]}"; do args+=(-d "$n"); done
  sudo certbot "${args[@]}"
fi
install_site "$STAGE/$DOMAIN.conf"
say "full TLS site installed"
rm -rf "$STAGE"
REMOTE
say "done"
