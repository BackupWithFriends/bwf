package e2e

// Helpers for the laptop app tests (contracts §24): a box and devices on
// one rendezvous, enrolment through the local API and the real CLI, device
// runs, and a scripted stand-in for a device that talks to the box's
// storage and control ports through its own tunnel.
//
// Like the S1 and S2 helpers these use raw JSON for every local API call
// and the real bwf binary for CLI calls, so that this package compiles
// before and after the implementation exists (a failing assertion then
// says which wire name of §24 is missing, instead of the whole package
// failing to build). The Go links to the implementation are
//   - daemon.Config.Mode (§24.18), set by reflection, and
//   - existing packages used as the M4 isolation tests use them: tunnel,
//     pairing (DerivePairKeys, VerificationPhrase) and rendezvous.
//
// The tests run the daemons in this process (contracts §24.19.2 says
// "real processes"), because the production bwfd refuses the 127.0.0.1
// endpoints that several daemons on one host need, and has no flag or
// variable for daemon.Config.AcceptLoopbackPeers. The netsim suite
// (test/netsim/device_*) runs real bwfd processes.

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bwf/bwf/internal/daemon"
	"github.com/bwf/bwf/internal/pairing"
	"github.com/bwf/bwf/internal/tunnel"
)

// ---------------------------------------------------------------------
// Starting boxes and devices.

// setMode sets daemon.Config.Mode (§24.18) by name, so that the package
// compiles before the field exists. A missing field fails the test with
// the reason, as runNow does for the S2 routes.
func setMode(t *testing.T, c *daemon.Config, mode string) {
	t.Helper()
	f := reflect.ValueOf(c).Elem().FieldByName("Mode")
	if !f.IsValid() || f.Kind() != reflect.String {
		t.Fatalf("device mode is not implemented: daemon.Config has no Mode string field (contracts §24.18)")
	}
	f.SetString(mode)
}

// devTiming is the fast timing of every box and device in these tests:
// the M5 health timers, the S2 timers, and the device timers of
// daemon.FastTiming (§24.18). mod may adjust it.
func devTiming(t *testing.T, mod func(*daemon.Timing)) *daemon.Timing {
	t.Helper()
	tm := fastHealthTiming(t)
	tuneS2Timing(t, &tm)
	if mod != nil {
		mod(&tm)
	}
	return &tm
}

// startHome starts the box of a laptop test: restic, fast timers, a
// forwarder on w.loopbackAddr(n) and a manual endpoint on loopback (so that
// devices on this host reach it). mod may change the timing.
func (w *world) startHome(name string, n int, mod func(*daemon.Timing)) *box {
	w.t.Helper()
	bin := s2Restic(w.t)
	b := w.startBox(name, func(c *daemon.Config) {
		c.Timing = devTiming(w.t, mod)
		c.ResticPath = bin
	})
	b.putSettings(map[string]any{"forwarder_bind": w.loopbackAddr(n)})
	b.setManualEndpoint()
	return b
}

// startDevice starts a daemon in device mode (§24.2): its own data
// directory, restic, fast timers, and a web UI on a free loopback port
// when web is true. A device has no forwarder bind and no manual
// endpoint (§24.2.3: they answer 409 wrong_role), so none is set. The
// device's rendezvous setting is the world's, which is what makes the
// code's "@127.0.0.1:port" an http:// address (§24.3.2).
func (w *world) startDevice(name string, web bool, mod func(*daemon.Config)) *box {
	w.t.Helper()
	bin := s2Restic(w.t)
	sockDir, err := os.MkdirTemp("", "bwf")
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { os.RemoveAll(sockDir) })
	zero := uint16(0)
	b := &box{
		w:       w,
		name:    name,
		dataDir: w.t.TempDir(),
		socket:  filepath.Join(sockDir, "s.sock"),
	}
	b.cfg = daemon.Config{
		DataDir:    b.dataDir,
		SocketPath: b.socket,
		UDPPort:    &zero,
		Rendezvous: w.rvAddr,
		Logger: slog.New(slog.NewTextHandler(w.logs, &slog.HandlerOptions{Level: slog.LevelDebug})).
			With("box", name),
		AcceptLoopbackPeers: true,
		Timing:              devTiming(w.t, nil),
		ResticPath:          bin,
	}
	setMode(w.t, &b.cfg, "device")
	if web {
		b.cfg.WebUI = true
		b.cfg.WebAddr = "127.0.0.1:0"
	}
	if mod != nil {
		mod(&b.cfg)
	}
	b.start()
	return b
}

