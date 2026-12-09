package web

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// Devices on a box (contracts §24.13.3, §29): the list, "add a device"
// with its one-time code, the enrolment page that shows when the laptop
// joins, a device's page (rename, alert days, quota) and revoke. Every
// change is a POST with the CSRF token; revoking also needs the admin
// password. The device code is a secret: it is rendered once,
// directly in the answer to the POST (the ⚑ rule of §20.8), and never put
// in a URL, a log line or a form field.

// devicesRoutes registers the box's device pages.
func (s *Server) devicesRoutes(h func(string, access, handlerFunc)) {
	h("GET /clients", accessAdmin, s.devicesPage)
	h("GET /clients/new", accessAdmin, s.deviceNewPage)
	h("POST /clients/new", accessAdmin, s.deviceNewPost)
	h("GET /clients/{id}", accessAdmin, s.devicePage)
	// GET /clients/connections/{id} and GET /clients/{id}/revoke overlap
	// as ServeMux patterns (neither is more specific), so one pattern
	// takes both and devicesSubPage tells them apart.
	h("GET /clients/{a}/{b}", accessAdmin, s.devicesSubPage)
	h("POST /clients/connections/{id}/cancel", accessAdmin, s.enrolmentCancelPost)
	h("POST /clients/{id}/edit", accessAdmin, s.deviceEditPost)
	h("POST /clients/{id}/dismiss", accessAdmin, s.deviceDismissPost)
	h("POST /clients/{id}/confirm", accessAdmin, s.deviceConfirmPost)
	h("POST /clients/{id}/revoke", accessAdmin, s.deviceRevokePost)

	// The paths of earlier versions (/devices...), for bookmarks and older
	// builds of the tray: a GET is sent to the new path (308), a POST is
	// still handled.
	h("GET /devices", accessPublic, movedTo("/devices", "/clients"))
	h("GET /devices/{rest...}", accessPublic, movedTo("/devices", "/clients"))
	h("POST /devices/new", accessAdmin, s.deviceNewPost)
	h("POST /devices/enrolments/{id}/cancel", accessAdmin, s.enrolmentCancelPost)
	h("POST /devices/{id}/edit", accessAdmin, s.deviceEditPost)
	h("POST /devices/{id}/dismiss", accessAdmin, s.deviceDismissPost)
	h("POST /devices/{id}/confirm", accessAdmin, s.deviceConfirmPost)
	h("POST /devices/{id}/revoke", accessAdmin, s.deviceRevokePost)
}

// movedTo answers a request for a path of an earlier version with a 308 to
// the same path under its new name (old is the prefix to replace by new),
// keeping the query. "enrolments" in the path became "connections".
func movedTo(old, new string) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request, _ *reqCtx) {
		rest := strings.TrimPrefix(r.URL.Path, old)
		rest = strings.Replace(rest, "/enrolments/", "/connections/", 1)
		target := new + rest
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusPermanentRedirect)
	}
}

// Reload interval of an enrolment waiting for the device (contracts
// §24.13.3: every 3 s, so that the words show soon after the code is
// typed on the laptop).
const refreshEnrolment = 3

// devicesSubPage dispatches GET /devices/enrolments/{id} and GET
// /devices/{id}/revoke.
func (s *Server) devicesSubPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	a, b := r.PathValue("a"), r.PathValue("b")
	switch {
	case (a == "connections" || a == "enrolments") && validID(b):
		s.renderEnrolment(w, r, c, b, http.StatusOK, "")
	case b == "revoke" && validID(a):
		s.renderDeviceRevoke(w, r, c, a, http.StatusOK, "")
	default:
		s.notFound(w, r)
	}
}

type devicesData struct {
	List localapi.DeviceList
}

func (s *Server) devicesPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	st, err := s.api.Status(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/")
		return
	}
	list, err := s.api.Devices(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/")
		return
	}
	p := s.newPage(c, "Clients", "devices")
	s.withStatus(p, st)
	// A pending enrolment changes by itself (a laptop answers, a code
	// expires): the list follows it.
	if len(list.PendingEnrolments) > 0 {
		s.autoRefresh(p, r, refreshInvite)
	}
	p.Data = devicesData{List: list}
	s.render(w, http.StatusOK, "devices.html", p)
}

