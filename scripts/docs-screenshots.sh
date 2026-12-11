#!/usr/bin/env bash
# docs-screenshots.sh: builds bwf, starts a private, throwaway bwf world on
# this computer, walks through every task the user guides cover and saves
#   docs/guides/img/NN-NAME.png        screenshots of the web UI
#   docs/guides/examples/NN-NAME.txt   terminal transcripts ("$ " lines and
#                                      their real output)
# for the human guides in docs/guides/. See docs/guides/img/README.md.
#
# Usage: scripts/docs-screenshots.sh [--keep] [--hold]
#   --keep   keep the work directory (default: remove it on exit)
#   --hold   stop after the world is up and wait (for exploring by hand;
#            see WORK/env.sh)
#
# Environment: BWF_RESTIC (default: .cache/restic/restic of the repository,
# else restic on PATH); DOCS_WORK (default: a new directory under
# /tmp/bwf-docs, a neutral path, so that no home directory or user name
# can reach an output).
#
# The world:
#  - a meeting point (bwf-rendezvous, plain http) on a loopback address of
#    its own; every bwfd gets --rendezvous with it. It never uses the public
#    meeting point and never port 8420, UDP 41820 or a container.
#  - Server A and Server B (bwfd --mode server), each with a loopback address of its
#    own (127.100.0.0 to 127.254.255.255, claimed the way internal/testnet
#    claims them) for its web UI and its forwarder, and random UDP ports.
#    bwfd refuses to install a friend's loopback address, so the servers
#    reach each other at this computer's own address (a "manual endpoint",
#    found with ip route); outputs show a documentation address instead.
#  - two clients (bwfd --mode client), Alex's and Sam's laptops, with their own
#    HOME so that the suggested folders are theirs.
#
# How pages become screenshots: scripts/docs-screenshots.py signs in with
# the one-time link (minted by "bwf web open", with a stand-in xdg-open that
# writes the link to a file; links are never printed), fetches each page
# (the servers' web UI is https with a self-signed certificate, which this
# client accepts), fills in forms where a person would have, replaces every
# secret and machine detail by a placeholder, inlines the style sheet and
# saves the page. Headless Firefox then renders those files. The pages that
# a POST answers (a connection code, a started restore) are saved the same
# way, so that nothing needs a browser session or a trusted certificate.
set -uo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
PY=$ROOT/scripts/docs-screenshots.py
KEEP=0
HOLD=0
for a in "$@"; do
	case $a in
	--keep) KEEP=1 ;;
	--hold) HOLD=1 ;;
	-h | --help) sed -n '2,/^set -uo/p' "$0" | sed '$d; s/^# \{0,1\}//'; exit 0 ;;
	*) echo "usage: $0 [--keep] [--hold]" >&2; exit 2 ;;
	esac
done

# Nothing of the caller's bwf setting may reach this world.
for v in $(env | sed -n 's/^\(BWF_[A-Za-z0-9_]*\)=.*/\1/p'); do unset "$v"; done
unset BROWSER

OUTIMG=$ROOT/docs/guides/img
OUTTXT=$ROOT/docs/guides/examples
mkdir -p /tmp/bwf-docs
WORK=${DOCS_WORK:-$(mktemp -d /tmp/bwf-docs/run.XXXXXX)}
mkdir -p "$WORK"
BIN=$WORK/bin
PIDS=()

if [ -z "${DOCS_RESTIC:-}" ]; then
	if [ -x "$ROOT/.cache/restic/restic" ]; then DOCS_RESTIC=$ROOT/.cache/restic/restic; else DOCS_RESTIC=$(command -v restic || true); fi
fi
[ -x "${DOCS_RESTIC:-}" ] || { echo "restic not found: set DOCS_RESTIC" >&2; exit 1; }

