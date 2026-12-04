#!/usr/bin/env bash
# m3-matrix.sh - plan §7.5 connectivity matrix plus ISP address-change cases, on the VM lab.
#
# Usage: ./m3-matrix.sh [--no-build] [--rows LIST] [--deadline SECS] [--recover-deadline SECS]
#
# What it does
#   1. Builds bwfd, bwf and bwf-rendezvous (CGO_ENABLED=0, linux/amd64) into a temp dir and
#      deploys them to every VM with deploy.sh (--no-build reuses the binaries already there).
#   2. Restarts bwf-rendezvous on bwf-rv (plain HTTP :8080, echo UDP 41821/41822).
#   3. For each row: resets both boxes (stop bwfd, wipe data dir, start bwfd), sets the
#      router NAT modes, pairs the boxes with the bwf CLI (invite on a, accept on b; no manual
#      endpoint, except fwd-sym where box b publishes its router's forwarded port), then polls
#      "bwf status --json" on both boxes until both say "connected" or
#      the deadline passes. It records connected / not connected and the diagnostic text
#      (partner last_error plus "bwf diagnose" summary).
#   4. Address-change cases on cone/cone (IPv6 off, so the IPv4 path is what is tested): one
#      router, then both routers, change their public address (wan-addr.sh) after the tunnel
#      is up; the case passes if both boxes complete a NEW handshake afterwards.
#   5. Prints a summary table. Exit status is 1 if any row deviates from its expectation.
#   At the end (also on error/interrupt) routers go back to cone with the original address and
#   bwfd is stopped on both boxes. bwf-rendezvous is left running.
#
# Rows (name: router a / router b -> expectation)
#   cone-cone    : cone --no-ipv6 / cone --no-ipv6            -> must connect (IPv4 hole punching)
#   fwd-sym      : symmetric --no-ipv6 / forward --no-ipv6 (b's router forwards wan:51820 to the
#                  box's 41820; b's manual endpoint is <wan>:51820) -> must connect, and a must
#                  reach b at exactly that manual endpoint (the observed <wan>:41820 is not forwarded)
#   v6-only      : symmetric / symmetric (v4 mapping per destination, v6 open) -> must connect, over IPv6
#   sym-cone-nov6: symmetric --no-ipv6 / cone --no-ipv6       -> connect OR the "forward a port" diagnostic
#   cgnat-cgnat  : cgnat / cgnat                              -> must NOT connect; must show the diagnostic
#   addr-single  : cone / cone (no v6), a's address changes   -> must reconnect (new handshake)
#   addr-both    : cone / cone (no v6), both addresses change -> must reconnect (new handshake)
#
# Environment
#   BWF_DEADLINE          seconds to wait for a connection per row (default 120)
#   BWF_RECOVER_DEADLINE  seconds to wait after an address change (default 180; M5 measured
#                         101-106 s with the liveness ping, 205 s before it)
#   BWF_FAST_TIMERS       1 (default) exports BWF_TEST_FAST_TIMERS=1 to bwfd (ignored if bwfd
#                         does not know it); 0 turns it off
#   BWF_DIAG_RE_UNSUPPORTED  regexp (grep -E) both boxes' explanations must match in the unsupported row
#   BWF_DIAG_RE_FORWARD      regexp a disconnected box's explanation must match (sym-cone-nov6, cgnat)
#   BWF_BIN_DIR           use prebuilt binaries from this directory instead of building
# Results (per-row diagnostics, bwfd logs) are written to results/<timestamp>/.
set -uo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