// setChoice is a device set that can be continued by a new enrolment.
type setChoice struct {
	ID, Label string
	SizeBytes uint64 // what it takes here: it counts against the limit at once
	Selected  bool
}

// deviceNewData is the "add a device" form. No friend is ticked at first:
// a new device's set is home only until the owner picks friends
// (contracts §25.3).
type deviceNewData struct {
	Name       string
	Friends    []friendChoice
	AllFriends bool
	Quota      string      // storage limit as typed; "" = none (§25.2)
	Expires    string      // the code's life in seconds: "86400" or "3600" (§29)
	Reattach   []setChoice // device sets without a device
}

// deviceNewForm builds the form's data from a status and the values to
// show again.
func deviceNewForm(st localapi.Status, name string, allFriends bool, quota, set string, dest map[string]bool) deviceNewData {
	d := deviceNewData{Name: name, AllFriends: allFriends, Quota: quota, Friends: friendChoices(st.Partners, dest)}
	for _, x := range st.Sets {
		if x.Source == "device" && x.DeviceID == "" {
			d.Reattach = append(d.Reattach, setChoice{ID: x.ID, Label: x.Label, SizeBytes: x.Run.SizeBytes, Selected: x.ID == set})
		}
	}
	return d
}

func (s *Server) deviceNewPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	st, err := s.api.Status(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/clients")
		return
	}
	// The storage limit starts as the box's default for new devices, in
	// exact text: the form posts it back as the device's limit.
	quota := ""
	if set, err := s.api.Settings(ctx); err == nil && set.DeviceDefaultQuotaBytes != nil && *set.DeviceDefaultQuotaBytes > 0 {
		quota = localapi.QuotaField(*set.DeviceDefaultQuotaBytes)
	}
	p := s.newPage(c, "Add a client", "devices")
	s.withStatus(p, st)
	p.Data = deviceNewForm(st, "", false, quota, "", preselected(st.Partners))
	s.render(w, http.StatusOK, "device_new.html", p)
}

// deviceCodeData is the code page. Code is a secret shown once.
type deviceCodeData struct {
	Enrolment localapi.Enrolment
	Command   string // "bwf connect CODE"
}

func (s *Server) deviceNewPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	allFriends := r.PostFormValue("all_friends") != ""
	quota := strings.TrimSpace(r.PostFormValue("quota"))
	expires := r.PostFormValue("expires")
	set := r.PostFormValue("set")
	dest := map[string]bool{}
	ids := []string{}
	for _, d := range r.PostForm["dest"] {
		if validID(d) && !dest[d] {
			dest[d] = true
			ids = append(ids, d)
		}
	}
	// The friends ticked, or every friend, or none: home only (contracts
	// §25.3). A reattach keeps its set's friends and sends none of these.
	req := localapi.DeviceAddRequest{Name: name}
	if set != "" && !validID(set) {
		set = ""
	}
	req.Set = set
	formErr := ""
	switch {
	case set != "":
	case allFriends && len(ids) > 0:
		formErr = errBothDestinations.Error()
	case allFriends:
		yes := true
		req.AllFriends = &yes
	case len(ids) > 0:
		req.Destinations = &ids
	default:
		req.HomeOnly = true
	}
	// The storage limit: empty or 0 is none; absent from the form (an old
	// page) is the box's default.
	if _, ok := r.PostForm["quota"]; ok && formErr == "" {
		q := uint64(0)
		if quota != "" {
			var err error
			if q, err = localapi.ParseQuota(quota); err != nil {
				formErr = "Storage limit: " + err.Error() + "."
			}
		}
		req.QuotaBytes = &q
	}
	// The code's life (contracts §29): the form offers 1 or 24 hours.
	switch expires {
	case "3600", "86400":
		req.ExpiresSeconds, _ = strconv.ParseInt(expires, 10, 64)
	case "":
	default:
		if formErr == "" {
			formErr = "The code works for: choose 1 hour or 24 hours."
		}
	}
	// Making a code posts a mailbox to the rendezvous (and may create the
	// household key), so it gets the invite's time.
	ctx, cancel := apiCtx(r, apiInvite)
	defer cancel()
	var enr localapi.Enrolment
	var err error
	if formErr == "" {
		enr, err = s.api.AddDevice(ctx, req)
	}
	st, stErr := s.api.Status(ctx)
	if formErr != "" || err != nil {
		status, msg := http.StatusBadRequest, formErr
		if err != nil {
			status, msg = apiMessage(err)
		}
		p := s.newPage(c, "Add a client", "devices")
		if stErr == nil {
			s.withStatus(p, st)
		}
		p.Error = msg
		form := deviceNewForm(st, name, allFriends, quota, set, dest)
		form.Expires = expires
		p.Data = form
		s.render(w, status, "device_new.html", p)
		return
	}
	p := s.newPage(c, "Connection code for "+enr.Name, "devices")
	if stErr == nil {
		// The first device can create the household key: the recovery
		// warning shows here (contracts §24.13.3).
		s.withStatus(p, st)
	}
	p.Script = true // the copy button
	p.Data = deviceCodeData{Enrolment: enr, Command: "bwf connect " + enr.Code}
	// render sets Cache-Control: no-store; the code is never stored.
	s.render(w, http.StatusOK, "device_code.html", p)
}

