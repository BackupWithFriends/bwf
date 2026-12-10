# Running the tests

`scripts/test.sh` is the routine. It has four modes:

| mode | what it runs | when |
|---|---|---|
| `scripts/test.sh quick [-run REGEX] [PACKAGE...]` | no `-race`: `go test ./internal/... ./cmd/... ./test/packaging` and, at the same time, `./test/e2e` (whose tests run in parallel); with packages, only those | between changes, for the affected tests |
| `scripts/test.sh full` | `gofmt -l` (also `tools`); `go vet` for linux, darwin (every package but `cmd/bwf-tray`, which needs cgo there) and windows, and of `test/container` with its tag; `go mod tidy -diff`; the `tools` module's `go vet` and `go test`; `shellcheck` on `scripts/*.sh`, `packaging/build/*.sh`, the macOS scripts and the Debian maintainer scripts (skipped with a message when `shellcheck` is missing); `CGO_ENABLED=0` builds of `bwfd` and `bwf` for linux amd64/arm64, darwin amd64/arm64 and windows amd64/arm64 and of `bwf-tray` for linux and windows amd64/arm64 (the release matrix); `go list -deps` showing that `bwfd` and `bwf` link no systray, godbus or `internal/tray`; `go test -race` on every package (e2e at the same time as the rest); then the netsim suite with `-race` | once, as the final gate |
| `scripts/test.sh netsim [-run REGEX]` | `go test -tags netsim ./test/netsim` | when the network code changed |
| `scripts/test.sh container [-run REGEX]` | `go test -tags container -count=1 -timeout 90m ./test/container`: the M8 acceptance test and the package test (below) | when packaging, the images or the user guide's commands changed; once at the end of a release, next to `full`. Not part of `full`: it needs podman and the network |

Every run uses `-count=1`. `full` runs all its steps even after a failure
and ends with a summary of each step and its time.

Environment:

- `BWF_RESTIC`: restic 0.18 or newer. The script defaults it to the
  repository's `.cache/restic/restic` if that exists; without restic the
  tests that need it skip.
- `RACE=1`: `quick` and `netsim` with `-race`.
- `PARALLEL=N`: `go test -parallel N` for every package. Without it each
  package uses its own default (below).
- `PKGP=N`: `go test -p N`, how many packages besides e2e run at once
  (default 4).

The routine (also in `DECISIONS.md`, "Test environment"): run without
`-race`, and only the affected tests, between changes; run the full gate
with `-race` once at the end. A flaky test is investigated to its cause:
never weaken an assertion or lengthen a product timeout to make it pass.

## Container tests

`test/container` (build tag `container`) holds the tests that need a
container engine (contracts §27.15.3, §27.15.4):

