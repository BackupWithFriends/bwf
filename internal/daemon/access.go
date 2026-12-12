package daemon

import (
	"context"
	"net"
	"net/http"
	"sync"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// apiTier is who may call a local API route in a system install
// (contracts §35.4). Outside a system install everyone who can open the
// socket may call every route.
type apiTier int

const (
	// tierAdmin: administrators of the computer and the service account.
	tierAdmin apiTier = iota
	// tierStatus: also everyone else who can connect; repo_url emptied.
	tierStatus
)

// apiTiers is the tier of every route the local API registers
// (apiRoutes). A route missing here is tierAdmin; TestAPITiersComplete
// fails when a registered route is missing, so that a new route is a
// deliberate choice. Only the two routes the tray polls are status.
var apiTiers = map[string]apiTier{
	"GET /v1/status": tierStatus,
	"GET /v1/alerts": tierStatus,

	"POST /v1/invites":                        tierAdmin,
	"GET /v1/invites/{id}":                    tierAdmin,
	"DELETE /v1/invites/{id}":                 tierAdmin,
	"POST /v1/accept":                         tierAdmin,
	"GET /v1/partners/{ref}":                  tierAdmin,
	"POST /v1/partners/{ref}/{action}":        tierAdmin,
	"PUT /v1/partners/{ref}/name":             tierAdmin,
	"POST /v1/partners/{ref}/unpair":          tierAdmin,
	"POST /v1/partners/{ref}/unpair/cancel":   tierAdmin,
	"POST /v1/partners/{ref}/unpair/delete":   tierAdmin,
	"POST /v1/partners/{ref}/forget":          tierAdmin,
	"POST /v1/partners/{ref}/removal/dismiss": tierAdmin,
	"POST /v1/partners/{ref}/replace":         tierAdmin,
	"POST /v1/partners/{ref}/replace/confirm": tierAdmin,
	"POST /v1/partners/{ref}/replace/decline": tierAdmin,
	"POST /v1/partners/{ref}/block":           tierAdmin,
	"POST /v1/partners/{ref}/unblock":         tierAdmin,
	"POST /v1/sets/{ref}/fetch":               tierAdmin,
	"GET /v1/fetches/{id}":                    tierAdmin,
	"POST /v1/fetches/{id}/cancel":            tierAdmin,
	"GET /v1/hold":                            tierAdmin,
	"PUT /v1/partners/{ref}/hold":             tierAdmin,
	"POST /v1/partners/{ref}/hold/approve":    tierAdmin,
	"POST /v1/partners/{ref}/hold/freeze":     tierAdmin,
	"POST /v1/partners/{ref}/hold/unfreeze":   tierAdmin,
	"POST /v1/partners/{ref}/hold/put-back":   tierAdmin,
	"GET /v1/set-purges":                      tierAdmin,
	"POST /v1/set-purges":                     tierAdmin,
	"DELETE /v1/set-purges/{set_id}":          tierAdmin,
	"GET /v1/settings":                        tierAdmin,
	"PUT /v1/settings":                        tierAdmin,
	"GET /v1/diagnose":                        tierAdmin,
	"GET /v1/doctor":                          tierAdmin,
	"GET /v1/events":                          tierAdmin,
	"POST /v1/alerts/test":                    tierAdmin,
	"GET /v1/sets":                            tierAdmin,
	"POST /v1/sets":                           tierAdmin,
	"GET /v1/sets/{ref}":                      tierAdmin,
	"PUT /v1/sets/{ref}":                      tierAdmin,
	"DELETE /v1/sets/{ref}":                   tierAdmin,
	"POST /v1/sets/{ref}/run":                 tierAdmin,
	"POST /v1/sets/{ref}/copy/retry":          tierAdmin,
	"GET /v1/sets/{ref}/snapshots":            tierAdmin,
	"POST /v1/sets/{ref}/restore":             tierAdmin,
	"GET /v1/restores":                        tierAdmin,
	"GET /v1/restores/{id}":                   tierAdmin,
	"POST /v1/restores/{id}/cancel":           tierAdmin,
	"GET /v1/recovery":                        tierAdmin,
	"POST /v1/recovery/init":                  tierAdmin,
	"POST /v1/recovery/sheet":                 tierAdmin,
	"POST /v1/recovery/challenge":             tierAdmin,
	"POST /v1/recovery/confirm":               tierAdmin,
	"POST /v1/recovery/import":                tierAdmin,
	"GET /v1/recovery/remote-sets":            tierAdmin,
	"POST /v1/recovery/adopt":                 tierAdmin,
	"GET /v1/browse":                          tierAdmin,
	"GET /v1/sizes":                           tierAdmin,
	"GET /v1/presets":                         tierAdmin,
	"GET /v1/space":                           tierAdmin,
	"GET /v1/web":                             tierAdmin,
	"POST /v1/web/setup-token":                tierAdmin,
	"POST /v1/web/password":                   tierAdmin,
	"POST /v1/web/logout-all":                 tierAdmin,
	"POST /v1/web/signin-link":                tierAdmin,
	"POST /v1/shutdown":                       tierAdmin,
	"POST /v1/role":                           tierAdmin,
	// Devices (contracts §24.11): the box's routes and the device's.
	"GET /v1/devices":                          tierAdmin,
	"POST /v1/devices":                         tierAdmin,
	"GET /v1/devices/enrolments/{id}":          tierAdmin,
	"POST /v1/devices/enrolments/{id}/confirm": tierAdmin,
	"DELETE /v1/devices/enrolments/{id}":       tierAdmin,
	"GET /v1/devices/{ref}":                    tierAdmin,
	"PUT /v1/devices/{ref}":                    tierAdmin,
	"POST /v1/devices/{ref}/revoke":            tierAdmin,
	"POST /v1/devices/{ref}/confirm":           tierAdmin,
	"POST /v1/enrol":                           tierAdmin,
	"GET /v1/enrol":                            tierAdmin,
	"POST /v1/enrol/confirm":                   tierAdmin,
	"POST /v1/enrol/cancel":                    tierAdmin,
	"POST /v1/enrol/forget":                    tierAdmin,
	"GET /v1/device":                           tierAdmin,
	"PUT /v1/device":                           tierAdmin,
	"POST /v1/device/run":                      tierAdmin,
	"GET /v1/device/history":                   tierAdmin,
	"GET /v1/device/suggestions":               tierAdmin,
	"GET /v1/device/snapshots":                 tierAdmin,
	"GET /v1/device/snapshots/{id}/ls":         tierAdmin,
	"POST /v1/device/restore":                  tierAdmin,
}

// errAdminOnly is the answer to a caller who is not an administrator on
// a route that is not a status route (contracts §35.4).
var errAdminOnly = &apiError{http.StatusForbidden, localapi.CodeAdminOnly, localapi.AdminOnlyText}

// callerAdminKey is the request context key of whether the local API
// caller is an administrator of the computer, set once per connection by
// the API server's ConnContext in a system install: a func() bool that
// decides at most once (a bool in tests).
type callerAdminKey struct{}

// callerAdmin reports whether the request's caller may use every route:
// always outside a system install; in one, only when the connection's
// caller was found to be an administrator or the service account (a
// missing or failed decision is status only).
func (d *Daemon) callerAdmin(r *http.Request) bool {
	if !d.cfg.SystemInstall {
		return true
	}
	switch v := r.Context().Value(callerAdminKey{}).(type) {
	case func() bool:
		return v()
	case bool:
		return v
	}
	return false
}

// apiConnContext is the local API server's ConnContext: the caller's
// user id for a sign-in link bound to it (§26.8), and in a system
// install whether the caller is an administrator (§35.4). Both are
// decided once per connection. ConnContext runs on the accept loop, so
// what may be slow (macOS asks dsmemberutil) is decided at the
// connection's first request instead, still once.
func (d *Daemon) apiConnContext(ctx context.Context, c net.Conn) context.Context {
	ctx = context.WithValue(ctx, peerUIDKey{}, socketPeerUID(c))
	if d.cfg.SystemInstall {
		ctx = context.WithValue(ctx, callerAdminKey{}, d.peerIsAdmin(c))
	}
	return ctx
}

// peerIsAdmin decides whether the process at the other end of a local
// API connection is an administrator of the computer or runs as the
// service account (contracts §35.4): Config.PeerAdmin when set (tests),
// else this system's check (access_*.go). Any failure is false. What
// must be read while the connection is fresh (the peer's process or
// user id) is read now; the returned function finishes the decision
// once.
func (d *Daemon) peerIsAdmin(c net.Conn) func() bool {
	if d.cfg.PeerAdmin != nil {
		v := d.cfg.PeerAdmin(c)
		return func() bool { return v }
	}
	return sync.OnceValue(d.systemPeerAdmin(c))
}

// redactForStatus empties every repo_url of an answer given to a caller
// who is not an administrator (contracts §35.4): in a system install the
// URL carries the forwarder token.
func redactForStatus(v any) any {
	s, ok := v.(localapi.Status)
	if !ok {
		return v
	}
	for i := range s.Partners {
		p := &s.Partners[i]
		p.RepoURL = ""
		for j := range p.MyData.Repositories {
			p.MyData.Repositories[j].RepoURL = ""
		}
		for j := range p.TheirData.Repositories {
			p.TheirData.Repositories[j].RepoURL = ""
		}
	}
	return s
}
