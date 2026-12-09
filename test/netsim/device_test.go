//go:build netsim

package netsim

// A laptop that moves (contracts §24.5.5, §24.19.3, task test 7): box A at
// home behind router A, the device D enrolled with it and backing up. D
// moves between networks and keeps backing up; each move is timed from the
// move (or the wake) to the moment D shows its box connected again, and
// then a real `bwf backup now --wait` must succeed.
//
// Bounds. §24.5.5's table is given in production timer values, and the
// netsim suite runs bwfd with BWF_TEST_FAST_TIMERS=1, which shortens the
// fetch intervals (DeviceFetchDown 3 s instead of 30 s and so on) but not
// WireGuard's. The tests assert the table's WORST CASE, in production
// values, plus 10 s of slack, which fast timers can only beat:
//
//	home LAN, local candidate right ............. 13 s + 10 s
//	away, box reachable directly (port forward) .. 13 s + 10 s
//	away, both behind ordinary NAT ............... 50 s + 10 s (the device
//	                                               was seen within the hour: DeviceFetchDown)
//	wake from sleep .............................. 13 s + 10 s
//
// Every case logs the seconds it measured, passed or not.

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"encoding/json"
)

const slack = 10 * time.Second

const (
	boundLAN    = 13*time.Second + slack // E + EventHelloTimeout + R
	boundDirect = boundLAN               // away, reachable at once
	boundNAT    = 50*time.Second + slack // both behind NAT, device seen within the hour
	boundWake   = 13*time.Second + slack
)

// resticForNetsim finds restic as the e2e suite does, skipping the test
// when there is none.
func resticForNetsim(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("BWF_RESTIC"); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if p, err := exec.LookPath("restic"); err == nil {
		return p
	}
	if p, err := filepath.Abs(filepath.Join("..", "..", ".cache", "restic", "restic")); err == nil {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	t.Skip("restic not found: set BWF_RESTIC (the client backs up with restic)")
	return ""
}

// startDeviceDaemon starts bwfd in device mode inside the device namespace
// and returns it as a box (so the bwf CLI helpers work).
func startDeviceDaemon(t *testing.T, dir string, h home) *box {
	t.Helper()
	data, err := os.MkdirTemp("", "bwf-ns-d")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(data) })
	user := filepath.Join(data, "home")
	if err := os.MkdirAll(user, 0o700); err != nil {
		t.Fatal(err)
	}
	b := &box{t: t, name: "laptop", h: h, data: filepath.Join(data, "bwf")}
	b.d = startProc(t, "bwfd-device", nsDevice, dir,
		[]string{"BWF_TEST_FAST_TIMERS=1", "USER=bwf", "HOME=" + user},
		filepath.Join(binDir, "bwfd"), "--mode", "client", "--data", b.data, "--rendezvous", rvHTTP,
		"--log-level", "debug", "--web", "off")
	waitFor(t, 15*time.Second, "the client daemon to answer", func() error {
		_, err := b.cli("status")
		return err
	})
	return b
}

// deviceView is what `bwf status --json` says about the device's box.
type deviceView struct {
	Connection string
	Endpoint   string
	LastSeen   time.Time
	LinkState  string
	Raw        string
}

// view reads the device's status (contracts §24.11.1: Status.device).
func (b *box) view() (deviceView, error) {
	var v deviceView
	out, err := b.cli("status", "--json")
	if err != nil {
		return v, err
	}
	v.Raw = out
	var m struct {
		Device struct {
			Link struct {
				State string `json:"state"`
			} `json:"link"`
			Box struct {
				Connection string    `json:"connection"`
				Endpoint   string    `json:"endpoint"`
				LastSeenAt time.Time `json:"last_seen_at"`
			} `json:"box"`
		} `json:"device"`
	}
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		return v, err
	}
	v.Connection, v.Endpoint, v.LastSeen, v.LinkState = m.Device.Box.Connection, m.Device.Box.Endpoint, m.Device.Box.LastSeenAt, m.Device.Link.State
	return v, nil
}

