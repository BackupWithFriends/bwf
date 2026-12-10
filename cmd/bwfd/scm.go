package main

import (
	"context"
	"sync"
	"time"
)

// The Windows service control manager's side of bwfd --service
// (contracts §35.2.1), written without the Windows types so that it is
// tested on every system; service_windows.go connects it to
// golang.org/x/sys/windows/svc.

// scmState is a state bwfd reports to the service manager. Stopped is
// not here: the svc package reports it when the handler returns.
type scmState int

const (
	scmStartPending scmState = iota
	scmRunning
	scmStopPending
)

// scmStatus is one status report.
type scmStatus struct {
	State scmState
	// Accepts: the service takes Stop and Shutdown (while Running).
	Accepts  bool
	WaitHint time.Duration
}

// scmRequest is a control request from the service manager.
type scmRequest int

const (
	scmInterrogate scmRequest = iota
	scmStop
	scmShutdown
)

const (
	// scmStartWait is StartPending's wait hint: bwfd listens within
	// seconds (no network wait comes before the local API).
	scmStartWait = 30 * time.Second
	// scmStopWait is StopPending's wait hint: bwfd's shutdown (§11.2) is
	// bounded below it.
	scmStopWait = 30 * time.Second
)

// The recovery actions bwfd sets on its own service at each start
// (contracts §35.2.1): a restart after each delay in turn, the last one
// repeating; the failure count resets after serviceRecoveryReset.
var serviceRecovery = []time.Duration{10 * time.Second, 10 * time.Second, 60 * time.Second}

const serviceRecoveryReset = 24 * time.Hour

// serveSCM runs bwfd under the service manager: it reports StartPending,
// starts run, reports Running once run calls ready, and on Stop or
// Shutdown cancels run's context and reports StopPending. It returns
// run's exit status when run returns, after which the caller reports
// Stopped. An Interrogate gets the current status again. reqs may be
// closed; report is called from serveSCM's goroutine only.
func serveSCM(reqs <-chan scmRequest, report func(scmStatus), run func(ctx context.Context, ready func()) int) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cur := scmStatus{State: scmStartPending, WaitHint: scmStartWait}
	report(cur)

	readyc := make(chan struct{})
	var once sync.Once
	ready := func() { once.Do(func() { close(readyc) }) }
	done := make(chan int, 1)
	go func() { done <- run(ctx, ready) }()

	stopping := false
	for {
		select {
		case <-readyc:
			readyc = nil
			if !stopping {
				cur = scmStatus{State: scmRunning, Accepts: true}
				report(cur)
			}
		case r, ok := <-reqs:
			if !ok {
				reqs = nil
				continue
			}
			switch r {
			case scmInterrogate:
				report(cur)
			case scmStop, scmShutdown:
				if stopping {
					report(cur)
					continue
				}
				stopping = true
				cancel()
				cur = scmStatus{State: scmStopPending, WaitHint: scmStopWait}
				report(cur)
			}
		case code := <-done:
			return code
		}
	}
}
