package daemon

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/backupwithfriends/bwf/internal/discovery"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/pairing"
	"github.com/backupwithfriends/bwf/internal/rendezvous"
	"github.com/backupwithfriends/bwf/internal/state"
	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// discardLog is the ErrorLog of the daemon's HTTP servers. The standard
// library's lines would name remote addresses, which for the local API
// mean nothing and for the control API are partner tunnel addresses; the
// daemon logs what matters itself.
var discardLog = log.New(io.Discard, "", 0)

// maxRequestBody bounds local API request bodies.
const maxRequestBody = 64 << 10

// apiError is an error with a local API status and code (contracts §11.3).
type apiError struct {
	status int
	code   string
	msg    string
}

func (e *apiError) Error() string { return e.msg }

func badRequest(msg string) error {
	return &apiError{http.StatusBadRequest, localapi.CodeBadRequest, msg}
}
func gone(msg string) error     { return &apiError{http.StatusGone, localapi.CodeGone, msg} }
func notFound(msg string) error { return &apiError{http.StatusNotFound, localapi.CodeNotFound, msg} }
func conflict(msg string) error { return &apiError{http.StatusConflict, localapi.CodeConflict, msg} }
func pairingFailed(msg string) error {
	return &apiError{http.StatusUnprocessableEntity, localapi.CodePairingFailed, msg}
}
func notImplemented(msg string) error {
	return &apiError{http.StatusNotImplemented, localapi.CodeNotImplemented, msg}
}

// rendezvousError maps a rendezvous client error to the local API's 502.
// The client's errors name the host and never the path (contracts §0.4).
func rendezvousError(err error) error {
	return &apiError{http.StatusBadGateway, localapi.CodeRendezvousError, err.Error()}
}

// apiHandler returns the local API (contracts §11.3). In a system
// install each route's tier (apiTiers, contracts §35.4) is checked here,
// before its handler runs.
func (d *Daemon) apiHandler() http.Handler {
	mux := http.NewServeMux()
	handle := func(pattern string, fn func(http.ResponseWriter, *http.Request) (any, error)) {
		tier := apiTiers[pattern] // missing: tierAdmin
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			admin := d.callerAdmin(r)
			if !admin && tier != tierStatus {
				d.writeAPIError(w, r, errAdminOnly)
				return
			}
			v, err := fn(w, r)
			if errors.Is(err, errWritten) {
				return // the handler wrote its answer itself
			}
			if err != nil {
				d.writeAPIError(w, r, err)
				return
			}
			if v == nil {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if !admin {
				v = redactForStatus(v)
			}
			writeJSON(w, http.StatusOK, v)
		})
	}
	d.apiRoutes(handle)
	// Everything else: an unknown path, or a CLI of another version. A
	// caller limited to the status routes gets 403 here too.
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !d.callerAdmin(r) {
			d.writeAPIError(w, r, errAdminOnly)
			return
		}
		writeJSON(w, http.StatusNotFound, localapi.ErrorBody{
			Error:   localapi.CodeUnknownAPI,
			Message: "unknown local API path " + r.Method + " " + r.URL.Path + "; bwf and bwfd may be different versions",
		})
	})
	return mux
}

