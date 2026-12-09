package control

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

// ServerConfig configures the control API handler.
type ServerConfig struct {
	// Software is this box's software string, for example "bwf/0.1.0".
	Software string
	// Versions is the list of control API versions served; nil means
	// Versions. Tests override it for the version-mismatch test.
	Versions []int
	// Identify maps a caller's tunnel address to the local pairing ID. It
	// returns false for an address that is not a current partner. Required.
	Identify func(remote netip.Addr) (pairingID string, ok bool)
	// OnHello, if non-nil, is called after a successful hello, for example
	// to record the partner's software string and the agreed version.
	OnHello func(pairingID string, req HelloRequest, agreed int)
	// Status, if non-nil, reports the caller's repositories on this box
	// for GET /v1/status (contracts §18.1). nil, or an error, answers 503:
	// the repository is not being served yet. The control package imports
	// no storage code (contracts §0.2); the daemon supplies this.
	// maxRepositories is the caller's max_repositories query, clamped
	// (ClampMaxRepositories, contracts §23.5.2); the listing is cut to it.
	Status func(pairingID string, maxRepositories int) (StatusResponse, error)
	// LegacyStatus ignores the max_repositories query (always
	// LegacyMaxRepositories), as an M7 box does (daemon.Config.M7Wire).
	LegacyStatus bool
	// Removal handles POST /v1/removal (contracts §23.2.5): the caller
	// tells this box that its owner removed this box's data there. nil
	// answers 404 unknown_api (an older box, or daemon.Config.M7Wire). An
	// error wrapping ErrTooMany answers 429 too_many; any other 503.
	Removal func(pairingID string, n RemovalNotice) error
	// Hold handles POST /v1/hold, PutBack POST /v1/hold/put-back, for the
	// caller's own area (contracts §21.3.2, §21.3.3). nil answers 404
	// unknown_api (an older storer, or daemon.Config.HoldUnsupported); an
	// error wrapping ErrNotFrozen answers 409 not_frozen, ErrBadHold 400,
	// any other 503.
	Hold    func(pairingID string, req HoldRequest) (HoldReport, error)
	PutBack func(ctx context.Context, pairingID string, repos []string) (PutBackResult, error)
	// Unpair handles POST /v1/unpair, CancelUnpair POST /v1/unpair/cancel
	// and RegisterIdentity POST /v1/recovery-identity (contracts
	// §22.7.4). With Unpair nil, POST /v1/unpair answers 501 (as since
	// M2) and the other two 404 unknown_api: an older box, or
	// daemon.Config.LifecycleUnsupported. CancelUnpair answers 409
	// cannot_resume for an error wrapping ErrCannotResume (its text is
	// the message); RegisterIdentity 409 identity_conflict for
	// ErrIdentityConflict and 409 unpaired for ErrUnpaired. Any other
	// error answers 503.
	Unpair           func(pairingID string) (UnpairReport, error)
	CancelUnpair     func(pairingID string) (resumed bool, err error)
	RegisterIdentity func(pairingID string, pub []byte) (IdentityReport, error)
	// IdentifyDevice maps a caller's tunnel address to an enrolled
	// device's local id (contracts §24.6). nil: no device is served (404
	// unknown_api on every device route for a caller that is not a
	// partner). Identify and IdentifyDevice never both know an address.
	IdentifyDevice func(remote netip.Addr) (deviceID string, ok bool)
	// Device handlers; each answers only callers that IdentifyDevice
	// knows. A nil handler answers 404 unknown_api (daemon.Config.
	// OldBoxWire: the box behaves as one older than device support while
	// still answering the device's hello). Errors: a *BusyError or
	// ErrDeviceBusy answers 409 busy, ErrDevicePaused 409 paused,
	// ErrSessionNotFound 404 not_found, anything else 503 unavailable.
	DeviceConfig  func(deviceID string) (DeviceConfig, error)
	DeviceStatus  func(deviceID string) (DeviceStatus, error)
	DeviceSession func(deviceID string, req DeviceSessionRequest) (DeviceSession, error)
	DeviceRenew   func(deviceID, sessionID string) (DeviceRenewal, error)
	DeviceEnd     func(deviceID, sessionID string, req DeviceSessionEnd) error
	// OnDeviceHello is called after a device's successful hello (it must
	// not wait for the state store, as OnHello).
	OnDeviceHello func(deviceID string, req HelloRequest, agreed int)
	// Logger receives one debug line per refused request; nil discards.
	Logger *slog.Logger
}