- **The acceptance test** follows the user guide's own commands: every
  command it runs is a line of a fenced `sh` block of
  `docs/user-guide.md` (or `docs/self-hosting.md` for the rendezvous),
  after a fixed table of substitutions (unique names, engine-chosen host
  ports, the test's network and rendezvous). A guide that no longer
  contains such a line fails the test, naming the line.
  `TestAcceptance` runs two boxes and a rendezvous on an `--internal`
  network: pairing, a backup set, its mirror, a check that the friend's
  volume holds nothing readable, and a byte-identical restore.
  `TestAcceptanceHostNetwork` runs the host-networking commands (each box
  with a loopback address of its own from `internal/testnet` for its web
  UI and forwarder; the rendezvous on the machine's outbound address,
  because a box never installs a partner address on loopback).
  `TestImageArbitraryUser` runs the image as another user.
- **The package test** installs the `.deb` and the `.rpm` in systemd
  containers made from the pinned release base images and checks the box
  service, the system socket and its group, the sign-in link's account
  check, the bundled restic, the read-all drop-in, restores, `systemd-analyze`,
  the user unit, reinstall and removal, and the removal's note on the kept
  `/var/lib/bwf` (printed only while it exists).

`TestMain` builds what the selected tests need with `scripts/release.sh`
(the images, the `.deb` and the `.rpm` for this machine's architecture)
unless `BWF_TEST_DIST_DIR` names a `dist/VERSION` directory a release run
already made. Other variables: `BWF_CONTAINER_ENGINE` (default `podman`),
`BWF_CT_PREFIX` (default `bwf-ct-`: every container, network, volume and
image the tests make is named with it and removed at the end, also after
a failure), and `BWF_USER_GUIDE` (a draft of the user guide to run
instead of `docs/user-guide.md`). The containers have no internet access;
only the image builds download base images and packages.

## Parallel tests

`test/e2e` and `internal/daemon` run their tests in parallel. Every
top-level test calls `t.Parallel()` unless a comment above it says why it
cannot. Go runs the serial tests of a package first, alone, and then the
parallel ones together.

How many run at once: each package's `TestMain` sets `-test.parallel` when
the command line does not give `-parallel` (`testnet.SetDefaultParallel`).
Go's own default is GOMAXPROCS, too many for tests that each run several
daemons and restic on a shared host. The defaults:

| package | without `-race` | with `-race` |
|---|---|---|
| `test/e2e` | 8 | 4 |
| `internal/daemon` | 8 | 4 |

(Measured below. Do not raise the default above 8 on a shared host.)

### What a parallel test must not do

- `t.Setenv`, `t.Chdir`, or anything else that changes the process
  (Go refuses `t.Setenv` in a parallel test anyway).
- Write a package variable (`forwarderRetry`, `storage.MinPurgeHold`, ...).
  `test/e2e`'s `TestMain` lowers `storage.MinPurgeHold` once, before any
  test runs.
- Use a fixed address or port. See below.
- Look at process-wide facts that other tests change, such as every
  restic child of the test process (`TestBackupSecrets` stays serial for
  that reason).

Restic: the e2e helpers pass the restic path to each daemon as
`daemon.Config.ResticPath` (bwfd's `--restic`), and `TestMain` sets
`BWF_RESTIC` for the whole process if it is not set, so that daemons
started without the field find the same restic.

### Addresses and ports

Every listener in the tests is either on port 0 (the kernel picks it and
the code reports the bound port: the rendezvous and its echo servers,
`httptest` servers, UDP tunnel ports, the web UI with `WebAddr:
"127.0.0.1:0"`, the fake SMTP and webhook servers, the fake ACME CA) or
on a loopback address of the test's own from `internal/testnet`.

`testnet.Addr(t)` returns a random address in 127.100.0.0 to
127.254.255.255 and holds it until the test ends by listening on it at
TCP port 30999 (`testnet.LockPort`). Every allocator, in every process,
must bind that port before it hands the address out, so no two tests,
and no two test runs, ever hold the same address. Linux and Windows
route all of 127.0.0.0/8 to loopback. macOS has only 127.0.0.1 on `lo0`:
there `Addr` takes a free address of the alias pool 127.100.0.1 to
127.100.0.200, which `scripts/ci-loopback.sh` adds (`sudo ifconfig lo0
alias`, until the next boot; CI and os-debug run it), and the tests skip
when the pool is missing. Test sockets on macOS go under `/tmp`
(`shortSocketDir`): `$TMPDIR` there is too long for the 104-byte limit.

Where it is used:

- Forwarders. Every state allocates forwarder ports from 8431, and a
  pairing's port is fixed before the forwarder binds it, so two boxes on
  one address collide: the second forwarder cannot listen (it retries
  every 30 s) and a test's restic can reach another box's forwarder.
  The harnesses (`startBox` in `test/e2e`, `newBox` in `internal/daemon`)
  give every box a forwarder bind of its own; `world.loopbackAddr(n)`
  names the e2e helpers' n-th address of a test.
- The web UI of the `bwfd` process in `TestWebACMEThroughBwfd`, whose
  address the fake CA must know before bwfd starts: port 8420 on a claimed
  address (a port taken from a closed `127.0.0.1:0` listener could be
  taken by a parallel test first).

At the end of every e2e test the harness checks the daemons' logs for
"address already in use" and fails the test if any listener met a taken
address: a collision is otherwise silent (the forwarder and the web UI
retry quietly). A test that occupies a port on purpose sets
`world.allowListenErrors`.

The netsim suite runs in its own user, network and mount namespaces, so
it shares no address with the host or with an e2e run at the same time.

## Timings

Measured on the development host (24 CPUs, shared with other work),
restic 0.18, Go 1.27.4. "Before" is the serial run at the commit before
this change.

| Run | Before (serial) | After (parallel) |
|---|---|---|
| `test/e2e` without `-race` | not measured (about 20 min) | 284–326 s |
| `test/e2e` with `-race` | 1337–2048 s | 545 s |
| `internal/...` and `cmd/...` with `-race` | about 9 min (`internal/daemon` 300–540 s) | 192 s (`internal/daemon` 166 s) |
| netsim with `-race` | 300–490 s (without `-race`) | 517 s |
| Full gate (`scripts/test.sh full`) | about 50–60 min | about 18 min |

The before numbers come from the full runs recorded for M7 through laptop
app slice 2 (`DECISIONS.md`). The after numbers are from the run that
landed this change. A workflow that ran the full suite three to five times
now spends minutes rather than hours on it.

## bwf doctor

`bwf doctor` (contracts §28.7) is a check you can run by hand and a test
step: it exits 0 for a new, unenrolled device (its lines are TODO, not
FAIL) and 1 when a check fails, so a smoke script can run it as it is
(`scripts/windows-smoke.ps1`, §28.8). `--json` prints the report for a
program to read. Its tests: `TestDoctorDevice`, `TestDoctorBox`,
`TestDoctorDeadline` and `TestHowReached` in `internal/daemon` (they use
a fake restic and set `doctorFree` and `doctorStat` to make the disk
and the file system checks exact), `TestDoctorOutput`,
`TestDoctorNotRunning`, `TestDoctorJSON` and `TestDoctorWebProbe` in
`cmd/bwf` (system calls come in through `doctorHooks`, so another
operating system can be tested on this one), `TestFree` in
`internal/diskfree` and `TestDiagnosticsChecklist` in `internal/web`.

## CI (GitHub Actions)

Three workflows (contracts §28.8), each run only for the work it tests
(DECISIONS.md, "Owner decision: CI only for the work being tested
(2026-12-10)"): Windows minutes count 2x and macOS minutes 10x on a
private repository.

| Workflow | Runs on | When |
|---|---|---|
| `ci.yml` | `ubuntu-latest` | every push (but `wip/` branches) and pull request that changes more than documentation (`docs/**`, `**/*.md`); a `v*` tag; by hand |
| `windows.yml` | `windows-latest` (the MSIs built on `ubuntu-latest`) | a push or pull request that changes Windows code (the `paths` list in the file: `*_windows.go`, `internal/tray`, `cmd/bwf-tray`, bwfd's service and firewall files, `packaging/windows`, the MSI build, `test/winsvc`, `go.mod`, ...); a `v*` tag; by hand |
| `macos.yml` | `macos-latest` | a push or pull request that changes macOS code (`*_darwin.go`, the `unix`-constrained files, `internal/tray`, `cmd/bwf-tray`, `internal/launchd`, `packaging/macos`, `test/macsvc`, `go.mod`, ...); a `v*` tag; by hand |

GitHub does not apply path filters to tag pushes, so a `v*` tag runs all
three. **A change to shared code (`internal/daemon`, `internal/storage`,
`cmd/bwf`, ...) does not run Windows or macOS**: a regression there shows
at the next Windows or macOS change, a run by hand, or the release. When a
change is risky for those systems (files, paths, processes, sockets,
anything `runtime.GOOS` decides), run them by hand on the branch:

```sh
gh workflow run windows.yml --ref BRANCH
gh workflow run macos.yml --ref BRANCH
```

(`gh workflow run` needs the workflow file on the default branch.) The
release checklist runs both on the release commit (docs/dev/releasing.md).

- **`ci.yml` `test`**: fetches the pinned restic with
  `scripts/ci-restic.sh OS ARCH DIR` (checksum from
  `packaging/restic/restic-0.18.1.sha256`) and sets `BWF_RESTIC` (as do
  the other two); checks `gofmt` and `go mod tidy -diff`, runs
  `go vet ./...` and `RACE=1 PARALLEL=4 scripts/test.sh quick`.
- **`macos.yml` `test`**: `go vet` and `go test -race` on the packages
  with OS-specific code (the "OS list" in the workflow's `OS_PKGS`), plus
  the quick server packages (storage, tunnel, netstack, scrub, retention,
  browse) and `internal/launchd`, then adds the loopback aliases and runs
  `./internal/daemon/...` without `-race` (about two minutes; since
  2026-12-10).
- **`windows.yml` `test`**: `go vet` on the OS list, then every package
  (`./internal/... ./cmd/...`) without `-race`, required (since
  2026-12-10; the daemon step was informational before).
- **`os-debug`** (by hand only): `gh workflow run os-debug.yml --ref
  BRANCH -f os=windows-latest -f pkgs=... -f run=REGEX` runs chosen
  tests on one system and uploads the log. Push work in progress to a
  `wip/` branch: those branches start none of the three workflows.
- **`windows-smoke`** (`windows.yml`, after `test`): builds `bwfd.exe`,
  `bwf.exe` and `bwf-tray.exe` with `CGO_ENABLED=0`, puts `restic.exe` next to them,
  starts `bwfd --mode client` in a temporary data directory, waits for
  `bwf status`, checks `bwf doctor --json` (role `device`, the API's name
  for a client; `restic` ok and bundled, `link` todo, no FAIL) and
  `bwf web`, then stops it with `bwf-tray --stop-bwfd`. On failure it
  uploads the `bwfd` output and `bwfd.log` (a setup token is in it; no
  password was set, and the machine is thrown away).
- **`windows-service`** (`windows.yml`, whenever it runs but for a pull
  request, whose branch push has run it; informational): builds both
  MSIs with `scripts/release.sh` and installs, upgrades and removes them
  on a Windows runner (`test/winsvc/windows-service.ps1`, contracts
  §35.10).
- **`macos-service`** (`macos.yml`, whenever it runs but for a pull
  request; informational until it has passed once): builds both macOS
  packages on a macOS runner and installs and checks the system one (`test/macsvc/macos-service.sh`,
  contracts §35.10). By hand on a `wip/` branch: `os-debug` with
  `-f os=macos-latest -f pkgs=./test/macsvc/...` runs the same as
  `TestMacOSService`, with every log in the test output.
- **A failed Windows step:** open the step in the run's log. A `go test`
  failure names the test; reproduce what you can on Linux with
  `GOOS=windows CGO_ENABLED=0 go test -c -o /dev/null PKG`, which compiles
  the tests but does not run them. A smoke failure comes with the uploaded
  logs. Actions are pinned by commit.
- **The skip rule:** a test that cannot pass on Windows (file modes,
  `os.Symlink`, POSIX shell scripts, signals, unix socket permissions)
  calls `t.Skip` with a specific reason under `runtime.GOOS == "windows"`.
  A test that should pass on Windows is fixed, not skipped. Use a
  `//go:build !windows` line only for a file that does not compile there.
- **Local compile check:** for each OS-list package and `./internal/daemon`,
  `GOOS=windows CGO_ENABLED=0 go test -c -o /dev/null ./PKG`.
- **Tests of the files:** `TestCIWorkflows`, `TestWindowsServiceJob`,
  `TestMacOSServiceJob`, `TestMacOSTestStep`, `TestCIResticScript` and
  `TestWindowsSmokeScript` in `test/packaging` read the workflows and the
  scripts as text. When a file moves or a new Windows or macOS file is
  named neither `*_windows.go` nor `*_darwin.go`, add it to the `paths`
  of `windows.yml` or `macos.yml` (push and pull_request alike).

## After installing the MSI

`scripts/windows-smoke.ps1` is run by a person, in PowerShell, from a copy
of the repository:
`powershell -ExecutionPolicy Bypass -File scripts\windows-smoke.ps1`. It
changes nothing. It checks the install folder, `restic.exe` 0.18.1, `bwf`
on `PATH`, start at login (INFO only), the tray process, `bwfd` answering,
`bwf doctor`, and prints the last 20 lines of `bwfd.log` without any line
with `setup_token`. It prints OK, FAIL or INFO and exits 1 if a check
failed.

## Known flakes

- A data race in the WireGuard netstack (`netTun.Close` against
  `WriteNotify`, see `DECISIONS.md` under "Owner follow-ups after M7")
  can fail a `-race` run at a daemon's shutdown, or, rarely, panic with
  "send on closed channel" without `-race`. With the tests in parallel the
  report or the panic can land on, or take down, other tests that run at
  the same time. It is in the dependency, not in the tests.
