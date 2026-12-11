package web

import (
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// Settings, the admin password, and diagnostics (plan §12.1, contracts
// §20.9). Alert secrets are write-only: the page never shows them, an
// empty field leaves them unchanged, and only the explicit checkbox
// clears them.

type settingsData struct {
	DisplayName string
	DataDir     string
	// UnpairGraceDays is the grace period of an ended pairing (contracts
	// §22.3.5).
	UnpairGraceDays int

	Rendezvous           string
	RendezvousOverridden bool
	RendezvousSource     string
	UDPPort              string
	UDPInUse             uint16
	UDPDiffers           bool
	ManualEndpoint       string

	ForwarderBind     string
	ForwarderLoopback bool
	// The follow-ups (contracts §23.11): the first forwarder port for new
	// friends, the sets accepted per friend, the burst additions and the
	// grace lead; Overridden maps a setting's JSON path to the bwfd flag
	// that sets it for this run.
	ForwarderFirstPort string
	MaxSetsPerFriend   string
	HoldBurstSize      string
	HoldBurstSnaps     string
	HoldBurstWeek      string
	GraceLead          string
	Overridden         map[string]string

	Webhook         string // redacted form
	SMTPHost        string
	SMTPPort        string
	SMTPUser        string
	SMTPFrom        string
	SMTPTo          string
	SMTPPasswordSet bool
	UnreachableDays string
	SnapshotDays    string
	QuotaPercent    string
	HoldBurst       string // percent of a backup deleted within a day (contracts §21.7)
	Destinations    []localapi.AlertDestination
	TestResults     []localapi.AlertTestDelivery
	TestOK          bool // every destination got the test alert

	WebListen       string
	WebListenSource string
	WebListenFixed  bool // set by --web or BWF_WEB for this run
	AllowedHosts    string
	Info            Info

	// Let's Encrypt (contracts §21.12.5): the stored setting (or the one
	// in force, for fields a bwfd flag or variable sets), and which fields
	// are fixed for this run.
	ACMEDomain          string
	ACMEEmail           string
	ACMEChallenge       string // "tls-alpn-01" or "http-01"
	ACMEDirectory       string
	ACMETermsAccepted   bool
	ACMEDomainFixed     bool
	ACMEEmailFixed      bool
	ACMEChallengeFixed  bool
	ACMEFixed           bool // any field fixed
	ACMEStaging         bool // the directory is not Let's Encrypt's production one
	ACMEProductionURL   string
	ACMEChallengeTLS    string
	ACMEChallengeHTTP01 string
	WebPort             string // the port the UI listens on, for the port-forward sentences

	// Devices (contracts §24.13.3), box role: the local endpoint published
	// to the devices, the space for all device sets together and the
	// device_backup_old alert's period in days.
	LocalEndpoint string
	DeviceCap     string
	// DeviceDefaultQuota is the storage limit a new device gets
	// (contracts §25.2), as the field shows it ("" = none).
	DeviceDefaultQuota string
	DeviceAlertDays    string
	// Self is a device's own view (device role only, device_settings.html).
	Self *localapi.DeviceSelf
}

// overrideFlags names the bwfd flag behind each overridable setting
// (contracts §23.6.3).
var overrideFlags = map[string]string{
	"forwarder_first_port":          "--forwarder-port",
	"alerts.unreachable_after_s":    "--alert-unreachable",
	"alerts.snapshot_max_age_s":     "--alert-snapshot-age",
	"alerts.grace_ending_lead_days": "--alert-grace-lead",
}

// sizeText shows a size setting in the form the field accepts: "0",
// whole GiB or MiB, else bytes.
func sizeText(n int64) string {
	switch {
	case n <= 0:
		return "0"
	case n%(1<<30) == 0:
		return strconv.FormatInt(n>>30, 10) + "GiB"
	case n%(1<<20) == 0:
		return strconv.FormatInt(n>>20, 10) + "MiB"
	}
	return strconv.FormatInt(n, 10)
}

// daysText prints seconds as days with at most two decimals.
func daysText(sec *int64) string {
	if sec == nil {
		return ""
	}
	v := strconv.FormatFloat(float64(*sec)/86400, 'f', 2, 64)
	v = strings.TrimRight(strings.TrimRight(v, "0"), ".")
	if v == "" {
		v = "0"
	}
	return v
}

// parseDays reads a number of days (decimals allowed) as seconds.
func parseDays(v string) (int64, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || f < 0 || f > 3650 {
		return 0, false
	}
	return int64(f*86400 + 0.5), true
}

// loadSettings fills the settings page from the API and the server.
func (s *Server) loadSettings(r *http.Request, p *page) (*settingsData, error) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	set, err := s.api.Settings(ctx)
	if err != nil {
		return nil, err
	}
	st, err := s.api.Status(ctx)
	if err != nil {
		return nil, err
	}
	s.withStatus(p, st)
	d := &settingsData{
		DisplayName:      deref(set.DisplayName),
		UnpairGraceDays:  30,
		DataDir:          st.Box.DataDir,
		Rendezvous:       deref(set.Rendezvous),
		RendezvousSource: st.Box.RendezvousSource,
		ManualEndpoint:   deref(set.ManualEndpoint),
		ForwarderBind:    deref(set.ForwarderBind),
		UDPInUse:         st.Box.UDPPort,
		Info:             s.Info(),
		WebListenSource:  s.cfg.ListenSource,
	}
	if set.UnpairGraceDays != nil {
		d.UnpairGraceDays = *set.UnpairGraceDays
	}
	if set.ForwarderFirstPort != nil {
		d.ForwarderFirstPort = strconv.Itoa(int(*set.ForwarderFirstPort))
	}
	if set.MaxSetsPerFriend != nil {
		d.MaxSetsPerFriend = strconv.Itoa(*set.MaxSetsPerFriend)
	}
	d.Overridden = map[string]string{}
	for _, path := range set.Overridden {
		if f, ok := overrideFlags[path]; ok {
			d.Overridden[path] = f
		}
	}
	d.RendezvousOverridden = d.RendezvousSource == "flag" || d.RendezvousSource == "env"
	if d.RendezvousOverridden {
		d.Rendezvous = st.Box.Rendezvous
	}
	if set.UDPPort != nil {
		d.UDPPort = strconv.Itoa(int(*set.UDPPort))
		d.UDPDiffers = *set.UDPPort != st.Box.UDPPort
	}
	if ip, err := netip.ParseAddr(d.ForwarderBind); err == nil && ip.IsLoopback() {
		d.ForwarderLoopback = true
	}
	if a := set.Alerts; a != nil {
		d.Webhook = a.Webhook
		if sm := a.SMTP; sm != nil {
			d.SMTPHost, d.SMTPUser, d.SMTPFrom, d.SMTPTo = deref(sm.Host), deref(sm.Username), deref(sm.From), deref(sm.To)
			if sm.Port != nil {
				d.SMTPPort = strconv.Itoa(*sm.Port)
			}
			d.SMTPPasswordSet = sm.PasswordSet
		}
		d.UnreachableDays = daysText(a.UnreachableAfterS)
		d.SnapshotDays = daysText(a.SnapshotMaxAgeS)
		if a.HoldBurstPercent != nil {
			d.HoldBurst = strconv.Itoa(*a.HoldBurstPercent)
		}
		if a.QuotaPercent != nil {
			d.QuotaPercent = strconv.Itoa(*a.QuotaPercent)
		}
		if a.HoldBurstBytes != nil {
			d.HoldBurstSize = sizeText(*a.HoldBurstBytes)
		}
		if a.HoldBurstSnapshots != nil {
			d.HoldBurstSnaps = strconv.FormatInt(*a.HoldBurstSnapshots, 10)
		}
		if a.HoldBurstWeekPercent != nil {
			d.HoldBurstWeek = strconv.Itoa(*a.HoldBurstWeekPercent)
		}
		if a.GraceEndingLeadDays != nil {
			d.GraceLead = strconv.Itoa(*a.GraceEndingLeadDays)
		}
	}
	if set.Web != nil {
		d.WebListen = deref(set.Web.Listen)
		if set.Web.AllowedHosts != nil {
			d.AllowedHosts = strings.Join(*set.Web.AllowedHosts, "\n")
		}
	}
	d.WebListenFixed = d.WebListenSource == "flag" || d.WebListenSource == "env"
	d.ACMEChallenge = ACMEChallengeTLSALPN
	d.WebPort = strconv.Itoa(DefaultPort)
	if len(d.Info.Addresses) > 0 {
		if _, p, err := net.SplitHostPort(d.Info.Addresses[0]); err == nil {
			d.WebPort = p
		}
	}
	d.ACMEProductionURL, d.ACMEChallengeTLS, d.ACMEChallengeHTTP01 = LetsEncryptDirectory, ACMEChallengeTLSALPN, ACMEChallengeHTTP
	if set.Web != nil && set.Web.ACME != nil {
		a := set.Web.ACME
		d.ACMEDomain, d.ACMEEmail, d.ACMEDirectory = deref(a.Domain), deref(a.Email), deref(a.DirectoryURL)
		if c := deref(a.Challenge); c != "" {
			d.ACMEChallenge = c
		}
		d.ACMETermsAccepted = !a.TermsAcceptedAt.IsZero()
		for _, f := range a.Overridden {
			switch f {
			case "domain":
				d.ACMEDomainFixed = true
			case "email":
				d.ACMEEmailFixed = true
			case "challenge":
				d.ACMEChallengeFixed = true
			}
		}
		d.ACMEFixed = len(a.Overridden) > 0
	}
	d.ACMEStaging = d.ACMEDirectory != "" && d.ACMEDirectory != LetsEncryptDirectory
	if s.device {
		d.Self = st.Device
		return d, nil
	}
	if al, err := s.api.Alerts(ctx); err == nil {
		d.Destinations = al.Destinations
	}
	d.LocalEndpoint, d.DeviceCap, d.DeviceAlertDays = deref(set.LocalEndpoint), "0", "7"
	// Exact text (QuotaField): the section posts both back on every save.
	if set.DeviceStoreCapBytes != nil && *set.DeviceStoreCapBytes > 0 {
		d.DeviceCap = localapi.QuotaField(*set.DeviceStoreCapBytes)
	}
	if q := set.DeviceDefaultQuotaBytes; q != nil && *q > 0 {
		d.DeviceDefaultQuota = localapi.QuotaField(*q)
	}
	if a := set.Alerts; a != nil && a.DeviceBackupOldDays != nil {
		d.DeviceAlertDays = strconv.Itoa(*a.DeviceBackupOldDays)
	}
	return d, nil
}

