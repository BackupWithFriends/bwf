package web

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// TestFirstRunStates walks S0 → S3 (contracts §20.7) on an empty box.
func TestFirstRunStates(t *testing.T) {
	e := newEnv(t, envOpts{noAdmin: true, empty: true})
	b := e.browser()
	p := b.Get("/setup")
	p = b.Submit(p, "setup-form", url.Values{"token": {e.setupToken()}, "password": {testPassword}, "password2": {testPassword}})
	if !strings.HasSuffix(p.URL, "/welcome/name") {
		t.Fatalf("after setup: %s", p.URL)
	}
	// S2: any page leads to the wizard; the layout has the
	// "setup unfinished" banner on other pages.
	if p := b.Get("/"); !strings.HasSuffix(p.URL, "/welcome/name") {
		t.Errorf("S2 / went to %s", p.URL)
	}
	if p := b.Get("/settings"); p.Status != 200 || !strings.Contains(p.Body, `href="/welcome"`) {
		t.Errorf("S2 /settings: %d without a link back to setup", p.Status)
	}
	p = b.Submit(b.Get("/welcome/name"), "name-form", url.Values{"display_name": {"Kitchen"}})
	if !strings.HasSuffix(p.URL, "/welcome/folders") || e.admin.Admin().WizardNamedAt.IsZero() {
		t.Fatalf("after naming: %s", p.URL)
	}
	p = b.Submit(p, "folders-form", url.Values{"sources": {"/home/me\n/srv/photos\n"}, "label": {"Home"}})
	if !strings.HasSuffix(p.URL, "/welcome/sheet") {
		t.Fatalf("after folders: %s", p.URL)
	}
	var create localapi.SetRequest
	for _, c := range e.api.Calls() {
		if c.Method == "POST" && c.Path == "/v1/sets" {
			json.Unmarshal([]byte(c.Body), &create)
		}
	}
	if create.Sources == nil || strings.Join(*create.Sources, ",") != "/home/me,/srv/photos" {
		t.Errorf("create set request %+v", create)
	}
	// The sheet within 5 minutes of setup: no password asked.
	if _, ok := p.Forms()["sheet-form"].Fields["password"]; ok {
		t.Error("the wizard sheet asks for the password right after setup")
	}
	p = b.Submit(p, "sheet-form", nil)
	if p.Status != 200 || len(p.All("data-sheet-pos", "")) != 42 {
		t.Fatalf("wizard sheet: %d", p.Status)
	}
	p = b.Submit(p, "challenge-form", nil)
	p = b.Submit(p, "confirm-form", url.Values{"word1": {"a"}, "word2": {"b"}, "word3": {"c"}, "word4": {"d"}})
	if !strings.HasSuffix(p.URL, "/welcome/friend") {
		t.Fatalf("after confirm: %s", p.URL)
	}
	p = b.Submit(p, "finish-form", nil)
	if !strings.HasSuffix(p.URL, "/") || strings.Contains(p.URL, "welcome") || e.admin.Admin().WizardDoneAt.IsZero() {
		t.Fatalf("after finish: %s", p.URL)
	}
	// S3: / is the dashboard.
	if p := b.Get("/"); p.Attr("box-name", "id") == "" && !strings.Contains(p.Body, "Kitchen") {
		t.Error("dashboard")
	}
	// Sheet after 5 minutes: the password is asked again.
	e.clock.Advance(6 * time.Minute)
	p = b.Get("/welcome/sheet")
	if _, ok := p.Forms()["sheet-form"].Fields["password"]; !ok {
		t.Error("the sheet does not ask for the password after 5 minutes")
	}
}

// A box set up with the command line never sees the wizard.
func TestSetupCompleteWithoutWizard(t *testing.T) {
	e := newEnv(t, envOpts{admin: AdminRecord{}})
	rec := e.admin.Admin()
	rec.WizardDoneAt, rec.WizardNamedAt = time.Time{}, time.Time{}
	e.admin.rec = rec
	b := e.browser()
	p := e.login(b)
	if strings.Contains(p.URL, "/welcome") {
		t.Fatalf("a configured server went to the wizard: %s", p.URL)
	}
	if !SetupComplete(time.Time{}, true, true, 1) || SetupComplete(time.Time{}, true, false, 1) || !SetupComplete(time.Now(), false, false, 0) {
		t.Error("SetupComplete")
	}
}