// enrol makes the device an enrolled device of the box, through the CLIs
// and the rendezvous, answering y on both sides.
func enrolDeviceCLI(t *testing.T, boxA, dev *box) {
	t.Helper()
	out := boxA.mustCLI("client", "add", "Client A", "--no-wait")
	m := regexp.MustCompile(`bwf connect (\S+)`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("bwf client add printed no code:\n%s", out)
	}
	cmd := exec.Command(filepath.Join(binDir, "bwf"), "--data", dev.data, "connect", m[1])
	cmd.Stdin = strings.NewReader("y\n")
	var enrolOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &enrolOut, &enrolOut
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { cmd.Process.Kill() })
	// The box confirms as soon as the device has answered (bwf device
	// confirm fails until there is a candidate).
	waitFor(t, 60*time.Second, "the server to confirm the client", func() error {
		_, err := boxA.cliIn([]byte("y\n"), "client", "confirm", "Client A")
		return err
	})
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("bwf connect: %v\n%s", err, enrolOut.String())
		}
	case <-time.After(2 * time.Minute):
		t.Fatalf("bwf connect did not finish:\n%s", enrolOut.String())
	}
	waitFor(t, 60*time.Second, "the client link to be active", func() error {
		v, err := dev.view()
		if err != nil {
			return err
		}
		if v.LinkState != "active" {
			return fmt.Errorf("link %q", v.LinkState)
		}
		return nil
	})
}

// roamer drives the device's moves and measures them.
type roamer struct {
	t   *testing.T
	dev *box
	src string
	n   int
}

