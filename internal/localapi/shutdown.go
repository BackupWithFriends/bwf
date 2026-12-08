package localapi

import (
	"context"
	"net/http"
)

// Stopping a laptop's bwfd (owner decision after M8: the tray's "Stop
// bwf", and the Windows installer through bwf-tray --stop-bwfd).

// ShutdownResponse answers POST /v1/shutdown: the daemon's process id, so
// that the caller can wait for it to exit (and end it if it does not).
// The daemon stops after it has sent this answer.
type ShutdownResponse struct {
	PID int `json:"pid"`
}

// Shutdown asks the daemon to stop, as SIGTERM does. Only a device
// accepts it; a box answers 409 wrong_role (its service manager stops
// it). An older bwfd answers 404 unknown_api.
func (c *Client) Shutdown(ctx context.Context) (ShutdownResponse, error) {
	var out ShutdownResponse
	err := c.do(ctx, http.MethodPost, "/v1/shutdown", struct{}{}, &out)
	return out, err
}