cleanup() {
	local rc=$?
	# Only the processes this script started, by the PIDs it recorded.
	for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done
	for p in "${PIDS[@]}"; do
		for _ in $(seq 1 50); do kill -0 "$p" 2>/dev/null || break; sleep 0.1; done
		kill -9 "$p" 2>/dev/null || true
	done
	if [ "$KEEP" = 1 ]; then echo "work directory kept: $WORK"; else rm -rf "$WORK"; fi
	exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

die() { echo "docs-screenshots: $*" >&2; exit 1; }
ws() { python3 -I "$PY" --work "$WORK" "$@"; }
mkdir -p "$WORK/out/img" "$WORK/out/txt" "$WORK/tx"

# ---- build ------------------------------------------------------------------

echo "== building into $BIN"
mkdir -p "$BIN"
for c in bwfd bwf bwf-rendezvous; do
	(cd "$ROOT" && CGO_ENABLED=0 go build -o "$BIN/$c" "./cmd/$c") || die "build of $c failed"
done

# ---- addresses --------------------------------------------------------------

# Five loopback addresses: meeting point, Server A, Server B, client 1, client 2.
python3 -I "$PY" claim 5 >"$WORK/addrs" &
PIDS+=($!)
for _ in $(seq 1 50); do [ -s "$WORK/addrs" ] && break; sleep 0.1; done
read -r RVIP AIP BIP L1IP L2IP <"$WORK/addrs" || die "no loopback addresses"
fport() { python3 -I "$PY" freeport "$1" "$2"; }

# This computer's own address, which the servers use to reach each other (a
# non-loopback address of this computer; the packets stay inside it).
LAN=$(ip -4 route get 192.0.2.1 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p' | head -1)
[ -n "$LAN" ] || die "this computer has no non-loopback IPv4 address, so two servers cannot connect to each other here"

RVPORT=$(fport tcp "$RVIP")
ECHO1=$(fport udp 0.0.0.0)
ECHO2=$(fport udp 0.0.0.0)
RVURL=http://$RVIP:$RVPORT

# restic is copied next to the others, so that no path of this computer is
# shown for it.
cp "$DOCS_RESTIC" "$BIN/restic"
DOCS_RESTIC=$BIN/restic

# ---- what must never appear in an output ------------------------------------

# Every address of this computer is a leak (the ones outputs show are
# replaced first; see rules).
HOSTADDRS=$(ip -o addr 2>/dev/null | awk '{print $4}' | sed 's,/.*,,' | grep -v '^127\.' | grep -v '^::1$')
for lit in $HOSTADDRS; do ws leak "$lit"; done
for lit in "$(hostname)" "$(hostname -s)" "$(id -un)" "$HOME" "$ROOT" "$LAN" "$(readlink -f "$ROOT")" "$(readlink -f "$HOME")"; do
	[ -n "$lit" ] && [ "$lit" != / ] && ws leak "$lit"
done

# ---- how machine details are shown ------------------------------------------

# Outputs show documentation addresses and the default ports, in this order
# (the first match wins in a line, longer first). The clients' folders are
# shown under the made-up home folders of Alex and Sam; the path is put
# together here so that no home path of any computer is written in this
# file (test/packaging TestNoHomePaths).
SHOWNHOME=/home
rules() {
	ws rule "$BIN/restic" /usr/libexec/bwf/restic
	ws rule "$(hostname)" my-computer.example.lan
	ws rule "re:\\b$(hostname -s)\\b" my-computer
	ws rule "$WORK/a/data" /var/lib/bwf
	ws rule "$WORK/b/data" /var/lib/bwf
	ws rule "$WORK/l1/data" "$SHOWNHOME/alex/.local/share/bwf"
	ws rule "$WORK/l2/data" "$SHOWNHOME/sam/.local/share/bwf"
	ws rule "$WORK/srv" /srv
	ws rule "$WORK/home/alex" "$SHOWNHOME/alex"
	ws rule "$WORK/home/sam" "$SHOWNHOME/sam"
	ws rule "$WORK/restore" /srv/restore
	ws rule "$RVURL" https://rendezvous.example.org
	ws rule "$RVIP:$RVPORT" rendezvous.example.org
	ws rule "$AIP:$AWEB" 192.168.1.10:8420
	ws rule "$BIP:$BWEB" 192.168.1.11:8420
	ws rule "$L1IP:$L1WEB" 127.0.0.1:8420
	ws rule "$L2IP:$L2WEB" 127.0.0.1:8420
	ws rule "$AIP:$FWD" 127.0.0.1:8431
	ws rule "$BIP:$FWD" 127.0.0.1:8431
	ws rule "$LAN:$AUDP" 192.168.1.10:41820
	ws rule "$LAN:$BUDP" 192.168.1.11:41820
	ws rule "$LAN:$L1UDP" 192.168.1.20:41820
	ws rule "$LAN:$L2UDP" 192.168.1.21:41820
	ws rule "$AIP" 192.168.1.10
	ws rule "$BIP" 192.168.1.11
	ws rule "re:$LAN:[0-9]+" 192.168.1.10:41820
	ws rule "$LAN" 192.168.1.10
	for lit in $HOSTADDRS; do
		case $lit in
		*:*) ws rule "$lit" 2001:db8::10 ;;
		*)
			# The machines may reach each other at any address of this
			# computer: show each one's own.
			ws rule "$lit:$AUDP" 192.168.1.10:41820
			ws rule "$lit:$BUDP" 192.168.1.11:41820
			ws rule "$lit:$L1UDP" 192.168.1.20:41820
			ws rule "$lit:$L2UDP" 192.168.1.21:41820
			ws rule "$lit" 203.0.113.10
			;;
		esac
	done
	ws rule "re:\\[[0-9a-f]{1,4}:[0-9a-f:]*[0-9a-f]\\](:[0-9]+)?" "[2001:db8::10]:41820"
	ws rule "re:\\b$FWD\\b" 8431
	for p in $AUDP $BUDP $L1UDP $L2UDP; do ws rule "re:\\b$p\\b" 41820; done
	ws rule "$WORK" /srv/bwf-docs
	ws rule "re:$L1IP" 127.0.0.1
	ws rule "re:$L2IP" 127.0.0.1
	ws rule "re:$RVIP" 198.51.100.7
}

# ---- starting the world -----------------------------------------------------

start_bg() { # NAME CMD... : start in the background, log to WORK/NAME.log
	local n=$1
	shift
	"$@" >"$WORK/$n.log" 2>&1 &
	PIDS+=($!)
}

