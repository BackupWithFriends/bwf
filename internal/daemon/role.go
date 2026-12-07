package daemon

// Roles (contracts §24.2): a data directory is a box or a device. The
// role is chosen when the state file is made and never changes, except
// that --mode device converts an empty box state (a laptop first started
// without the flag).

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/state"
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
			d.log.Info("this data directory was an empty box; it is now a device (bwfd --mode device)")
			d.convertedToDevice = true
			return nil
		}
	}
	other := "a box"
	if role == state.RoleDevice {
		other = "a device"
	}
	return errors.New("this data directory belongs to " + other + "; use another --data directory")
}

// isDevice reports whether this daemon runs in device role.
func (d *Daemon) isDevice() bool { return d.store.Get().IsDevice() }

// Messages of 409 wrong_role (contracts §24.2.3).
const (
	msgDeviceRole = "This is a device: it backs up to its home box and has no friends or backup sets of its own."
	msgBoxRole    = "This is a box. Run this on the device."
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
