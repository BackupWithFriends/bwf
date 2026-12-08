# Running the tests

`scripts/test.sh` is the routine. It has three modes:

| mode | what it runs | when |
|---|---|---|
| `scripts/test.sh quick [-run REGEX] [PACKAGE...]` | no `-race`: `go test ./internal/... ./cmd/...` and, at the same time, `./test/e2e` (whose tests run in parallel); with packages, only those | between changes, for the affected tests |
| `scripts/test.sh full` | `gofmt -l`; `go vet` for linux, darwin (every package but `cmd/bwf-tray`, which needs cgo there) and windows; `go mod tidy -diff`; `CGO_ENABLED=0` builds of `bwfd` and `bwf` for linux amd64/arm64, darwin amd64/arm64 and windows amd64 and of `bwf-tray` for linux and windows; `go list -deps` showing that `bwfd` and `bwf` link no systray, godbus or `internal/tray`; `go test -race` on every package (e2e at the same time as the rest); then the netsim suite with `-race` | once, as the final gate |
| `scripts/test.sh netsim [-run REGEX]` | `go test -tags netsim ./test/netsim` | when the network code changed |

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
and no two test runs, ever hold the same address. Linux routes all of
127.0.0.0/8 to loopback; elsewhere the tests that need it skip.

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

## Known flakes

- A data race in the WireGuard netstack (`netTun.Close` against
  `WriteNotify`, see `DECISIONS.md` under "Owner follow-ups after M7")
  can fail a `-race` run at a daemon's shutdown, or, rarely, panic with
  "send on closed channel" without `-race`. With the tests in parallel the
  report or the panic can land on, or take down, other tests that run at
  the same time. It is in the dependency, not in the tests.
