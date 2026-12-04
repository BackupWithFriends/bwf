#!/usr/bin/env bash
# punch-test.sh - IPv4 cone<->cone UDP hole-punch check between bwf-box-a and bwf-box-b.
# Usage: ./punch-test.sh [runs=3] [skew_seconds=0.5]   (B starts 'skew' s before A, the worst case)
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
runs=${1:-3}; skew=${2:-0.5}
S=(ssh -F "$SSH_CONFIG" -o BatchMode=yes)
PY='import socket,sys,time
peer=(sys.argv[1],41820);tag=sys.argv[2]
s=socket.socket(socket.AF_INET,socket.SOCK_DGRAM);s.bind(("0.0.0.0",41820));s.settimeout(0.2)
end=time.time()+6;got=None
while time.time()<end and not got:
    s.sendto(("PUNCH from "+tag).encode(),peer)
    try:
        d,a=s.recvfrom(100);got=(d,a)
    except socket.timeout: pass
for _ in range(3): s.sendto(b"PUNCH from "+tag.encode(),peer)
print(tag,"received",got if got else "NOTHING")'
fail=0
for i in $(seq "$runs"); do
  for r in bwf-router-a bwf-router-b; do "${S[@]}" $r 'doas conntrack -F >/dev/null 2>&1 || true'; done
  "${S[@]}" bwf-box-b "python3 -c '$PY' ${ADDR4[bwf-router-a]} B" >/tmp/bwf-pb.$$ 2>&1 &
  pb=$!; sleep "$skew"
  "${S[@]}" bwf-box-a "python3 -c '$PY' ${ADDR4[bwf-router-b]} A" >/tmp/bwf-pa.$$ 2>&1 || true
  wait $pb || true
  echo "run $i: $(cat /tmp/bwf-pa.$$) | $(cat /tmp/bwf-pb.$$)"
  grep -q NOTHING /tmp/bwf-pa.$$ /tmp/bwf-pb.$$ && fail=1
done
rm -f /tmp/bwf-pa.$$ /tmp/bwf-pb.$$
exit $fail