// restartSame stops a box or device and starts it again on the same UDP
// port, without waiting for any partner.
func (b *box) restartSame() {
	b.w.t.Helper()
	port := b.status().Box.UDPPort
	b.stop()
	b.cfg.UDPPort = &port
	b.start()
}

// ---------------------------------------------------------------------
// The box's side: add a device, confirm, list, revoke.

// addDevice is POST /v1/devices (§24.11.2). It returns the status and the
// Enrolment answer (which has the code).
func (b *box) addDevice(name string, extra map[string]any) (int, map[string]any) {
	b.w.t.Helper()
	req := map[string]any{"name": name}
	for k, v := range extra {
		req[k] = v
	}
	return b.call(http.MethodPost, "/v1/devices", req)
}

// mustAddDevice is addDevice, failing unless it answers 2xx with a code,
// and returns the enrolment.
func (b *box) mustAddDevice(name string, extra map[string]any) map[string]any {
	b.w.t.Helper()
	code, m := b.addDevice(name, extra)
	if code/100 != 2 || jstr(m, "code") == "" || jstr(m, "id") == "" {
		b.w.t.Fatalf("%s: POST /v1/devices %q = %d %v", b.name, name, code, m)
	}
	return m
}

// waitEnrolState waits until the enrolment is in the state and returns it.
func (b *box) waitEnrolState(id, state string, budget time.Duration) map[string]any {
	b.w.t.Helper()
	var m map[string]any
	waitFor(b.w.t, budget, b.name+" enrolment "+id[:8]+" to be "+state, func() string {
		code, mm := b.call(http.MethodGet, "/v1/devices/enrolments/"+id, nil)
		m = mm
		if code != 200 {
			return fmt.Sprintf("GET = %d %v", code, mm)
		}
		if s := jstr(mm, "state"); s != state {
			return "state " + s + " " + jstr(mm, "error")
		}
		return ""
	})
	return m
}

// confirmEnrolment is POST .../confirm with the candidate's key.
func (b *box) confirmEnrolment(id, pub string, wordsMatch any) (int, map[string]any) {
	b.w.t.Helper()
	body := map[string]any{"public_key": pub}
	if wordsMatch != nil {
		body["words_match"] = wordsMatch
	}
	return b.call(http.MethodPost, "/v1/devices/enrolments/"+id+"/confirm", body)
}

// devices is GET /v1/devices: the enrolled devices.
func (b *box) devices() []map[string]any {
	b.w.t.Helper()
	m := b.mustAPI(http.MethodGet, "/v1/devices", nil)
	var out []map[string]any
	l, _ := m["devices"].([]any)
	for _, e := range l {
		if em, ok := e.(map[string]any); ok {
			out = append(out, em)
		}
	}
	return out
}

// pendingEnrolments is the pending_enrolments list of GET /v1/devices.
func (b *box) pendingEnrolments() []any {
	b.w.t.Helper()
	m := b.mustAPI(http.MethodGet, "/v1/devices", nil)
	l, _ := m["pending_enrolments"].([]any)
	return l
}

// device returns the enrolled device with this name or fails the test.
func (b *box) device(name string) map[string]any {
	b.w.t.Helper()
	for _, d := range b.devices() {
		if strings.EqualFold(jstr(d, "name"), name) {
			return d
		}
	}
	b.w.t.Fatalf("%s has no device %q: %v", b.name, name, b.devices())
	return nil
}

// ---------------------------------------------------------------------
// The device's side.

// deviceSelf is GET /v1/device (DeviceSelf, §24.11.3).
func (d *box) deviceSelf() map[string]any {
	d.w.t.Helper()
	return d.mustAPI(http.MethodGet, "/v1/device", nil)
}

