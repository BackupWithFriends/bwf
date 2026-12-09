//go:build netsim

package netsim

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// proc is a background process with its output in a log file.
type proc struct {
	name string
	cmd  *exec.Cmd
	log  string // log file path
	done chan struct{}
}

// startProc starts argv in the namespace ns ("" = the root/internet
// namespace) with its stdout and stderr in a file under dir.
func startProc(t *testing.T, name, ns, dir string, env []string, argv ...string) *proc {
	t.Helper()
	if ns != "" {
		argv = append([]string{"ip", "netns", "exec", ns}, argv...)
	}
	logPath := filepath.Join(dir, name+".log")
	f, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", name, err)
	}
	p := &proc{name: name, cmd: cmd, log: logPath, done: make(chan struct{})}
	go func() { cmd.Wait(); f.Close(); close(p.done) }()
	t.Cleanup(p.stop)
	return p
}

// stop asks the process to exit (ip netns exec execs, so this is the daemon
// itself) and kills it after a few seconds.
func (p *proc) stop() {
	select {
	case <-p.done:
		return
	default:
	}
	p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		p.cmd.Process.Kill()
		<-p.done
	}
}

// tail returns the last n lines of the process' log.
func (p *proc) tail(n int) string {
	b, err := os.ReadFile(p.log)
	if err != nil {
		return err.Error()
	}
	var lines []string
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		// wireguard-go's worker start/stop chatter would drown the tail.
		if !strings.Contains(l, "Routine:") {
			lines = append(lines, l)
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// startRendezvous runs bwf-rendezvous in the internet (root) namespace.
func startRendezvous(t *testing.T, dir string) *proc {
	t.Helper()
	// Rate limits off: both homes may share one address when NATed, and the
	// test makes many short requests.
	p := startProc(t, "rendezvous", "", dir, nil,
		filepath.Join(binDir, "bwf-rendezvous"), "--http", ":8080", "--rate=-1")
	waitFor(t, 10*time.Second, "meeting point to answer", func() error {
		out, err := runErr(nil, "curl", "-sf", "-m", "2", rvHTTP+"/v1/info")
		if err != nil {
			return fmt.Errorf("%v: %s", err, out)
		}
		return nil
	})
	return p
}

// waitFor polls fn every 200 ms until it returns nil, or fails the test.
func waitFor(t *testing.T, d time.Duration, what string, fn func() error) {
	t.Helper()
	deadline := time.Now().Add(d)
	var err error
	for {
		if err = fn(); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s: %v", d, what, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// box is one bwfd running in a box namespace, with its CLI.
type box struct {
	t    *testing.T
	name string // "alice" / "bob"
	h    home
	data string // data directory
	d    *proc
}

// startBox starts bwfd for a box with its own data directory. The fast-timer
// variable is set; a daemon that does not know it ignores it.
func startBox(t *testing.T, dir, name string, h home) *box {
	t.Helper()
	// Unix socket paths are short (about 100 bytes); keep the data dir short.
	data, err := os.MkdirTemp("", "bwf-ns-"+name[:1])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(data) })
	b := &box{t: t, name: name, h: h, data: data}
	b.d = startProc(t, "bwfd-"+name, h.boxNS, dir,
		[]string{"BWF_TEST_FAST_TIMERS=1"},
		// The web UI (contracts §20) is not what these cases test; --web off
		// keeps every box from also serving it on :8420 in its namespace.
		filepath.Join(binDir, "bwfd"), "--data", data, "--rendezvous", rvHTTP, "--log-level", "debug", "--web", "off")
	waitFor(t, 15*time.Second, name+" daemon to answer", func() error {
		_, err := b.cli("status")
		return err
	})
	b.mustCLI("settings", "--display-name", name)
	return b
}

// cli runs the bwf command line tool against this box's daemon. The CLI
// talks over a unix socket (a file), so it needs no namespace of its own.
func (b *box) cli(args ...string) (string, error) {
	return b.cliIn(nil, args...)
}

func (b *box) cliIn(stdin []byte, args ...string) (string, error) {
	cmd := exec.Command(filepath.Join(binDir, "bwf"), append([]string{"--data", b.data}, args...)...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err != nil {
		return out.String() + errb.String(), fmt.Errorf("bwf %s: %v", strings.Join(args, " "), err)
	}
	return out.String(), nil
}

func (b *box) mustCLI(args ...string) string {
	b.t.Helper()
	out, err := b.cli(args...)
	if err != nil {
		b.t.Fatalf("%s: %v\n%s", b.name, err, out)
	}
	return out
}

// status returns "bwf status --json" decoded.
func (b *box) status() (localapi.Status, error) {
	var s localapi.Status
	out, err := b.cli("status", "--json")
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal([]byte(out), &s)
}

// partner returns the box's only partner, if it has one.
func (b *box) partner() (localapi.Partner, error) {
	s, err := b.status()
	if err != nil {
		return localapi.Partner{}, err
	}
	if len(s.Partners) != 1 {
		return localapi.Partner{}, fmt.Errorf("%d friends", len(s.Partners))
	}
	return s.Partners[0], nil
}

// diagnoseText returns the human diagnostic: "bwf diagnose" plus the
// partner's last_error, which is where the connection diagnostic may appear.
func (b *box) diagnoseText() string {
	out, err := b.cli("diagnose")
	if err != nil {
		out += "\n(error: " + err.Error() + ")"
	}
	if p, err := b.partner(); err == nil && p.LastError != "" {
		out += "\npartner last_error: " + p.LastError
	}
	return out
}

// pair makes an invite on a and accepts it on b, both via the CLI. The
// invite string is passed between the two on standard input, never logged.
func pair(t *testing.T, a, b *box) {
	t.Helper()
	out := a.mustCLI("invite", "--quota", "10G")
	// Output: header line, blank line, the invite string, blank, summary.
	lines := strings.Split(out, "\n")
	invite := ""
	for i, l := range lines {
		if strings.TrimSpace(l) == "" && i+1 < len(lines) && strings.TrimSpace(lines[i+1]) != "" {
			invite = strings.TrimSpace(lines[i+1])
			break
		}
	}
	if invite == "" {
		t.Fatalf("no invite string in bwf invite output (%d lines)", len(lines))
	}
	if out, err := b.cliIn([]byte(invite), "accept", "-", "--quota", "10G", "--no-wait"); err != nil {
		t.Fatalf("accept: %v\n%s", err, out)
	}
	waitFor(t, 30*time.Second, "pairing to complete on both servers", func() error {
		for _, x := range []*box{a, b} {
			if _, err := x.partner(); err != nil {
				return fmt.Errorf("%s: %v", x.name, err)
			}
		}
		return nil
	})
}
