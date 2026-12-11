package main

// bwf doctor (contracts §28.7): the checklist. bwfd makes most of the
// checks (GET /v1/doctor); this file adds the ones only the client can
// make (is bwfd running, does the web page answer) and what it can tell
// when bwfd does not answer.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/backupwithfriends/bwf/internal/bwfdlog"
	"github.com/backupwithfriends/bwf/internal/diskfree"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/restic"
	"github.com/backupwithfriends/bwf/internal/state"
	"github.com/backupwithfriends/bwf/internal/version"
)

// doctorAnswerWait is how long bwfd has to answer the checklist.
const doctorAnswerWait = 5 * time.Second

// doctorHooks are the system calls of bwf doctor, replaced in tests.
type doctorHooks struct {
	goos string
	// run runs a program and returns its standard output.
	run func(ctx context.Context, name string, args ...string) (string, error)
	// free is diskfree.Free.
	free func(path string) (free, total uint64, err error)
	// get asks a web page: its HTTP status. pin is the SHA-256 of the
	// certificate bwfd serves ("" in plain HTTP).
	get func(ctx context.Context, rawURL, pin string) (int, error)
	// systemService reports whether dataDir is the data folder of the
	// system install on this computer (Windows, macOS), whose bwfd is a
	// service that the Start menu or Applications does not start.
	systemService func(dataDir string) bool
}

// isSystemService is doctorHooks.systemService.
func isSystemService(dataDir string) bool {
	sys, err := localapi.SystemDataDir()
	return err == nil && localapi.SystemInstalled() && filepath.Clean(dataDir) == filepath.Clean(sys)
}

func (c *cli) hooks() doctorHooks {
	h := doctorHooks{goos: runtime.GOOS, run: runProgram, free: diskfree.Free, get: probePage, systemService: isSystemService}
	if c.doc != nil {
		if c.doc.goos != "" {
			h.goos = c.doc.goos
		}
		if c.doc.run != nil {
			h.run = c.doc.run
		}
		if c.doc.systemService != nil {
			h.systemService = c.doc.systemService
		}
		if c.doc.free != nil {
			h.free = c.doc.free
		}
		if c.doc.get != nil {
			h.get = c.doc.get
		}
	}
	return h
}

func runProgram(ctx context.Context, name string, args ...string) (string, error) {
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = &out
	err := cmd.Run()
	return out.String(), err
}

// probePage is the web probe (contracts §28.7.5): GET, no redirect
// followed, nothing sent but the request. For https the certificate
// is accepted on a loopback host (it is bwf's own, self-signed), when
// its SHA-256 is pin (the one bwfd reports it serves, "3A:7F:..."), or
// when it verifies for the URL's host; else the error is a *certError.
func probePage(ctx context.Context, rawURL, pin string) (int, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return 0, err
	}
	tr := &http.Transport{Proxy: nil, DisableKeepAlives: true}
	if u.Scheme == "https" {
		// Checked by VerifyConnection instead.
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true, VerifyConnection: verifyPeer(u.Hostname(), pin)} //nolint:gosec // see verifyPeer
	}
	hc := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

// certError: something answered the probe, but with a certificate that
// is neither the one bwfd reports nor valid for the host.
type certError struct{ err error }

func (e *certError) Error() string { return "its certificate is not bwfd's: " + e.err.Error() }
func (e *certError) Unwrap() error { return e.err }

// verifyPeer checks the server's certificate for probePage: any on a
// loopback host, the one whose SHA-256 is pin, else one that verifies
// for host with the system's roots.
func verifyPeer(host, pin string) func(tls.ConnectionState) error {
	return func(cs tls.ConnectionState) error {
		if isLoopbackHost(host) {
			return nil
		}
		if len(cs.PeerCertificates) == 0 {
			return &certError{errors.New("no certificate")}
		}
		leaf := cs.PeerCertificates[0]
		if pin != "" {
			sum := sha256.Sum256(leaf.Raw)
			if strings.EqualFold(hex.EncodeToString(sum[:]), strings.ReplaceAll(pin, ":", "")) {
				return nil
			}
		}
		opts := x509.VerifyOptions{DNSName: host, Intermediates: x509.NewCertPool()}
		for _, c := range cs.PeerCertificates[1:] {
			opts.Intermediates.AddCert(c)
		}
		if _, err := leaf.Verify(opts); err != nil {
			return &certError{err}
		}
		return nil
	}
}

func isLoopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func (c *cli) doctor(g globals, args []string) error {
	fs := c.newFlagSet("doctor", &g)
	asJSON := fs.Bool("json", false, "print JSON")
	fix := fs.Bool("fix", false, "make the safe fixes it offers (asks first at a terminal)")
	yes := fs.Bool("yes", false, "with --fix: make them without asking")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("doctor takes no arguments")
	}
	if *yes && !*fix {
		return usagef("--yes belongs to --fix: bwf doctor --fix --yes")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	h := c.hooks()
	rep := c.doctorReport(g, h)
	for _, ck := range rep.Checks {
		if ck.Status == localapi.DoctorFail {
			rep.Failed++
		}
	}
	fixes := doctorFixes(rep)
	fixFailed := false
	if *fix && *asJSON {
		// No questions in JSON: the fixes are made only with --yes.
		if *yes {
			fixFailed = c.makeFixes(fixes, &rep, true)
		}
	}
	if *asJSON {
		if err := printJSON(c.out, rep); err != nil {
			return err
		}
	} else {
		c.printDoctor(rep)
		if *fix {
			fixFailed = c.fixInteractively(fixes, *yes)
		}
	}
	if rep.Failed > 0 || fixFailed {
		return errExit1
	}
	return nil
}

// doctorFixes lists the safe fixes of a report once each: two stuck
// copies of one set to two friends are retried by one run of the set.
func doctorFixes(rep localapi.DoctorReport) []localapi.DoctorFix {
	var out []localapi.DoctorFix
	for _, ck := range rep.Checks {
		for _, f := range ck.Fixes {
			if !slices.ContainsFunc(out, func(o localapi.DoctorFix) bool { return o.SetID == f.SetID && o.Action == f.Action }) {
				out = append(out, f)
			}
		}
	}
	return out
}

// fixInteractively is bwf doctor --fix after the checklist: it asks about
// each fix at a terminal, makes them all with --yes, and with no terminal
// and no --yes only lists them. It reports whether a fix failed.
func (c *cli) fixInteractively(fixes []localapi.DoctorFix, yes bool) bool {
	if len(fixes) == 0 {
		fmt.Fprintln(c.out, "Nothing for --fix to do.")
		return false
	}
	if !yes && !stdinIsTerminal(c.stdin) {
		fmt.Fprintln(c.out, "These fixes are available (bwf doctor --fix --yes makes them; at a terminal bwf asks about each):")
		for _, f := range fixes {
			fmt.Fprintf(c.out, "  %s\n", f.Question)
		}
		return false
	}
	var rep localapi.DoctorReport
	failed := c.makeFixes(fixes, &rep, yes)
	for _, r := range rep.Fixed {
		fmt.Fprintf(c.out, "  %s\n", r.Message)
	}
	if len(rep.Fixed) > 0 {
		fmt.Fprintln(c.out, "Run bwf doctor again in a minute to see the result.")
	}
	return failed
}

// makeFixes makes each fix (after asking, unless yes) and records the
// results in rep.Fixed. It reports whether one failed.
func (c *cli) makeFixes(fixes []localapi.DoctorFix, rep *localapi.DoctorReport, yes bool) (failed bool) {
	in := bufio.NewReader(c.stdin)
	for _, f := range fixes {
		if !yes && !c.askYes(in, f.Question) {
			continue
		}
		cx, cancel := ctx()
		msg, err := c.runFix(cx, f)
		cancel()
		r := localapi.DoctorFixResult{Action: f.Action, SetID: f.SetID, Done: err == nil, Message: msg}
		if err != nil {
			r.Message = "Could not do it (" + strings.TrimSuffix(strings.ToLower(f.Question), " now?") + "): " + err.Error()
			failed = true
		}
		rep.Fixed = append(rep.Fixed, r)
	}
	return failed
}

// runFix makes one fix with an existing local API action.
func (c *cli) runFix(cx context.Context, f localapi.DoctorFix) (string, error) {
	switch f.Action {
	case localapi.DoctorFixFirstBackup:
		if f.SetID == "" {
			if _, err := c.api.DeviceRunNow(cx); err != nil {
				return "", err
			}
			return "Started the first backup.", nil
		}
		set, err := c.api.RunSet(cx, f.SetID)
		if err != nil {
			return "", err
		}
		return "Started the first backup of " + set.Label + ".", nil
	case localapi.DoctorFixRetryCopy:
		set, err := c.api.RetryCopy(cx, f.SetID)
		if err != nil {
			return "", err
		}
		return "Asked for another try of the copy of " + set.Label + ".", nil
	}
	return "", fmt.Errorf("this bwf does not know the fix %q", f.Action)
}

