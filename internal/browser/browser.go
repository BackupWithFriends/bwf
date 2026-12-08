// Package browser opens a web address in the user's default browser
// (contracts §26.8.6), for bwf-tray's "Open bwf" and "bwf web open".
//
// The address may carry a one-time sign-in token, so it is treated as a
// secret: it is passed to the opener as one argument (never through a
// shell) and no error this package returns contains it.
package browser

import (
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"strings"
	"time"
)

// waitOpener is how long Open waits for the opening program (xdg-open,
// open) to finish: they normally hand the address to the browser and
// exit at once, so a failure (no browser configured) shows within this
// time and is reported. A program still running after it (an xdg-open
// that runs the browser itself) is left to run and reaped in the
// background, so that the tray's loop is not held up.
var waitOpener = 2 * time.Second

// Open opens rawURL, an absolute http or https address, in the default
// browser.
func Open(rawURL string) error {
	if err := check(rawURL); err != nil {
		return err
	}
	return open(rawURL)
}

// check accepts only an absolute http or https URL with a host, so that
// nothing that starts with "-" or names a file or another scheme reaches
// the opener.
func check(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		strings.HasPrefix(rawURL, "-") || strings.ContainsAny(rawURL, " \t\r\n") {
		return errNotWeb
	}
	return nil
}

// errNotWeb is check's refusal.
var errNotWeb = errors.New("only an http or https address can be opened in a browser")

// run starts program with the address as its only argument and waits up
// to waitOpener for it. Errors name the program, never the address.
func run(program, rawURL string) error {
	cmd := exec.Command(program, rawURL)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("cannot start %s: %s", program, startReason(err))
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t := time.NewTimer(waitOpener)
	defer t.Stop()
	select {
	case err := <-done:
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return fmt.Errorf("%s failed (exit status %d)", program, ee.ExitCode())
		}
		if err != nil {
			return fmt.Errorf("%s failed", program)
		}
		return nil
	case <-t.C:
		// Still running (an opener that waits for the browser): it is
		// reaped by the goroutine above when it ends.
		return nil
	}
}

// startReason says why a program could not start, without arguments.
func startReason(err error) string {
	if errors.Is(err, exec.ErrNotFound) {
		return "it is not installed"
	}
	var pe interface{ Unwrap() error }
	if errors.As(err, &pe) {
		if inner := pe.Unwrap(); inner != nil {
			return inner.Error()
		}
	}
	return "it could not be run"
}