// enrolmentData is an enrolment's page.
type enrolmentData struct {
	E localapi.Enrolment
}

// renderEnrolment shows an enrolment (never its code), with msg as the
// form error.
func (s *Server) renderEnrolment(w http.ResponseWriter, r *http.Request, c *reqCtx, id string, status int, msg string) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	e, err := s.api.Enrolment(ctx, id)
	if err != nil {
		s.apiError(w, r, c, err, "/clients")
		return
	}
	e.Code = "" // only the answer to POST /v1/devices carries it; never shown again
	p := s.newPage(c, "Adding "+e.Name, "devices")
	if e.State == localapi.EnrolWaiting {
		s.autoRefresh(p, r, refreshEnrolment)
	}
	p.Error = msg
	p.Data = enrolmentData{E: e}
	s.render(w, status, "device_enrolment.html", p)
}

func (s *Server) enrolmentCancelPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	if !validID(id) {
		s.notFound(w, r)
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	if _, err := s.api.CancelEnrolment(ctx, id); err != nil {
		s.apiError(w, r, c, err, "/clients/connections/"+id)
		return
	}
	s.flash(c, "The connection code was cancelled. Make a new code to add the client.")
	s.redirect(w, r, "/clients")
}

// deviceData is a device's page.
type deviceData struct {
	D        localapi.Device
	Set      *localapi.Set // nil when it cannot be read
	Name     string        // the form's values (shown again after an error)
	OldDays  string
	QuotaTxt string
}

// loadDevice fetches the device of the {id} path value; on failure it
// answered.
func (s *Server) loadDevice(w http.ResponseWriter, r *http.Request, c *reqCtx, id string) (localapi.Device, bool) {
	if !validID(id) {
		s.notFound(w, r)
		return localapi.Device{}, false
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	dev, err := s.api.Device(ctx, id)
	if err != nil {
		s.apiError(w, r, c, err, "/clients")
		return localapi.Device{}, false
	}
	return dev, true
}

func (s *Server) devicePage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.renderDevice(w, r, c, http.StatusOK, "", nil)
}

