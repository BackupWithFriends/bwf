package netstack

import (
	"errors"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestCloseWhileSending closes the TUN while application goroutines are
// still sending packets through the stack. Upstream's Close closed the
// channel WriteNotify sends on, so a send racing Close panicked with "send
// on closed channel" (or, under -race, was reported as a data race). Each
// round must finish without a panic, and Read must report os.ErrClosed.
func TestCloseWhileSending(t *testing.T) {
	rounds := 100
	if testing.Short() {
		rounds = 10
	}
	local := netip.MustParseAddr("192.0.2.1")
	remote := netip.AddrPortFrom(netip.MustParseAddr("192.0.2.2"), 9)
	for range rounds {
		dev, tnet, err := CreateNetTUN([]netip.Addr{local}, nil, 1280)
		if err != nil {
			t.Fatal(err)
		}

		// Stand in for WireGuard's RoutineReadFromTUN.
		readDone := make(chan error, 1)
		go func() {
			bufs := [][]byte{make([]byte, 2048)}
			sizes := []int{0}
			for {
				if _, err := dev.Read(bufs, sizes, 0); err != nil {
					readDone <- err
					return
				}
			}
		}()

		var stop atomic.Bool
		var wg sync.WaitGroup
		for range 16 {
			c, err := tnet.DialUDPAddrPort(netip.AddrPort{}, remote)
			if err != nil {
				t.Fatal(err)
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer c.Close()
				buf := make([]byte, 1000)
				for !stop.Load() {
					if _, err := c.Write(buf); err != nil {
						return
					}
				}
			}()
		}
		time.Sleep(10 * time.Millisecond)
		if err := dev.Close(); err != nil {
			t.Fatal(err)
		}
		// A second Close must not panic either.
		if err := dev.Close(); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-readDone:
			if !errors.Is(err, os.ErrClosed) {
				t.Fatalf("Read after Close: %v, want os.ErrClosed", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Read did not return after Close")
		}
		stop.Store(true)
		wg.Wait()
	}
}