// renderSettings shows the settings page; overlay puts the user's input
// back after an error (never a secret field).
func (s *Server) renderSettings(w http.ResponseWriter, r *http.Request, c *reqCtx, status int, msg string, overlay func(*settingsData)) {
	p := s.newPage(c, "Settings", "settings")
	d, err := s.loadSettings(r, p)
	if err != nil {
		s.apiError(w, r, c, err, "/")
		return
	}
	if overlay != nil {
		overlay(d)
	}
	p.Error = msg
	p.Data = d
	if s.device {
		s.render(w, status, "device_settings.html", p)
		return
	}
	s.render(w, status, "settings.html", p)
}

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.renderSettings(w, r, c, http.StatusOK, "", nil)
}

// putSettings sends a settings change and redirects, or shows the error.
func (s *Server) putSettings(w http.ResponseWriter, r *http.Request, c *reqCtx, req localapi.Settings, done string, overlay func(*settingsData)) {
	s.putSettingsTo(w, r, c, req, done, "/settings", overlay)
}

// putSettingsTo is putSettings with the page to redirect to.
func (s *Server) putSettingsTo(w http.ResponseWriter, r *http.Request, c *reqCtx, req localapi.Settings, done, to string, overlay func(*settingsData)) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	if _, err := s.api.UpdateSettings(ctx, req); err != nil {
		status, msg := apiMessage(err)
		s.renderSettings(w, r, c, status, msg, overlay)
		return
	}
	if req.DisplayName != nil {
		s.box.set(strings.TrimSpace(*req.DisplayName))
	}
	s.flash(c, done)
	s.redirect(w, r, to)
}