// enrol is POST /v1/enrol {"code"}.
func (d *box) enrol(code string) (int, map[string]any) {
	d.w.t.Helper()
	return d.call(http.MethodPost, "/v1/enrol", map[string]any{"code": code})
}

// waitLinkState waits for the device's link state ("confirm_needed",
// "waiting_box", "active", "revoked") on GET /v1/enrol.
func (d *box) waitLinkState(state string, budget time.Duration) map[string]any {
	d.w.t.Helper()
	var m map[string]any
	waitFor(d.w.t, budget, d.name+" link to be "+state, func() string {
		code, mm := d.call(http.MethodGet, "/v1/enrol", nil)
		m = mm
		if code != 200 {
			return fmt.Sprintf("GET /v1/enrol = %d %v", code, mm)
		}
		if s := jstr(mm, "state"); s != state {
			return "state " + s
		}
		return ""
	})
	return m
}

// enrolDevice does the whole enrolment through the local API, as two
// users would: the box makes a code, the device enters it, both show the
// same six words, both confirm. It returns the enrolled device as the box
// lists it. dev must be a device-mode daemon and home a box. extra is
// added to the POST /v1/devices request.
func enrolDevice(t *testing.T, home, dev *box, name string, extra map[string]any) map[string]any {
	t.Helper()
	enr := home.mustAddDevice(name, extra)
	id := jstr(enr, "id")
	code, de := dev.enrol(jstr(enr, "code"))
	if code/100 != 2 {
		t.Fatalf("%s: POST /v1/enrol = %d %v", dev.name, code, de)
	}
	cand := home.waitEnrolState(id, "confirm_needed", 30*time.Second)
	if bw, dw := jstr(cand, "words"), jstr(de, "words"); bw == "" || bw != dw {
		t.Fatalf("the two screens show different words: box %q, device %q", bw, dw)
	}
	if c, m := dev.call(http.MethodPost, "/v1/enrol/confirm", map[string]any{
		"box_public_key": jstr(de, "box_public_key"), "words_match": true}); c/100 != 2 {
		t.Fatalf("%s: POST /v1/enrol/confirm = %d %v", dev.name, c, m)
	}
	if c, m := home.confirmEnrolment(id, jstr(cand, "public_key"), true); c/100 != 2 {
		t.Fatalf("%s: confirm enrolment = %d %v", home.name, c, m)
	}
	dev.waitLinkState("active", 60*time.Second)
	return home.device(name)
}

// setDeviceSources is PUT /v1/device with the folders.
func (d *box) setDeviceSources(dirs ...string) map[string]any {
	d.w.t.Helper()
	return d.mustAPI(http.MethodPut, "/v1/device", map[string]any{"sources": dirs})
}

// deviceRun reads the run object of DeviceSelf.
func (d *box) deviceRun() map[string]any {
	d.w.t.Helper()
	r, _ := d.deviceSelf()["run"].(map[string]any)
	return r
}

// startDeviceRun is POST /v1/device/run (§24.9.4). It fails the test when
// the route does not exist and returns the status.
func (d *box) startDeviceRun() int {
	d.w.t.Helper()
	code, text := d.apiText(http.MethodPost, "/v1/device/run", map[string]any{})
	switch {
	case code == 200 || code == 202 || code == 409:
	case code == 404 || code == 405:
		d.w.t.Fatalf("device runs are not implemented: POST /v1/device/run = %d %s", code, text)
	default:
		d.w.t.Fatalf("%s: POST /v1/device/run = %d %s", d.name, code, text)
	}
	return code
}

// deviceBackup starts a backup on the device and waits for a new
// success. It returns the run object.
func (d *box) deviceBackup(budget time.Duration) map[string]any {
	d.w.t.Helper()
	prev := jtime(d.deviceRun(), "last_success_at")
	d.startDeviceRun()
	var run map[string]any
	waitFor(d.w.t, budget, d.name+" backup", func() string {
		run = d.deviceRun()
		if st := jstr(run, "state"); st == "running" || !jtime(run, "last_success_at").After(prev) {
			return fmt.Sprintf("run = %v", run)
		}
		return ""
	})
	return run
}