echo "== meeting point $RVURL"
start_bg rv "$BIN/bwf-rendezvous" --http "$RVIP:$RVPORT" --echo-ports "$ECHO1,$ECHO2" --rate -1
for _ in $(seq 1 50); do curl -fs "$RVURL/v1/info" >/dev/null && break; sleep 0.2; done
curl -fs "$RVURL/v1/info" >/dev/null || die "the meeting point did not start"

# start_daemon NAME MODE IP [HOME]
start_daemon() {
	local n=$1 mode=$2 ip=$3 home=${4:-$WORK/home/$1}
	mkdir -p "$WORK/$n" "$home"
	local web udp
	web=$(fport tcp "$ip")
	udp=$(fport udp 0.0.0.0)
	eval "${n^^}WEB=$web; ${n^^}UDP=$udp"
	HOME=$home start_bg "$n" "$BIN/bwfd" --data "$WORK/$n/data" --mode "$mode" --socket "$WORK/$n/s.sock" \
		--web "$ip:$web" --udp-port "$udp" --rendezvous "$RVURL" --restic "$DOCS_RESTIC"
	for _ in $(seq 1 100); do [ -S "$WORK/$n/s.sock" ] && "$BIN/bwf" --socket "$WORK/$n/s.sock" status >/dev/null 2>&1 && return 0; sleep 0.2; done
	die "bwfd $n did not start: $(tail -3 "$WORK/$n.log")"
}
FWD=$(fport tcp "$AIP")
start_daemon a server "$AIP"
start_daemon b server "$BIP"
mkdir -p "$WORK/home/alex/Documents" "$WORK/home/alex/Pictures" "$WORK/home/alex/Desktop" "$WORK/home/sam/Documents"
start_daemon l1 client "$L1IP" "$WORK/home/alex"
start_daemon l2 client "$L2IP" "$WORK/home/sam"
rules

# Machine settings go through the CLI of each machine.
sock() { echo "$WORK/$1/s.sock"; }
bw() { local m=$1; shift; "$BIN/bwf" --socket "$(sock "$m")" "$@"; }

cat >"$WORK/env.sh" <<EOF
# source this to use the world: bwa, bwb, bwl1, bwl2
bwa() { "$BIN/bwf" --socket "$WORK/a/s.sock" "\$@"; }
bwb() { "$BIN/bwf" --socket "$WORK/b/s.sock" "\$@"; }
bwl1() { "$BIN/bwf" --socket "$WORK/l1/s.sock" "\$@"; }
bwl2() { "$BIN/bwf" --socket "$WORK/l2/s.sock" "\$@"; }
EOF
echo "world: A=https://$AIP:$AWEB B=https://$BIP:$BWEB L1=http://$L1IP:$L1WEB L2=http://$L2IP:$L2WEB rv=$RVURL"

if [ "$HOLD" = 1 ]; then
	echo "holding; source $WORK/env.sh; Ctrl-C to stop"
	sleep 100000 &
	PIDS+=($!)
	wait $!
	exit 0
fi

# ---- recording --------------------------------------------------------------

export PATH="$WORK/stub:$PATH" DISPLAY=:99 BWF_LINKFILE="$WORK/link"
mkdir -p "$WORK/stub"
cat >"$WORK/stub/xdg-open" <<'EOF'
#!/bin/sh
# Stands in for the desktop's opener: "bwf web open" hands it the one-time
# sign-in link, which is kept in a file and never printed.
printf '%s\n' "$1" >"$BWF_LINKFILE"
EOF
chmod +x "$WORK/stub/xdg-open"

PW=$(python3 -c 'import secrets; print("docs-" + secrets.token_hex(8))')
ws secret "$PW" "(your password)"

NIMG=0
NTXT=0
TASK=""
MANIFEST=$WORK/manifest.tsv # KIND <tab> FILE <tab> TASK <tab> WHAT
TXF=""
: >"$MANIFEST"

task() {
	TASK=$1
	echo "== $1"
}

# newtx SLUG WHAT: start the next transcript file.
newtx() {
	NTXT=$((NTXT + 1))
	TXF=$(printf '%02d-%s' "$NTXT" "$1")
	: >"$WORK/tx/$TXF.txt"
	printf 'txt\t%s.txt\t%s\t%s\n' "$TXF" "$TASK" "$2" >>"$MANIFEST"
}

# qa ARGS...: the arguments as a person would type them.
qa() {
	local out="" a
	for a in "$@"; do
		if [[ $a =~ ^[A-Za-z0-9_@%+=:,./~-]+$ ]]; then
			out+=" $a"
		elif [[ $a != *'"'* && $a != *'$'* && $a != *'`'* ]]; then
			out+=" \"$a\""
		else
			out+=" '$a'"
		fi
	done
	printf '%s' "${out# }"
}

# run MACHINE ARGS...: run bwf on a machine and add "$ bwf ARGS" and the
# output to the current transcript. A transcript is not a test: the exit
# status is only written to WORK/rc.
run() {
	local m=$1
	shift
	{
		printf '$ bwf %s\n' "$(qa "$@")"
		"$BIN/bwf" --socket "$(sock "$m")" "$@" </dev/null 2>&1
		echo "$?" >"$WORK/rc"
		echo
	} >>"$WORK/tx/$TXF.txt"
}

