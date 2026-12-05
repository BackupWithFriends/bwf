package web

import (
	"crypto/tls"
	"net"
	"strings"
	"testing"
	"time"
)

// One source cannot hold every connection slot: past maxConnsPerSource
// open connections its next one is closed at once, while another source
// is still served (M6 review).
func TestConnectionsPerSource(t *testing.T) {
	e := newEnv(t, envOpts{})
	addr := strings.TrimPrefix(e.base, "https://")
	cfg := &tls.Config{InsecureSkipVerify: true}
	var held []net.Conn
	t.Cleanup(func() {
		for _, c := range held {
			c.Close()
		}
	})
	for i := 0; i < maxConnsPerSource; i++ {
		c, err := tls.Dial("tcp", addr, cfg)
		if err != nil {
			t.Fatalf("connection %d: %v", i+1, err)
		}
		held = append(held, c)
	}
	// The next one from 127.0.0.1 is closed before any handshake.
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", addr, cfg)
	if err == nil {
		c.Close()
		t.Fatal("a connection past the per-source limit was served")
	}
	// Another source address is still served (Linux answers on all of
	// 127/8; elsewhere the check is skipped).
	d := &net.Dialer{Timeout: 5 * time.Second, LocalAddr: &net.TCPAddr{IP: net.ParseIP("127.0.0.2")}}
	raw, err := d.Dial("tcp", addr)
	if err != nil {
		t.Skipf("no second loopback address: %v", err)
	}
	other := tls.Client(raw, cfg)
	defer other.Close()
	other.SetDeadline(time.Now().Add(5 * time.Second))
	if err := other.Handshake(); err != nil {
		t.Errorf("another source was refused: %v", err)
	}
	// Closing one frees its place (once the server has seen the close).
	held[0].Close()
	held = held[1:]
	for deadline := time.Now().Add(10 * time.Second); ; {
		c, err = tls.Dial("tcp", addr, cfg)
		if err == nil {
			held = append(held, c)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after closing one: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
