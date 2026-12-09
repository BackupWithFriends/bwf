package daemon

// The device's net watch (contracts §24.5.5): the wake rule with a fake
// clock, interface changes, and one event reaching each of the fetch loop
// and the hello loop.

import (
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/state"
)

// fakeDevClock is a device clock the test steps by hand.
type fakeDevClock struct {
	mu   sync.Mutex
	wall time.Time
	mono time.Duration
}

func (c *fakeDevClock) Wall() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wall
}

func (c *fakeDevClock) Mono() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mono
}

func (c *fakeDevClock) step(wall, mono time.Duration) {
	c.mu.Lock()
	c.wall, c.mono = c.wall.Add(wall), c.mono+mono
	c.mu.Unlock()
}

// fakeInterfaces is one Wi-Fi interface whose address the test changes.
type fakeInterfaces struct {
	mu   sync.Mutex
	addr netip.Prefix
}

func (f *fakeInterfaces) list() ([]net.Interface, map[string][]netip.Prefix, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return []net.Interface{{Index: 1, Name: "wlan0", Flags: net.FlagUp}},
		map[string][]netip.Prefix{"wlan0": {f.addr}}, nil
}

func (f *fakeInterfaces) set(p string) {
	f.mu.Lock()
	f.addr = netip.MustParsePrefix(p)
	f.mu.Unlock()
}

func TestIsWake(t *testing.T) {
	t.Parallel()
	tm := DefaultTiming() // NetWatch 1 s (test) or more, WakeGap 10 s
	tick := tm.NetWatch
	for _, c := range []struct {
		name       string
		wall, mono time.Duration
		want       bool
	}{
		{"an ordinary tick", tick, tick, false},
		{"a slow tick within the gap", tick + 5*time.Second, tick + 5*time.Second, false},
		{"wall stepped by more than the gap, monotonic did not move", tick + time.Hour, tick, true},
		{"wall stepped by exactly the gap", tick + tm.WakeGap, tick, false},
		{"wall stepped back", tick - time.Hour, tick, false},
		{"monotonic jumped (it counts sleep)", time.Hour, time.Hour, true},
		{"monotonic just past the tick and the gap", tick + tm.WakeGap + time.Millisecond, tick + tm.WakeGap + time.Millisecond, true},
	} {
		if got := isWake(c.wall, c.mono, tm); got != c.want {
			t.Errorf("%s: isWake(%v, %v) = %v, want %v", c.name, c.wall, c.mono, got, c.want)
		}
	}
}