func (s *Server) settingsBoxPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	name := r.PostFormValue("display_name")
	s.putSettings(w, r, c, localapi.Settings{DisplayName: &name}, "The server name was saved.",
		func(d *settingsData) { d.DisplayName = name })
}

// settingsNetworkPost sends only the fields the form had: a value set by a
// flag or variable for this run is shown read-only and not sent.
func (s *Server) settingsNetworkPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var req localapi.Settings
	form := r.PostForm
	if form.Has("rendezvous") {
		v := form.Get("rendezvous")
		req.Rendezvous = &v
	}
	if form.Has("manual_endpoint") {
		v := form.Get("manual_endpoint")
		req.ManualEndpoint = &v
	}
	overlay := func(d *settingsData) {
		if req.Rendezvous != nil {
			d.Rendezvous = *req.Rendezvous
		}
		if req.ManualEndpoint != nil {
			d.ManualEndpoint = *req.ManualEndpoint
		}
		if form.Has("udp_port") {
			d.UDPPort = form.Get("udp_port")
		}
	}
	if form.Has("udp_port") {
		n, err := strconv.ParseUint(strings.TrimSpace(form.Get("udp_port")), 10, 16)
		if err != nil {
			s.renderSettings(w, r, c, http.StatusBadRequest, "UDP port: use a number from 0 to 65535.", overlay)
			return
		}
		p := uint16(n)
		req.UDPPort = &p
	}
	s.putSettings(w, r, c, req, "The network settings were saved. A new UDP port takes effect when bwfd restarts.", overlay)
}