// changeFiles makes the next backup have something new to add.
func (r *roamer) changeFiles() {
	r.n++
	b := make([]byte, 20_000)
	rand.Read(b)
	if err := os.WriteFile(filepath.Join(r.src, fmt.Sprintf("roam-%d.bin", r.n)), b, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// roam runs move (which returns the instant the clock starts), waits for
// the device to show its box connected with a sign of life after that
// instant, then requires a successful backup. wantEndpoint, if not "", must
// be the box's address as the device sees it.
func (r *roamer) roam(name string, bound time.Duration, wantEndpoint string, move func() time.Time) {
	t := r.t
	t.Helper()
	r.changeFiles()
	start := move()
	deadline := start.Add(bound + 90*time.Second) // keep measuring past the bound to report it
	var v deviceView
	for {
		var err error
		if v, err = r.dev.view(); err == nil && v.Connection == "connected" && v.LastSeen.After(start) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: the client did not show its server connected within %v of the move (bound %v): %+v", name, time.Since(start).Round(time.Second), bound, v)
		}
		time.Sleep(250 * time.Millisecond)
	}
	connected := time.Since(start)
	out, err := r.dev.cli("backup", "now", "--wait")
	backedUp := time.Since(start)
	t.Logf("MEASURED %-28s connected after %6.1fs, backed up after %6.1fs (bound %v), server seen at %s",
		name, connected.Seconds(), backedUp.Seconds(), bound, v.Endpoint)
	if err != nil {
		t.Errorf("%s: backup now --wait failed: %v\n%s", name, err, out)
	}
	if connected > bound {
		t.Errorf("%s: reconnect took %v, bound %v (contracts §24.5.5 worst case plus %v)", name, connected.Round(100*time.Millisecond), bound, slack)
	}
	if wantEndpoint != "" && v.Endpoint != wantEndpoint {
		t.Errorf("%s: the client reaches its server at %q, want %q", name, v.Endpoint, wantEndpoint)
	}
}

// TestDeviceRoaming: the device is enrolled and backs up on the home LAN,
// goes to a hotel behind another NAT, comes home, goes to a hotel again
// (now behind a symmetric NAT, with the box port-forwarded), and wakes
// from sleep. Every step backs up again.
func TestDeviceRoaming(t *testing.T) {
	requireInner(t)
	t.Setenv("BWF_RESTIC", resticForNetsim(t))
	tp := newTopology(t)
	dir := t.TempDir()
	if keep := os.Getenv(envLogDir); keep != "" {
		dir = filepath.Join(keep, strings.ReplaceAll(t.Name(), "/", "_"))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rv := startRendezvous(t, dir)
	tp.setNAT(homeA, ModeCone, true)
	tp.addDeviceRules(homeA, ModeCone)
	tp.setNAT(homeB, ModeCone, true) // the hotel
	tp.addDeviceRules(homeB, ModeCone)
	tp.addDeviceNS()
	alice := startBox(t, dir, "alice", homeA)
	tp.attachDevice(homeA) // the laptop starts at home
	dev := startDeviceDaemon(t, dir, homeA)
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for _, x := range []*box{alice, dev} {
			out, _ := x.cli("status")
			st, _ := x.cli("diagnose")
			t.Logf("===== %s status =====\n%s\n===== %s diagnose =====\n%s\n===== %s log =====\n%s", x.name, out, x.name, st, x.name, x.d.tail(80))
		}
		t.Logf("%s\n===== meeting point =====\n%s", tp.dumpNetwork(), rv.tail(20))
	})

	enrolDeviceCLI(t, alice, dev)
	src := filepath.Join(t.TempDir(), "docs")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	r := &roamer{t: t, dev: dev, src: src}
	r.changeFiles()
	dev.mustCLI("backup", "edit", "--source", src)
	if out, err := dev.cli("backup", "now", "--wait"); err != nil {
		t.Fatalf("the first backup at home: %v\n%s", err, out)
	}
	// At home the box is found on the LAN, not through the router's WAN
	// address (contracts §24.5.4: the box's local candidate comes first).
	home := fmt.Sprintf("%s:%d", homeA.box4(), boxPort)
	waitFor(t, 30*time.Second, "the client to reach the server on the LAN", func() error {
		v, err := dev.view()
		if err != nil {
			return err
		}
		if v.Connection != "connected" || v.Endpoint != home {
			return fmt.Errorf("connection %q endpoint %q, want %q", v.Connection, v.Endpoint, home)
		}
		return nil
	})

	// 1. Home -> hotel, both behind ordinary NAT: a punch is needed.
	r.roam("home to hotel (cone/cone)", boundNAT, "", func() time.Time {
		start := time.Now()
		tp.moveDevice(homeB)
		return start
	})
	// 2. Hotel -> home: the LAN again, and the box's LAN address.
	r.roam("hotel to home LAN", boundLAN, home, func() time.Time {
		start := time.Now()
		tp.moveDevice(homeA)
		return start
	})
	// 3. The box's owner forwards a port and publishes it; the hotel is now
	// a symmetric NAT, which can only be crossed through the forwarded port.
	tp.setNAT(homeA, ModeForward, true)
	tp.addDeviceRules(homeA, ModeForward)
	tp.setNAT(homeB, ModeSymmetricNo6, true)
	tp.addDeviceRules(homeB, ModeSymmetricNo6)
	manual := fmt.Sprintf("%s:%d", homeA.wan4, fwdPort)
	alice.mustCLI("settings", "--manual-endpoint", manual)
	waitFor(t, 90*time.Second, "the client to learn the server's manual endpoint", func() error {
		raw, err := os.ReadFile(filepath.Join(dev.data, "state.json"))
		if err != nil {
			return err
		}
		if !strings.Contains(string(raw), manual) {
			return fmt.Errorf("%s is not in the client's box_candidates yet", manual)
		}
		return nil
	})
	r.roam("home to hotel (symmetric, forwarded)", boundDirect, manual, func() time.Time {
		start := time.Now()
		tp.moveDevice(homeB)
		return start
	})
	// 4. Sleep and wake in the hotel: the process is stopped for longer than
	// WakeGap (10 s); the time of the wake is the start.
	r.roam("wake from sleep", boundWake, "", func() time.Time {
		pid := dev.d.cmd.Process
		if err := pid.Signal(syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		time.Sleep(15 * time.Second)
		woke := time.Now()
		if err := pid.Signal(syscall.SIGCONT); err != nil {
			t.Fatal(err)
		}
		return woke
	})
}
