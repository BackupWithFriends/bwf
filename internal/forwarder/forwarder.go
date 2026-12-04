// Package forwarder is the local end of a partner's storage (plan §8.3,
// contracts §17.3): a TCP listener on this box (127.0.0.1 by default) whose
// connections are carried through the WireGuard tunnel to the partner's
// storage service, [partner tunnel address]:8000. restic talks to it as
// rest:http://127.0.0.1:8431/.
//
// The forwarder does not look at the traffic. When it cannot reach the
// partner it answers the local client with a minimal HTTP error itself, so
// that restic prints a clear reason at once instead of waiting.
package forwarder

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"
)

// DialTimeout bounds one dial through the tunnel.
const DialTimeout = 10 * time.Second

// How long the forwarder keeps reading a refused client's request before
// closing, so that the client sees the error response rather than a reset.
const drainTimeout = 2 * time.Second

// Status lines of the forwarder's own answers. restic prints them as
// "unexpected HTTP response (503): 503 bwf tunnel to partner is down".
const (
	reasonDown        = "bwf tunnel to partner is down"
	reasonUnreachable = "bwf cannot reach the partner's storage"
)

// Config configures a Forwarder.
type Config struct {
	// Listen is the local address: the forwarder bind setting and the
	// pairing's forwarder port. Port 0 picks a free port (tests).
	Listen netip.AddrPort
	// Dial opens a connection to the partner's storage service through
	// the tunnel. Required.
	Dial func(ctx context.Context) (net.Conn, error)
	// Ready reports whether the tunnel to the partner is up. When it is
	// not, connections are refused at once, without a dial. nil means
	// always ready.
	Ready func() bool
	// DialTimeout bounds each dial; 0 means DialTimeout.
	DialTimeout time.Duration
	// Logger receives debug lines about refused connections; nil
	// discards.
	Logger *slog.Logger
}

// Forwarder is one listening forwarder. Make it with Listen.
type Forwarder struct {
	cfg  Config
	ln   net.Listener
	addr netip.AddrPort
	log  *slog.Logger

	ctx    context.Context // cancelled by Close; bounds dials
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]struct{} // both ends of every connection in flight
}

// Listen starts listening and serving. Close stops it.
func Listen(cfg Config) (*Forwarder, error) {
	if cfg.Dial == nil {
		return nil, errors.New("forwarder: no dial function")
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = DialTimeout
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	ln, err := net.Listen("tcp", cfg.Listen.String())
	if err != nil {
		return nil, err
	}
	addr, err := netip.ParseAddrPort(ln.Addr().String())
	if err != nil {
		ln.Close()
		return nil, fmt.Errorf("forwarder: unexpected listen address %s", ln.Addr())
	}
	ctx, cancel := context.WithCancel(context.Background())
	f := &Forwarder{
		cfg:    cfg,
		ln:     ln,
		addr:   addr,
		log:    log,
		ctx:    ctx,
		cancel: cancel,
		conns:  make(map[net.Conn]struct{}),
	}
	f.wg.Add(1)
	go f.acceptLoop()
	return f, nil
}

// Addr returns the address the forwarder listens on.
func (f *Forwarder) Addr() netip.AddrPort { return f.addr }

// Close stops listening, closes every connection in flight, and waits
// until every goroutine of the forwarder has finished.
func (f *Forwarder) Close() error {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		f.wg.Wait()
		return nil
	}
	f.closed = true
	conns := f.conns
	f.conns = nil
	f.mu.Unlock()

	f.cancel()
	err := f.ln.Close()
	for c := range conns {
		c.Close()
	}
	f.wg.Wait()
	return err
}

func (f *Forwarder) acceptLoop() {
	defer f.wg.Done()
	var backoff time.Duration
	for {
		c, err := f.ln.Accept()
		if err != nil {
			if f.isClosed() || errors.Is(err, net.ErrClosed) {
				return
			}
			// Any other error is transient (too many open files, a
			// connection aborted before it was accepted). Keep the
			// forwarder alive and back off as net/http does: 5 ms
			// doubling up to 1 s.
			if backoff == 0 {
				backoff = 5 * time.Millisecond
			} else if backoff *= 2; backoff > time.Second {
				backoff = time.Second
			}
			f.log.Debug("forwarder accept failed; retrying", "err", err, "retry_in", backoff)
			select {
			case <-time.After(backoff):
			case <-f.ctx.Done():
				return
			}
			continue
		}
		backoff = 0
		if !f.track(c) {
			c.Close()
			return
		}
		f.wg.Add(1)
		go f.handle(c)
	}
}