func TestSecretFieldsNotRefilled(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	// Wrong login: the password field is empty.
	p := b.Submit(b.Get("/login"), "login-form", url.Values{"password": {"wrong password!"}})
	if p.Status != 403 || p.Forms()["login-form"].Fields.Get("password") != "" || strings.Contains(p.Body, "wrong password!") {
		t.Errorf("login refill: %d", p.Status)
	}
	e.login(b)
	// Wrong current password on the change form.
	p = b.Submit(b.Get("/settings"), "password-form", url.Values{"current": {"wrong password!"}, "password": {"another good password"}, "password2": {"another good password"}})
	if p.Status != 403 || strings.Contains(p.Body, "another good password") || strings.Contains(p.Body, "wrong password!") {
		t.Errorf("password change refill: %d", p.Status)
	}
	// SMTP password with a bad port: the page comes back without it.
	p = b.Submit(b.Get("/settings"), "alerts-form", url.Values{"smtp_password": {secretSMTP}, "smtp_port": {"x"}, "webhook_url": {secretWebhook}})
	if p.Status != 400 {
		t.Errorf("bad port: %d", p.Status)
	}
	checkPage(t, p)
	// The sheet's re-auth.
	p = b.Submit(b.Get("/recovery"), "sheet-form", url.Values{"password": {"wrong password!"}})
	if p.Status != 403 || strings.Contains(p.Body, "wrong password!") {
		t.Errorf("sheet re-auth: %d", p.Status)
	}
	// The invite string on accept after an error.
	e.api.errs["POST /v1/accept"] = localapi.ErrorBody{Error: "invalid_invite", Message: "this invite is not valid"}
	p = b.Submit(b.Get("/accept"), "accept-form", url.Values{"invite": {secretInvite}})
	if p.Status != 400 || strings.Contains(p.Body, secretInvite) {
		t.Errorf("accept refill: %d", p.Status)
	}
}

func TestImportRefill(t *testing.T) {
	f := newFakeAPI(t, true)
	e := newEnv(t, envOpts{fakeData: f})
	b := e.browser()
	e.login(b)
	words := strings.Join(sheetWordList, " ")
	f.errs["POST /v1/recovery/import"] = localapi.ErrorBody{Error: "invalid_sheet", Message: "the check words do not match"}
	p := b.Submit(b.Get("/recovery/import"), "import-form", url.Values{"words": {words}})
	if p.Status != 400 || !strings.Contains(p.Body, words) {
		t.Errorf("import error: %d, words not re-filled", p.Status)
	}
	// Too few words: refilled too.
	p = b.Submit(b.Get("/recovery/import"), "import-form", url.Values{"words": {"one two three"}})
	if p.Status != 400 || !strings.Contains(p.Body, "one two three") {
		t.Errorf("short import: %d", p.Status)
	}
	delete(f.errs, "POST /v1/recovery/import")
	p = b.Submit(b.Get("/recovery/import"), "import-form", url.Values{"words": {words}})
	if !strings.HasSuffix(p.URL, "/recovery") || strings.Contains(p.Body, sheetWordList[0]) {
		t.Errorf("import: %s", p.URL)
	}
	if msg, _ := p.ByID("flash"); !strings.Contains(msg, "the check word of row 1") {
		t.Errorf("miscopied notice not shown: %q", msg)
	}
}

func TestWriteOnlyAlertSettings(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	p := b.Get("/settings")
	form := p.Forms()["alerts-form"]
	if form.Fields.Get("webhook_url") != "" || form.Fields.Get("smtp_password") != "" {
		t.Fatal("a secret field has a value")
	}
	if !strings.Contains(p.Body, "https://hooks.example/…") {
		t.Error("the redacted webhook is not shown")
	}
	// Submitting the page unchanged changes no secret and no threshold.
	b.Submit(p, "alerts-form", nil)
	var put localapi.Settings
	if err := json.Unmarshal([]byte(e.api.lastSettingsPut), &put); err != nil || put.Alerts == nil {
		t.Fatalf("PUT body %q", e.api.lastSettingsPut)
	}
	a := put.Alerts
	if a.WebhookURL != nil || a.SMTP == nil || a.SMTP.Password != nil || a.UnreachableAfterS != nil || a.SnapshotMaxAgeS != nil {
		t.Errorf("unchanged form sent %s", e.api.lastSettingsPut)
	}
	// Changing a threshold sends it; the clear boxes send "".
	b.Submit(b.Get("/settings"), "alerts-form", url.Values{"unreachable_days": {"1.5"}, "webhook_off": {"1"}, "smtp_password_clear": {"1"}})
	put = localapi.Settings{}
	json.Unmarshal([]byte(e.api.lastSettingsPut), &put)
	a = put.Alerts
	if a.UnreachableAfterS == nil || *a.UnreachableAfterS != 129600 || a.SnapshotMaxAgeS != nil ||
		a.WebhookURL == nil || *a.WebhookURL != "" || a.SMTP.Password == nil || *a.SMTP.Password != "" {
		t.Errorf("changed form sent %s", e.api.lastSettingsPut)
	}
}