// renderDevice shows a device; overlay puts the user's input back after
// an error.
func (s *Server) renderDevice(w http.ResponseWriter, r *http.Request, c *reqCtx, status int, msg string, overlay func(*deviceData)) {
	dev, ok := s.loadDevice(w, r, c, r.PathValue("id"))
	if !ok {
		return
	}
	d := deviceData{D: dev, Name: dev.Name, OldDays: strconv.Itoa(dev.BackupOldDays), QuotaTxt: "0"}
	if dev.QuotaBytes > 0 {
		d.QuotaTxt = localapi.QuotaField(dev.QuotaBytes) // exact: saved back unchanged
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	if set, err := s.api.Set(ctx, dev.SetID); err == nil {
		d.Set = &set
	}
	if overlay != nil {
		overlay(&d)
	}
	p := s.newPage(c, dev.Name, "devices")
	if dev.Running {
		s.autoRefresh(p, r, refreshSet)
	}
	p.Error = msg
	p.Data = d
	s.render(w, status, "device.html", p)
}

// deviceEditPost renames a device (its set's label follows) and sets its
// alert period and quota; only changed fields are sent.
func (s *Server) deviceEditPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	dev, ok := s.loadDevice(w, r, c, id)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	days := strings.TrimSpace(r.PostFormValue("backup_old_days"))
	quota := strings.TrimSpace(r.PostFormValue("quota"))
	overlay := func(d *deviceData) { d.Name, d.OldDays, d.QuotaTxt = name, days, quota }
	fail := func(status int, msg string) { s.renderDevice(w, r, c, status, msg, overlay) }
	var req localapi.DeviceUpdate
	if name != dev.Name {
		req.Name = &name
	}
	n, err := strconv.Atoi(days)
	if err != nil || n < -1 || n > 365 {
		fail(http.StatusBadRequest, "Alert after: use a number of days from 1 to 365, 0 for the server's setting, or -1 for no alert.")
		return
	}
	if n != dev.BackupOldDays {
		req.BackupOldDays = &n
	}
	q, err := localapi.ParseQuota(quota)
	if err != nil {
		fail(http.StatusBadRequest, "Space limit: "+err.Error()+".")
		return
	}
	if q != dev.QuotaBytes {
		req.QuotaBytes = &q
	}
	if req.Name == nil && req.BackupOldDays == nil && req.QuotaBytes == nil {
		s.flash(c, "Nothing changed.")
		s.redirect(w, r, "/clients/"+id)
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	if _, err := s.api.UpdateDevice(ctx, id, req); err != nil {
		fail(apiMessage(err))
		return
	}
	s.flash(c, "The client was saved.")
	s.redirect(w, r, "/clients/"+id)
}

// renderDeviceRevoke shows the revoke page of device id.
func (s *Server) renderDeviceRevoke(w http.ResponseWriter, r *http.Request, c *reqCtx, id string, status int, msg string) {
	dev, ok := s.loadDevice(w, r, c, id)
	if !ok {
		return
	}
	p := s.newPage(c, "Remove "+dev.Name, "devices")
	p.Error = msg
	p.Data = deviceData{D: dev}
	s.render(w, status, "device_revoke.html", p)
}

// deviceRevokePost removes a device: the typed name and the admin password
// are required. The device's set is kept as a normal set.
func (s *Server) deviceRevokePost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	if !validID(id) {
		s.notFound(w, r)
		return
	}
	fail := func(status int, msg string) { s.renderDeviceRevoke(w, r, c, id, status, msg) }
	typed := strings.TrimSpace(r.PostFormValue("confirm_name"))
	if typed == "" {
		fail(http.StatusBadRequest, "Type the client's name to confirm.")
		return
	}
	if !s.reauth(w, r, c, "password", fail) {
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	res, err := s.api.RevokeDevice(ctx, id, typed)
	if err != nil {
		fail(apiMessage(err))
		return
	}
	s.flash(c, res.Device.Name+" was removed: it can no longer reach this server. Its backups are kept here as the set "+res.Set.Label+".")
	s.redirect(w, r, "/sets/"+res.Set.ID)
}

// settingsDevicesPost saves the box's device settings (contracts §24.13.3:
// the local endpoint, the cap on all device sets and the default alert
// period).
func (s *Server) settingsDevicesPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	f := r.PostForm
	local := strings.TrimSpace(f.Get("local_endpoint"))
	capText := strings.TrimSpace(f.Get("device_cap"))
	defText := strings.TrimSpace(f.Get("device_default_quota"))
	daysText := strings.TrimSpace(f.Get("device_alert_days"))
	overlay := func(d *settingsData) {
		d.LocalEndpoint, d.DeviceCap, d.DeviceDefaultQuota, d.DeviceAlertDays = local, capText, defText, daysText
	}
	capBytes, err := localapi.ParseQuota(capText)
	if err != nil {
		s.renderSettings(w, r, c, http.StatusBadRequest, "Space for all clients: "+err.Error()+".", overlay)
		return
	}
	// The storage limit a new device gets (contracts §25.2): empty or 0
	// is none.
	var defBytes uint64
	if defText != "" {
		if defBytes, err = localapi.ParseQuota(defText); err != nil {
			s.renderSettings(w, r, c, http.StatusBadRequest, "Storage limit for new clients: "+err.Error()+".", overlay)
			return
		}
	}
	days, err := strconv.Atoi(daysText)
	if err != nil || days < 0 || days > 365 {
		s.renderSettings(w, r, c, http.StatusBadRequest, "Alert after: use a number of days from 1 to 365, or 0 for no alert.", overlay)
		return
	}
	req := localapi.Settings{LocalEndpoint: &local, DeviceStoreCapBytes: &capBytes,
		Alerts: &localapi.AlertSettings{DeviceBackupOldDays: &days}}
	if _, ok := f["device_default_quota"]; ok {
		req.DeviceDefaultQuotaBytes = &defBytes
	}
	s.putSettingsTo(w, r, c, req, "The client settings were saved.", "/settings#clients", overlay)
}