// TestNetWatchEvents runs the real net watch loop of a device (made with
// New only, so no other loop takes the tokens) with a fake clock and
// fake interfaces. Each event runs onNetEvent (fast fetches, a discovery
// probe, and after a wake the catch-up run) and puts exactly one token
// into the fetch loop's channel and one into the hello loop's; a quiet
// tick puts none.
func TestNetWatchEvents(t *testing.T) {
	t.Parallel()
	clk := &fakeDevClock{wall: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
	ifs := &fakeInterfaces{}
	ifs.set("192.168.1.20/24")
	cfg := roleConfig(t, t.TempDir(), state.RoleDevice)
	cfg.Timing = &Timing{NetWatch: 10 * time.Millisecond, WakeGap: 10 * time.Second}
	cfg.hooks.clock = clk
	cfg.hooks.interfaces = ifs.list
	d, err := newRoleDaemon(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	go d.netWatchLoop(ctx)

	// drain empties the channels and reports what they held.
	type seen struct {
		fetch, hello, probe int
		run                 string
		fast                bool
	}
	drain := func() seen {
		var s seen
		for _, ch := range []struct {
			c *chan struct{}
			n *int
		}{{&d.dev.fetchEvent, &s.fetch}, {&d.dev.helloEvent, &s.hello}, {&d.net.kick, &s.probe}} {
			for {
				select {
				case <-*ch.c:
					*ch.n++
					continue
				default:
				}
				break
			}
		}
		select {
		case s.run = <-d.dev.runKick:
		default:
		}
		d.dev.mu.Lock()
		s.fast = time.Now().Before(d.dev.fastUntil)
		d.dev.fastUntil = time.Time{}
		d.dev.mu.Unlock()
		return s
	}
	ticks := func(n int) { time.Sleep(time.Duration(n) * d.timing.NetWatch) }
	// event waits for an event's tokens, then lets more ticks pass so
	// that a second, spurious event would show.
	event := func(what string) seen {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for len(d.dev.helloEvent) == 0 || len(d.dev.fetchEvent) == 0 {
			if time.Now().After(deadline) {
				t.Fatalf("%s: no event reached the loops", what)
			}
			time.Sleep(time.Millisecond)
		}
		ticks(10)
		return drain()
	}

	ticks(10)
	if s := drain(); s != (seen{}) {
		t.Fatalf("quiet ticks gave %+v", s)
	}

	clk.step(time.Hour, 0) // the wall clock jumps, the monotonic one does not: a wake
	if s := event("wall step"); s != (seen{fetch: 1, hello: 1, probe: 1, run: "catch_up", fast: true}) {
		t.Fatalf("wall step: %+v", s)
	}

	clk.step(time.Hour, time.Hour) // the monotonic clock counts the sleep: a wake
	if s := event("monotonic jump"); s != (seen{fetch: 1, hello: 1, probe: 1, run: "catch_up", fast: true}) {
		t.Fatalf("monotonic jump: %+v", s)
	}

	ifs.set("10.0.0.7/24") // another Wi-Fi: an event, not a wake
	if s := event("interface change"); s != (seen{fetch: 1, hello: 1, probe: 1, fast: true}) {
		t.Fatalf("interface change: %+v", s)
	}

	ticks(10)
	if s := drain(); s != (seen{}) {
		t.Fatalf("quiet ticks after the events gave %+v", s)
	}
}

// deadPathConn is a tunnel connection whose reads block until it is closed:
// a hello to a path that died with the network change.
type deadPathConn struct {
	net.Conn
	closed chan struct{}
	once   sync.Once
}

func (c *deadPathConn) Read([]byte) (int, error) {
	<-c.closed
	return 0, net.ErrClosed
}

func (c *deadPathConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// TestNetEventWhileHelloStalls: the device's hello loop is stuck in a
// hello to the box (up to LivenessTimeout) when the Wi-Fi changes. The
// event must still reinstall the box's candidates and start the fast
// window at once, not after the hello gives up, and not be lost to the
// fetch loop (review of slice 1: both loops read one shared channel, and
// the fetch loop could take both tokens).
func TestNetEventWhileHelloStalls(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	var (
		mu      sync.Mutex
		stall   bool
		stalled []*deadPathConn
	)
	ifs := &fakeInterfaces{}
	ifs.set("192.0.2.10/24")
	dev := w.newBox("laptop-a", func(c *Config) {
		deviceConfig(c)
		c.Timing.LivenessInterval = 500 * time.Millisecond
		c.Timing.LivenessTimeout = 20 * time.Second
		c.Timing.NetWatch = 100 * time.Millisecond
		c.hooks.interfaces = ifs.list
		c.TunnelConnHook = func(p netip.AddrPort, conn net.Conn, dialed bool) net.Conn {
			mu.Lock()
			defer mu.Unlock()
			if !stall || !dialed || p.Port() != 8001 {
				return conn
			}
			s := &deadPathConn{Conn: conn, closed: make(chan struct{})}
			stalled = append(stalled, s)
			return s
		}
	})
	enrolDevice(t, box, dev, "laptop-a")

	// The path dies: the next hello hangs.
	mu.Lock()
	stall = true
	mu.Unlock()
	waitFor(t, 10*time.Second, "a hello in flight on the dead path", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(stalled) > 0
	})
	since := time.Now()
	dev.d.dev.mu.Lock()
	dev.d.dev.fastUntil = time.Time{}
	dev.d.dev.mu.Unlock()

	ifs.set("198.51.100.20/24") // another network
	waitFor(t, 5*time.Second, "the network event handled while the hello hangs", func() bool {
		dev.d.dev.mu.Lock()
		defer dev.d.dev.mu.Unlock()
		return time.Now().Before(dev.d.dev.fastUntil)
	})
	mu.Lock()
	first := stalled[0]
	mu.Unlock()
	select {
	case <-first.closed:
		t.Fatalf("the stalled hello ended (after %v) before the event was handled; the test proves nothing", time.Since(since))
	default:
	}
	// Let the hellos through again; the device reconnects.
	mu.Lock()
	stall = false
	for _, s := range stalled {
		s.Close()
	}
	mu.Unlock()
}
