package tunnel

// Milestone M0 acceptance tests (plan §17):
//
//   - TestTwoProcessHTTP: two separate OS processes, each with its own
//     wireguard-go device, are connected through loopback UDP and an HTTP
//     request crosses the tunnel.
//   - TestM0ProbeSharesSocket: echo probes leave from the WireGuard socket,
//     probe-magic packets never reach the device, and stray, hostile or junk
//     UDP packets arriving on that socket do not disturb a running tunnel
//     transfer.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/echo"
)

// ---------------------------------------------------------------------------
// Test 1: two processes
// ---------------------------------------------------------------------------

// goTool finds the go command, preferring the toolchain running the tests.
func goTool(t *testing.T) string {
	t.Helper()
	exe := "go"
	if runtime.GOOS == "windows" {
		exe = "go.exe"
	}
	if p := filepath.Join(runtime.GOROOT(), "bin", exe); fileExists(p) {
		return p
	}
	p, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go command not found; cannot build cmd/bwf-spike")
	}
	return p
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// spikeEnv returns the environment for a bwf-spike child: ours plus the
// secrets, which the spike reads from the environment rather than argv.
func spikeEnv(priv PrivateKey, psk PresharedKey) []string {
	return append(os.Environ(),
		"BWF_SPIKE_KEY="+priv.Base64Secret(),
		"BWF_SPIKE_PSK="+psk.Base64Secret())
}

// startSpike starts the spike binary and returns once it has printed its
// READY line. The process is killed when the test ends.
func startSpike(t *testing.T, bin string, env []string, args ...string) (port uint16, cmd *exec.Cmd) {
	t.Helper()
	cmd = exec.Command(bin, args...)
	cmd.Env = env
	// os/exec copies into a non-*os.File writer from its own goroutine, so
	// stderr must be safe to read while the child is still running.
	stderr := &syncBuffer{}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Kill is a no-op error if the process already exited.
		cmd.Process.Kill()
		cmd.Wait()
	})

	// Read the READY line on a goroutine so a hung child cannot hang us.
	type ready struct {
		line string
		err  error
	}
	ch := make(chan ready, 1)
	go func() {
		line, err := bufio.NewReader(stdout).ReadString('\n')
		ch <- ready{line, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil || !strings.HasPrefix(r.line, "READY ") {
			t.Fatalf("spike %v: no READY line (%q, %v); stderr: %s", args, r.line, r.err, stderr.String())
		}
		for _, f := range strings.Fields(r.line) {
			if v, ok := strings.CutPrefix(f, "port="); ok {
				p, err := strconv.ParseUint(v, 10, 16)
				if err != nil {
					t.Fatalf("bad port in %q", r.line)
				}
				return uint16(p), cmd
			}
		}
		t.Fatalf("no port in %q", r.line)
	case <-time.After(15 * time.Second):
		t.Fatalf("spike %v: timed out waiting for READY; stderr: %s", args, stderr.String())
	}
	return 0, nil
}

// TestTwoProcessHTTP builds cmd/bwf-spike and runs two copies: a server that
// answers HTTP inside its tunnel and a client that fetches from it. They
// share nothing but loopback UDP and the keys passed in their environment.
//
// The server listens on UDP port 0 and reports the port it got, so there is
// no free-port race. The client is given that endpoint; the server learns
// the client's address from the handshake.
func TestTwoProcessHTTP(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "bwf-spike")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command(goTool(t), "build", "-o", bin, "github.com/backupwithfriends/bwf/cmd/bwf-spike")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building cmd/bwf-spike: %v\n%s", err, out)
	}

	privS, err := GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	privC, err := GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	psk, err := GeneratePresharedKey()
	if err != nil {
		t.Fatal(err)
	}

	const body = "hello across two processes"
	serverPort, _ := startSpike(t, bin, spikeEnv(privS, psk),
		"-serve", "-body", body,
		"-peer-key", privC.PublicKey().String())

	url := "http://" + netip.AddrPortFrom(DeriveAddress(privS.PublicKey()), 8000).String() + "/"
	// The context kills the client if it hangs. Output runs on this
	// goroutine, so nothing touches client from another goroutine.
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	client := exec.CommandContext(ctx, bin,
		"-get", url, "-timeout", "20s",
		"-peer-key", privS.PublicKey().String(),
		"-peer-endpoint", fmt.Sprintf("127.0.0.1:%d", serverPort))
	client.Env = spikeEnv(privC, psk)
	var stderr bytes.Buffer // read only after Output has returned
	client.Stderr = &stderr
	out, runErr := client.Output()
	if ctx.Err() != nil {
		t.Fatalf("client process timed out; stderr: %s", stderr.String())
	}
	if runErr != nil {
		t.Fatalf("client failed: %v; stderr: %s", runErr, stderr.String())
	}
	// The client prints READY first, then the body.
	lines := strings.SplitN(string(out), "\n", 2)
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "READY ") {
		t.Fatalf("unexpected client output %q", out)
	}
	if lines[1] != body {
		t.Fatalf("body = %q, want %q", lines[1], body)
	}
}