// doctorReport asks bwfd and builds the whole checklist.
func (c *cli) doctorReport(g globals, h doctorHooks) localapi.DoctorReport {
	rep := localapi.DoctorReport{Socket: c.socket, Checks: []localapi.DoctorCheck{}}
	cx, cancel := context.WithTimeout(context.Background(), doctorAnswerWait)
	defer cancel()
	doc, err := c.api.Doctor(cx)
	if err == nil {
		rep.Role, rep.DataDir = doc.Role, doc.DataDir
		rep.Checks = append(rep.Checks, localapi.DoctorCheck{ID: localapi.DoctorBwfd, Status: localapi.DoctorOK,
			Message: "bwfd is running (data folder " + doc.DataDir + ")"})
		for _, ck := range doc.Checks {
			if ck.ID == localapi.DoctorWeb && ck.Status == localapi.DoctorOK {
				ck = c.probeWeb(h)
			}
			rep.Checks = append(rep.Checks, ck)
		}
		if h.systemService(rep.DataDir) {
			rep.Checks = append(rep.Checks, c.doctorSystem(h, rep.Role)...)
		}
		return rep
	}
	// bwfd did not answer.
	rep.DataDir = c.doctorDataDir(g)
	if sum, serr := state.Peek(rep.DataDir); serr == nil {
		rep.Role = sum.Role
	}
	first := localapi.DoctorCheck{ID: localapi.DoctorBwfd, Status: localapi.DoctorFail}
	var nr *localapi.NotRunningError
	var pe *localapi.PermissionError
	var ae *localapi.APIError
	switch {
	case errors.As(err, &nr):
		first = c.doctorNotRunning(h, rep.DataDir, rep.Role)
	case errors.As(err, &pe):
		first.Message = pe.Error()
	case errors.Is(err, context.DeadlineExceeded):
		first.Message = "bwfd runs but does not answer within 5 seconds"
		first.Fix = stuckFix(h.goos, rep.Role)
	case errors.As(err, &ae) && ae.Code == localapi.CodeUnknownAPI:
		first.Message = "bwfd does not know bwf doctor: it is an older version than bwf (" + version.Software() + ")"
		first.Fix = "Update bwfd to the same version as bwf, then restart it"
	default:
		first.Message = "bwfd did not answer: " + explain(err)
	}
	rep.Checks = append(rep.Checks, first)
	rep.Checks = append(rep.Checks, c.doctorLocal(h, rep.DataDir, rep.Role)...)
	if h.systemService(rep.DataDir) {
		rep.Checks = append(rep.Checks, c.doctorSystem(h, rep.Role)...)
	}
	return rep
}

// stuckFix is the fix when bwfd runs but does not answer. The tray's
// "Stop bwf" ends only the bwfd it started; one started some other way
// is ended by hand.
func stuckFix(goos, role string) string {
	switch {
	case goos == "windows":
		return "Restart bwfd: in the tray, choose Stop bwf, then Start bwf\nIf the tray offers no Stop bwf, end bwfd in Task Manager, then start bwf from the Start menu"
	case goos == "darwin":
		return "Restart bwfd: in the tray, choose Stop bwf, then Start bwf\nIf the tray offers no Stop bwf, end bwfd in Activity Monitor, then open bwf from Applications"
	case role == state.RoleBox:
		return "Restart it: sudo systemctl restart bwfd"
	}
	return "Restart it: systemctl --user restart bwfd (or in the tray, Stop bwf, then Start bwf)"
}

// doctorDataDir is the data folder bwfd would use: --data, BWF_DATA, the
// folder of a given socket, the packages' folder for the system socket,
// else the per-user default.
func (c *cli) doctorDataDir(g globals) string {
	if g.data != "" {
		return g.data
	}
	if d := c.getenv("BWF_DATA"); d != "" {
		return d
	}
	if filepath.Base(c.socket) == localapi.SocketName {
		if c.socket == localapi.SystemSocketPath {
			return "/var/lib/bwf"
		}
		return filepath.Dir(c.socket)
	}
	if d, err := localapi.DefaultDataDir(); err == nil {
		return d
	}
	return filepath.Dir(c.socket)
}