// ---------------------------------------------------------------------
// The real CLI, asynchronously (bwf enrol blocks until the box confirms).

// asyncCLI is a bwf process the test talks to through stdin.
type asyncCLI struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	out   *syncBuffer
	done  chan error
}

// startCLI starts `bwf --socket S args...` with stdin kept open: the test
// writes the answers (send), as a person would.
func (b *box) startCLI(args ...string) *asyncCLI {
	b.w.t.Helper()
	cmd := exec.Command(bwfBinary(b.w.t), append([]string{"--socket", b.socket}, args...)...)
	cmd.Env = append(os.Environ(), "BWF_SOCKET=", "BWF_DATA=")
	in, err := cmd.StdinPipe()
	if err != nil {
		b.w.t.Fatal(err)
	}
	c := &asyncCLI{cmd: cmd, stdin: in, out: &syncBuffer{}, done: make(chan error, 1)}
	cmd.Stdout, cmd.Stderr = c.out, c.out
	if err := cmd.Start(); err != nil {
		b.w.t.Fatal(err)
	}
	go func() { c.done <- cmd.Wait() }()
	b.w.t.Cleanup(func() { cmd.Process.Kill() })
	return c
}

// send writes a line to the CLI's stdin.
func (c *asyncCLI) send(line string) { fmt.Fprintln(c.stdin, line) }

// waitOutput waits until the output matches re and returns the submatches.
func (c *asyncCLI) waitOutput(t *testing.T, re *regexp.Regexp, budget time.Duration) []string {
	t.Helper()
	var m []string
	waitFor(t, budget, "bwf output matching "+re.String(), func() string {
		if m = re.FindStringSubmatch(c.out.String()); m != nil {
			return ""
		}
		return "output so far: " + c.out.String()
	})
	return m
}

// wait waits for the CLI to exit and returns its output and exit code.
func (c *asyncCLI) wait(t *testing.T, budget time.Duration) (string, int) {
	t.Helper()
	select {
	case err := <-c.done:
		return c.out.String(), exitCode(err)
	case <-time.After(budget):
		c.cmd.Process.Kill()
		t.Fatalf("bwf did not finish within %v; output:\n%s", budget, c.out.String())
	}
	return "", -1
}

// codeLine matches "bwf enrol CODE" in the output of `bwf device add`
// (§24.12: "On the laptop, run: bwf enrol CODE").
var codeLine = regexp.MustCompile(`bwf enrol (\S+)`)

// ---------------------------------------------------------------------
// A scripted stand-in for a device (§24.19.2 items 3 and 4).

// standIn is the device's own tunnel, built from the device's state.json
// (its WireGuard key and its device secret) after the device daemon was
// stopped. It talks to the box's storage (8000) and control (8001) ports
// exactly as the device's bwfd does, but sends whatever the test wants.
type standIn struct {
	t      *testing.T
	tun    *tunnel.Tunnel
	dial   dialFunc
	boxIP  netip.Addr
	boxPub tunnel.PublicKey
	pub    tunnel.PublicKey

	// timeout bounds each request in nanoseconds (default 30 s); tests that
	// expect a refused tunnel shorten it (setTimeout).
	timeout atomic.Int64

	closeOnce sync.Once
	stop      chan struct{} // closed by close: ends the renew loops
	mu        sync.Mutex
	ended     map[string]bool // sessions the test ended: no more renewals
}

// deviceDisk is the part of a device's state.json the stand-in needs.
type deviceDisk struct {
	PrivateKey string `json:"private_key"`
	Role       string `json:"role"`
	DeviceLink *struct {
		State        string `json:"state"`
		BoxPublicKey string `json:"box_public_key"`
		DeviceSecret string `json:"device_secret"`
		SetID        string `json:"set_id"`
	} `json:"device_link"`
}

// readDevice reads the device's state file.
func (d *box) readDevice() (raw []byte, ds deviceDisk) {
	d.w.t.Helper()
	raw, err := os.ReadFile(filepath.Join(d.dataDir, "state.json"))
	if err != nil {
		d.w.t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &ds); err != nil {
		d.w.t.Fatal(err)
	}
	return raw, ds
}

