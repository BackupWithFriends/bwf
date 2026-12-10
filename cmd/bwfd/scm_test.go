package main

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"
)

// fakeSCM is the service manager's side of serveSCM in a test.
type fakeSCM struct {
	reqs chan scmRequest
	mu   sync.Mutex
	seen []scmStatus
	got  chan scmStatus
}

func newFakeSCM() *fakeSCM {
	return &fakeSCM{reqs: make(chan scmRequest), got: make(chan scmStatus, 16)}
}

func (f *fakeSCM) report(s scmStatus) {
	f.mu.Lock()
	f.seen = append(f.seen, s)
	f.mu.Unlock()
	f.got <- s
}

func (f *fakeSCM) next(t *testing.T) scmStatus {
	t.Helper()
	select {
	case s := <-f.got:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("no status reported")
	}
	return scmStatus{}
}

var (
	startPending = scmStatus{State: scmStartPending, WaitHint: 30 * time.Second}
	running      = scmStatus{State: scmRunning, Accepts: true}
	stopPending  = scmStatus{State: scmStopPending, WaitHint: 30 * time.Second}
)

// TestServeSCM: StartPending, Running once the local API listens, an
// Interrogate answered with the current status, Stop: StopPending and
// the context cancelled; the exit status is run's (contracts §35.2.1).
func TestServeSCM(t *testing.T) {
	for _, tc := range []struct {
		name string
		req  scmRequest
		code int
	}{
		{"stop", scmStop, 0},
		{"shutdown", scmShutdown, 0},
		{"stop, run fails", scmStop, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeSCM()
			readyNow := make(chan func())
			result := make(chan int, 1)
			go func() {
				result <- serveSCM(f.reqs, f.report, func(ctx context.Context, ready func()) int {
					readyNow <- ready
					<-ctx.Done()
					return tc.code
				})
			}()
			if s := f.next(t); s != startPending {
				t.Fatalf("first status %+v", s)
			}
			f.reqs <- scmInterrogate
			if s := f.next(t); s != startPending {
				t.Errorf("interrogate while starting: %+v", s)
			}
			ready := <-readyNow
			ready()
			ready() // a second call changes nothing
			if s := f.next(t); s != running {
				t.Fatalf("after ready: %+v", s)
			}
			f.reqs <- scmInterrogate
			if s := f.next(t); s != running {
				t.Errorf("interrogate while running: %+v", s)
			}
			f.reqs <- tc.req
			if s := f.next(t); s != stopPending {
				t.Errorf("after %v: %+v", tc.req, s)
			}
			if got := <-result; got != tc.code {
				t.Errorf("exit status %d, want %d", got, tc.code)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if want := []scmStatus{startPending, startPending, running, running, stopPending}; !reflect.DeepEqual(f.seen, want) {
				t.Errorf("statuses %+v, want %+v", f.seen, want)
			}
		})
	}
}

// TestServeSCMFailsToStart: run returns before it is ready (bwfd could
// not start): no Running, its exit status returned.
func TestServeSCMFailsToStart(t *testing.T) {
	f := newFakeSCM()
	code := serveSCM(f.reqs, f.report, func(context.Context, func()) int { return 3 })
	if code != 3 {
		t.Errorf("exit status %d", code)
	}
	if want := []scmStatus{startPending}; !reflect.DeepEqual(f.seen, want) {
		t.Errorf("statuses %+v", f.seen)
	}
}

// TestServeSCMStopsWhileStarting: a stop before ready (a shutdown of the
// computer) cancels run; a late ready reports nothing; a closed request
// channel is not a stop.
func TestServeSCMStopsWhileStarting(t *testing.T) {
	f := newFakeSCM()
	readyNow := make(chan func())
	result := make(chan int, 1)
	finish := make(chan struct{}) // run returns only then, so the requests below are read
	go func() {
		result <- serveSCM(f.reqs, f.report, func(ctx context.Context, ready func()) int {
			readyNow <- ready
			<-ctx.Done()
			ready()
			<-finish
			return 0
		})
	}()
	f.next(t)
	<-readyNow
	f.reqs <- scmShutdown
	if s := f.next(t); s != stopPending {
		t.Errorf("after shutdown: %+v", s)
	}
	f.reqs <- scmStop
	if s := f.next(t); s != stopPending {
		t.Errorf("a second stop: %+v", s)
	}
	close(f.reqs)
	close(finish)
	if got := <-result; got != 0 {
		t.Errorf("exit status %d", got)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.seen {
		if s.State == scmRunning {
			t.Errorf("Running reported after a stop: %+v", f.seen)
		}
	}
}

// TestServiceRecovery: restart after 10 s, 10 s, then 60 s; the count
// resets after a day (contracts §35.2.1).
func TestServiceRecovery(t *testing.T) {
	if want := []time.Duration{10 * time.Second, 10 * time.Second, time.Minute}; !reflect.DeepEqual(serviceRecovery, want) {
		t.Errorf("recovery %v", serviceRecovery)
	}
	if serviceRecoveryReset != 24*time.Hour {
		t.Errorf("reset %v", serviceRecoveryReset)
	}
}