func (s *Server) settingsForwarderPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	bind := r.PostFormValue("forwarder_bind")
	port := strings.TrimSpace(r.PostFormValue("forwarder_first_port"))
	overlay := func(d *settingsData) { d.ForwarderBind, d.ForwarderFirstPort = bind, port }
	req := localapi.Settings{ForwarderBind: &bind}
	done := "The forwarder address was saved."
	// The port is sent only when changed: the field shows the value in
	// force, which may be bwfd's --forwarder-port, and saving the address
	// must not store the flag's value as the setting.
	ctx, cancel := apiCtx(r, apiDefault)
	cur, err := s.api.Settings(ctx)
	cancel()
	if err != nil {
		s.apiError(w, r, c, err, "/settings")
		return
	}
	if cur.ForwarderFirstPort != nil && port == strconv.Itoa(int(*cur.ForwarderFirstPort)) {
		port = ""
	}
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1024 || n > 65535 {
			s.renderSettings(w, r, c, http.StatusBadRequest, "First port for new friends: use a port from 1024 to 65535.", overlay)
			return
		}
		p := uint16(n)
		req.ForwarderFirstPort = &p
		done = "The forwarder settings were saved. New friends get ports from " + port + "; existing friends keep theirs."
	}
	s.putSettingsTo(w, r, c, req, done, "/settings#h-fwd", overlay)
}

// settingsStoringPost sets how many backup sets this box accepts per
// friend (contracts §23.5, §23.11).
func (s *Server) settingsStoringPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	v := strings.TrimSpace(r.PostFormValue("max_sets_per_friend"))
	overlay := func(d *settingsData) { d.MaxSetsPerFriend = v }
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > 1024 {
		s.renderSettings(w, r, c, http.StatusBadRequest, "Backup sets you accept per friend: use a number from 1 to 1024.", overlay)
		return
	}
	s.putSettingsTo(w, r, c, localapi.Settings{MaxSetsPerFriend: &n}, "The number of backup sets you accept per friend was saved.", "/settings#h-storing", overlay)
}