// TestSetFormFullRequest: the edit form sends every field, so an
// unchanged form keeps the set as it is.
func TestSetFormFullRequest(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	e.api.Calls()
	b.Submit(b.Get("/sets/"+setID+"/edit"), "set-form", nil)
	var req localapi.SetRequest
	found := false
	for _, c := range e.api.Calls() {
		if c.Method == "PUT" && c.Path == "/v1/sets/"+setID {
			found = true
			json.Unmarshal([]byte(c.Body), &req)
		}
	}
	if !found {
		t.Fatal("no PUT")
	}
	if req.Label == nil || *req.Label != xssLabel || req.Sources == nil || (*req.Sources)[0] != xssPath ||
		req.Excludes == nil || req.AllFriends == nil || !*req.AllFriends || req.Destinations != nil ||
		req.Schedule == nil || *req.Schedule.IntervalS != 86400 || *req.Schedule.At != "02:13" || *req.Schedule.JitterS != 600 ||
		req.Retention == nil || *req.Retention.KeepDaily != 7 || *req.Retention.KeepYearly != 3 || req.Paused == nil || *req.Paused {
		b, _ := json.Marshal(req)
		t.Errorf("edit request %s", b)
	}
}

func TestOneTimeSecretsNotInURLs(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	p := b.Submit(b.Get("/invite"), "invite-form", url.Values{"quota": {"500G"}})
	if strings.Contains(p.URL, secretInvite) || strings.Contains(p.URL, "bwf1-") {
		t.Errorf("invite in the URL %s", p.URL)
	}
	if p.Header.Get("Cache-Control") != "no-store" {
		t.Error("invite page cacheable")
	}
	// The invite page itself: no link carries the invite.
	for _, a := range p.All("href", "") {
		if strings.Contains(a["href"], "bwf1-") {
			t.Errorf("a link carries the invite: %s", a["href"])
		}
	}
	p = b.Submit(b.Get("/recovery"), "sheet-form", url.Values{"password": {testPassword}})
	if strings.Contains(p.URL, sheetWordList[0]) {
		t.Error("sheet words in a URL")
	}
	for _, attr := range []string{"href", "action", "src"} {
		for _, el := range p.All(attr, "") {
			for _, w := range sheetWordList {
				if strings.Contains(el[attr], w) {
					t.Errorf("a %s carries a sheet word", attr)
				}
			}
		}
	}
	// A GET with a password in the query is never accepted as a login.
	resp := e.raw(e.browser(), "GET", "/login?password="+url.QueryEscape(testPassword), nil, nil)
	if resp.StatusCode != 200 || e.srv.sessions.signedIn() != 1 {
		t.Errorf("GET login: %d, %d signed in", resp.StatusCode, e.srv.sessions.signedIn())
	}
}

func TestSecretsNotLogged(t *testing.T) {
	e := newEnv(t, envOpts{noAdmin: true, empty: false})
	tok := e.setupToken()
	b := e.browser()
	p := b.Submit(b.Get("/setup"), "setup-form", url.Values{"token": {tok}, "password": {testPassword}, "password2": {testPassword}})
	_ = p
	other := e.browser()
	other.Submit(other.Get("/login"), "login-form", url.Values{"password": {"wrong password!"}})
	b.Submit(b.Get("/invite"), "invite-form", url.Values{"quota": {"500G"}})
	b.Submit(b.Get("/settings"), "alerts-form", url.Values{"smtp_password": {secretSMTP}, "webhook_url": {secretWebhook}})
	b.Submit(b.Get("/recovery"), "sheet-form", url.Values{"password": {testPassword}})
	b.Submit(b.Get("/settings"), "password-form", url.Values{"current": {testPassword}, "password": {"another good password"}, "password2": {"another good password"}})
	logs := e.logs.String()
	u, _ := url.Parse(e.base)
	var cookie string
	for _, c := range b.HTTPClient().Jar.Cookies(u) {
		cookie = c.Value
	}
	for _, s := range append([]string{testPassword, "wrong password!", "another good password", secretInvite, secretSMTP, secretWebhook, cookie, "$argon2id$"}, sheetWordList...) {
		if s != "" && strings.Contains(logs, s) {
			t.Errorf("logged: %q", s)
		}
	}
	// The setup token: the one line.
	if strings.Count(logs, tok) != 1 {
		t.Errorf("the setup token is logged %d times", strings.Count(logs, tok))
	}
	if strings.Count(logs, "failed sign-in attempts") != 1 {
		t.Error("the failed sign-in is not logged once")
	}
}