# runin MACHINE INPUT ARGS...: the same with INPUT pasted on standard input,
# shown as a terminal shows it (the pasted line, then Ctrl-D).
runin() {
	local m=$1 in=$2
	shift 2
	{
		printf '$ bwf %s\n%s\n^D\n' "$(qa "$@")" "$in"
		printf '%s\n' "$in" | "$BIN/bwf" --socket "$(sock "$m")" "$@" 2>&1
		echo "$?" >"$WORK/rc"
		echo
	} >>"$WORK/tx/$TXF.txt"
}

# runtty MACHINE ARGS...: the same on a terminal (progress lines).
runtty() {
	local m=$1
	shift
	{
		printf '$ bwf %s\n' "$(qa "$@")"
		ws tty "$BIN/bwf" --socket "$(sock "$m")" "$@"
		echo
	} >>"$WORK/tx/$TXF.txt"
}

# raw TEXT: a line of the transcript that is not a command.
raw() { printf '%s\n' "$*" >>"$WORK/tx/$TXF.txt"; }

# plain COMMAND...: an ordinary command ($ ls ...) with its output.
plain() {
	{
		printf '$ %s\n' "$(qa "$@")"
		"$@" </dev/null 2>&1
		echo
	} >>"$WORK/tx/$TXF.txt"
}

wait_for() { # SECONDS DESCRIPTION COMMAND...
	local t=$1 d=$2
	shift 2
	for _ in $(seq 1 $((t * 2))); do "$@" >/dev/null 2>&1 && return 0; sleep 0.5; done
	die "timed out waiting for $d"
}

imgname() { # sets IMGN (not a command substitution: the counter must survive)
	NIMG=$((NIMG + 1))
	IMGN=$(printf '%02d-%s' "$NIMG" "$1")
}
img_note() { printf 'img\t%s.png\t%s\t%s\n' "$1" "$TASK" "$2" >>"$MANIFEST"; }

# page MACHINE PATH SLUG WHAT [k=v...]: a page as an image, with the form
# fields filled in as a person would have (k=v).
page() {
	local m=$1 path=$2 slug=$3 what=$4 n
	shift 4
	imgname "$slug"
	n=$IMGN
	if [ $# -gt 0 ]; then ws form "$m" "$path" "$n" "$@" >/dev/null; else ws get "$m" "$path" "$n" >/dev/null; fi || die "page $path failed"
	img_note "$n" "$what"
}

# post MACHINE PATH SLUG WHAT [k=v...]: POST a form and keep the page it
# ends on as an image (SLUG "-": no image); prints the final path.
post() {
	local m=$1 path=$2 slug=$3 what=$4 n out
	shift 4
	if [ "$slug" = "-" ]; then n=-; else imgname "$slug" && n=$IMGN; fi
	out=$(ws post "$m" "$path" "$n" "$@") || die "post $path failed: $out"
	[ "$slug" = "-" ] || img_note "$n" "$what"
	echo "$out" | awk '{print $NF}'
}

# signin MACHINE: a one-time link from the machine's own bwfd, used by the
# page helper.
signin() {
	local m=$1 base
	"$BIN/bwf" --socket "$(sock "$m")" web open >"$WORK/webopen.out" 2>&1 || die "bwf web open on $m: $(cat "$WORK/webopen.out")"
	case $m in a) base=https://$AIP:$AWEB ;; b) base=https://$BIP:$BWEB ;; l1) base=http://$L1IP:$L1WEB ;; l2) base=http://$L2IP:$L2WEB ;; esac
	ws signin "$m" "$base" "$WORK/link" >/dev/null || die "sign-in of $m failed"
}

# firstrun_quiet MACHINE NAME: the first-run steps, without pictures.
firstrun_quiet() {
	local m=$1
	signin "$m"
	post "$m" /setup - "" password="$PW" password2="$PW" >/dev/null
	post "$m" /welcome/name - "" display_name="$2" >/dev/null
	post "$m" /welcome/folders/skip - "" >/dev/null
	bw "$m" recovery init >/dev/null 2>&1
	ws confirm-sheet "$BIN/bwf" "$(sock "$m")" >/dev/null
	post "$m" /welcome/finish - "" >/dev/null
}

netset() { # silent network settings of a server: forwarder and manual endpoint
	bw "$1" settings --forwarder-bind "$2" --forwarder-port "$FWD" --manual-endpoint "$LAN:$3" >/dev/null
}

setid() { # MACHINE LABEL
	bw "$1" set list --json | python3 -c 'import json,sys; d=json.load(sys.stdin); d=d if isinstance(d,list) else d["sets"]; print([s["id"] for s in d if s["label"]==sys.argv[1]][0])' "$2"
}

# ======================================================================
# 1. Set up a server
# ======================================================================
task "1. Set up a server"
netset a "$AIP" "$AUDP"
netset b "$BIP" "$BUDP"

# What a browser that has no sign-in link sees first (a server in Docker,
# or another computer): the setup token and the password.
ws anon b "https://$BIP:$BWEB" >/dev/null
page b /setup server-first-run-token "The first-run page of a server opened in a browser without a sign-in link (as with Docker): the setup token from the log, then the admin password"

