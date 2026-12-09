package tray

import (
	"context"
	"errors"
	"net"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// Unreachable is why the tray got no status (contracts §28.1.4).
type Unreachable int

const (
	NotRunning   Unreachable = iota // *localapi.NotRunningError: nothing listens
	NoPermission                    // *localapi.PermissionError
	NotAnswering                    // a timeout: the socket accepts, nothing answers in time
	BadAnswer                       // any other error (EOF, an answer that is not a status, an HTTP error)
)

// Classify sorts a failed status call.
func Classify(err error) Unreachable {
	var nr *localapi.NotRunningError
	var pe *localapi.PermissionError
	var ne net.Error
	switch {
	case errors.As(err, &nr):
		return NotRunning
	case errors.As(err, &pe):
		return NoPermission
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return NotAnswering
	}
	return BadAnswer
}