// apiRoutes registers every local API route with handle. apiHandler is
// its one caller in production; TestAPITiersComplete lists the routes
// with it.
func (d *Daemon) apiRoutes(handle func(string, func(http.ResponseWriter, *http.Request) (any, error))) {
	handle("GET /v1/status", d.handleStatus)
	handle("POST /v1/invites", d.handleCreateInvite)
	handle("GET /v1/invites/{id}", d.handleGetInvite)
	handle("DELETE /v1/invites/{id}", d.handleCancelInvite)
	handle("POST /v1/accept", d.handleAccept)
	handle("GET /v1/partners/{ref}", d.handleGetPartner)
	handle("POST /v1/partners/{ref}/{action}", d.handlePartnerAction)
	handle("PUT /v1/partners/{ref}/name", d.handleRenamePartner)
	// The lifecycle (contracts §22.11).
	d.lifecycleRoutes(handle)
	// The delete hold (contracts §21.10.2).
	handle("GET /v1/hold", d.handleHoldList)
	handle("PUT /v1/partners/{ref}/hold", d.handleSetHold)
	handle("POST /v1/partners/{ref}/hold/approve", d.handleApproveHold)
	handle("POST /v1/partners/{ref}/hold/freeze", d.handleFreeze(true))
	handle("POST /v1/partners/{ref}/hold/unfreeze", d.handleFreeze(false))
	handle("POST /v1/partners/{ref}/hold/put-back", d.handlePutBack)
	handle("GET /v1/set-purges", d.handleSetPurges)
	handle("POST /v1/set-purges", d.handleCreateSetPurge)
	handle("DELETE /v1/set-purges/{set_id}", d.handleCancelSetPurge)
	handle("GET /v1/settings", d.handleGetSettings)
	handle("PUT /v1/settings", d.handlePutSettings)
	handle("GET /v1/diagnose", d.handleDiagnose)
	handle("GET /v1/doctor", d.handleDoctor)
	handle("GET /v1/events", d.handleEvents)
	handle("GET /v1/alerts", d.handleAlerts)
	handle("POST /v1/alerts/test", d.handleTestAlert)
	handle("GET /v1/sets", d.handleListSets)
	handle("POST /v1/sets", d.handleCreateSet)
	handle("GET /v1/sets/{ref}", d.handleGetSet)
	handle("PUT /v1/sets/{ref}", d.handleUpdateSet)
	handle("DELETE /v1/sets/{ref}", d.handleDeleteSet)
	handle("POST /v1/sets/{ref}/run", d.handleRunSet)
	handle("POST /v1/sets/{ref}/copy/retry", d.handleRetryCopy)
	handle("GET /v1/sets/{ref}/snapshots", d.handleSnapshots)
	handle("POST /v1/sets/{ref}/restore", d.handleRestore)
	handle("GET /v1/restores", d.handleListRestores)
	handle("GET /v1/restores/{id}", d.handleRestoreStatus)
	handle("POST /v1/restores/{id}/cancel", d.handleCancelRestore)
	handle("GET /v1/recovery", d.handleRecovery)
	handle("POST /v1/recovery/init", d.handleRecoveryInit)
	handle("POST /v1/recovery/sheet", d.handleRecoverySheet)
	handle("POST /v1/recovery/challenge", d.handleRecoveryChallenge)
	handle("POST /v1/recovery/confirm", d.handleRecoveryConfirm)
	handle("POST /v1/recovery/import", d.handleRecoveryImport)
	handle("GET /v1/recovery/remote-sets", d.handleRemoteSets)
	handle("POST /v1/recovery/adopt", d.handleAdopt)
	// The folder picker, sizes, presets and disk space (contracts §32).
	handle("GET /v1/browse", d.handleBrowse)
	handle("GET /v1/sizes", d.handleSizes)
	handle("GET /v1/presets", d.handlePresets)
	handle("GET /v1/space", d.handleSpace)
	handle("GET /v1/web", d.handleWeb)
	handle("POST /v1/web/setup-token", d.handleWebSetupToken)
	handle("POST /v1/web/password", d.handleWebPassword)
	handle("POST /v1/web/logout-all", d.handleWebLogoutAll)
	handle("POST /v1/web/signin-link", d.handleWebSignInLink)
	handle("POST /v1/shutdown", d.handleShutdown)
	handle("POST /v1/role", d.handleRole)
	// Devices (contracts §24.11): the box's and the device's routes;
	// roleGate answers 409 wrong_role for the other role's.
	d.deviceBoxRoutes(handle)
	d.deviceRoutes(handle)
}