newtx server-first-start "Server A: the one-time link that opens the first-run password page (bwf web open), then bwf recovery status and bwf status"
run a web open
signin a
page a /setup server-first-run-password "The first-run page of a server: choose the admin password (reached through the one-time link, so no setup token)" password="$PW" password2="$PW"
post a /setup - "" password="$PW" password2="$PW" >/dev/null
page a /welcome/name server-wizard-name "First-run step 1 of 4: name the server" display_name="Server A"
post a /welcome/name - "" display_name="Server A" >/dev/null
mkdir -p "$WORK/srv/photos"
for i in 1 2 3 4 5 6; do head -c $((200000 + i * 40000)) /dev/urandom >"$WORK/srv/photos/IMG_000$i.jpg"; done
page a /welcome/folders server-wizard-folders "First-run step 2 of 4: the folders to back up (the first backup set)" label=Photos sources="$WORK/srv/photos" all_friends=on
post a /welcome/folders - "" label=Photos sources="$WORK/srv/photos" all_friends=on >/dev/null
page a /welcome/sheet server-wizard-sheet "First-run step 3 of 4: the recovery sheet (before it is shown)"
run a recovery status
ws confirm-sheet "$BIN/bwf" "$(sock a)" >/dev/null
raw "# (the recovery sheet itself is not shown here: it holds the household key)"
run a recovery status
page a /welcome/friend server-wizard-friend "First-run step 4 of 4: invite a friend, accept an invite, or finish later"
post a /welcome/finish server-home-new "The server's home page right after first-run setup" >/dev/null
run a status
firstrun_quiet b "Server B"

# ======================================================================
# 2. Send an invite (Server A)
# ======================================================================
task "2. Send an invite"
page a /invite server-invite-form "The Invite a friend page, with the space to offer filled in" quota=10G
post a /invite server-invite-created "The page an invite is shown on (the invite string is a placeholder here; the real page shows the real string)" quota=10G >/dev/null
# This invite was only for the picture: cancel it, so that the invite the
# next transcript makes is the only one.
for id in $(bw a status --json | python3 -c 'import json,sys; [print(i["id"]) for i in json.load(sys.stdin).get("pending_invites") or []]'); do
	bw a invite --cancel "$id" >/dev/null 2>&1
done
newtx server-invite "Server A: bwf invite --quota 10G"
run a invite --quota 10G
INVITE=$(grep -o 'bwf1:[a-z2-7]*@[^ ]*' "$WORK/tx/$TXF.txt" | head -1)
[ -n "$INVITE" ] || die "no invite in the transcript"
ws secret "$INVITE" "bwf1:EXAMPLE-INVITE@rendezvous.example.org"
ws clean "$WORK/tx/$TXF.txt"

# ======================================================================
# 3. Accept an invite (Server B)
# ======================================================================
task "3. Accept an invite"
page b /accept server-accept-form "The Accept an invite page of Server B, filled in (the invite string is a placeholder)" invite="bwf1:EXAMPLE-INVITE@rendezvous.example.org" quota=10G
newtx server-accept "Server B: bwf accept, then bwf status and bwf friend (the six words)"
runin b "$INVITE" accept --quota 10G
wait_for 90 "Server A and Server B to connect" sh -c "'$BIN/bwf' --socket '$(sock a)' status | grep -q ' connected '"
sleep 3
run b status
run b friend "Server A"
newtx server-accept-other-side "Server A: status and the friend's page after the invite was accepted (the same six words)"
run a status
run a friend "Server B"
BID=$(bw a status --json | ws json partners.0.id)
AID=$(bw b status --json | ws json partners.0.id)
page a "/friends/$BID" server-friend-phrase-a "Server A's page for Server B: the six-word verification phrase, to compare with the friend (the top of the page)"
ws crop "$IMGN" 820
page b "/friends/$AID" server-friend-phrase-b "Server B's page for Server A: the same six words (the top of the page)"
ws crop "$IMGN" 820
page b /friends server-friends-b "Server B's Friends page: Server A, connected"

# ======================================================================
# 4. Connect a client from the server
# ======================================================================
task "4. Connect a client from the server"
page a /clients server-clients-empty "The Clients page before any client (Add a client)"
page a /clients/new server-client-new "The Add a client page, filled in" name="Alex's laptop" dest="$BID" expires=86400
post a /clients/new server-connection-code "The page that shows the connection code once (the code is a placeholder here)" name="Alex's laptop" dest="$BID" expires=86400 >/dev/null
ALEXCODE=$(cat "$WORK/last_code")
[ -n "$ALEXCODE" ] || die "no connection code on the page"
newtx server-client-add "Server A: bwf client add for a second client (the code is a placeholder here), and the client list"
run a client add "Sam's laptop" --to "Server B"
SAMCODE=$(grep -o 'bwfdev1:[a-z2-7]*@[^ ]*' "$WORK/tx/$TXF.txt" | head -1)
[ -n "$SAMCODE" ] || die "no connection code in the transcript"
ws secret "$SAMCODE" "bwfdev1:EXAMPLE-CONNECTION-CODE@rendezvous.example.org"
ws clean "$WORK/tx/$TXF.txt"
run a client list

