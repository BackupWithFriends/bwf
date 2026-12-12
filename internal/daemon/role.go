package daemon

// Roles (contracts §24.2): a data directory is a box or a device. The
// role is chosen when the state file is made and never changes, except
// that --mode device converts an empty box state (a laptop first started
// without the flag).

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/backupwithfriends/bwf/internal/bwfdlog"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
)

// devClock is a clock with separate wall and monotonic readings (the
// device's wake rule, §24.5.5); tests fake it.
type devClock interface {
	// Wall is the wall-clock time without a monotonic reading.
	Wall() time.Time
	// Mono is a monotonic reading (any origin).
	Mono() time.Duration
}

// realClock reads the process's clocks.
type realClock struct{ start time.Time }

func (c realClock) Wall() time.Time     { return time.Now().Round(0) }
func (c realClock) Mono() time.Duration { return time.Since(c.start) }

var processStart = time.Now()

// clock returns the device clock (a test's, or the real one).
func (d *Daemon) clock() devClock {
	if d.cfg.hooks.clock != nil {
		return d.cfg.hooks.clock
	}
	return realClock{start: processStart}
}

// checkRole applies the role rules of §24.2.1 after the state is open.
func (d *Daemon) checkRole(store *state.Store, existed bool) error {
	st := store.Get()
	role := st.Role
	if role == "" {
		role = state.RoleBox
	}
	if d.cfg.Mode == "" || d.cfg.Mode == role || !existed {
		return nil
	}
	if d.cfg.Mode == state.RoleDevice {
		converted := false
		err := store.Update(func(s *state.State) error {
			converted = s.ConvertToDevice()
			if !converted {
				return errNoChange
			}
			return nil
		})
		if err != nil && !errors.Is(err, errNoChange) {
			return err
		}
		if converted {
			d.log.Info("this data directory was an empty server; it is now a client (bwfd --mode client)")
			d.convertedToDevice = true
			return nil
		}
		if d.cfg.ModeSource == ModeChoice {
			// The server stopped being empty between the choice and the
			// restart: it stays a server.
			d.log.Warn("the client role was chosen, but this server is no longer empty; it stays a server")
			d.cfg.Mode = ""
			return nil
		}
	}
	return &RoleMismatchError{Dir: d.cfg.DataDir, Summary: (state.Summary{}).FromState(st), Started: d.modeStarted()}
}

// modeStarted says how the mode was asked for: "--mode client",
// "BWF_MODE=client".
func (d *Daemon) modeStarted() string {
	mode := d.cfg.Mode // stored as "box" or "device"; people read server and client
	switch mode {
	case "box":
		mode = "server"
	case "device":
		mode = "client"
	}
	if d.cfg.ModeSource == "env" {
		return "BWF_MODE=" + mode
	}
	return "--mode " + mode
}

// RoleMismatchError is a data directory of the other role (contracts
// §28.1.2). Error is the whole text, several lines; bwfd prints the first
// after "bwfd: " and the rest indented, and exits with status 3.
type RoleMismatchError struct {
	Dir     string        // the data directory, absolute
	Summary state.Summary // what it holds
	Started string        // the mode asked for, and how: "--mode client" or "BWF_MODE=client"
}

// ExitStatusRoleMismatch is bwfd's exit status for this error: starting
// again will not help.
const ExitStatusRoleMismatch = bwfdlog.ExitRoleMismatch

func (e *RoleMismatchError) Error() string {
	var b strings.Builder
	if e.Summary.Role == state.RoleDevice {
		to := "a client not connected to a server yet"
		if e.Summary.BoxName != "" {
			to = "a client backed up to " + e.Summary.BoxName
		}
		fmt.Fprintf(&b, "this data directory belongs to a client, not a server: %s is %s.\n", e.Dir, to)
		fmt.Fprintf(&b, "bwfd was started as a server (%s).\n", e.Started)
		b.WriteString("If this computer is that client, start bwfd with --mode client (bwf-tray and the bwfd user service do), or without --mode.\n")
		fmt.Fprintf(&b, "If this computer should be a server: stop bwfd, rename the folder %s (for example to %s-client-old), then start bwfd again.", e.Dir, e.Dir)
		return b.String()
	}
	fmt.Fprintf(&b, "this data directory belongs to a server, not a client: %s holds %s.\n", e.Dir, e.Summary.Holds())
	fmt.Fprintf(&b, "bwfd was started as a client (%s).\n", e.Started)
	b.WriteString("If this computer is that server, start bwfd without --mode client (on a server installed from a package: sudo systemctl start bwfd).\n")
	fmt.Fprintf(&b, "If this computer is a client and you do not need that server: stop bwf, rename the folder %s (for example to %s-server-old), then start bwf again. bwf makes a new, empty folder for the client; the old folder stays until you delete it.", e.Dir, e.Dir)
	return b.String()
}

// isDevice reports whether this daemon runs in device role.
func (d *Daemon) isDevice() bool { return d.store.Get().IsDevice() }

// Messages of 409 wrong_role (contracts §24.2.3).
const (
	msgDeviceRole = "This is a client: it backs up to its home server and has no friends or backup sets of its own."
	msgBoxRole    = "This is a server. Run this on the client."
)

func wrongRole(msg string) error {
	return &apiError{http.StatusConflict, localapi.CodeWrongRole, msg}
}

// boxOnly reports whether a local API request is for box role only
// (contracts §24.2.3). Settings are checked by the settings handler.
func boxOnly(method, path string) bool {
	for _, p := range []string{"/v1/invites", "/v1/accept", "/v1/partners", "/v1/hold", "/v1/set-purges",
		"/v1/sets", "/v1/recovery", "/v1/devices", "/v1/alerts"} {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

// deviceOnly reports whether a local API request is for device role only.
func deviceOnly(method, path string) bool {
	if path == "/v1/enrol" || strings.HasPrefix(path, "/v1/enrol/") {
		return true
	}
	if path == "/v1/device" || strings.HasPrefix(path, "/v1/device/") {
		return true
	}
	return false
}

// roleGate wraps the local API: the other role's routes answer 409
// wrong_role.
func (d *Daemon) roleGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !d.callerAdmin(r) {
			// A caller limited to the status routes (system install,
			// contracts §35.4) gets 403 admin_only from apiHandler for
			// every other route, the other role's included.
			next.ServeHTTP(w, r)
			return
		}
		dev := d.isDevice()
		switch {
		case dev && boxOnly(r.Method, r.URL.Path):
			d.writeAPIError(w, r, wrongRole(msgDeviceRole))
			return
		case !dev && deviceOnly(r.Method, r.URL.Path):
			d.writeAPIError(w, r, wrongRole(msgBoxRole))
			return
		}
		next.ServeHTTP(w, r)
	})
}