// writeAPIError writes err as a JSON error answer.
func (d *Daemon) writeAPIError(w http.ResponseWriter, r *http.Request, err error) {
	var ae *apiError
	if !errors.As(err, &ae) {
		// An unexpected error. Our errors never contain secrets, but log
		// it so that the user can find it.
		d.log.Error("local API request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		ae = &apiError{http.StatusInternalServerError, localapi.CodeInternal, err.Error()}
	}
	writeJSON(w, ae.status, localapi.ErrorBody{Error: ae.code, Message: ae.msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		http.Error(w, `{"error":"internal","message":"cannot encode the answer"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	w.Write(append(b, '\n'))
}

// decodeBody reads a JSON request body into v.
func decodeBody(r *http.Request, v any) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBody+1))
	if err != nil {
		return badRequest("could not read the request body")
	}
	if len(b) > maxRequestBody {
		return badRequest("the request body is too large")
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, v); err != nil {
		return badRequest("malformed JSON in the request")
	}
	return nil
}

// ---- Handlers

func (d *Daemon) handleStatus(_ http.ResponseWriter, r *http.Request) (any, error) {
	d.expireInvites(r.Context())
	st := d.store.Get()
	rv, source, err := d.rendezvous()
	if err != nil {
		return nil, err
	}
	var s localapi.Status
	s.Box = localapi.BoxStatus{
		PublicKey:        d.ownPub.String(),
		TunnelAddress:    d.tun.Address().String(),
		DisplayName:      st.DisplayName,
		UDPPort:          d.tun.LocalPort(),
		Rendezvous:       rv.String(),
		RendezvousSource: source,
		Software:         d.software,
		DataDir:          d.cfg.DataDir,
	}
	s.Partners = make([]localapi.Partner, 0, len(st.Pairings))
	for _, p := range st.Pairings {
		s.Partners = append(s.Partners, d.partnerInfo(st, p))
	}
	s.PendingInvites = make([]localapi.InviteInfo, 0, len(st.PendingInvites))
	for _, pi := range st.PendingInvites {
		s.PendingInvites = append(s.PendingInvites, pendingInfo(pi))
	}
	s.Role = roleName(st)
	s.RoleChoice = d.roleChoice(st)
	if st.IsDevice() {
		// A device has no partners, invites or sets of its own (§24.11.1).
		ds := d.deviceSelf()
		s.Device = &ds
		s.Sets = []localapi.Set{}
		s.Restic = ds.Restic
		s.Warnings = ds.Warnings
		return s, nil
	}
	dl := d.deviceList(st)
	s.Devices, s.PendingEnrolments = dl.Devices, dl.PendingEnrolments
	s.Sets = d.setsOf(st)
	s.Recovery = recoveryStatus(st)
	s.Restic, _ = d.resticStatus()
	s.Warnings = d.boxWarnings(st, s.Restic)
	return s, nil
}

func (d *Daemon) handleCreateInvite(_ http.ResponseWriter, r *http.Request) (any, error) {
	var req localapi.CreateInviteRequest
	if err := decodeBody(r, &req); err != nil {
		return nil, err
	}
	return d.createInvite(r.Context(), req.QuotaBytes)
}

func (d *Daemon) handleGetInvite(_ http.ResponseWriter, r *http.Request) (any, error) {
	info, ok := d.inviteInfo(r.Context(), r.PathValue("id"))
	if !ok {
		return nil, notFound("unknown invite (finished, or bwfd restarted)")
	}
	return info, nil
}

func (d *Daemon) handleCancelInvite(_ http.ResponseWriter, r *http.Request) (any, error) {
	return nil, d.cancelInvite(r.Context(), r.PathValue("id"))
}

func (d *Daemon) handleAccept(_ http.ResponseWriter, r *http.Request) (any, error) {
	var req localapi.AcceptRequest
	if err := decodeBody(r, &req); err != nil {
		return nil, err
	}
	// The exchange is a few short requests; bound it even if the client
	// waits forever.
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	return d.acceptWith(ctx, req)
}

func (d *Daemon) handleGetPartner(_ http.ResponseWriter, r *http.Request) (any, error) {
	st := d.store.Get()
	p, err := findPartner(st, r.PathValue("ref"))
	if err != nil {
		return nil, err
	}
	return d.partnerInfo(st, *p), nil
}

func (d *Daemon) handlePartnerAction(_ http.ResponseWriter, r *http.Request) (any, error) {
	if _, err := findPartner(d.store.Get(), r.PathValue("ref")); err != nil {
		return nil, err
	}
	switch action := r.PathValue("action"); action {
	case "allow-prune":
		// The prune window was replaced by the delete hold (§21.10.2).
		return nil, badRequest(localapi.AllowPruneReplaced)
	default:
		return nil, badRequest("unknown friend action " + strconv.Quote(action) +
			"; use unpair, replace, block, unblock or forget")
	}
}

func (d *Daemon) handleGetSettings(_ http.ResponseWriter, _ *http.Request) (any, error) {
	return d.settingsWithACME(d.store.Get()), nil
}

// settingsWithACME is settingsOf with web.acme (contracts §21.12.5), which
// shows the fields bwfd flags set for this run as they are in force.
//
// The values shown are those in force: a setting a bwfd flag or variable
// overrides for this run shows the override, and its JSON path is listed
// in overridden (contracts §23.6.3).
func (d *Daemon) settingsWithACME(st *state.State) localapi.Settings {
	s := settingsOf(st)
	s.Web.ACME = d.acmeSettingsOf(st)
	port := d.forwarderFirstPort(st)
	s.ForwarderFirstPort = &port
	s.Alerts = alertSettingsOf(d.alertSettings(st))
	s.Overridden = d.overridden()
	if rv, source, err := d.rendezvous(); err == nil {
		eff := rv.String()
		s.RendezvousEffective, s.RendezvousSource = &eff, source
	}
	if d.tun != nil {
		if p := d.tun.LocalPort(); p != 0 {
			s.UDPPortInUse = &p
		}
	}
	listen, source := d.effectiveWebListen(st)
	s.Web.ListenEffective, s.Web.ListenSource = &listen, source
	return s
}

func settingsOf(st *state.State) localapi.Settings {
	s := st.Settings
	name := st.DisplayName
	hosts := append([]string{}, s.Web.AllowedHosts...)
	grace := s.GraceDays()
	sets, port := s.SetsPerFriend(), s.FirstForwarderPort()
	return localapi.Settings{
		UnpairGraceDays:     &grace,
		MaxSetsPerFriend:    &sets,
		ForwarderFirstPort:  &port,
		DisplayName:         &name,
		Rendezvous:          &s.Rendezvous,
		UDPPort:             &s.UDPPort,
		ManualEndpoint:      &s.ManualEndpoint,
		ForwarderBind:       &s.ForwarderBind,
		LocalEndpoint:       &s.LocalEndpoint,
		DeviceStoreCapBytes: &s.DeviceStoreCapBytes,
		// Box role (contracts §25.2).
		DeviceDefaultQuotaBytes: &s.DeviceDefaultQuotaBytes,
		Alerts:                  alertSettingsOf(s.Alerts),
		Web:                     &localapi.WebSettings{Listen: &s.Web.Listen, AllowedHosts: &hosts},
	}
}

// handleAlerts is GET /v1/alerts (contracts §18.4).
func (d *Daemon) handleAlerts(_ http.ResponseWriter, _ *http.Request) (any, error) {
	return d.alertList(), nil
}

// handleTestAlert is POST /v1/alerts/test (contracts §18.4).
func (d *Daemon) handleTestAlert(_ http.ResponseWriter, r *http.Request) (any, error) {
	var req struct{}
	if err := decodeBody(r, &req); err != nil {
		return nil, err
	}
	return d.testAlert(r.Context())
}

// handlePutSettings sets the fields present in the request. Every value is
// checked first, so a bad request changes nothing.
func (d *Daemon) handlePutSettings(_ http.ResponseWriter, r *http.Request) (any, error) {
	var req localapi.Settings
	if err := decodeBody(r, &req); err != nil {
		return nil, err
	}
	if d.isDevice() {
		if f := boxOnlySettings(req); f != "" {
			return nil, wrongRole(msgDeviceRole + " (" + f + " is a server setting)")
		}
	}
	var (
		name, rv, manual, bind, local string
	)
	if req.LocalEndpoint != nil {
		var err error
		if local, err = checkLocalEndpoint(*req.LocalEndpoint); err != nil {
			return nil, err
		}
	}
	if req.DisplayName != nil {
		if !pairing.ValidDisplayName(*req.DisplayName) {
			return nil, badRequest("invalid display name: use 1 to 64 characters, without control or text-direction characters")
		}
		name = strings.TrimSpace(*req.DisplayName)
	}
	if req.Rendezvous != nil {
		addr, err := rendezvous.ParseAddress(*req.Rendezvous)
		if err != nil {
			return nil, badRequest(err.Error())
		}
		rv = addr.String()
	}
	if req.ManualEndpoint != nil {
		var err error
		if manual, err = d.checkManualEndpoint(*req.ManualEndpoint); err != nil {
			return nil, err
		}
	}
	if req.ForwarderBind != nil {
		ip, err := netip.ParseAddr(strings.TrimSpace(*req.ForwarderBind))
		if err != nil || ip.Zone() != "" {
			return nil, badRequest("invalid forwarder bind address: use an IP address such as 127.0.0.1")
		}
		bind = ip.String()
	}
	var webListen *string
	var webHosts *[]string
	var acme *acmeChange
	if req.Web != nil {
		var err error
		if webListen, webHosts, err = checkWebSettings(req.Web); err != nil {
			return nil, err
		}
		// A device's pages listen on this computer only (contracts
		// §25.1.1); --web-allow-remote is a start flag, never stored.
		if webListen != nil && d.isDevice() {
			if err := state.CheckDeviceWebListen(*webListen); err != nil {
				return nil, badRequest("A client's web UI listens on this computer only: give 127.0.0.1:PORT or [::1]:PORT (or off).")
			}
		}
		if acme, err = checkACMESettings(req.Web.ACME, d.store.Get().Settings.Web.ACME); err != nil {
			return nil, err
		}
	}
	if q := req.DeviceDefaultQuotaBytes; q != nil && *q > localapi.MaxQuota {
		return nil, badRequest(fmt.Sprintf("device_default_quota_bytes: at most %d bytes", uint64(localapi.MaxQuota)))
	}
	if g := req.UnpairGraceDays; g != nil && (*g < state.MinGraceDays || *g > state.MaxGraceDays) {
		return nil, badRequest(fmt.Sprintf("unpair_grace_days: give %d to %d days", state.MinGraceDays, state.MaxGraceDays))
	}
	if n := req.MaxSetsPerFriend; n != nil && (*n < 1 || *n > state.MaxSetsPerFriendCeiling) {
		return nil, badRequest(fmt.Sprintf("max_sets_per_friend: give 1 to %d", state.MaxSetsPerFriendCeiling))
	}
	if p := req.ForwarderFirstPort; p != nil && *p < state.MinForwarderFirstPort {
		return nil, badRequest(fmt.Sprintf("forwarder_first_port: give %d to 65535", state.MinForwarderFirstPort))
	}
	if req.Alerts != nil {
		// Checked here against the current settings so that a bad request
		// changes nothing; applied again below, inside the update.
		if _, err := applyAlertSettings(d.store.Get().Settings.Alerts, req.Alerts); err != nil {
			return nil, err
		}
	}

	var manualChanged, rvChanged, bindChanged, alertsChanged, listenChanged, acmeChanged, setsChanged bool
	var localChanged, capChanged, defQuotaChanged bool
	now := d.now()
	err := d.store.Update(func(s *state.State) error {
		if req.LocalEndpoint != nil && s.Settings.LocalEndpoint != local {
			s.Settings.LocalEndpoint, localChanged = local, true
		}
		if c := req.DeviceStoreCapBytes; c != nil && s.Settings.DeviceStoreCapBytes != *c {
			s.Settings.DeviceStoreCapBytes, capChanged = *c, true
		}
		if q := req.DeviceDefaultQuotaBytes; q != nil && s.Settings.DeviceDefaultQuotaBytes != *q {
			// New devices only (contracts §25.2).
			s.Settings.DeviceDefaultQuotaBytes, defQuotaChanged = *q, true
		}
		if g := req.UnpairGraceDays; g != nil {
			// Applies to pairings ended from now on (an ended pairing
			// keeps the setting it recorded, contracts §22.3.5).
			s.Settings.UnpairGraceDays = *g
		}
		if n := req.MaxSetsPerFriend; n != nil && s.Settings.SetsPerFriend() != *n {
			s.Settings.MaxSetsPerFriend = *n
			setsChanged = true
		}
		if p := req.ForwarderFirstPort; p != nil {
			// Only where new pairings start looking (contracts §23.6.2).
			s.Settings.ForwarderFirstPort = *p
		}
		if acme != nil {
			// Checked again against the state inside the update (a
			// concurrent change may have turned it off meanwhile).
			if _, err := checkACMESettings(req.Web.ACME, s.Settings.Web.ACME); err != nil {
				return err
			}
			acmeChanged = acme.apply(&s.Settings.Web.ACME, now)
		}
		if webListen != nil && s.Settings.Web.Listen != *webListen {
			s.Settings.Web.Listen = *webListen
			listenChanged = true
		}
		if webHosts != nil {
			s.Settings.Web.AllowedHosts = *webHosts
		}
		if req.DisplayName != nil {
			s.DisplayName = name
		}
		if req.Rendezvous != nil && s.Settings.Rendezvous != rv {
			s.Settings.Rendezvous = rv
			rvChanged = true
		}
		if req.UDPPort != nil {
			s.Settings.UDPPort = *req.UDPPort
		}
		if req.ManualEndpoint != nil && s.Settings.ManualEndpoint != manual {
			s.Settings.ManualEndpoint = manual
			manualChanged = true
		}
		if req.ForwarderBind != nil && s.Settings.ForwarderBind != bind {
			s.Settings.ForwarderBind = bind
			bindChanged = true
		}
		if req.Alerts != nil {
			next, err := applyAlertSettings(s.Settings.Alerts, req.Alerts)
			if err != nil {
				return err
			}
			s.Settings.Alerts = next
			alertsChanged = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if manualChanged {
		d.log.Info("manual endpoint changed; republishing", "manual_endpoint", manual)
	}
	if manualChanged || localChanged {
		// A partner behind the same router gets the local endpoint too
		// (samenet.go); for the others, the republish sends nothing.
		d.republishAll()
	}
	if manualChanged || localChanged {
		d.republishDevices()
	}
	if capChanged {
		d.log.Info("client store cap changed", "device_store_cap_bytes", *req.DeviceStoreCapBytes)
		d.clearStoreFull("") // contracts §25.2
	}
	if defQuotaChanged {
		d.log.Info("default storage limit for new clients changed", "device_default_quota_bytes", *req.DeviceDefaultQuotaBytes)
	}
	if bindChanged {
		// The forwarders listen on the new address at once (contracts
		// §17.3).
		d.log.Info("forwarder bind address changed; the forwarders listen again", "forwarder_bind", bind)
		d.rebindForwarders()
	}
	if alertsChanged {
		// Never log the values: the webhook URL and the password are
		// secrets.
		d.log.Info("alert settings changed")
		d.alerts.settingsGen.Add(1)
		d.wakeDelivery()
		d.wakeAlertCheck()
	}
	if listenChanged {
		to := *webListen
		switch to {
		case "":
			to = "the default (:" + strconv.Itoa(state.DefaultWebPort) + ")"
		case state.WebListenOff:
			to = "off"
		}
		d.log.Info("web UI listen setting changed; it takes effect when bwfd restarts", "listen", *webListen)
		d.event(evWeb, "", "", "The web UI address changes to %s when bwfd restarts.", to)
	}
	if acmeChanged {
		d.acmeChanged()
	}
	if setsChanged {
		// L changes at once on every area; partners learn it at their
		// next poll (contracts §23.5.3).
		d.log.Info("set limit per friend changed", "max_sets_per_friend", *req.MaxSetsPerFriend)
		d.applyPolicies()
	}
	if rvChanged {
		// Address discovery uses the new rendezvous from its next round
		// (unless --rendezvous overrides the setting for this run).
		d.kickDiscovery()
	}
	return d.settingsWithACME(d.store.Get()), nil
}

// checkManualEndpoint validates a manual endpoint ("" clears it) with the
// endpoint blob's rules for manual candidates (contracts §5.1), so that a
// value that would make every publish fail is refused up front.
func (d *Daemon) checkManualEndpoint(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	blob := pairing.EndpointBlob{
		Candidates: []pairing.Candidate{{Addr: s, Source: pairing.SourceManual}},
		Timestamp:  d.now(),
		Counter:    1,
	}
	if blob.Validate() != nil {
		return "", badRequest("invalid manual endpoint: use HOST:PORT, for example 203.0.113.7:41820, [2001:db8::7]:41820 or home.example.org:41820")
	}
	return s, nil
}

func (d *Daemon) handleDiagnose(_ http.ResponseWriter, r *http.Request) (any, error) {
	return d.diagnose(r.Context()), nil
}

func (d *Daemon) handleEvents(_ http.ResponseWriter, _ *http.Request) (any, error) {
	return localapi.EventList{Events: d.events.list(0)}, nil
}

// diagnoseEvents is how many recent events GET /v1/diagnose includes.
const diagnoseEvents = 20

// diagnose is GET /v1/diagnose (plan §7.4). It checks the rendezvous and
// probes its echo afresh (up to about 15 s), then reports this box's
// network, an explanation for every partner that is not connected, and
// the recent connection events.
func (d *Daemon) diagnose(ctx context.Context) localapi.Diagnosis {
	st := d.store.Get()
	var dg localapi.Diagnosis
	dg.UDPPort = d.tun.LocalPort()
	dg.ManualEndpoint = st.Settings.ManualEndpoint

	var sentences []string
	addr, _, err := d.rendezvous()
	if err != nil {
		dg.Rendezvous.Error = err.Error()
		sentences = append(sentences, "The meeting point address is invalid: "+err.Error()+".")
	} else {
		dg.Rendezvous.Address = addr.String()
		d.discoverOnce(ctx, addr, true)
		d.net.mu.Lock()
		info, infoErr := d.net.info, d.net.infoErr
		d.net.mu.Unlock()
		if infoErr != "" {
			dg.Rendezvous.Error = infoErr
			sentences = append(sentences, fmt.Sprintf("The meeting point %s is not usable: %s.", addr.HostPort(), infoErr))
		} else {
			dg.Rendezvous.Reachable = true
			dg.Rendezvous.APIVersions = info.APIVersions
			dg.Rendezvous.EchoPorts = info.EchoPorts
			sentences = append(sentences, fmt.Sprintf("The meeting point %s is reachable.", addr.HostPort()))
		}
	}

	report, _, _ := d.netSnapshot()
	dg.IPv4 = familyDiagnosis(report.IPv4)
	dg.IPv6 = familyDiagnosis(report.IPv6)
	dg.Network = report.Describe()
	dg.CheckedAt = report.At
	sentences = append(sentences, discovery.Summary(d.situation()))
	dg.Summary = strings.Join(sentences, " ")

	dg.Partners = make([]localapi.PartnerDiagnosis, 0, len(st.Pairings))
	for _, p := range st.Pairings {
		info := d.partnerInfo(st, p)
		pd := localapi.PartnerDiagnosis{ID: p.ID, Name: info.Name, Connection: info.Connection, Endpoint: info.Endpoint}
		if info.Connection != localapi.Connected {
			pd.Message = d.partnerNotConnected(p, info)
		}
		dg.Partners = append(dg.Partners, pd)
	}
	dg.Events = d.events.list(diagnoseEvents)
	return dg
}

// familyDiagnosis converts one family of a discovery report.
func familyDiagnosis(f discovery.FamilyReport) localapi.FamilyDiagnosis {
	fd := localapi.FamilyDiagnosis{Available: f.Available, Mapping: string(f.Mapping), Direct: f.Direct}
	if fd.Mapping == "" {
		fd.Mapping = string(discovery.MappingUnknown)
	}
	for _, o := range f.Observed {
		if o.IsValid() && !slices.Contains(fd.Observed, o.String()) {
			fd.Observed = append(fd.Observed, o.String())
		}
	}
	return fd
}

// ---- Partners

// partnerInfo builds the local API view of a pairing.
func (d *Daemon) partnerInfo(st *state.State, p state.Pairing) localapi.Partner {
	name := p.Name()
	phrase, err := pairing.VerificationPhrase(st.PrivateKey.PublicKey(), p.PartnerPublicKey)
	if err != nil {
		phrase = "" // equal keys; Validate prevents this
	}
	// State validation guarantees an IP literal bind; a zero AddrPort
	// would only print as "invalid AddrPort".
	fwd, _ := forwarderAddr(st, p)
	// In a system install the URL carries the forwarder's token
	// (contracts §35.4); apiHandler empties it for a caller who is not an
	// administrator.
	m := d.managerFor(p.ID)
	var token string
	if m != nil {
		token = m.fwdToken
	}
	info := localapi.Partner{
		ID:                 p.ID,
		Name:               name,
		DisplayName:        p.PartnerDisplayName,
		Kind:               p.Kind,
		Slot:               p.Slot,
		PublicKey:          p.PartnerPublicKey.String(),
		TunnelAddress:      tunnel.DeriveAddress(p.PartnerPublicKey).String(),
		VerificationPhrase: phrase,
		QuotaOfferedBytes:  p.QuotaOfferedBytes,
		QuotaReceivedBytes: p.QuotaReceivedBytes,
		Forwarder:          fwd.String(),
		RepoURL:            repoURLToken(fwd, token),
		StorageAppendOnly:  false, // deletes go to the hold (contracts §21.10.1)
		Connection:         localapi.Disconnected,
		FirstConnectedAt:   p.FirstConnectedAt,
		PartnerSoftware:    p.PartnerSoftware,
		ProtoVersion:       p.ProtoVersion,
		CreatedAt:          p.CreatedAt,
	}

	// Live state from the tunnel and the manager. Whether the tunnel is up
	// is the manager's judgement (monotonic, see handshake.go); without a
	// manager the partner is shown as disconnected anyway.
	var up bool
	if m != nil {
		up, _ = m.tunnelUp()
	}
	if stats, err := d.tun.PeerStats(p.PartnerPublicKey); err == nil {
		info.LastHandshakeAt = stats.LastHandshake
		switch {
		case stats.Endpoint.IsValid():
			info.Endpoint = stats.Endpoint.String()
		case len(stats.Candidates) > 0:
			strs := make([]string, len(stats.Candidates))
			for i, c := range stats.Candidates {
				strs[i] = c.String()
			}
			info.Endpoint = strings.Join(strs, ",")
		}
	}
	if d.storage != nil {
		if r := d.storage.Repo(p.ID); r != nil {
			info.StorageUsedBytes = r.UsedBytes()
			info.StorageAppendOnly = r.Policy().RefuseDeletes
		}
	}
	if m != nil {
		// While the forwarder listens, its address is the configured one;
		// otherwise say why it does not.
		_, info.ForwarderError = m.forwarderState()
		info.StorageError = m.storageError()
		checking, helloOK, lastErr := m.snapshot()
		info.LastError = lastErr
		switch {
		case up && helloOK:
			info.Connection = localapi.Connected
		case checking:
			info.Connection = localapi.Connecting
		}
	}
	d.healthInfo(st, p, &info)
	d.lifecycleInfo(st, p, &info)
	// The follow-ups (contracts §23.9.1, §23.12).
	info.TheirData.MaxSets, info.TheirData.MaxSetsReason = d.setLimit(st, p.ID)
	info.Warnings = append(info.Warnings, d.setsLimitWarnings(st, p, &info)...)
	d.removalInfo(p, &info, d.now())
	return info
}

// findPartner resolves a partner reference (contracts §11.3): a pairing
// ID, a unique ID prefix of at least 4 hex characters, an alias, or a
// display name (case-insensitive, exact).
func findPartner(st *state.State, ref string) (*state.Pairing, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, badRequest("no friend given")
	}
	for i := range st.Pairings {
		if st.Pairings[i].ID == ref {
			return &st.Pairings[i], nil
		}
	}
	isHexPrefix := len(ref) >= 4
	if _, err := hex.DecodeString(ref + strings.Repeat("0", len(ref)%2)); err != nil || strings.ToLower(ref) != ref {
		isHexPrefix = false
	}
	var matches []*state.Pairing
	for i := range st.Pairings {
		p := &st.Pairings[i]
		if (isHexPrefix && strings.HasPrefix(p.ID, ref)) ||
			(p.Alias != "" && strings.EqualFold(p.Alias, ref)) ||
			strings.EqualFold(p.PartnerDisplayName, ref) {
			matches = append(matches, p)
		}
	}
	if len(matches) > 1 {
		// An active pairing wins over ended ones of the same name
		// (contracts §22.11).
		var active []*state.Pairing
		for _, p := range matches {
			if p.Active() {
				active = append(active, p)
			}
		}
		if len(active) == 1 {
			matches = active
		}
	}
	switch len(matches) {
	case 0:
		return nil, notFound("no friend matches " + strconv.Quote(ref))
	case 1:
		return matches[0], nil
	}
	var list []string
	for _, p := range matches {
		list = append(list, fmt.Sprintf("%s (%s)", p.Name(), p.ID))
	}
	sort.Strings(list)
	return nil, conflict(fmt.Sprintf("%q matches more than one friend: %s; use the ID", ref, strings.Join(list, ", ")))
}

// boxOnlySettings names the first box-only setting in a request ("" if
// none): on a device they answer 409 wrong_role (contracts §24.2.3).
func boxOnlySettings(req localapi.Settings) string {
	switch {
	case req.ForwarderBind != nil:
		return "forwarder_bind"
	case req.ForwarderFirstPort != nil:
		return "forwarder_first_port"
	case req.ManualEndpoint != nil:
		return "manual_endpoint"
	case req.LocalEndpoint != nil:
		return "local_endpoint"
	case req.Rendezvous != nil:
		return "rendezvous"
	case req.MaxSetsPerFriend != nil:
		return "max_sets_per_friend"
	case req.UnpairGraceDays != nil:
		return "unpair_grace_days"
	case req.Alerts != nil:
		return "alerts"
	case req.DeviceStoreCapBytes != nil:
		return "device_store_cap_bytes"
	case req.DeviceDefaultQuotaBytes != nil:
		return "device_default_quota_bytes"
	}
	return ""
}

// checkLocalEndpoint checks the local_endpoint setting: "" or an IP
// literal with a port, no name (contracts §24.14.2).
func checkLocalEndpoint(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	ap, err := netip.ParseAddrPort(s)
	if err != nil || ap.Port() == 0 || ap.Addr().Zone() != "" || ap.Addr().IsUnspecified() {
		return "", badRequest("invalid local endpoint: use an IP address and port, for example 192.168.1.20:41820")
	}
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()).String(), nil
}