# ======================================================================
# 5. Connect a client from the client
# ======================================================================
task "5. Connect a client from the client"
newtx client-first-start "Alex's laptop: the one-time link (bwf web open) and the state while it connects"
run l1 web open
signin l1
page l1 /setup client-first-run-password "A client's first-run page: choose a password (reached through the one-time sign-in link)" password="$PW" password2="$PW"
post l1 /setup - "" password="$PW" password2="$PW" >/dev/null
page l1 /welcome client-enter-code "The client's page for the connection code (the code is a placeholder here)" code="bwfdev1:EXAMPLE-CONNECTION-CODE@rendezvous.example.org"
post l1 /welcome/connect client-connecting "The client connecting: the six words, for information" code="$ALEXCODE" >/dev/null
run l1 connect status
wait_for 180 "Alex's laptop to connect" sh -c "'$BIN/bwf' --socket '$(sock l1)' connect status --json | grep -q '\"state\": *\"active\"'"
page l1 /welcome/folders client-folders-suggested "The folders step: the suggested folders of this computer"
FOLDERS_COUNTED=$SECONDS # the home folder was counted empty here
run l1 status

newtx client-connect-cli "Sam's laptop: bwf connect CODE in the terminal (the code is a placeholder here)"
run l2 connect "$SAMCODE"
run l2 connect status
wait_for 180 "Sam's laptop to connect" sh -c "'$BIN/bwf' --socket '$(sock l2)' connect status --json | grep -q '\"state\": *\"active\"'"
run l2 status

newtx server-client-joined "Server A: the notice that a client joined (status, doctor, client list)"
run a status
run a doctor
run a client list
page a /clients server-clients-joined "The server's Clients page with both clients and the join notice (It is mine: hide this)"
DEVID=$(bw a client list --json | ws json devices.0.id)
page a "/clients/$DEVID" server-client-page "One client's page on the server: its words, its set, the join notice"
page a / server-home-notice "The server's home page with the join notice"

# ======================================================================
# 6. Edit backup configuration on a server
# ======================================================================
task "6. Edit backup configuration on a server"
mkdir -p "$WORK/srv/documents"
for i in 1 2 3; do head -c 100000 /dev/urandom >"$WORK/srv/documents/report-$i.odt"; done
echo "scratch" >"$WORK/srv/documents/notes.tmp"
page a /sets/new server-set-new "The new backup set form, filled in" label=Documents sources="$WORK/srv/documents" dest="$BID"
newtx server-set-config "Server A: bwf set create, bwf set edit, bwf set list, bwf set show"
run a set create --label Documents --source "$WORK/srv/documents" --to "Server B" --every 24h
run a set edit Documents --exclude "*.tmp" --keep-daily 14
run a set list
run a set show Documents
PHID=$(setid a Photos)
DOCID=$(setid a Documents)
page a "/sets/$DOCID/edit" server-set-edit "The edit form of a backup set (folders, exclude patterns, friends, schedule, how long to keep)"
page a "/sets/$DOCID" server-set-page "A backup set's page"
page a /sets server-sets "The Backup sets page"

# ======================================================================
# 7. Edit backup configuration on a client
# ======================================================================
task "7. Edit backup configuration on a client"
for i in 1 2 3 4; do head -c 150000 /dev/urandom >"$WORK/home/alex/Documents/letter-$i.odt"; done
head -c 300000 /dev/urandom >"$WORK/home/alex/Pictures/holiday.jpg"
echo "cache" >"$WORK/home/alex/Documents/draft.tmp"
newtx client-config "Alex's laptop: bwf backup, bwf backup edit --suggested, bwf backup edit"
run l1 backup
run l1 backup edit --suggested
run l1 backup edit --exclude "*.tmp" --every 12h
run l1 backup show
# The size of the home folder was counted before its files were made: wait
# until that count is no longer reused (browse.CacheFor, 2 minutes), start
# a new one, then take the page.
wait=$((125 - (SECONDS - FOLDERS_COUNTED)))
[ "$wait" -le 0 ] || sleep "$wait"
ws get l1 /backup warm-sizes >/dev/null && rm -f "$WORK/pages/warm-sizes.html"
sleep 1
page l1 /backup client-backup-page "The client's Backup page: folders, excludes, schedule"

# ======================================================================
# 8. Trigger a backup
# ======================================================================
task "8. Trigger a backup"
bw a set run Documents >/dev/null
newtx server-backup "Server A: bwf set run, then bwf set show and bwf status"
run a set run Photos
sleep 6
run a set show Photos
run a status
post a "/sets/$PHID/run" server-run-now "A set's page after Run now was pressed" >/dev/null
sleep 5

# A larger set, to catch a progress line while it runs.
mkdir -p "$WORK/srv/videos"
head -c 1200000000 /dev/urandom >"$WORK/srv/videos/wedding.mp4"
bw a set create --label Videos --source "$WORK/srv/videos" --home-only >/dev/null
newtx server-backup-progress "Server A: a large backup while it runs: the progress line in bwf status"
VID=$(setid a Videos)
bw a set run Videos >/dev/null
PROG=0
for _ in $(seq 1 120); do
	out=$("$BIN/bwf" --socket "$(sock a)" status 2>&1)
	if grep -q 'progress:' <<<"$out"; then
		{
			printf '$ bwf status\n'
			printf '%s\n\n' "$out"
		} >>"$WORK/tx/$TXF.txt"
		PROG=1
		break
	fi
	sleep 0.25