// doctorLocal are the checks the client makes itself while bwfd does not
// answer: restic and the disk; every other one is skipped (contracts
// §28.7.4).
func (c *cli) doctorLocal(h doctorHooks, dataDir, role string) []localapi.DoctorCheck {
	ids := []string{localapi.DoctorLink, localapi.DoctorBox, localapi.DoctorRendezvous, localapi.DoctorFolders,
		localapi.DoctorLastBackup, localapi.DoctorWeb}
	if role == state.RoleBox {
		ids = []string{localapi.DoctorFriends, localapi.DoctorRendezvous, localapi.DoctorFolders,
			localapi.DoctorLastBackup, localapi.DoctorWeb}
	}
	out := []localapi.DoctorCheck{c.localRestic()}
	for _, id := range ids {
		out = append(out, localapi.DoctorCheck{ID: id, Status: localapi.DoctorSkip, Message: "Not checked: bwfd is not running"})
	}
	return append(out, localDisk(h, dataDir))
}

// localRestic finds restic as bwfd would (BWF_RESTIC, the copy next to
// the programs, PATH) and runs "restic version".
func (c *cli) localRestic() localapi.DoctorCheck {
	path, source, err := restic.Locate("", c.getenv)
	rs := localapi.ResticStatus{Path: path, Source: source}
	if err == nil {
		cx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var r *restic.Restic
		if r, err = restic.Probe(cx, path, restic.Env{Path: c.getenv("PATH")}); err == nil {
			rs.Available, rs.Version = true, r.Version.String()
		}
	}
	if err != nil {
		rs.Error = err.Error()
	}
	return localapi.DoctorResticCheck(rs)
}

