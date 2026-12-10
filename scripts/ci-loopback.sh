#!/bin/sh
# ci-loopback.sh: on macOS, adds the loopback addresses the tests use
# (internal/testnet, AliasPool: 127.100.0.1 to 127.100.0.200) as aliases
# of lo0. macOS has only 127.0.0.1 there; Linux and Windows route all of
# 127.0.0.0/8 to loopback, so elsewhere it does nothing. Needs sudo; for
# CI runners and a developer's Mac. The aliases last until the next boot
# (sudo ifconfig lo0 -alias ADDR removes one).
set -eu
[ "$(uname -s)" = Darwin ] || exit 0
i=1
while [ "$i" -le 200 ]; do
	sudo ifconfig lo0 alias "127.100.0.$i" up
	i=$((i + 1))
done
echo "lo0: 127.100.0.1-127.100.0.200 added"