DEADLINE=${BWF_DEADLINE:-120}
RECOVER_DEADLINE=${BWF_RECOVER_DEADLINE:-180}
FAST=${BWF_FAST_TIMERS:-1}
# The per-partner explanations (status "last_error") of discovery.NotConnected: the both-sides-
# restrictive wording, and the "forward a port" fix. bwf diagnose's general advice is not used:
# it is printed for any restrictive NAT, whatever happened to the connection.
DIAG_UNSUPPORTED=${BWF_DIAG_RE_UNSUPPORTED:-'not supported.*carrier-grade NAT'}
DIAG_FORWARD=${BWF_DIAG_RE_FORWARD:-'forward UDP port [0-9]+ on your router'}
ALL_ROWS=(cone-cone fwd-sym v6-only sym-cone-nov6 cgnat-cgnat addr-single addr-both)
ROWS=("${ALL_ROWS[@]}")
BUILD=1
while [[ $# -gt 0 ]]; do
  case $1 in
    --no-build) BUILD=0 ;;
    --rows) IFS=, read -ra ROWS <<<"$2"; shift ;;
    --deadline) DEADLINE=$2; shift ;;
    --recover-deadline) RECOVER_DEADLINE=$2; shift ;;
    -h|--help) sed -n '2,/^set -u/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown argument $1" >&2; exit 2 ;;
  esac
  shift
done

RV_NAME=rv.bwf.lab                 # resolves to both rv addresses (added to the boxes' /etc/hosts)
RV_URL=http://$RV_NAME:8080
DATA=/home/alpine/bwf-data
PORT=41820
RESULTS="$LAB_DIR/results/$(date +%Y%m%d-%H%M%S)"
mkdir -p "$RESULTS"
SSHC=(ssh -F "$SSH_CONFIG" -o BatchMode=yes -o ServerAliveInterval=10)
sh_() { "${SSHC[@]}" "$@"; }                    # sh_ VM 'command'
bwfc() { local b=$1; shift; sh_ "$b" "bwf --data $DATA $*"; }   # run the bwf CLI on a box

# Helper that runs on a box: reads "bwf status --json" on stdin, prints
# connection<TAB>last-handshake-epoch<TAB>endpoint<TAB>last_error for the first partner.
STATE_PY='import sys,json,datetime
s=json.load(sys.stdin); p=(s.get("partners") or [None])[0]
if not p: print("none\t0\t\t"); sys.exit()
h=p.get("last_handshake_at") or ""
try: e=int(datetime.datetime.fromisoformat(h).timestamp()) if h and not h.startswith("0001") else 0
except Exception: e=0
print("\t".join([p.get("connection",""),str(e),p.get("endpoint",""),(p.get("last_error") or "").replace("\n"," ")]))'

log() { printf '\033[1m[m3]\033[0m %s\n' "$*" >&2; }