// ---------------------------------------------------------------------------
// Test 2: probes share the WireGuard socket
// ---------------------------------------------------------------------------

// syncBuffer is an io.Writer that can be read while being written to.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String returns the captured text.
func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// count returns how many times s occurs in the captured text.
func (b *syncBuffer) count(s string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Count(b.buf.String(), s)
}

// probeLog records what A's probe handler is given.
type probeLog struct {
	mu        sync.Mutex
	echoPorts []uint16                     // observed port of every valid echo response
	nonces    map[[echo.NonceSize]byte]int // responses received per nonce
	injected  int                          // magic packets from the injector socket
	other     int                          // anything else (should stay zero)
	echoAddr  netip.AddrPort
	injAddr   netip.AddrPort
}

func (p *probeLog) handle(src netip.AddrPort, payload []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch src {
	case p.echoAddr:
		nonce, observed, err := echo.ParseResponse(payload)
		if err != nil {
			p.other++
			return
		}
		p.nonces[nonce]++
		p.echoPorts = append(p.echoPorts, observed.Port())
	case p.injAddr:
		p.injected++
	default:
		p.other++
	}
}

func (p *probeLog) snapshot() (ports []uint16, nonces map[[echo.NonceSize]byte]int, injected, other int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	nonces = make(map[[echo.NonceSize]byte]int, len(p.nonces))
	for k, v := range p.nonces {
		nonces[k] = v
	}
	return append([]uint16(nil), p.echoPorts...), nonces, p.injected, p.other
}

// waitSettled polls get until it reaches target, stops changing for
// settleTime, or 5 seconds pass, and returns the last value. Loopback UDP
// can drop datagrams under load, so a target that is never reached must
// not cost the full timeout.
func waitSettled(get func() int, target int) int {
	const settleTime = 500 * time.Millisecond
	deadline := time.Now().Add(5 * time.Second)
	last, lastChange := get(), time.Now()
	for last < target && time.Now().Before(deadline) && time.Since(lastChange) < settleTime {
		time.Sleep(10 * time.Millisecond)
		if v := get(); v != last {
			last, lastChange = v, time.Now()
		}
	}
	return last
}

