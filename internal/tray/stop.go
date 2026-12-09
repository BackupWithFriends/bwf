package tray

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// Stopping the laptop's bwfd (owner decision after M8): the tray's "Stop
// bwf" where the tray starts bwfd (Windows, macOS), and bwf-tray
// --stop-bwfd, which the Windows installer runs before it upgrades or
// removes bwf. bwfd is asked over the local API (POST /v1/shutdown) and
// stops as on SIGTERM; one that has not exited after StopGrace is ended
// (TerminateProcess on Windows, SIGKILL elsewhere). Its state is always
// written safely, so ending it loses at most the backup that was running.

// StopGrace is how long a stopping bwfd may take before it is ended.
const StopGrace = 30 * time.Second

const (
	// stopKillWait is how long an ended bwfd may take to go.
	stopKillWait = 5 * time.Second
	stopPoll     = 100 * time.Millisecond
)

// StopResult says how StopBwfd ended.
type StopResult int

const (
	// StopNotRunning: nothing listened on the socket.
	StopNotRunning StopResult = iota
	// StopClean: bwfd exited after it was asked.
	StopClean
	// StopKilled: bwfd did not exit within the grace time and was ended.
	StopKilled
)

// ErrStopTooOld: the bwfd on the socket does not know POST /v1/shutdown.
var ErrStopTooOld = errors.New("this bwfd is an older version that cannot be stopped from here")

// proc is a running process found by its id; per system (stop_*.go).
type proc interface {
	alive() bool
	kill() error
	release()
}

// StopBwfd stops the bwfd that answers on api, waiting up to grace for
// it to exit before it ends it. A device only: a box answers 409
// wrong_role, returned as the error.
func StopBwfd(ctx context.Context, api *localapi.Client, grace time.Duration, log *slog.Logger) (StopResult, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	cx, cancel := context.WithTimeout(ctx, actionTimeout)
	resp, err := api.Shutdown(cx)
	cancel()
	var nr *localapi.NotRunningError
	var ae *localapi.APIError
	switch {
	case errors.As(err, &nr):
		return StopNotRunning, nil
	case errors.As(err, &ae) && ae.Code == localapi.CodeUnknownAPI:
		return 0, ErrStopTooOld
	case err != nil:
		return 0, err
	case resp.PID <= 0:
		return 0, errors.New("bwfd did not say its process id")
	}
	p, err := openProc(resp.PID)
	if err != nil {
		// It cannot be opened: it has exited already (or, on Windows,
		// may not be opened, which StopBwfd cannot help).
		log.Info("tray: bwfd stopped", "pid", resp.PID)
		return StopClean, nil
	}
	defer p.release()
	if waitExit(ctx, p, grace) {
		log.Info("tray: bwfd stopped", "pid", resp.PID)
		return StopClean, nil
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	log.Warn("tray: bwfd did not stop in time; ending it", "pid", resp.PID, "waited", grace)
	if err := p.kill(); err != nil {
		return 0, fmt.Errorf("ending bwfd (process %d): %w", resp.PID, err)
	}
	if waitExit(ctx, p, stopKillWait) {
		return StopKilled, nil
	}
	return 0, fmt.Errorf("bwfd (process %d) did not end", resp.PID)
}

// waitExit polls until p has exited (true) or d has passed or ctx ended.
func waitExit(ctx context.Context, p proc, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		if !p.alive() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(stopPoll):
		}
	}
}