// localDisk is the disk check from the nearest folder that exists (the
// data folder may not have been made yet).
func localDisk(h doctorHooks, dataDir string) localapi.DoctorCheck {
	p := dataDir
	for {
		if _, err := os.Stat(p); err == nil || !errors.Is(err, fs.ErrNotExist) {
			break
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	free, total, err := h.free(p)
	if err != nil {
		return localapi.DoctorCheck{ID: localapi.DoctorDisk, Status: localapi.DoctorWarn,
			Message: "Could not check the free space on the disk of " + dataDir + ": " + err.Error()}
	}
	return localapi.DoctorDiskCheck(dataDir, free, total)
}

// probeWeb asks the web page the daemon says it serves.
func (c *cli) probeWeb(h doctorHooks) localapi.DoctorCheck {
	ck := localapi.DoctorCheck{ID: localapi.DoctorWeb, Status: localapi.DoctorOK}
	cx, cancel := context.WithTimeout(context.Background(), doctorAnswerWait)
	defer cancel()
	ws, err := c.api.Web(cx)
	addr := ""
	if err == nil {
		addr = localapi.WebPlainAddress(ws)
	}
	if addr == "" {
		ck.Message = "bwf's pages are served"
		return ck
	}
	pc, pcancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer pcancel()
	pin := ""
	if strings.HasPrefix(addr, "https:") {
		pin = ws.CertSHA256
	}
	code, err := h.get(pc, addr+"login", pin)
	var ce *certError
	switch {
	case errors.As(err, &ce):
		// Something answers, but not with bwfd's certificate: most
		// likely a proxy in front of bwf, or another program.
		ck.Status = localapi.DoctorWarn
		ck.Message = "Something answers at " + addr + ", but " + ce.Error()
		ck.Fix = "If you put a proxy in front of bwf, give it a valid certificate; else check which program listens at this address"
	case err != nil:
		ck.Status = localapi.DoctorFail
		ck.Message = "bwfd listens at " + addr + ", but nothing answers there: " + err.Error()
		ck.Fix = "Check that no firewall or other program is in the way, or choose another address: bwf settings --web-listen 127.0.0.1:PORT, then restart bwf"
	case code >= 500:
		ck.Status = localapi.DoctorFail
		ck.Message = fmt.Sprintf("bwf's pages at %s answer with an error (HTTP %d)", addr, code)
		ck.Fix = "Restart bwf; if it stays so, look at the log of bwfd"
	default:
		ck.Message = "bwf's pages answer at " + addr
	}
	return ck
}

// doctorNotRunning is the "bwfd" check when nothing listens on the
// socket (contracts §28.7.4).
func (c *cli) doctorNotRunning(h doctorHooks, dataDir, role string) localapi.DoctorCheck {
	ck := localapi.DoctorCheck{ID: localapi.DoctorBwfd, Status: localapi.DoctorFail, Message: "bwfd is not running"}
	loaded := false
	if h.goos == "linux" {
		cx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		out, err := h.run(cx, "systemctl", "--user", "show", "bwfd.service", "--property=LoadState", "--value")
		cancel()
		loaded = err == nil && strings.TrimSpace(out) == "loaded"
	}
	first, rest := "", []string(nil)
	switch h.goos {
	case "windows", "darwin":
		if f, r, err := bwfdlog.LastFatal(filepath.Join(dataDir, "bwfd.log"), 0); err == nil {
			first, rest = f, r
		}
	case "linux":
		if loaded {
			first, rest = c.unitFailure(h)
		}
	}
	if first != "" {
		ck.Message = "bwfd is not running: its last start failed: " + first
		ck.Fix = strings.Join(rest, "\n")
		if ck.Fix != "" {
			return ck
		}
	}
	system := h.systemService != nil && h.systemService(dataDir)
	switch {
	case h.goos == "windows" && system:
		ck.Message = "the bwf service (bwfd) is stopped"
		ck.Fix = `Choose "Start bwf" in the tray menu, or as an administrator: sc start bwfd`
	case h.goos == "darwin" && system:
		ck.Message = "the bwf service (bwfd) is stopped"
		ck.Fix = `Choose "Start bwf" in the bwf menu, or: sudo launchctl kickstart system/com.backupwithfriends.bwfd`
	case h.goos == "windows":
		ck.Fix = "Start bwf from the Start menu (it starts bwfd)"
	case h.goos == "darwin":
		ck.Fix = "Open bwf from Applications (it starts bwfd)"
	case h.goos == "linux" && loaded:
		ck.Fix = "Start it: systemctl --user start bwfd"
	case role == state.RoleBox:
		ck.Fix = "Start it: sudo systemctl start bwfd"
	default:
		ck.Fix = "Start it: bwfd --mode client (a client) or bwfd (a server)"
	}
	return ck
}

// unitFailure is bwfd's fatal lines in the journal of a failed user unit.
func (c *cli) unitFailure(h doctorHooks) (string, []string) {
	cx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := h.run(cx, "systemctl", "--user", "show", "bwfd.service", "--property=ActiveState", "--value")
	if err != nil || strings.TrimSpace(out) != "failed" {
		return "", nil
	}
	out, err = h.run(cx, "journalctl", append([]string{"--user"}, bwfdlog.JournalArgs("bwfd.service")...)...)
	if err != nil {
		return "", nil
	}
	return bwfdlog.Parse(string(bytes.ToValidUTF8([]byte(out), nil)))
}

// ---- output

func (c *cli) printDoctor(rep localapi.DoctorReport) {
	who := "this computer"
	switch rep.Role {
	case state.RoleDevice:
		who = "this computer"
	case state.RoleBox:
		who = "this server"
	}
	fmt.Fprintf(c.out, "bwf doctor: %s (data folder %s)\n", who, rep.DataDir)
	warns := 0
	for _, ck := range rep.Checks {
		line := ck.Message
		if ck.ShowsTime() {
			line += " (" + formatTime(ck.At) + ")"
		}
		fmt.Fprintf(c.out, "  %-6s%s\n", localapi.DoctorWord(ck.Status), line)
		if ck.Status == localapi.DoctorWarn {
			warns++
		}
		if ck.Fix == "" {
			continue
		}
		label := "Fix: "
		if ck.Status == localapi.DoctorTodo {
			label = "Next: "
		}
		for i, l := range strings.Split(ck.Fix, "\n") {
			if i == 0 {
				fmt.Fprintf(c.out, "        %s%s\n", label, lowerFirst(l))
			} else {
				fmt.Fprintf(c.out, "        %s\n", l)
			}
		}
	}
	switch {
	case rep.Failed == 1:
		fmt.Fprintln(c.out, "1 problem found.")
	case rep.Failed > 1:
		fmt.Fprintf(c.out, "%d problems found.\n", rep.Failed)
	case warns == 1:
		fmt.Fprintln(c.out, "No problem found; 1 thing to look at.")
	case warns > 1:
		fmt.Fprintf(c.out, "No problem found; %d things to look at.\n", warns)
	default:
		fmt.Fprintln(c.out, "No problem found.")
	}
}

// lowerFirst makes the first word of a sentence lower case after "Fix: "
// ("Choose another address" becomes "choose another address"); a command
// or a name in capitals ("bwf", "BWF_RESTIC") stays as it is.
func lowerFirst(s string) string {
	r := []rune(s)
	if len(r) > 1 && unicode.IsUpper(r[0]) && unicode.IsLower(r[1]) {
		r[0] = unicode.ToLower(r[0])
		return string(r)
	}
	return s
}