// track registers c so that Close can close it. It returns false once the
// forwarder is closed.
func (f *Forwarder) track(c net.Conn) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return false
	}
	f.conns[c] = struct{}{}
	return true
}

// isClosed reports whether Close has been called.
func (f *Forwarder) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

func (f *Forwarder) untrack(c net.Conn) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.conns, c)
}

// handle forwards one local connection.
func (f *Forwarder) handle(local net.Conn) {
	defer f.wg.Done()
	defer f.untrack(local)
	defer local.Close()

	if f.cfg.Ready != nil && !f.cfg.Ready() {
		f.log.Debug("forwarder connection refused: the tunnel is down")
		refuse(local, reasonDown, "bwfd: the tunnel to this partner is down. Check the partner with: bwf status\n")
		return
	}
	ctx, cancel := context.WithTimeout(f.ctx, f.cfg.DialTimeout)
	remote, err := f.cfg.Dial(ctx)
	cancel()
	if err != nil {
		f.log.Debug("forwarder could not reach the partner's storage", "err", err)
		refuse(local, reasonUnreachable, "bwfd: could not reach the partner's storage through the tunnel. Check the partner with: bwf status\n")
		return
	}
	if !f.track(remote) {
		remote.Close()
		return
	}
	defer f.untrack(remote)
	defer remote.Close()
	splice(local, remote)
}

// splice copies in both directions until both are finished. When one
// direction ends, the other side's write half is closed (if the
// connection supports it) so that the end of a request or response is
// passed on.
//
// An error in one direction does not cut the other one off at once: the
// other direction gets up to drainTimeout to pass on what has already
// arrived, and then both connections are closed by the caller. This
// matters when the storage service answers an upload early (507 over
// quota) and then closes the connection with the rest of the upload
// unread: the write towards it fails, but its answer is already on the
// way back and must still reach restic.
func splice(a, b net.Conn) {
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		_, err := io.Copy(dst, src)
		cw, canHalfClose := dst.(interface{ CloseWrite() error })
		switch {
		case err == nil && canHalfClose:
			cw.CloseWrite()
		case err == nil:
			// No half-close: ending the connection is the only way to
			// pass the end on.
			a.Close()
			b.Close()
		default:
			deadline := time.Now().Add(drainTimeout)
			_ = a.SetDeadline(deadline)
			_ = b.SetDeadline(deadline)
			if canHalfClose {
				cw.CloseWrite() // what dst has received so far is all it gets
			}
		}
		done <- struct{}{}
	}
	go cp(a, b)
	go cp(b, a)
	<-done
	<-done
}

// refuse answers a local client with a complete HTTP error response and
// closes the connection.
//
// It first waits for the request's header (up to drainTimeout): an HTTP
// client treats an answer that arrives before it has sent its request as
// garbage on an idle connection, not as the response. After answering it
// keeps reading the rest of the request for a moment, so that closing
// does not reset the connection before the client has read the answer.
func refuse(c net.Conn, reason, body string) {
	_ = c.SetReadDeadline(time.Now().Add(drainTimeout))
	var head []byte
	buf := make([]byte, 4096)
	for len(head) < 64<<10 && !bytes.Contains(head, []byte("\r\n\r\n")) {
		n, err := c.Read(buf)
		head = append(head, buf[:n]...)
		if err != nil {
			break
		}
	}
	_ = c.SetWriteDeadline(time.Now().Add(drainTimeout))
	_, _ = fmt.Fprintf(c, "HTTP/1.1 503 %s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		reason, len(body), body)
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
	_ = c.SetReadDeadline(time.Now().Add(drainTimeout))
	_, _ = io.Copy(io.Discard, io.LimitReader(c, 16<<20))
}