cleanup() {
  log "cleanup: routers -> cone (original addresses), stopping bwfd"
  "$LAB_DIR/wan-addr.sh" both revert >/dev/null 2>&1
  "$LAB_DIR/nat-mode.sh" both cone >/dev/null 2>&1
  for b in bwf-box-a bwf-box-b; do sh_ $b 'pkill bwfd' >/dev/null 2>&1; done
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# ---- build and deploy -------------------------------------------------------------------
if [[ $BUILD == 1 && -z ${BWF_BIN_DIR:-} ]]; then
  BWF_BIN_DIR=$(mktemp -d)
  log "building into $BWF_BIN_DIR"
  repo=$(cd "$LAB_DIR/../.." && pwd)
  for c in bwfd bwf bwf-rendezvous; do
    (cd "$repo" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o "$BWF_BIN_DIR/$c" "./cmd/$c") \
      || { echo "build of $c failed" >&2; exit 2; }
  done
fi
if [[ -n ${BWF_BIN_DIR:-} ]]; then
  log "deploying"
  "$LAB_DIR/deploy.sh" "$BWF_BIN_DIR/bwfd" "$BWF_BIN_DIR/bwf" "$BWF_BIN_DIR/bwf-rendezvous" 2>/dev/null \
    || { echo "deploy failed" >&2; exit 2; }
fi

# Note: busybox pkill -x fails on a binary that deploy.sh replaced (/proc exe says "(deleted)"),
# so the scripts use plain pkill (matches the process name, not the command line).
# ---- rendezvous --------------------------------------------------------------------------
log "restarting bwf-rendezvous"
sh_ bwf-rv 'pkill bwf-rendezvous; for i in 1 2 3 4 5 6; do pgrep bwf-rendezvous >/dev/null || break; sleep 0.5; done; pkill -9 bwf-rendezvous; setsid nohup bwf-rendezvous --http :8080 >/tmp/bwf-rv.log 2>&1 </dev/null & sleep 1; pgrep bwf-rendezvous >/dev/null' \
  || { echo "rendezvous did not start" >&2; exit 2; }
for b in bwf-box-a bwf-box-b; do   # the name resolves to v4 and v6, like a real rendezvous host
  sh_ $b "grep -q ' $RV_NAME\$' /etc/hosts || printf '%s %s\n%s %s\n' ${ADDR4[bwf-rv]} $RV_NAME ${ADDR6[bwf-rv]} $RV_NAME | doas tee -a /etc/hosts >/dev/null"
  sh_ $b "printf '%s' '$STATE_PY' > /tmp/bwf-state.py"
done

# ---- per-row helpers -----------------------------------------------------------------------
start_box() { # box name [manual-endpoint] : fresh data dir, daemon up, display name set
  local b=$1 n=$2 manual=${3:-} env=""
  [[ $FAST == 1 ]] && env="BWF_TEST_FAST_TIMERS=1"
  sh_ "$b" "pkill bwfd; sleep 0.5; rm -rf $DATA; mkdir -p $DATA
    $env setsid nohup bwfd --data $DATA --rendezvous $RV_URL --udp-port $PORT --log-level debug >/home/alpine/bwfd.log 2>&1 </dev/null &
    for i in \$(seq 20); do bwf --data $DATA status >/dev/null 2>&1 && exit 0; sleep 0.5; done; exit 1" || return 1
  bwfc "$b" settings --display-name "$n" >/dev/null || return 1
  if [[ -n $manual ]]; then bwfc "$b" settings --manual-endpoint "$manual" >/dev/null || return 1; fi
}

state() { sh_ "$1" "bwf --data $DATA status --json | python3 /tmp/bwf-state.py" 2>/dev/null || printf "error\t0\t\t\n"; }

pair() { # invite on a, accept on b, no manual endpoint
  local inv
  inv=$(bwfc bwf-box-a invite --quota 1G | awk 'NF==1 && length($1)>40 {print $1; exit}')
  [[ -n $inv ]] || { echo "no invite produced" >&2; return 1; }
  # via stdin so the invite never shows in a process list
  printf '%s\n' "$inv" | sh_ bwf-box-b "bwf --data $DATA accept - --quota 1G --no-wait" >/dev/null || return 1
}

# wait_connected SECS : both boxes report "connected"; sets CONN_A/CONN_B/WAITED
wait_connected() {
  local limit=$1 t0=$SECONDS sa sb
  while :; do
    sa=$(state bwf-box-a); sb=$(state bwf-box-b)
    if [[ ${sa%%$'\t'*} == connected && ${sb%%$'\t'*} == connected ]]; then
      WAITED=$((SECONDS - t0)); return 0
    fi
    (( SECONDS - t0 >= limit )) && { WAITED=$((SECONDS - t0)); return 1; }
    sleep 5
  done
}

# collect_diag ROW : gather diagnostics from both boxes into $RESULTS/ROW.diag, echo it
collect_diag() {
  local row=$1 f="$RESULTS/$1.diag" b
  : >"$f"
  for b in bwf-box-a bwf-box-b; do
    {
      echo "== $b status"
      sh_ $b "bwf --data $DATA status --json | python3 /tmp/bwf-state.py"
      echo "== $b partner"; sh_ $b "bwf --data $DATA status --json" | python3 -c '
import sys,json
for p in json.load(sys.stdin).get("partners",[]): print(p.get("name"),p.get("connection"),p.get("endpoint",""),p.get("last_error",""))'
      echo "== $b diagnose"; bwfc $b diagnose
    } >>"$f" 2>&1
    sh_ $b "cat /home/alpine/bwfd.log" >"$RESULTS/$row.$b.log" 2>&1
  done
  cat "$f"
}

declare -a SUM_NAME SUM_RESULT SUM_VERDICT SUM_NOTE
record() { SUM_NAME+=("$1"); SUM_RESULT+=("$2"); SUM_VERDICT+=("$3"); SUM_NOTE+=("$4"); }

# boxes_with DIAG PATTERN : how many boxes' status lines (connection<TAB>handshake<TAB>endpoint
# <TAB>last_error, the line after "== bwf-box-X status") match PATTERN (grep -E)
boxes_with() { grep -A1 -E '^== bwf-box-[ab] status$' "$1" | grep -cE "$2"; }

# first diagnostic line worth showing in the table
diag_line() { grep -iE "could not connect|carrier|forward|restrictive|unsupported|cannot" "$1" | head -1 | sed 's/^[^\t]*\t[^\t]*\t[^\t]*\t//' | cut -c1-110; }

# ---- connectivity rows -----------------------------------------------------------------------
# run_row NAME MODE_A MODE_B EXPECT [B_MANUAL]   (modes may carry --no-ipv6;
#   EXPECT: connect|connect-v6|no-connect|either; B_MANUAL: box b's manual endpoint, which box a
#   must then be connected to)
run_row() {
  local name=$1 ma=$2 mb=$3 expect=$4 bmanual=${5:-} result verdict note=""
  log "row $name: a=$ma b=$mb (expect $expect)"
  # shellcheck disable=SC2086  # modes are "<mode>" or "<mode> --no-ipv6"
  "$LAB_DIR/nat-mode.sh" a $ma >/dev/null && "$LAB_DIR/nat-mode.sh" b $mb >/dev/null \
    || { record "$name" ERROR FAIL "nat-mode.sh failed"; return; }
  if ! { start_box bwf-box-a alice && start_box bwf-box-b bob "$bmanual" && pair; }; then
    record "$name" ERROR FAIL "could not start daemons / pair"; return
  fi
  if wait_connected "$DEADLINE"; then result="connected (${WAITED}s)"; else result="not connected"; fi
  collect_diag "$name" >/dev/null
  local diag="$RESULTS/$name.diag"
  case $expect in
    connect|connect-v6)
      [[ $result == connected* ]] && verdict=PASS || verdict=FAIL
      # connect-v6: both boxes must see the partner at an IPv6 address ("[addr]:port")
      if [[ $verdict == PASS && $expect == connect-v6 ]] && (( $(boxes_with "$diag" $'^connected\t[0-9]+\t\\[') != 2 )); then
        verdict=FAIL; note="connected, but not over IPv6"
      fi
      # with a manual endpoint on b: a must be connected to b exactly there
      if [[ $verdict == PASS && -n $bmanual ]]; then
        local epa; epa=$(state bwf-box-a | cut -f3)
        if [[ $epa != "$bmanual" ]]; then verdict=FAIL; note="a reaches b at '$epa', not at the manual endpoint $bmanual"
        else note="a reaches b at its manual endpoint $bmanual"; fi
      fi ;;
    no-connect)
      if [[ $result == connected* ]]; then verdict=FAIL; note="connected but must not"
      # both boxes gave up, each with the "not supported" explanation that names the fix
      elif (( $(boxes_with "$diag" $'^disconnected\t.*'"($DIAG_UNSUPPORTED).*($DIAG_FORWARD)") == 2 )); then verdict=PASS
      else verdict=FAIL; note="not both boxes disconnected with /$DIAG_UNSUPPORTED/ and /$DIAG_FORWARD/"; fi ;;
    either)
      if [[ $result == connected* ]]; then verdict=PASS
      # a box gave up and tells one side to forward a port
      elif (( $(boxes_with "$diag" $'^disconnected\t.*'"$DIAG_FORWARD") >= 1 )); then verdict=PASS
      else verdict=FAIL; note="not connected and no diagnostic matching /$DIAG_FORWARD/"; fi ;;
  esac
  [[ $result == connected* ]] || note=${note:-$(diag_line "$diag")}
  record "$name" "$result" "$verdict" "$note"
}