func TestCertificate(t *testing.T) {
	dir := shortDir(t)
	e := newEnv(t, envOpts{certDir: dir})
	info := e.srv.Info()
	if !regexp.MustCompile(`^([0-9A-F]{2}:){31}[0-9A-F]{2}$`).MatchString(info.CertSHA256) || !info.CertSelfSigned {
		t.Fatalf("fingerprint %q", info.CertSHA256)
	}
	leaf := e.srv.Certificate()
	if leaf.NotAfter.Sub(leaf.NotBefore) < 396*24*time.Hour || leaf.NotAfter.Sub(leaf.NotBefore) > 398*24*time.Hour {
		t.Errorf("validity %v", leaf.NotAfter.Sub(leaf.NotBefore))
	}
	names := strings.Join(leaf.DNSNames, ",")
	if !strings.Contains(names, "localhost") || !strings.Contains(names, "testbox") || !strings.Contains(names, "testbox.local") {
		t.Errorf("SANs %v", leaf.DNSNames)
	}
	if fi, err := os.Stat(filepath.Join(dir, "tls-key.pem")); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Errorf("key file: %v %v", err, fi.Mode())
	}
	// A restart keeps the certificate.
	e2 := newEnv(t, envOpts{certDir: dir})
	if e2.srv.Info().CertSHA256 != info.CertSHA256 {
		t.Error("a restart changed the certificate")
	}
	// Within 30 days of the end: renewed.
	e3 := newEnv(t, envOpts{certDir: dir, clockAt: leaf.NotAfter.Add(-29 * 24 * time.Hour)})
	if e3.srv.Info().CertSHA256 == info.CertSHA256 {
		t.Error("not renewed within 30 days of the end")
	}
	// A damaged bwf-made pair is created again.
	os.WriteFile(filepath.Join(dir, "tls-key.pem"), []byte("garbage"), 0o600)
	e4 := newEnv(t, envOpts{certDir: dir})
	if !e4.srv.Info().CertSelfSigned {
		t.Error("not re-created")
	}
	// A user's pair that does not load is an error, and is not replaced.
	user := shortDir(t)
	userCert := userCertificatePEM(t)
	os.WriteFile(filepath.Join(user, "tls-cert.pem"), userCert, 0o644)
	os.WriteFile(filepath.Join(user, "tls-key.pem"), []byte("not a key"), 0o600)
	_, err := New(Config{Listen: "127.0.0.1:0", CertDir: user, API: localapi.NewClient(filepath.Join(user, "none.sock")), Admin: &memAdmin{}, KDF: &cheapKDF})
	if err == nil {
		t.Fatal("a broken user pair was accepted")
	}
	if got, _ := os.ReadFile(filepath.Join(user, "tls-cert.pem")); string(got) != string(userCert) {
		t.Error("a user's certificate was replaced")
	}
}

// userCertificatePEM is a certificate not made by bwf.
func userCertificatePEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "backup.home.arpa", Organization: []string{"Me"}},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), DNSNames: []string{"backup.home.arpa"}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// TestRoleChoiceWizard: a new system install's wizard asks first whether
// this computer is a server or a client (contracts §35.7). Server goes
// on to the name; client asks the daemon and ends on a page that says
// how to open bwf again.
func TestRoleChoiceWizard(t *testing.T) {
	e := newEnv(t, envOpts{noAdmin: true, empty: true})
	e.api.mu.Lock()
	e.api.status.RoleChoice = true
	e.api.mu.Unlock()
	b := e.browser()
	p := b.Submit(b.Get("/setup"), "setup-form", url.Values{"token": {e.setupToken()}, "password": {testPassword}, "password2": {testPassword}})
	if !strings.HasSuffix(p.URL, "/welcome/role") {
		t.Fatalf("after setup: %s", p.URL)
	}
	if h := p.Attr("role-server", "href"); h != "/welcome/name" {
		t.Errorf("the server choice leads to %q", h)
	}
	if p := b.Get("/welcome/name"); p.Status != 200 {
		t.Errorf("the name step after choosing server: %d", p.Status)
	}
	p = b.Submit(b.Get("/welcome/role"), "role-form", nil)
	if p.Status != 200 {
		t.Fatalf("client: %d %s", p.Status, p.URL)
	}
	if txt, ok := p.ByID("role-client-done"); !ok || !strings.Contains(txt, "now a client") {
		t.Errorf("client page: %q", txt)
	}
	var role []string
	for _, c := range e.api.Calls() {
		if c.Method == "POST" && c.Path == "/v1/role" {
			role = append(role, c.Body)
		}
	}
	if len(role) != 1 || !strings.Contains(role[0], `"role":"device"`) {
		t.Errorf("POST /v1/role calls: %q", role)
	}
	// Without the choice the step is not shown.
	e.api.mu.Lock()
	e.api.status.Role = "box"
	e.api.mu.Unlock()
	if p := b.Get("/welcome/role"); strings.HasSuffix(p.URL, "/welcome/role") {
		t.Errorf("the role step without role_choice stayed at %s", p.URL)
	}
}