type server struct {
	cfg ServerConfig
	log *slog.Logger
}

// NewServer returns the control API handler. The daemon serves it with an
// http.Server on its own tunnel address, port 8001, inside the netstack.
func NewServer(cfg ServerConfig) http.Handler {
	if cfg.Versions == nil {
		cfg.Versions = Versions
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &server{cfg: cfg, log: log.With("component", "control")}
}

// ServeHTTP routes by hand: there are only a few paths.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	// Identify the caller first, for every path. With correct AllowedIPs an
	// unknown source cannot reach us at all; this is defence in depth.
	remote, ok := remoteAddr(r)
	var pairingID string
	if ok && s.cfg.Identify != nil {
		pairingID, ok = s.cfg.Identify(remote)
	} else {
		ok = false
	}
	if !ok && remote.IsValid() {
		// Not a partner: an enrolled device? A device reaches hello and
		// the device routes only (contracts §24.6).
		if s.cfg.IdentifyDevice == nil {
			if isDevicePath(r.URL.Path) {
				s.unknownAPI(w)
				return
			}
		} else if deviceID, isDev := s.cfg.IdentifyDevice(remote); isDev {
			switch {
			case r.URL.Path == "/v1/hello":
				if allowMethod(w, r, http.MethodPost) {
					s.hello(w, r, deviceID, true)
				}
			case isDevicePath(r.URL.Path):
				s.device(w, r, deviceID)
			default:
				s.log.Debug("control friend route refused to a client")
				writeError(w, http.StatusForbidden, "unknown_peer", "this address is not a friend of this server")
			}
			return
		}
	}
	if ok && isDevicePath(r.URL.Path) {
		s.log.Debug("control client route refused to a friend")
		writeError(w, http.StatusForbidden, "unknown_peer", "this address is not a client of this server")
		return
	}
	if !ok {
		s.log.Debug("control request from an unknown address refused")
		writeError(w, http.StatusForbidden, "unknown_peer", "this address is not a friend of this server")
		return
	}

	switch r.URL.Path {
	case "/v1/hello":
		if !allowMethod(w, r, http.MethodPost) {
			return
		}
		s.hello(w, r, pairingID, false)
	case "/v1/status":
		if !allowMethod(w, r, http.MethodGet) {
			return
		}
		max := ClampMaxRepositories(r.URL.Query().Get("max_repositories"))
		if s.cfg.LegacyStatus {
			max = LegacyMaxRepositories
		}
		s.status(w, pairingID, max)
	case "/v1/removal":
		if s.cfg.Removal == nil {
			writeError(w, http.StatusNotFound, "unknown_api", "unknown path or API version")
			return
		}
		if !allowMethod(w, r, http.MethodPost) {
			return
		}
		s.removal(w, r, pairingID)
	case "/v1/unpair":
		if !allowMethod(w, r, http.MethodPost) {
			return
		}
		if s.cfg.Unpair == nil {
			writeError(w, http.StatusNotImplemented, "not_implemented", "this server cannot end a pairing (it runs an older bwf)")
			return
		}
		s.unpair(w, r, pairingID)
	case "/v1/unpair/cancel":
		if s.cfg.CancelUnpair == nil {
			writeError(w, http.StatusNotFound, "unknown_api", "unknown path or API version")
			return
		}
		if !allowMethod(w, r, http.MethodPost) {
			return
		}
		s.cancelUnpair(w, r, pairingID)
	case "/v1/recovery-identity":
		if s.cfg.RegisterIdentity == nil {
			writeError(w, http.StatusNotFound, "unknown_api", "unknown path or API version")
			return
		}
		if !allowMethod(w, r, http.MethodPost) {
			return
		}
		s.registerIdentity(w, r, pairingID)
	case "/v1/hold":
		if s.cfg.Hold == nil {
			writeError(w, http.StatusNotFound, "unknown_api", "unknown path or API version")
			return
		}
		if !allowMethod(w, r, http.MethodPost) {
			return
		}
		s.hold(w, r, pairingID)
	case "/v1/hold/put-back":
		if s.cfg.PutBack == nil {
			writeError(w, http.StatusNotFound, "unknown_api", "unknown path or API version")
			return
		}
		if !allowMethod(w, r, http.MethodPost) {
			return
		}
		s.putBack(w, r, pairingID)
	default:
		writeError(w, http.StatusNotFound, "unknown_api", "unknown path or API version")
	}
}