// newStandIn stops the device dev and brings up a tunnel with its
// identity towards home.
func newStandIn(t *testing.T, home, dev *box) *standIn {
	t.Helper()
	dev.stop()
	_, ds := dev.readDevice()
	if ds.DeviceLink == nil || ds.DeviceLink.DeviceSecret == "" {
		t.Fatalf("%s: state.json has no device_link.device_secret (contracts §24.14): %+v", dev.name, ds)
	}
	key, err := tunnel.ParsePrivateKey(ds.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	boxPub, err := tunnel.ParsePublicKey(ds.DeviceLink.BoxPublicKey)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(ds.DeviceLink.DeviceSecret)
	if err != nil || len(raw) != 32 {
		t.Fatalf("device_secret is not base64 of 32 bytes: %v", err)
	}
	var secret pairing.PairSecret
	copy(secret[:], raw)
	keys := pairing.DerivePairKeys(secret)
	tun, err := tunnel.New(tunnel.Config{PrivateKey: key, ListenPort: 0, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	boxUDP := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), home.status().Box.UDPPort)
	if err := tun.AddPeer(tunnel.PeerConfig{
		PublicKey:           boxPub,
		PresharedKey:        keys.WireGuardPSK,
		Candidates:          []netip.AddrPort{boxUDP},
		PersistentKeepalive: time.Second,
	}); err != nil {
		t.Fatal(err)
	}
	s := &standIn{t: t, tun: tun, boxIP: tunnel.DeriveAddress(boxPub), boxPub: boxPub, pub: key.PublicKey(),
		stop: make(chan struct{}), ended: map[string]bool{}}
	s.timeout.Store(int64(30 * time.Second))
	t.Cleanup(s.close)
	s.dial = func(c context.Context, address string) (net.Conn, error) {
		return tun.Net().DialContext(c, "tcp", address)
	}
	return s
}

// close ends the renew loops and the tunnel; it is safe to call twice. A
// test closes the stand-in before it starts the real device again: both
// have the same WireGuard key, and the box would send to whichever spoke
// last.
func (s *standIn) close() {
	s.closeOnce.Do(func() {
		close(s.stop)
		s.tun.Close()
	})
}

func (s *standIn) setTimeout(d time.Duration) { s.timeout.Store(int64(d)) }

// waitHandshake waits for a WireGuard handshake with the box.
func (s *standIn) waitHandshake(budget time.Duration) bool {
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		if st, err := s.tun.PeerStats(s.boxPub); err == nil && !st.LastHandshake.IsZero() {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func (s *standIn) storage() string { return net.JoinHostPort(s.boxIP.String(), "8000") }
func (s *standIn) control() string { return net.JoinHostPort(s.boxIP.String(), "8001") }

// httpDo sends one request with a body and a content type over a fresh
// connection to address and returns the status and body. Paths are sent
// exactly as written.
func (s *standIn) httpDo(address, method, path, ctype string, body []byte) (int, string, error) {
	limit := time.Duration(s.timeout.Load())
	c, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	conn, err := s.dial(c, address)
	if err != nil {
		return 0, "", err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(limit))
	hdr := fmt.Sprintf("%s %s HTTP/1.1\r\nHost: bwf\r\nConnection: close\r\nContent-Length: %d\r\n", method, path, len(body))
	if ctype != "" {
		hdr += "Content-Type: " + ctype + "\r\n"
	}
	go conn.Write(append([]byte(hdr+"\r\n"), body...))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, string(b), nil
}

// repo is a request on the storage port. A connection that is refused or
// closed gives status 0: not a success either.
func (s *standIn) repo(method, path string, body []byte) int {
	s.t.Helper()
	code, _, _ := s.httpDo(s.storage(), method, path, "application/octet-stream", body)
	return code
}

// repoText is repo with the answer body.
func (s *standIn) repoText(method, path string, body []byte) (int, string) {
	s.t.Helper()
	code, text, _ := s.httpDo(s.storage(), method, path, "application/octet-stream", body)
	return code, text
}

// ctl is a JSON request on the control port.
func (s *standIn) ctl(method, path string, body any) (int, map[string]any) {
	s.t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	code, text, err := s.httpDo(s.control(), method, path, "application/json", raw)
	if err != nil {
		return 0, nil // refused, closed or unreachable
	}
	var m map[string]any
	_ = json.Unmarshal([]byte(text), &m)
	return code, m
}

// session opens a session of the kind (§24.6) and returns its id and the
// password; the status and the answer are returned too, for refusals.
func (s *standIn) session(kind string) (id, password string, code int, m map[string]any) {
	s.t.Helper()
	code, m = s.ctl(http.MethodPost, "/v1/device/session", map[string]any{"kind": kind})
	if code == 200 {
		id, _ = m["session"].(string)
		password, _ = m["password"].(string)
		// A device renews its session at least every renew_s (§24.7.4); the
		// fast lease is only a minute.
		every := 10 * time.Second
		if rs, _ := m["renew_s"].(float64); rs >= 2 {
			every = time.Duration(rs/2*1000) * time.Millisecond
		}
		go s.renewLoop(id, every)
	}
	return
}

// renewLoop renews the session until the test ends it or closes the
// stand-in.
func (s *standIn) renewLoop(id string, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-tick.C:
		}
		s.mu.Lock()
		over := s.ended[id]
		s.mu.Unlock()
		if over {
			return
		}
		s.ctl(http.MethodPost, "/v1/device/session/"+id+"/renew", map[string]any{})
	}
}

// endSession is POST .../end with a "cancelled" result.
func (s *standIn) endSession(id string) int {
	s.t.Helper()
	s.mu.Lock()
	s.ended[id] = true
	s.mu.Unlock()
	code, _ := s.ctl(http.MethodPost, "/v1/device/session/"+id+"/end", map[string]any{
		"result": "cancelled", "snapshot": "", "started_at": time.Now().UTC().Format(time.RFC3339Nano),
		"error": "", "warning": "", "files_new": 0, "files_changed": 0, "bytes_added": 0,
	})
	return code
}

// proxy listens on 127.0.0.1:0 and relays every connection to the box's
// storage port through the tunnel: the test's restic uses it as the
// session forwarder of §24.5.2 (without a token: the stand-in is the
// device). It returns the restic URL.
func (s *standIn) proxy() string {
	s.t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				cx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				up, err := s.dial(cx, s.storage())
				if err != nil {
					return
				}
				defer up.Close()
				done := make(chan struct{}, 2)
				go func() { io.Copy(up, c); done <- struct{}{} }()
				go func() { io.Copy(c, up); done <- struct{}{} }()
				<-done
			}()
		}
	}()
	return "rest:http://" + ln.Addr().String() + "/"
}