// settingsAlertsPost applies the alert form. Empty secret fields send
// nothing (the API leaves them unchanged); only the checkboxes send "".
// Thresholds are sent only when changed, so that a value that is not a
// whole number of days survives an unrelated change.
func (s *Server) settingsAlertsPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	f := r.PostForm
	a := &localapi.AlertSettings{SMTP: &localapi.SMTPSettings{}}
	if f.Get("webhook_off") != "" {
		empty := ""
		a.WebhookURL = &empty
	} else if v := strings.TrimSpace(f.Get("webhook_url")); v != "" {
		a.WebhookURL = &v
	}
	host, user, from, to := f.Get("smtp_host"), f.Get("smtp_username"), f.Get("smtp_from"), f.Get("smtp_to")
	a.SMTP.Host, a.SMTP.Username, a.SMTP.From, a.SMTP.To = &host, &user, &from, &to
	if f.Get("smtp_password_clear") != "" {
		empty := ""
		a.SMTP.Password = &empty
	} else if v := f.Get("smtp_password"); v != "" {
		a.SMTP.Password = &v
	}
	// The user's non-secret input, for a page shown again after an error.
	overlay := func(d *settingsData) {
		d.SMTPHost, d.SMTPUser, d.SMTPFrom, d.SMTPTo = host, user, from, to
		d.SMTPPort = f.Get("smtp_port")
		d.UnreachableDays, d.SnapshotDays, d.QuotaPercent = f.Get("unreachable_days"), f.Get("snapshot_age_days"), f.Get("quota_percent")
		d.HoldBurst = f.Get("hold_burst_percent")
		d.HoldBurstSize, d.HoldBurstSnaps = f.Get("hold_burst_size"), f.Get("hold_burst_snapshots")
		d.HoldBurstWeek, d.GraceLead = f.Get("hold_burst_week_percent"), f.Get("grace_ending_lead_days")
	}
	bad := func(msg string) { s.renderSettings(w, r, c, http.StatusBadRequest, msg, overlay) }
	if v := strings.TrimSpace(f.Get("smtp_port")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			bad("SMTP port: use a number such as 587 or 465.")
			return
		}
		a.SMTP.Port = &n
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	cur, err := s.api.Settings(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/settings")
		return
	}
	var curA localapi.AlertSettings
	if cur.Alerts != nil {
		curA = *cur.Alerts
	}
	for _, t := range []struct {
		field string
		cur   *int64
		dst   **int64
		name  string
	}{
		{"unreachable_days", curA.UnreachableAfterS, &a.UnreachableAfterS, "Friend unreachable"},
		{"snapshot_age_days", curA.SnapshotMaxAgeS, &a.SnapshotMaxAgeS, "Last backup older than"},
	} {
		v := strings.TrimSpace(f.Get(t.field))
		if !f.Has(t.field) || v == daysText(t.cur) {
			continue
		}
		sec, ok := parseDays(v)
		if !ok {
			bad(t.name + ": use a number of days, such as 3 or 1.5 (0 turns the alert off).")
			return
		}
		*t.dst = &sec
	}
	if v := strings.TrimSpace(f.Get("quota_percent")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			bad("Quota: use a percentage from 0 to 100.")
			return
		}
		a.QuotaPercent = &n
	}
	if v := strings.TrimSpace(f.Get("hold_burst_percent")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 100 {
			bad("Deleted within a day: use a percentage from 0 to 100.")
			return
		}
		a.HoldBurstPercent = &n
	}
	// The burst additions and the grace lead (contracts §23.11); sent
	// only when changed, like the thresholds above.
	if v := strings.TrimSpace(f.Get("hold_burst_size")); v != "" && (curA.HoldBurstBytes == nil || v != sizeText(*curA.HoldBurstBytes)) {
		n, err := localapi.ParseQuota(v)
		if err != nil || (n != 0 && n < 1<<20) || n > 1<<53-1 {
			bad("Deleted within a day (amount): use a size such as 10GiB or 500MB, at least 1MiB, or 0 to turn it off.")
			return
		}
		b := int64(n)
		a.HoldBurstBytes = &b
	}
	if v := strings.TrimSpace(f.Get("hold_burst_snapshots")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 || n > 1_000_000 {
			bad("Snapshot files deleted within a day: use a number from 0 to 1000000.")
			return
		}
		a.HoldBurstSnapshots = &n
	}
	if v := strings.TrimSpace(f.Get("hold_burst_week_percent")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 100 {
			bad("Deleted within 7 days: use a percentage from 0 to 100.")
			return
		}
		a.HoldBurstWeekPercent = &n
	}
	if v := strings.TrimSpace(f.Get("grace_ending_lead_days")); v != "" && (curA.GraceEndingLeadDays == nil || v != strconv.Itoa(*curA.GraceEndingLeadDays)) {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 365 {
			bad("Warn before an ended pairing's data is deleted: use a number of days from 1 to 365.")
			return
		}
		a.GraceEndingLeadDays = &n
	}
	s.putSettings(w, r, c, localapi.Settings{Alerts: a}, "The alert settings were saved.", overlay)
}