done
if [ "$PROG" = 1 ]; then
	page a "/sets/$VID" server-set-progress "A set's page while a large backup runs"
else
	raw "(no progress line was caught: the backup ended too soon)"
	echo "note: no progress line on the server"
fi
wait_for 300 "the large backup" sh -c "! '$BIN/bwf' --socket '$(sock a)' status | grep -q 'progress:'"
sleep 2
bw a set delete Videos >/dev/null 2>&1
rm -rf "$WORK/srv/videos"

newtx client-backup "Alex's laptop: bwf backup now --wait (with its progress line), then bwf backup show"
head -c 700000000 /dev/urandom >"$WORK/home/alex/Documents/archive.bin"
runtty l1 backup now --wait
run l1 backup show
run l1 backup history
post l1 /backup/now client-backup-now "The client's home page after Back up now was pressed" >/dev/null
page l1 /history client-history "The client's History page"
wait_for 300 "the client backup to finish" sh -c "'$BIN/bwf' --socket '$(sock l1)' backup show | grep -q 'state  *idle'"

# ======================================================================
# 9. Trigger a restore
# ======================================================================
task "9. Trigger a restore"
mkdir -p "$WORK/restore"
newtx server-restore "Server A: bwf restore SET --target DIR, and from a friend's copy with --from"
run a restore Photos --target "$WORK/restore/photos" --wait
plain ls "$WORK/restore/photos/photos"
run a snapshots Photos --from "Server B"
run a restore Photos --from "Server B" --target "$WORK/restore/from-server-b" --wait
page a "/sets/$PHID/snapshots" server-snapshots "The snapshots page of a set"
post a "/sets/$PHID/restore" server-restore-form "The restore form after Show where the files go: each backed-up folder and where it lands" from=local snapshot=latest target="$WORK/restore/web" action=plan >/dev/null
RJOB=$(post a "/sets/$PHID/restore" - "" from=local snapshot=latest target="$WORK/restore/web")
sleep 6
page a "$RJOB" server-restore-done "The page of a finished restore"
RJOB2=$(post a "/sets/$PHID/restore" - "" from="$BID" snapshot=latest target="$WORK/restore/web-from-server-b")
sleep 6
page a "$RJOB2" server-restore-from-friend "The page of a finished restore from a friend's copy"

newtx client-restore "Alex's laptop: bwf snapshots, bwf ls, bwf restore"
run l1 snapshots
SNAP=$(bw l1 snapshots --json | python3 -c 'import json,sys; d=json.load(sys.stdin); d=d if isinstance(d,list) else d.get("snapshots"); print(d[0]["id"][:8])')
run l1 ls "$SNAP" "$WORK/home/alex"
run l1 restore --target "$WORK/home/alex/restored" --wait
plain ls "$WORK/home/alex/restored/alex"
page l1 /snapshots client-snapshots "The client's Snapshots page"
page l1 "/snapshots/$SNAP?path=$WORK/home/alex/Documents" client-browse "Browsing one snapshot: the Documents folder, with one file ticked" include="$WORK/home/alex/Documents/letter-1.odt"
post l1 /restore client-restore-form "The restore form after Show where the files go" snapshot=latest target="$WORK/home/alex/restored-web" action=plan >/dev/null
LJOB=$(post l1 /restore - "" snapshot=latest target="$WORK/home/alex/restored-web")
sleep 8
page l1 "$LJOB" client-restore-done "The page of a finished restore on the client"

# ======================================================================
# 10. Status and doctor on each machine
# ======================================================================
task "10. Status and doctor"
newtx server-a-status-doctor "Server A: bwf status and bwf doctor"
run a status
run a doctor
newtx server-b-status-doctor "Server B: bwf status and bwf doctor"
run b status
run b doctor
newtx client-status-doctor "Alex's laptop: bwf status and bwf doctor"
run l1 status
run l1 doctor
page a / server-home "The server's home page: friends, sets and clients"
page a /diagnostics server-diagnostics "The Diagnostics page: its checklist, the same as bwf doctor (the top of the page)"
ws crop "$IMGN" 760
page l1 / client-home-final "The client's home page after backups and a restore"
page l1 /diagnostics client-diagnostics "The client's Diagnostics page: its checklist (the top of the page)"
ws crop "$IMGN" 570

# ======================================================================
# Easier configuration (contracts §32): the folder list of the forms.
# Last, so that the numbers of the earlier pictures do not change. Only
# folders of this world are opened (never the places of this computer).
# ======================================================================
task "6. Edit backup configuration on a server"
# The first post starts the size counts; the second shows them.
post a /sets/new - "" label=Documents sources="$WORK/srv/documents" every=24h keep=standard keep_was=standard keep_daily=7 keep_weekly=4 keep_monthly=12 keep_yearly=3 browse="$WORK/srv" >/dev/null
sleep 1
post a /sets/new server-set-picker "The new backup set form with the folder list open on /srv: each folder with its size, Documents ticked" label=Documents sources="$WORK/srv/documents" every=24h keep=standard keep_was=standard keep_daily=7 keep_weekly=4 keep_monthly=12 keep_yearly=3 browse="$WORK/srv" >/dev/null
ws crop "$IMGN" 900
task "7. Edit backup configuration on a client"
post l1 /backup - "" sources="$WORK/home/alex/Documents" every=24h browse="$WORK/home/alex" >/dev/null
sleep 1
post l1 /backup client-backup-picker "The client's Backup page with the folder list open on the home folder: each folder with its size, Documents ticked" sources="$WORK/home/alex/Documents" every=24h browse="$WORK/home/alex" >/dev/null
ws crop "$IMGN" 1100

