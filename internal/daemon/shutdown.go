package daemon

import (
	"net/http"
	"os"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// msgStopBox refuses POST /v1/shutdown on a box: its service manager
// starts and stops it, and would not know that it stopped.
const msgStopBox = "This is a server: stop it with what started it (sudo systemctl stop bwfd, or docker stop bwf)."

// handleShutdown is POST /v1/shutdown (owner decision after M8: the
// tray's "Stop bwf" and bwf-tray --stop-bwfd). A device stops as on
// SIGTERM, after this answer, which carries its process id so that the
// caller can wait for it to exit. A box refuses (409 wrong_role).
func (d *Daemon) handleShutdown(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := decodeStrict(r, &struct{}{}); err != nil {
		return nil, err
	}
	if !d.isDevice() {
		return nil, wrongRole(msgStopBox)
	}
	// serve's select sees it; the API server's Shutdown then waits for
	// this answer to be written before it closes the connection.
	d.stopOnce.Do(func() { close(d.stopReq) })
	return localapi.ShutdownResponse{PID: os.Getpid()}, nil
}