// TestM0ProbeSharesSocket checks that echo probes and stray UDP packets
// share the WireGuard socket without disturbing it. A is the tunnel under
// test. It receives, from an unrelated UDP socket, magic-prefixed packets,
// random garbage and WireGuard-looking junk, and it sends echo requests from
// its WireGuard socket to a separate echo server.
//
// Phase 1 (quiet socket, exact counts) proves where each kind of packet goes:
//
//   - Probe-magic packets go to the handler and never to the device. The
//     only observable of "reached the device" is wireguard-go's own log:
//     any packet whose first four bytes are not a WireGuard type 1..4 makes
//     the device log "Received message with unknown type". The garbage
//     packets are sent after the magic packets and must produce exactly that
//     many log lines (this is the control that proves the log observable
//     works); the magic packets, which are processed earlier by the same
//     receive goroutine, must have produced none.
//   - WireGuard-looking junk (type 1, right length, bad MAC) is dropped by
//     the device ("invalid mac1" is logged, again a control that it did
//     arrive).
//
// Phase 2 repeats the injections and sends echo probes while an 8 MiB HTTP
// transfer runs from B to A through the tunnel. It proves:
//
//   - Probes leave from the WireGuard socket: the echo server reports the
//     source port it saw, and that equals A.LocalPort() for every response.
//     The echo server listens on its own socket, so the only way it can see
//     that port is if the request really was sent from A's WireGuard socket.
//   - The tunnel is undisturbed: the body arrives with the right SHA-256 and
//     the peer's last-handshake time is unchanged.
//   - No packet is misrouted under load: counts may fall short (see below)
//     but never exceed what was sent to each destination.
//
// UDP may drop datagrams even on loopback: on a single CPU the transfer can
// fill a socket's receive queue faster than it is drained, and the kernel
// may cap our buffer size request (net.core.rmem_max). So phase 2 tolerates
// a few lost probes. Every check about where a packet went stays exact.
func TestM0ProbeSharesSocket(t *testing.T) {
	const (
		numMagic       = 20
		numGarbage     = 20
		numJunk        = 20
		bodySize       = 8 << 20
		minProbes      = 100
		maxLossPercent = 10 // of echo probes in phase 2; see above
	)

	// --- tunnels. A logs at debug level into a buffer we can inspect. ---
	logBuf := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	privA, _ := GeneratePrivateKey()
	privB, _ := GeneratePrivateKey()
	a, err := New(Config{PrivateKey: privA, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	b, err := New(Config{PrivateKey: privB})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })

	psk, err := GeneratePresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	lo := netip.MustParseAddr("127.0.0.1")
	// Same ordering trick as connectPair: B stays silent, A handshakes.
	if err := b.AddPeer(PeerConfig{PublicKey: privA.PublicKey(), PresharedKey: psk,
		Endpoint: netip.AddrPortFrom(lo, a.LocalPort()), PersistentKeepalive: -1}); err != nil {
		t.Fatal(err)
	}
	if err := a.AddPeer(PeerConfig{PublicKey: privB.PublicKey(), PresharedKey: psk,
		Endpoint: netip.AddrPortFrom(lo, b.LocalPort())}); err != nil {
		t.Fatal(err)
	}

	// --- HTTP server on B: /small and /big (8 MiB of random bytes). ---
	big := make([]byte, bodySize)
	rand.Read(big)
	wantSum := sha256.Sum256(big)
	ln, err := b.Net().ListenTCP(&net.TCPAddr{IP: b.Address().AsSlice(), Port: 8000})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/small", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })
	mux.HandleFunc("/big", func(w http.ResponseWriter, r *http.Request) { w.Write(big) })
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	base := "http://" + netip.AddrPortFrom(b.Address(), 8000).String()
	client := &http.Client{
		Transport: &http.Transport{DialContext: a.Net().DialContext},
		Timeout:   90 * time.Second,
	}
	t.Cleanup(client.CloseIdleConnections)

	// Warm up: completes the handshake so we have a baseline to compare.
	resp, err := client.Get(base + "/small")
	if err != nil {
		t.Fatalf("warm-up GET: %v", err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	before, err := a.PeerStats(privB.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	if before.LastHandshake.IsZero() {
		t.Fatal("no handshake after warm-up")
	}

	// --- echo server on its own loopback socket. ---
	echoConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { echoConn.Close() })
	go echo.Serve(echoConn)
	echoAddr := echoConn.LocalAddr().(*net.UDPAddr).AddrPort()

	// --- injector: an unrelated socket that sends into A's WG port. ---
	inj, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(a.LocalPort())})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inj.Close() })
	injAddr := inj.LocalAddr().(*net.UDPAddr).AddrPort()

	pl := &probeLog{nonces: map[[echo.NonceSize]byte]int{}, echoAddr: echoAddr, injAddr: injAddr}
	a.Bind().SetProbeHandler(pl.handle)
	injectedCount := func() int { _, _, n, _ := pl.snapshot(); return n }

	const unknownType, badMAC = "Received message with unknown type", "invalid mac1"

	// The three kinds of injected packet. Order matters for the log check:
	// all magic packets of a phase are sent before its garbage and junk.
	// One socket is read by one goroutine in order, so by the time the
	// last garbage line is logged every magic packet has been processed.
	sendInjected := func(pkt []byte) {
		if _, err := inj.Write(pkt); err != nil {
			t.Errorf("inject: %v", err)
		}
	}
	injectMagic := func() {
		pkt := append(append([]byte{}, echo.Magic[:]...), make([]byte, 40)...)
		pkt[4] = 0xFF // not a valid echo type; the handler just counts it
		sendInjected(pkt)
	}
	injectGarbage := func() {
		pkt := make([]byte, 64)
		rand.Read(pkt)
		pkt[0] = 0xEE // first uint32 can never be a WireGuard type 1..4
		sendInjected(pkt)
	}
	injectJunk := func() {
		pkt := make([]byte, 148) // size of a handshake initiation
		rand.Read(pkt[4:])
		pkt[0] = 1 // type 1, three zero bytes follow
		sendInjected(pkt)
	}

	// --- phase 1: quiet socket, exact counts. ---
	// The warm-up may have logged things, so take baselines.
	unknown0, mac0 := logBuf.count(unknownType), logBuf.count(badMAC)
	for i := 0; i < numMagic; i++ {
		injectMagic()
	}
	for i := 0; i < numGarbage; i++ {
		injectGarbage()
	}
	for i := 0; i < numJunk; i++ {
		injectJunk()
	}
	// Junk is sent last, so wait for its log lines first: once they are
	// all there, every earlier packet has been processed, and the other
	// counts can be read exactly (a magic packet that wrongly reached the
	// device would already be counted as an extra unknown-type line).
	mac1 := waitSettled(func() int { return logBuf.count(badMAC) }, mac0+numJunk)
	injected1 := waitSettled(injectedCount, numMagic)
	unknown1 := logBuf.count(unknownType)
	if injected1 != numMagic {
		t.Errorf("phase 1: handler got %d injected magic packets, want %d", injected1, numMagic)
	}
	if got := unknown1 - unknown0; got != numGarbage {
		t.Errorf("phase 1: device logged %d unknown-type messages, want exactly %d (garbage only; magic packets must not reach it)", got, numGarbage)
	}
	if got := mac1 - mac0; got != numJunk {
		t.Errorf("phase 1: device logged %d invalid-mac1 messages, want %d", got, numJunk)
	}

	// --- phase 2: the transfer, in the background. ---
	type result struct {
		sum [32]byte
		n   int64
		err error
	}
	resCh := make(chan result, 1)
	go func() {
		resp, err := client.Get(base + "/big")
		if err != nil {
			resCh <- result{err: err}
			return
		}
		defer resp.Body.Close()
		h := sha256.New()
		n, err := io.Copy(h, resp.Body)
		var r result
		copy(r.sum[:], h.Sum(nil))
		r.n, r.err = n, err
		resCh <- r
	}()

	// Probes and injections while the transfer runs.
	sentNonces := map[[echo.NonceSize]byte]bool{}
	sendProbe := func() {
		nonce, err := echo.RandomNonce()
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Bind().SendProbe(echoAddr, echo.NewRequest(nonce)); err != nil {
			t.Fatalf("SendProbe: %v", err)
		}
		sentNonces[nonce] = true
	}
	for i := 0; i < numMagic; i++ {
		injectMagic()
	}
	for i := 0; i < numGarbage; i++ {
		injectGarbage()
		sendProbe()
	}
	for i := 0; i < numJunk; i++ {
		injectJunk()
		sendProbe()
	}
	// Keep probing until the transfer is done and enough probes were sent.
	var res result