// settingsAlertTestPost sends a test alert and shows the outcome at the
// top of the settings page (where the user looks after pressing the
// button) and each destination's result in the Alerts section.
func (s *Server) settingsAlertTestPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	res, err := s.api.TestAlert(ctx)
	if err != nil {
		status, msg := apiMessage(err)
		if status == http.StatusBadRequest {
			// The daemon's text names CLI flags.
			msg = "No alert destination is saved yet. Fill in a webhook address or an email server above, save, then send a test alert."
		}
		s.renderSettings(w, r, c, status, msg, nil)
		return
	}
	results := res.Results
	if results == nil {
		results = []localapi.AlertTestDelivery{}
	}
	var failed []string
	for _, d := range results {
		if !d.OK {
			failed = append(failed, d.Kind+" to "+d.Target+": "+plainError(d.Error))
		}
	}
	msg := ""
	if len(failed) > 0 {
		msg = "The test alert was not delivered by " + strings.Join(failed, "; ") + ". The results are under Alerts below."
	}
	s.renderSettings(w, r, c, http.StatusOK, msg, func(d *settingsData) {
		d.TestResults = results
		d.TestOK = len(failed) == 0 && len(results) > 0
	})
}

func (s *Server) settingsWebPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	f := r.PostForm
	web := &localapi.WebSettings{}
	if f.Has("listen") {
		v := strings.TrimSpace(f.Get("listen"))
		web.Listen = &v
	}
	hosts := splitLines(f.Get("allowed_hosts"))
	web.AllowedHosts = &hosts
	overlay := func(d *settingsData) {
		if web.Listen != nil {
			d.WebListen = *web.Listen
		}
		d.AllowedHosts = f.Get("allowed_hosts")
	}
	s.putSettings(w, r, c, localapi.Settings{Web: web}, "The web UI settings were saved. A new listen address takes effect when bwfd restarts.", overlay)
}

// settingsACMEPost saves the Let's Encrypt form (contracts §21.12.5), or
// turns it off with the "Turn off" button. Fields a bwfd flag or variable
// sets for this run are shown read-only and not sent. The daemon checks
// the values and the acceptance of the terms.
func (s *Server) settingsACMEPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	f := r.PostForm
	a := &localapi.ACMESettings{}
	off := f.Get("action") == "off"
	if off {
		empty := ""
		a.Domain = &empty
	} else {
		if f.Has("acme_domain") {
			v := strings.TrimSpace(f.Get("acme_domain"))
			a.Domain = &v
		}
		if f.Has("acme_email") {
			v := strings.TrimSpace(f.Get("acme_email"))
			a.Email = &v
		}
		if f.Has("acme_challenge") {
			v := f.Get("acme_challenge")
			a.Challenge = &v
		}
		if f.Get("accept_terms") != "" {
			yes := true
			a.AcceptTerms = &yes
		}
	}
	overlay := func(d *settingsData) {
		if a.Domain != nil {
			d.ACMEDomain = *a.Domain
		}
		if a.Email != nil {
			d.ACMEEmail = *a.Email
		}
		if a.Challenge != nil {
			d.ACMEChallenge = *a.Challenge
		}
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	if _, err := s.api.UpdateSettings(ctx, localapi.Settings{Web: &localapi.WebSettings{ACME: a}}); err != nil {
		status, msg := apiMessage(err)
		s.renderSettings(w, r, c, status, msg, overlay)
		return
	}
	msg := "The Let's Encrypt setting was saved. The web UI asks for a certificate now; the Web UI section shows how it went."
	if off {
		msg = "Let's Encrypt was turned off; the web UI uses its self-signed certificate."
	}
	if st := s.acme.status(); st != nil && st.State == ACMEStateRestartNeeded {
		msg += " Restart bwfd to use the new setting for the next certificate."
	}
	s.flash(c, msg)
	s.redirect(w, r, "/settings#acme")
}

