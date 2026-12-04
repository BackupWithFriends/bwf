#!/usr/bin/env bash
# Deploy the backupwithfriends.com website and the rv rendezvous to a host
# that already runs nginx (nginxconfig.io layout) and certbot.
#
# Usage: deploy/install.sh <ssh-host> [--cert-email you@example.org]
#
# Run from the repository on a machine with Go. It builds bwf-rendezvous
# from the committed HEAD (not the working tree), copies it and the files
# in deploy/ to the host, and installs them with sudo:
#
#   /usr/local/bin/bwf-rendezvous
#   /etc/systemd/system/bwf-rendezvous.service
#   /var/www/backupwithfriends.com/public/        (deploy/site)
#   /etc/nginx/sites-available/backupwithfriends.com.conf  (+ sites-enabled link)
#
# The first run installs an HTTP-only nginx site and asks certbot for one
# certificate (apex, www, rv) through the webroot, then switches to the
# full TLS site. That step needs public DNS for all three names to point
# at the host already; until then the script stops after the bootstrap
# and says so. Running it again is safe.
set -euo pipefail

HOST=${1:?usage: install.sh <ssh-host> [--cert-email EMAIL]}
shift
CERT_EMAIL=""
while [ $# -gt 0 ]; do
  case $1 in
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

# --- build from HEAD -----------------------------------------------------
REV=$(git -C "$REPO" rev-parse --short HEAD)
ARCH=$(ssh "$HOST" uname -m)
case $ARCH in
  x86_64) GOARCH=amd64 ;;
  aarch64) GOARCH=arm64 ;;
  *) echo "unsupported architecture $ARCH" >&2; exit 1 ;;
esac
say "building bwf-rendezvous at $REV for linux/$GOARCH"
git -C "$REPO" worktree add --detach -q "$WORK/src" HEAD
(cd "$WORK/src" && CGO_ENABLED=0 GOOS=linux GOARCH=$GOARCH go build -trimpath \
  -ldflags "-s -w -X github.com/bwf/bwf/internal/version.Version=0.0.0-$REV" \
  -o "$WORK/bwf-rendezvous" ./cmd/bwf-rendezvous)

# --- copy ----------------------------------------------------------------
STAGE=bwf-deploy-staging
say "copying to $HOST:~/$STAGE"
ssh "$HOST" "rm -rf ~/$STAGE && mkdir -p ~/$STAGE"
scp -q "$WORK/bwf-rendezvous" "$DEPLOY/systemd/bwf-rendezvous.service" \
  "$DEPLOY/nginx/$DOMAIN.conf" "$DEPLOY/nginx/$DOMAIN.bootstrap.conf" "$HOST:$STAGE/"
scp -q -r "$DEPLOY/site" "$HOST:$STAGE/site"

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
sudo install -m 0755 -o root -g root "$STAGE/bwf-rendezvous" /usr/local/bin/bwf-rendezvous.new
sudo mv -f /usr/local/bin/bwf-rendezvous.new /usr/local/bin/bwf-rendezvous
sudo install -m 0644 -o root -g root "$STAGE/bwf-rendezvous.service" /etc/systemd/system/bwf-rendezvous.service
sudo systemctl daemon-reload
sudo systemctl enable -q bwf-rendezvous
sudo systemctl restart bwf-rendezvous
sleep 1
systemctl is-active -q bwf-rendezvous || { sudo journalctl -u bwf-rendezvous -n 30 --no-pager; exit 1; }
say "bwf-rendezvous running"

# Website.
sudo mkdir -p "/var/www/$DOMAIN/public"
sudo rsync -a --delete --chown=root:root --chmod=D0755,F0644 "$STAGE/site/" "/var/www/$DOMAIN/public/"

# nginx: bootstrap until the certificate exists, then the full site.
install_site() {
  sudo install -m 0644 -o root -g root "$1" "/etc/nginx/sites-available/$DOMAIN.conf"
  sudo ln -sfn "/etc/nginx/sites-available/$DOMAIN.conf" "/etc/nginx/sites-enabled/$DOMAIN.conf"
  if ! sudo nginx -t -q; then
    say "nginx -t failed; removing $DOMAIN.conf so the other sites keep working"
    sudo rm -f "/etc/nginx/sites-enabled/$DOMAIN.conf"
    sudo nginx -t -q && sudo systemctl reload nginx
    exit 1
  fi
  sudo systemctl reload nginx
}
CERT=/etc/letsencrypt/live/$DOMAIN/fullchain.pem
if ! sudo test -f "$CERT"; then
  install_site "$STAGE/$DOMAIN.bootstrap.conf"
  say "no certificate yet; HTTP-only bootstrap site installed"
  # Every name must resolve here, or certbot fails (and counts against the
  # Let's Encrypt failure limit).
  MINE4=$(ip -4 -o route get 1.1.1.1 | sed -n 's/.* src \([0-9.]*\).*/\1/p')   # host with a public address on its interface
  for n in "${NAMES[@]}"; do
    got=$(getent ahostsv4 "$n" | awk 'NR==1{print $1}')
    if [ -z "$MINE4" ] || [ "$got" != "$MINE4" ]; then
      say "DNS for $n is '${got:-none}', not this host (${MINE4:-unknown}); fix DNS and run again"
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