# ---- address-change rows -------------------------------------------------------------------
# run_change NAME WHICH   (WHICH: a|both)
run_change() {
  local name=$1 which=$2 verdict note="" result ta tb sa sb
  log "row $name: cone/cone no-v6, change $which's public address after connect"
  "$LAB_DIR/nat-mode.sh" both cone --no-ipv6 >/dev/null || { record "$name" ERROR FAIL "nat-mode.sh failed"; return; }
  if ! { start_box bwf-box-a alice && start_box bwf-box-b bob && pair; }; then
    record "$name" ERROR FAIL "could not start daemons / pair"; return
  fi
  if ! wait_connected "$DEADLINE"; then
    collect_diag "$name" >/dev/null
    record "$name" "not connected" FAIL "never connected before the change: $(diag_line "$RESULTS/$name.diag")"; return
  fi
  "$LAB_DIR/wan-addr.sh" "$which" change >/dev/null || { record "$name" ERROR FAIL "wan-addr.sh failed"; return; }
  ta=$(sh_ bwf-box-a 'date +%s'); tb=$(sh_ bwf-box-b 'date +%s')   # each box's own clock
  local t0=$SECONDS ok=0
  while (( SECONDS - t0 < RECOVER_DEADLINE )); do
    sa=$(state bwf-box-a); sb=$(state bwf-box-b)
    IFS=$'\t' read -r ca ha _ <<<"$sa"; IFS=$'\t' read -r cb hb _ <<<"$sb"
    if [[ $ca == connected && $cb == connected && ${ha:-0} -gt $ta && ${hb:-0} -gt $tb ]]; then ok=1; break; fi
    sleep 5
  done
  collect_diag "$name" >/dev/null
  if (( ok )); then result="recovered ($((SECONDS - t0))s)"; verdict=PASS
  else result="no new handshake"; verdict=FAIL; note=$(diag_line "$RESULTS/$name.diag"); fi
  "$LAB_DIR/wan-addr.sh" both revert >/dev/null
  record "$name" "$result" "$verdict" "$note"
}