loop:
	for {
		select {
		case res = <-resCh:
			break loop
		default:
			sendProbe()
			time.Sleep(2 * time.Millisecond)
		}
	}
	for len(sentNonces) < minProbes {
		sendProbe()
	}
	sent := len(sentNonces)

	// --- transfer checks ---
	if res.err != nil {
		t.Fatalf("transfer failed: %v", res.err)
	}
	if res.n != bodySize || res.sum != wantSum {
		t.Fatalf("transfer corrupted: got %d bytes, checksum match=%v", res.n, res.sum == wantSum)
	}
	after, err := a.PeerStats(privB.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	if !after.LastHandshake.Equal(before.LastHandshake) {
		t.Fatalf("handshake was redone: %v -> %v", before.LastHandshake, after.LastHandshake)
	}

	// --- probe checks ---
	waitSettled(func() int { p, _, _, _ := pl.snapshot(); return len(p) }, sent)
	ports, nonces, injected, other := pl.snapshot()
	for _, p := range ports {
		if p != a.LocalPort() {
			t.Fatalf("echo server saw source port %d, want WireGuard port %d", p, a.LocalPort())
		}
	}
	for nonce, n := range nonces {
		if !sentNonces[nonce] {
			t.Errorf("echo response for a nonce that was never sent")
		}
		if n != 1 {
			t.Errorf("%d echo responses for one probe, want 1", n)
		}
	}
	if minResponses := sent - sent*maxLossPercent/100; len(ports) < minResponses {
		t.Errorf("got %d echo responses for %d probes, want at least %d", len(ports), sent, minResponses)
	} else if len(ports) < sent {
		t.Logf("%d of %d echo probes lost (tolerated)", sent-len(ports), sent)
	}
	if got := injected - injected1; got > numMagic {
		t.Errorf("phase 2: handler got %d injected magic packets, but only %d were sent", got, numMagic)
	}
	if other != 0 {
		t.Errorf("handler got %d packets from unexpected sources or malformed", other)
	}

	// --- device-side checks for phase 2: upper bounds only, see above. ---
	unknown2 := waitSettled(func() int { return logBuf.count(unknownType) }, unknown1+numGarbage)
	mac2 := waitSettled(func() int { return logBuf.count(badMAC) }, mac1+numJunk)
	if got := unknown2 - unknown1; got > numGarbage {
		t.Errorf("phase 2: device logged %d unknown-type messages, but only %d garbage packets were sent (magic packets reached it)", got, numGarbage)
	}
	if got := mac2 - mac1; got > numJunk {
		t.Errorf("phase 2: device logged %d invalid-mac1 messages, but only %d junk packets were sent", got, numJunk)
	}
}