// resticFor returns a restic helper through the stand-in's proxy.
func (s *standIn) resticFor(password string) *restic {
	return newRestic(s.t, s.proxy(), password)
}

// ---------------------------------------------------------------------
// Repository digests, for "nothing changed" checks.

// treeDigest maps every regular file of dir (relative path) to its size
// and SHA-256, except restic lock files, which a device may add and
// remove.
func treeDigest(dir string) map[string]string {
	out := map[string]string{}
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		if strings.HasPrefix(rel, "locks"+string(filepath.Separator)) {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		out[rel] = fmt.Sprintf("%d:%x", len(raw), sha256.Sum256(raw))
		return nil
	})
	return out
}

// keepsEverything fails the test if an object in before is missing or
// different in now (new objects are fine: a device may append).
func keepsEverything(t *testing.T, what string, before, now map[string]string) {
	t.Helper()
	var bad []string
	for k, v := range before {
		if now[k] != v {
			bad = append(bad, k)
		}
	}
	if len(bad) > 0 {
		if len(bad) > 8 {
			bad = bad[:8]
		}
		t.Errorf("%s: objects changed or went missing, for example %v", what, bad)
	}
}

// deviceSetID returns the set id of the enrolled device (Device.set_id).
func deviceSetID(t *testing.T, dev map[string]any) string {
	t.Helper()
	id := jstr(dev, "set_id")
	if !hex32Re.MatchString(id) {
		t.Fatalf("device %v has no valid set_id", dev)
	}
	return id
}