// settingsPasswordPost changes the admin password: the current one always,
// the new one twice. Every other session is signed out and this one gets
// a new cookie and token.
func (s *Server) settingsPasswordPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	fail := func(status int, msg string) { s.renderSettings(w, r, c, status, msg, nil) }
	if !s.reauth(w, r, c, "current", fail) {
		return
	}
	pw := r.PostFormValue("password")
	if err := checkPolicy(pw, r.PostFormValue("password2")); err != nil {
		fail(http.StatusBadRequest, err.Error()+".")
		return
	}
	h, err := s.hash(r.Context(), pw)
	if err != nil {
		s.renderError(w, r, c.sess, http.StatusServiceUnavailable, "The server is busy; try again in a moment.")
		return
	}
	now := s.now()
	if err := s.admin.UpdateAdmin(func(a *AdminRecord) error {
		a.PasswordHash, a.PasswordSetAt = h, now
		return nil
	}); err != nil {
		fail(http.StatusInternalServerError, "The password could not be stored: "+err.Error())
		return
	}
	s.sessions.revokeOthers(c.sess)
	s.sessions.voidLinks()
	nc := s.signIn(w, r, c)
	s.event("The web UI admin password was changed.")
	s.flash(nc, "The admin password was changed. Every other browser was signed out.")
	s.redirect(w, r, "/settings")
}

// checklistItem is one line of the checklist at the top of /diagnostics
// (contracts §28.7.6).
type checklistItem struct {
	localapi.DoctorCheck
	Word     string
	ShowTime bool
}

type diagnosticsData struct {
	// Checklist is the checks of GET /v1/doctor without bwfd and web (this
	// page is served by them); ChecklistError says why there is none.
	Checklist      []checklistItem
	ChecklistError string
	Diagnosis      localapi.Diagnosis
	DiagnoseError  string
	Events         []localapi.Event // newest first
	Restic         localapi.ResticStatus
	ResticKnown    bool
}

func (s *Server) diagnosticsPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDiagnose)
	defer cancel()
	d := diagnosticsData{}
	p := s.newPage(c, "Diagnostics", "diagnostics")
	if st, err := s.api.Status(ctx); err == nil {
		s.withStatus(p, st)
		d.Restic, d.ResticKnown = st.Restic, true
	}
	dctx, dcancel := apiCtx(r, apiDoctor)
	if doc, err := s.api.Doctor(dctx); err != nil {
		_, msg := apiMessage(err)
		d.ChecklistError = msg
	} else {
		for _, ck := range doc.Checks {
			if ck.ID == localapi.DoctorBwfd || ck.ID == localapi.DoctorWeb {
				continue
			}
			d.Checklist = append(d.Checklist, checklistItem{DoctorCheck: ck, Word: localapi.DoctorWord(ck.Status), ShowTime: ck.ShowsTime()})
		}
	}
	dcancel()
	var err error
	if d.Diagnosis, err = s.api.Diagnose(ctx); err != nil {
		_, d.DiagnoseError = apiMessage(err)
	}
	if ev, err := s.api.Events(ctx); err == nil {
		d.Events = slices.Clone(ev.Events)
		slices.Reverse(d.Events)
	}
	p.Data = d
	s.render(w, http.StatusOK, "diagnostics.html", p)
}