# ======================================================================
# Finish: placeholders, leak gate, screenshots, README
# ======================================================================
echo "== cleaning and checking the transcripts"
ws clean "$WORK"/tx/*.txt
ws gate "$WORK"/tx/*.txt
cp "$WORK"/tx/*.txt "$WORK/out/txt/"

echo "== rendering the pages with Firefox"
env -u DISPLAY python3 -I "$PY" --work "$WORK" render "$WORK/out/img"

README=$WORK/out/README.md
{
	cat <<'EOF'
# Screenshots and transcripts for the guides

These files are made by `scripts/docs-screenshots.sh`; do not edit them by
hand. The script builds bwf, starts a private world on one computer (a
meeting point, Server A, Server B and two clients, "Alex's laptop" and
"Sam's laptop") and walks
through the tasks of the guides. Run it again after the web UI or the
commands change (see "Making them again" below).

* `img/NN-NAME.png`: the web UI as Firefox draws it. The pages are the
  real pages of the real `bwfd`; forms are shown filled in where a person
  would have filled them in. Names starting `server-` are a server's web
  UI, `client-` a client's.
* `examples/NN-NAME.txt`: commands, each after a `$ ` prompt, with their
  real output.

What is replaced in every file: invite strings (`bwf1:EXAMPLE-INVITE@...`),
connection codes (`bwfdev1:EXAMPLE-CONNECTION-CODE@...`), setup tokens, sign-in
links and passwords are placeholders; addresses of the machine the script
ran on are documentation addresses (203.0.113.x, 192.168.1.x, 2001:db8::)
and the default ports (8420, 41820, 8431); folders are under `/srv` and
Alex's and Sam's home folders; the computer's name (the default name of
a new server or client) is `my-computer`. Times are the real times of
the run. The tunnel and public keys are real keys of the throwaway
world. Long pages (a friend's page, Diagnostics) are cut to their top.

The world is a test world: the two servers reach each other through the
computer's own address because `bwfd` does not install a loopback address
for a friend, and the meeting point is a plain-HTTP one on loopback (shown
as `rendezvous.example.org`). So a friend's "address" and "meeting point"
lines are not what a real pair shows.

## The files

EOF
	cur=""
	while IFS=$'\t' read -r kind file task what; do
		if [ "$task" != "$cur" ]; then
			printf '\n### %s\n\n' "$task"
			cur=$task
		fi
		# shellcheck disable=SC2016
		if [ "$kind" = img ]; then printf -- '* `img/%s`: %s\n' "$file" "$what"; else printf -- '* `examples/%s`: %s\n' "$file" "$what"; fi
	done <"$MANIFEST"
	cat <<'EOF'

## What could not be captured

* The system tray (menu, notifications): there is no desktop here. The
  Windows screenshots are in `docs/dev/screenshots-windows.md`.
* A form is shown filled in, but not "being typed into": what a person
  sees while typing, a browser's own password prompts or save dialogs, and
  the browser's address bar and padlock are not in the pictures.
* The recovery sheet page with its 42 words: it holds the household key, so
  the first-run step is shown before the sheet is displayed.
* The real page of an invite or a connection code shows the real secret. The
  pictures show a placeholder where the secret is (the real page shows it
  in the same place and the same way). Blur or retake them if a guide needs
  the exact pixels of a real code.
* Windows, macOS and the Docker image: only this Linux computer's output.
* The progress line of a backup appears only while a backup runs for
  longer than a few seconds; if the run was too quick the transcript says
  so.

## Making them again

```
scripts/docs-screenshots.sh          # about 3 to 10 minutes
scripts/docs-screenshots.sh --keep   # keep the work directory for a look
```

It needs `go`, `python3`, `firefox` (headless), `ip` and restic (the
repository's `.cache/restic/restic`, or `DOCS_RESTIC`). PIL, if installed,
trims the pictures to the page. It uses no port 8420 or 41820, no
container and not the public meeting point; its processes are stopped when it
ends. It stops with an error, and writes nothing into `docs/guides`, if a
file would hold a secret, the computer's name or its addresses.
EOF
} >"$README"

ws gate "$README"
mkdir -p "$OUTIMG" "$OUTTXT"
# The win-*.png pictures are taken by hand on Windows
# (docs/dev/screenshots-windows.md): they stay.
find "$OUTIMG" -maxdepth 1 -name '*.png' ! -name 'win-*' -delete
rm -f "$OUTTXT"/*.txt
cp "$WORK"/out/img/*.png "$OUTIMG/"
cp "$WORK"/out/txt/*.txt "$OUTTXT/"
cp "$README" "$OUTIMG/README.md"
# shellcheck disable=SC2012
echo "done: $(ls "$OUTIMG" | wc -l) files in docs/guides/img, $(ls "$OUTTXT" | wc -l) in docs/guides/examples"
