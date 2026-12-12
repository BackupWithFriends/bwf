#!/usr/bin/env bash
# scripts/test.sh: the project's test routine (docs/dev/testing.md).
#
#   scripts/test.sh quick [-run REGEX] [PACKAGE...]
#       In-between runs: no -race. Without packages, runs ./internal/...,
#       ./cmd/... and ./test/packaging and, at the same time, ./test/e2e
#       (its tests run in parallel). With packages, runs only those (the
#       affected ones).
#   scripts/test.sh full
#       The final gate, once at the end: gofmt, go vet (also for darwin
#       and windows, and the container tests), go mod tidy -diff, the
#       tools module (gofmt, vet, test), shellcheck, the CGO_ENABLED=0
#       release builds, the go list -deps check, -race on every package
#       but netsim (e2e at the same time as the rest), then netsim with
#       -race.
#   scripts/test.sh netsim [-run REGEX]
#       The network-namespace suite alone (no -race unless RACE=1).
#   scripts/test.sh container [-run REGEX]
#       The container tests (test/container, build tag container): the
#       acceptance test from the user guide's commands and the package
#       test. Needs podman (or BWF_CONTAINER_ENGINE) and the network for
#       image and package pulls; builds what it needs with
#       scripts/release.sh. Not part of full.
#
# Environment:
#   BWF_RESTIC  restic 0.18+ for the tests that run it; default: the
#               repository's .cache/restic/restic if it exists.
#   RACE=1      quick and netsim: add -race.
#   PARALLEL=N  go test -parallel N for every package (default: each
#               package's own: 8 for e2e and internal/daemon, 4 under
#               -race; never more than 8 on a shared host).
#   PKGP=N      go test -p N: packages tested at once besides e2e
#               (default 4).
#
# Every run uses -count=1. The exit status is non-zero if any step fails;
# all steps of the full gate run even after a failure, and a summary
# lists each one with its time.

# The step functions run through step() and trap, which shellcheck does
# not follow.
# shellcheck disable=SC2329
set -u
ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT" || exit 2

if [ -z "${BWF_RESTIC:-}" ] && [ -x "$ROOT/.cache/restic/restic" ]; then
	export BWF_RESTIC="$ROOT/.cache/restic/restic"
fi

PKGP=${PKGP:-4}
PAR=()
[ -n "${PARALLEL:-}" ] && PAR=(-parallel "$PARALLEL")

LOGDIR=$(mktemp -d "${TMPDIR:-/tmp}/bwf-test.XXXXXX")
E2E_PID=
# On exit or interrupt, stop a background e2e run (go test and the test
# binary it started) and remove the logs.
cleanup() {
	if [ -n "$E2E_PID" ] && kill -0 "$E2E_PID" 2>/dev/null; then
		pkill -TERM -P "$E2E_PID" 2>/dev/null
		kill -TERM "$E2E_PID" 2>/dev/null
		wait "$E2E_PID" 2>/dev/null
	fi
	rm -rf "$LOGDIR"
}
trap cleanup EXIT
trap 'exit 130' INT TERM
SUMMARY=()
FAILED=0

now() { date +%s; }

# step NAME CMD...: runs a command, records its time and result.
step() {
	local name=$1
	shift
	local t0 rc
	t0=$(now)
	printf '\n=== %s\n' "$name"
	"$@"
	rc=$?
	local dt=$(($(now) - t0))
	if [ $rc -eq 0 ]; then
		SUMMARY+=("ok    ${dt}s  $name")
	else
		SUMMARY+=("FAIL  ${dt}s  $name (exit $rc)")
		FAILED=1
	fi
	return "$rc"
}

summary() {
	printf '\n=== summary\n'
	printf '%s\n' "${SUMMARY[@]}"
	if [ $FAILED -ne 0 ]; then
		echo "FAIL"
	else
		echo "PASS"
	fi
}

# units_and_e2e FLAGS...: go test on ./internal/... and ./cmd/... while
# ./test/e2e runs at the same time in a second go test (it is the longest
# package; started first, it is the whole run's critical path). The e2e
# output is printed when both are done.
units_and_e2e() {
	local e2elog="$LOGDIR/e2e.log" t0 rc_e2e rc_units
	t0=$(now)
	go test -count=1 -timeout 60m "${PAR[@]}" "$@" ./test/e2e >"$e2elog" 2>&1 &
	E2E_PID=$!
	go test -count=1 -timeout 30m -p "$PKGP" "${PAR[@]}" "$@" ./internal/... ./cmd/... ./test/packaging
	rc_units=$?
	SUMMARY+=("$([ $rc_units -eq 0 ] && echo 'ok  ' || echo 'FAIL')  $(($(now) - t0))s  units: go test $* ./internal/... ./cmd/... ./test/packaging")
	wait "$E2E_PID"
	rc_e2e=$?
	E2E_PID=
	printf '\n--- test/e2e\n'
	cat "$e2elog"
	SUMMARY+=("$([ $rc_e2e -eq 0 ] && echo 'ok  ' || echo 'FAIL')  $(($(now) - t0))s  e2e: go test $* ./test/e2e")
	[ $rc_units -eq 0 ] && [ $rc_e2e -eq 0 ]
}

gofmt_check() {
	local out
	out=$(gofmt -l cmd internal test tools)
	[ -z "$out" ] && return 0
	echo "gofmt would change:"
	echo "$out"
	return 1
}

vet_all() {
	local rc=0 notray
	go vet ./... || rc=1
	# bwf-tray needs cgo on darwin (systray), so darwin vets the rest.
	notray=$(go list ./... | grep -v '/cmd/bwf-tray$')
	# shellcheck disable=SC2086
	CGO_ENABLED=0 GOOS=darwin go vet $notray || rc=1
	CGO_ENABLED=0 GOOS=windows go vet ./... || rc=1
	# The container tests build only with their tag.
	go vet -tags container ./test/container || rc=1
	return "$rc"
}