for row in "${ROWS[@]}"; do
  case $row in
    # IPv6 is off on the IPv4 rows: with it on, the boxes would connect over IPv6 and the
    # row would not test what it names.
    cone-cone)     run_row cone-cone     "cone --no-ipv6" "cone --no-ipv6" connect ;;
    fwd-sym)       run_row fwd-sym       "symmetric --no-ipv6" "forward --no-ipv6" connect "${ADDR4[bwf-router-b]}:51820" ;;
    v6-only)       run_row v6-only       symmetric symmetric connect-v6 ;;
    sym-cone-nov6) run_row sym-cone-nov6 "symmetric --no-ipv6" "cone --no-ipv6" either ;;
    cgnat-cgnat)   run_row cgnat-cgnat   cgnat cgnat no-connect ;;
    addr-single)   run_change addr-single a ;;
    addr-both)     run_change addr-both both ;;
    *) echo "unknown row $row (have: ${ALL_ROWS[*]})" >&2; exit 2 ;;
  esac
done

# ---- summary ---------------------------------------------------------------------------------
echo
printf '%-15s %-22s %-8s %s\n' ROW RESULT VERDICT NOTE
rc=0
for i in "${!SUM_NAME[@]}"; do
  printf '%-15s %-22s %-8s %s\n' "${SUM_NAME[i]}" "${SUM_RESULT[i]}" "${SUM_VERDICT[i]}" "${SUM_NOTE[i]}"
  [[ ${SUM_VERDICT[i]} == PASS ]] || rc=1
done
echo
echo "details: $RESULTS"
exit $rc