// enrolWord is an enrolment state in plain words.
func enrolWord(st string) string {
	switch st {
	case localapi.EnrolWaiting:
		return "◐ Waiting for the client to use the code"
	case localapi.EnrolConfirmNeeded: // an earlier build's connection
		return "◐ Waiting for the six words to be confirmed"
	case localapi.EnrolDone:
		return "✓ Joined"
	case localapi.EnrolExpired:
		return "○ The code expired"
	case localapi.EnrolCancelled:
		return "○ Cancelled"
	case localapi.EnrolDeclined:
		return "○ Declined"
	case localapi.EnrolFailed:
		return "! Failed"
	}
	return st
}

// devConnWord is a device's (or, on a device, its box's) connection in
// plain words.
func devConnWord(st string) string {
	switch st {
	case localapi.DeviceConnected:
		return "● Connected"
	case localapi.DeviceOffline, localapi.BoxDisconnected:
		return "○ Not connected"
	case localapi.DeviceNeverConnected:
		return "○ Not connected yet"
	case localapi.BoxConnecting:
		return "◐ Connecting…"
	}
	return st
}

// resultWord is a run's result in plain words; it starts with the result
// itself ("ok", "warning", ...), as the CLI prints it.
func resultWord(res string) string {
	switch res {
	case "ok":
		return "✓ ok"
	case "warning":
		return "! warning (some files were left out)"
	case "failed":
		return "! failed"
	case "cancelled":
		return "○ cancelled"
	}
	return res
}

// devicesWithWarnings lists the devices that have a warning, for Home.
// devicesJoined is the devices whose join notice shows (contracts §29).
func devicesJoined(list []localapi.Device) []localapi.Device {
	return slices.DeleteFunc(slices.Clone(list), func(d localapi.Device) bool { return d.JoinNotice == "" })
}

// deviceDismissPost hides a device's join notice and goes back to the
// page the button was on: home, the devices list or the device's page.
func (s *Server) deviceDismissPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	back := "/clients/" + id
	switch r.PostFormValue("back") {
	case "home":
		back = "/"
	case "devices":
		back = "/clients"
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	d, err := s.api.UpdateDevice(ctx, id, localapi.DeviceUpdate{DismissJoinNotice: true})
	if err != nil {
		s.apiError(w, r, c, err, back)
		return
	}
	s.flash(c, "The notice that "+d.Name+" joined is hidden.")
	s.redirect(w, r, back)
}

// deviceConfirmPost confirms a device that continues an earlier set
// (contracts §29.12): the ticked box and the admin password.
func (s *Server) deviceConfirmPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	if !validID(id) {
		s.notFound(w, r)
		return
	}
	fail := func(status int, msg string) { s.renderDevice(w, r, c, status, msg, nil) }
	if r.PostFormValue("words_match") == "" {
		fail(http.StatusBadRequest, "Tick the box only if this is your client and it shows these six words.")
		return
	}
	if !s.reauth(w, r, c, "password", fail) {
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	d, err := s.api.ConfirmDevice(ctx, id)
	if err != nil {
		fail(apiMessage(err))
		return
	}
	s.flash(c, d.Name+" is confirmed: it continues its earlier set.")
	s.redirect(w, r, "/clients/"+id)
}

func devicesWithWarnings(list []localapi.Device) []localapi.Device {
	return slices.DeleteFunc(slices.Clone(list), func(d localapi.Device) bool { return len(d.Warnings) == 0 })
}