# tools_module: the release tools (tools/, a module of its own, standard
# library only).
tools_module() {
	(cd tools && go vet ./... && go test -count=1 ./...)
}

# Lint with shellcheck: the release script, the build scripts run in containers,
# the macOS scripts and the Debian maintainer scripts (shellcheck_all).
shellcheck_all() {
	if ! command -v shellcheck >/dev/null; then
		echo "shellcheck is not installed: skipped"
		return 0
	fi
	shellcheck scripts/*.sh packaging/build/*.sh packaging/macos/*.sh packaging/macos/postinstall packaging/macos/preinstall \
		packaging/macos/system-preinstall packaging/macos/system-postinstall test/macsvc/*.sh \
		packaging/deb/postinst packaging/deb/prerm packaging/deb/postrm website/build.sh
}

# The website: the docs pages build, with no broken link (website/build.sh).
website_build() {
	if ! command -v hugo >/dev/null; then
		echo "hugo is not installed: skipped"
		return 0
	fi
	local out
	out=$(mktemp -d)
	website/build.sh "$out" && rm -rf "$out"
}

builds() {
	local out="$LOGDIR/bin" rc=0 target goos goarch cmd
	for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64; do
		goos=${target%/*}
		goarch=${target#*/}
		for cmd in bwfd bwf; do
			echo "build $cmd $goos/$goarch"
			CGO_ENABLED=0 GOOS=$goos GOARCH=$goarch go build -o "$out/$goos-$goarch/$cmd" "./cmd/$cmd" || rc=1
		done
	done
	for target in linux/amd64 linux/arm64 windows/amd64 windows/arm64; do
		goos=${target%/*}
		goarch=${target#*/}
		echo "build bwf-tray $goos/$goarch"
		CGO_ENABLED=0 GOOS=$goos GOARCH=$goarch go build -o "$out/$goos-$goarch/bwf-tray" ./cmd/bwf-tray || rc=1
	done
	return "$rc"
}

deps_check() {
	local rc=0 goos cmd deps bad
	for goos in linux darwin windows; do
		for cmd in bwfd bwf; do
			deps=$(CGO_ENABLED=0 GOOS=$goos go list -deps "./cmd/$cmd") || {
				rc=1
				continue
			}
			for bad in fyne.io/systray github.com/godbus/dbus github.com/backupwithfriends/bwf/internal/tray; do
				if grep -q "^$bad" <<<"$deps"; then
					echo "$cmd on $goos links $bad"
					rc=1
				fi
			done
		done
	done
	[ "$rc" -eq 0 ] && echo "bwfd and bwf link no systray, godbus or internal/tray (linux, darwin, windows)"
	return "$rc"
}

race_all() {
	# Everything but netsim, which runs on its own afterwards. e2e runs at
	# the same time as the rest (units_and_e2e).
	local others
	# test/macsvc and test/winsvc/runas are helpers run on a macOS or
	# Windows CI runner (no tests of their own here).
	others=$(go list ./... | grep -v -e '/test/netsim$' -e '/test/e2e$' -e '/test/packaging$' -e '/test/macsvc$' -e '/test/winsvc/runas$' -e '/internal/' -e '/cmd/')
	if [ -n "$others" ]; then
		echo "packages outside internal, cmd, test/packaging and test/e2e: $others" >&2
		return 1
	fi
	units_and_e2e -race
}

usage() {
	sed -n '2,38p' "$0" | sed 's/^# \{0,1\}//'
	exit 2
}

mode=${1:-}
[ -n "$mode" ] || usage
shift

RUN=()
if [ "${1:-}" = "-run" ]; then
	[ $# -ge 2 ] || usage
	RUN=(-run "$2")
	shift 2
fi
RACEFLAG=()
[ "${RACE:-}" = "1" ] && RACEFLAG=(-race)

echo "bwf tests: mode $mode, BWF_RESTIC=${BWF_RESTIC:-unset}, $(go version)"

case "$mode" in
quick)
	if [ $# -gt 0 ]; then
		step "go test ${RACEFLAG[*]} ${RUN[*]} $*" go test -count=1 -timeout 60m -p "$PKGP" "${PAR[@]}" "${RACEFLAG[@]}" "${RUN[@]}" "$@"
	else
		units_and_e2e "${RACEFLAG[@]}" "${RUN[@]}" || FAILED=1
	fi
	;;
full)
	[ $# -eq 0 ] && [ ${#RUN[@]} -eq 0 ] || usage
	step "gofmt -l" gofmt_check
	step "go vet (linux, darwin, windows)" vet_all
	step "go mod tidy -diff" go mod tidy -diff
	step "tools module: vet and test" tools_module
	step "shellcheck" shellcheck_all
	step "website: docs pages and links" website_build
	step "CGO_ENABLED=0 builds" builds
	step "go list -deps: no tray libraries in bwfd and bwf" deps_check
	race_all || FAILED=1
	step "netsim -race" go test -tags netsim -count=1 -race -timeout 40m "${PAR[@]}" ./test/netsim
	;;
netsim)
	[ $# -eq 0 ] || usage
	step "netsim ${RACEFLAG[*]} ${RUN[*]}" go test -tags netsim -count=1 -timeout 40m "${PAR[@]}" "${RACEFLAG[@]}" "${RUN[@]}" ./test/netsim
	;;
container)
	[ $# -eq 0 ] || usage
	step "container ${RUN[*]}" go test -tags container -count=1 -timeout 90m -v "${RUN[@]}" ./test/container
	;;
*)
	usage
	;;
esac

summary
exit $FAILED
