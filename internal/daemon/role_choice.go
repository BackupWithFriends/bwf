package daemon

// The first-run role choice of a system install (contracts §35.7): bwfd
// under --service without --mode starts an empty data directory as a
// server; while it is still empty an administrator may make it a client
// (POST /v1/role). bwfd then stops and Run returns a *RestartError; the
// caller (cmd/bwfd) starts it again at once in the same process with
// --mode client's conversion, so that the service never stops.

import (
	"fmt"
	"net/http"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
)

// ModeChoice is Config.ModeSource for a mode chosen over the local API
// (POST /v1/role): the restart after the choice.
const ModeChoice = "choice"

// RestartError ends Run when the role was chosen over the local API:
// the caller starts bwfd again with Config.Mode = Mode and
// Config.ModeSource = ModeChoice.
type RestartError struct {
	Mode string // state.RoleDevice
}

func (e *RestartError) Error() string { return "restarting as a client" }

// Refusals of POST /v1/role (contracts §35.7).
const (
	msgRoleNotSystem = "Only an all-users install of bwf on Windows or macOS chooses its role this way. Elsewhere start bwfd with --mode client (the tray does)."
	msgRoleFixed     = "bwfd was started with %s, so its role is fixed. Start it without --mode to choose."
	msgRoleNotEmpty  = "This server already holds %s: only an empty server can become a client."
	msgRoleToServer  = "This is a client: a client cannot become a server. Reinstall bwf to start again as a server."
)

// roleChoice reports whether the first-run wizard and bwf setup ask
// whether this computer is a server or a client (localapi.Status
// RoleChoice): a system install whose role was not fixed by --mode,
// still an empty server, whose setup has not begun (the wizard did not
// pass its first step).
func (d *Daemon) roleChoice(st *state.State) bool {
	return d.cfg.SystemInstall && d.cfg.Mode == "" && st.EmptyBox() && st.WebAdmin.WizardNamedAt.IsZero()
}

// handleRole is POST /v1/role: {"role": "device"} makes an empty server
// of a system install a client, then bwfd restarts as one (the answer
// says restarting); {"role": "box"} on a server and the role it already
// has change nothing.
func (d *Daemon) handleRole(_ http.ResponseWriter, r *http.Request) (any, error) {
	var req localapi.RoleRequest
	if err := decodeStrict(r, &req); err != nil {
		return nil, err
	}
	st := d.store.Get()
	have := roleName(st)
	switch req.Role {
	case state.RoleBox, state.RoleDevice:
	default:
		return nil, badRequest(`role must be "box" (server) or "device" (client)`)
	}
	if req.Role == have {
		return localapi.RoleResponse{Role: have}, nil
	}
	if have == state.RoleDevice {
		return nil, conflict(msgRoleToServer)
	}
	switch {
	case !d.cfg.SystemInstall:
		return nil, conflict(msgRoleNotSystem)
	case d.cfg.Mode != "":
		return nil, conflict(fmt.Sprintf(msgRoleFixed, d.modeStarted()))
	case !st.EmptyBox():
		return nil, conflict(fmt.Sprintf(msgRoleNotEmpty, (state.Summary{}).FromState(st).Holds()))
	}
	d.log.Info("an administrator chose the client role over the local API; restarting as a client")
	d.restartAs.Store(state.RoleDevice)
	// serve's select sees it, as for POST /v1/shutdown; the answer is
	// written before the API server closes.
	d.stopOnce.Do(func() { close(d.stopReq) })
	return localapi.RoleResponse{Role: state.RoleDevice, Restarting: true}, nil
}