// hello handles POST /v1/hello.
// For a device (isDevice) OnDeviceHello is called instead of OnHello.
func (s *server) hello(w http.ResponseWriter, r *http.Request, pairingID string, isDevice bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "request body is larger than 4096 bytes")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "could not read the request body")
		return
	}
	var req HelloRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "malformed JSON")
		return
	}
	if !validVersions(req.ControlVersions) {
		writeError(w, http.StatusBadRequest, "bad_request", "control_versions must list 1 to 16 versions from 1 to 65535")
		return
	}
	if !validSoftware(req.Software) {
		writeError(w, http.StatusBadRequest, "bad_request", "software must be 1 to 64 printable ASCII characters")
		return
	}

	agreed := negotiate(s.cfg.Versions, req.ControlVersions)
	if agreed == 0 {
		writeJSON(w, http.StatusConflict, errorBody{
			Error:           "no_common_version",
			Message:         (&VersionError{Protocol: "control API", Ours: s.cfg.Versions, Theirs: req.ControlVersions}).Error(),
			ControlVersions: slices.Clone(s.cfg.Versions),
		})
		return
	}
	switch {
	case isDevice && s.cfg.OnDeviceHello != nil:
		s.cfg.OnDeviceHello(pairingID, req, agreed)
	case !isDevice && s.cfg.OnHello != nil:
		s.cfg.OnHello(pairingID, req, agreed)
	}
	writeJSON(w, http.StatusOK, HelloResponse{
		ControlVersion:  agreed,
		ControlVersions: slices.Clone(s.cfg.Versions),
		Software:        s.cfg.Software,
	})
}

// status handles GET /v1/status: the caller's own repositories only. The
// caller was identified by its tunnel source address, so it cannot ask
// about another partner.
func (s *server) status(w http.ResponseWriter, pairingID string, maxRepositories int) {
	if s.cfg.Status == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "storage status is not available")
		return
	}
	sr, err := s.cfg.Status(pairingID, maxRepositories)
	if err != nil {
		s.log.Debug("control status not available", "partner_id", pairingID, "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "your repository on this server is not being served yet; try again later")
		return
	}
	if sr.Repositories == nil {
		sr.Repositories = []RepoStatus{}
	}
	// Never more than the caller said it can see (the daemon cuts the
	// listing already; this is defence in depth).
	if len(sr.Repositories) > maxRepositories {
		sr.Repositories = sr.Repositories[:maxRepositories]
	}
	writeJSON(w, http.StatusOK, sr)
}

// remoteAddr parses the caller's IP address from r.RemoteAddr.
func remoteAddr(r *http.Request) (netip.Addr, bool) {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}, false
	}
	return ap.Addr().Unmap(), true
}

// allowMethod answers 405 and returns false unless r uses method.
func allowMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	writeError(w, http.StatusMethodNotAllowed, "method_not_allowed",
		"use "+strings.ToUpper(method)+" for this path")
	return false
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, errorBody{Error: code, Message: msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(w, `{"error":"internal","message":"internal error"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(append(b, '\n'))
}
