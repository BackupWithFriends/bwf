package tray

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/backupwithfriends/bwf/internal/browser"
	"github.com/backupwithfriends/bwf/internal/localapi"
)

// Backend draws the tray (contracts §26.12.1). The real one wraps
// fyne.io/systray in cmd/bwf-tray; tests use a fake that records the
// models it is given and delivers clicks.
type Backend interface {
	// Run shows the tray and blocks until Quit. It calls ready, once,
	// on another goroutine, when Apply may be called. It must be called
	// from the main goroutine (macOS needs the main thread).
	Run(ready func())
	// Apply makes the tray show m. Calls come from one goroutine.
	Apply(m Model)
	// Clicks delivers the items the user chooses.
	Clicks() <-chan ItemID
	// Quit removes the tray; Run then returns.
	Quit()
}

// Clock is the time source of the loop; tests drive a fake one.
type Clock interface {
	Now() time.Time
	NewTimer(d time.Duration) Timer
}

// Timer is the part of time.Timer the loop uses.
type Timer interface {
	C() <-chan time.Time
	Stop() bool
	Reset(d time.Duration) bool
}

// realClock is the system clock.
type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }
func (realClock) NewTimer(d time.Duration) Timer {
	return realTimer{time.NewTimer(d)}
}

type realTimer struct{ t *time.Timer }

func (r realTimer) C() <-chan time.Time        { return r.t.C }
func (r realTimer) Stop() bool                 { return r.t.Stop() }
func (r realTimer) Reset(d time.Duration) bool { return r.t.Reset(d) }

// Config is what an App needs.
type Config struct {
	API       *localapi.Client
	Backend   Backend
	Autostart Autostart              // nil: not supported
	Open      func(url string) error // nil: browser.Open
	Clock     Clock                  // nil: the real clock
	Location  *time.Location         // nil: time.Local
	Logger    *slog.Logger           // nil: discard
	// Launcher starts bwfd when none answers (bwf-tray --start-bwfd,
	// contracts §27.4.5); nil: the tray only watches.
	Launcher *Launcher
	// Unit is the service manager entry that runs bwfd (Linux: the
	// systemd user unit), used by "Stop bwf" and "Start bwf" when there
	// is no Launcher; nil: none.
	Unit Unit
	// Notifier shows a device's notifications (contracts §28.6); nil:
	// none, and no "Notifications" item.
	Notifier Notifier
	// SettingsPath is the tray's settings file (SettingsPath, §28.6.4);
	// "": the settings live in memory only. Used only with a Notifier.
	SettingsPath string
	// StatusOnly: the tray's user is not an administrator of a system
	// install, so bwfd answers it the status only (contracts §35.4): the
	// menu hides what needs an administrator. Also turned on when an
	// action is answered 403 admin_only.
	StatusOnly bool
	// OpenSetup: once bwfd first answers, open bwf in the browser if its
	// first-run setup is not finished (bwf-tray --open-setup, which the
	// Windows installers run after an interactive install).
	OpenSetup bool
}

// unitTexts is a Unit that words the menu's lines about itself (the
// Windows service); a Unit without it is the systemd user unit.
type unitTexts interface {
	LogHint() string
	NotByUnit() string
}

// Values of Control.Busy.
const (
	busyStopping = "stopping"
	busyStarting = "starting"
)

// Intervals (contracts §26.6, §26.7) and call timeouts (§26.4).
const (
	notifyQueue      = 4                // notifications waiting for the notifier (§28.6.2)
	notifyWarnPeriod = 10 * time.Minute // at most one Warn line for failed notifications

	devicePoll     = 5 * time.Second
	boxPoll        = 15 * time.Second
	noticeLifetime = 30 * time.Second

	deviceStatusTimeout = 5 * time.Second
	boxStatusTimeout    = 10 * time.Second
	alertsTimeout       = 5 * time.Second
	actionTimeout       = 15 * time.Second
	webTimeout          = 5 * time.Second
)

// backoff is the wait after the 1st, 2nd, … failed poll in a row; the
// last value repeats.
var backoff = []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second}

// App is the tray's logic. Its state belongs to the goroutine running
// Loop; nothing else reads or writes it, except notifyWarned, which
// belongs to notifyLoop.
type App struct {
	api    *localapi.Client
	be     Backend
	auto   Autostart
	open   func(string) error
	clock  Clock
	loc    *time.Location
	log    *slog.Logger
	launch *Launcher // nil: none
	unit   Unit      // nil: none (or a launcher, which wins)
	// stop stops bwfd for "Stop bwf" without a unit (StopBwfd; tests
	// replace it).
	stop func(ctx context.Context) (StopResult, error)

	ctlBusy     string         // Control.Busy
	userStopped bool           // Control.Stopped
	ctlDone     chan ctlResult // a stop or start finished

	// Why a unit's bwfd is not running (contracts §28.1.2), asked at most
	// once a minute while it does not answer.
	unitFail   UnitFailure
	unitAsked  time.Time
	unitAsking bool
	unitDone   chan UnitFailure
	logHint    string
	notByUnit  string // the notice when bwfd answers after the unit stopped
	statusOnly bool   // Config.StatusOnly, or an action was answered admin_only
	openSetup  bool   // Config.OpenSetup, until bwfd first answers

	status   *localapi.Status    // nil after a failed poll
	alerts   *localapi.AlertList // a box's; nil when unknown
	err      error               // the last poll's
	role     string              // of the last status ever received
	failures int                 // failed polls in a row
	notice   string
	noticeAt time.Time
	autoOn   bool

	shown    Model // the last model given to the backend
	hasShown bool
	wasUp    *bool // for logging changes of reachability

	notifier     Notifier // nil: no notifications
	settings     *settingsStore
	notifyCh     chan Notification // to notifyLoop
	notifyWarned time.Time         // notifyLoop's: the last Warn line
}

// NewApp makes an App; Loop runs it.
func NewApp(cfg Config) *App {
	a := &App{api: cfg.API, be: cfg.Backend, auto: cfg.Autostart, open: cfg.Open,
		clock: cfg.Clock, loc: cfg.Location, log: cfg.Logger, launch: cfg.Launcher,
		unit: cfg.Unit, ctlDone: make(chan ctlResult, 1), unitDone: make(chan UnitFailure, 1),
		notifier: cfg.Notifier, notifyCh: make(chan Notification, notifyQueue),
		statusOnly: cfg.StatusOnly, openSetup: cfg.OpenSetup, notByUnit: noticeNotByUnit}
	if a.launch != nil {
		a.unit = nil // the tray starts bwfd itself
	}
	if a.auto == nil {
		a.auto = unsupportedAutostart{}
	}
	if a.open == nil {
		a.open = browser.Open
	}
	if a.clock == nil {
		a.clock = realClock{}
	}
	if a.loc == nil {
		a.loc = time.Local
	}
	if a.log == nil {
		a.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	switch {
	case a.launch != nil:
		a.logHint = "Log: " + a.launch.LogPath()
	case a.unit != nil:
		a.logHint = "Log: journalctl --user -u bwfd"
		if t, ok := a.unit.(unitTexts); ok {
			a.logHint, a.notByUnit = t.LogHint(), t.NotByUnit()
		}
	default:
		a.logHint = "Details: run bwf doctor in a terminal"
	}
	a.stop = func(ctx context.Context) (StopResult, error) { return StopBwfd(ctx, a.api, StopGrace, a.log) }
	path := cfg.SettingsPath
	if a.notifier == nil {
		path = "" // no notifications: the file is not used
	}
	a.settings = newSettingsStore(path, a.log)
	return a
}

// manages: the tray starts and stops bwfd (a launcher or a unit), so the
// menu has "Stop bwf" / "Start bwf".
func (a *App) manages() bool { return (a.launch != nil || a.unit != nil) && !a.statusOnly }

// Loop runs until Quit is chosen or ctx ends; then it calls
// Backend.Quit. One goroutine, one timer, one request at a time
// (contracts §26.7).
func (a *App) Loop(ctx context.Context) error {
	defer a.be.Quit()
	on, err := a.auto.Enabled()
	if err != nil {
		a.log.Warn("tray: cannot read the start-at-login entry", "err", err)
	}
	a.autoOn = on
	if a.notifier != nil {
		a.settings.load()
		nctx, stopNotify := context.WithCancel(ctx)
		defer stopNotify()
		go a.notifyLoop(nctx)
	}

	timer := a.clock.NewTimer(0) // the first poll at once
	defer timer.Stop()
	clicks := a.be.Clicks()
	var exits <-chan int // nil without a launcher: never ready
	if a.launch != nil {
		exits = a.launch.Exits()
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case status := <-exits:
			a.setNotice(a.launch.Exited(a.clock.Now(), status))
			a.apply()
		case f := <-a.unitDone:
			a.unitAsking = false
			a.unitFail = f
			a.apply()
		case r := <-a.ctlDone:
			// A stop or start finished: show it, and poll at once.
			a.ctlBusy = ""
			if r.stopFailed {
				// bwfd may still run: the tray watches (and starts) it
				// as before.
				a.userStopped = false
				if a.launch != nil {
					a.launch.Release()
				}
			}
			a.setNotice(r.notice)
			a.apply()
			timer.Stop()
			timer.Reset(0)
		case <-timer.C():
			next := a.poll(ctx)
			a.firstRun(ctx)
			a.apply()
			timer.Reset(next)
		case id, ok := <-clicks:
			if !ok {
				return nil
			}
			if !a.clickable(id) {
				continue // disabled or hidden: nothing is sent
			}
			if id == ItemQuit {
				a.log.Info("tray: quit chosen")
				return nil
			}
			a.act(ctx, id)
			a.apply()
			// Poll at once after an action, then the normal interval.
			timer.Stop()
			timer.Reset(0)
		}
	}
}

// clickable: the item is shown and enabled in the model last applied.
func (a *App) clickable(id ItemID) bool {
	if !a.hasShown || id < 0 || id >= NumItems || id.IsLabel() {
		return false
	}
	it := a.shown.Items[id]
	return it.Visible && it.Enabled
}

// input is what Derive gets now.
func (a *App) input(now time.Time) Input {
	byUnit := a.launch == nil && a.unit != nil
	return Input{Status: a.status, Alerts: a.alerts, Err: a.err, Role: a.role,
		Now: now, Loc: a.loc, Notice: a.notice, Autostart: a.autoOn,
		Control: Control{Shown: a.manages(), Busy: a.ctlBusy, Stopped: a.userStopped, ByUnit: byUnit,
			CanEnd: byUnit || (a.launch != nil && a.launch.Running())},
		Launch: a.launchState(), LogHint: a.logHint,
		Notifier: a.notifier != nil, NotifyOn: a.settings.cur.Notify.On, StatusOnly: a.statusOnly}
}

// apply derives the model and gives it to the backend if it changed.
func (a *App) apply() {
	now := a.clock.Now()
	if a.notice != "" && now.Sub(a.noticeAt) >= noticeLifetime {
		a.notice = ""
	}
	m := Derive(a.input(now))
	if a.hasShown && m == a.shown {
		return
	}
	a.shown, a.hasShown = m, true
	a.be.Apply(m)
}

// launchState is why bwfd is not running, from the launcher or the unit.
func (a *App) launchState() LaunchState {
	switch {
	case a.launch != nil:
		return a.launch.State()
	case a.unit != nil:
		return LaunchState{Failure: a.unitFail.Text, Fatal: a.unitFail.Fatal}
	}
	return LaunchState{}
}

// askUnit asks the unit why bwfd is not running, at most once a minute.
func (a *App) askUnit(ctx context.Context) {
	now := a.clock.Now()
	if a.unit == nil || a.unitAsking || (!a.unitAsked.IsZero() && now.Sub(a.unitAsked) < time.Minute) {
		return
	}
	a.unitAsked, a.unitAsking = now, true
	unit := a.unit
	go func() {
		f, err := unit.Failure(ctx)
		if err != nil {
			f = UnitFailure{}
		}
		a.unitDone <- f
	}()
}

// poll asks for the status (and a box's alerts) and returns the wait
// until the next poll.
func (a *App) poll(ctx context.Context) time.Duration {
	if a.notifier != nil {
		a.settings.reload() // the flags may have changed the file (§28.6.4)
	}
	timeout := boxStatusTimeout
	if a.role == roleDevice {
		timeout = deviceStatusTimeout
	}
	cx, cancel := context.WithTimeout(ctx, timeout)
	st, err := a.api.Status(cx)
	cancel()
	if err != nil {
		a.status, a.alerts, a.err = nil, nil, err
		a.failures++
		a.noteReachable(false, err)
		// Nothing listens on the socket (not an HTTP error answer):
		// the launcher may start bwfd.
		var nr *localapi.NotRunningError
		if a.launch != nil && errors.As(err, &nr) {
			a.setNotice(a.launch.Unreachable(a.clock.Now()))
		}
		if a.launch == nil && errors.As(err, &nr) && a.ctlBusy == "" && !a.userStopped {
			a.askUnit(ctx)
		}
		return backoff[min(a.failures, len(backoff))-1]
	}
	a.status, a.err, a.failures = &st, nil, 0
	a.unitFail, a.unitAsked = UnitFailure{}, time.Time{}
	if a.ctlBusy == "" {
		a.userStopped = false // it runs again, however it was started
	}
	a.role = st.Role
	if a.role == "" {
		a.role = "box" // an older daemon: a box
	}
	a.noteReachable(true, nil)
	if a.launch != nil {
		a.launch.Answered(a.clock.Now())
	}
	if a.role == roleDevice {
		a.alerts = nil
		a.notifyStatus(&st)
		return devicePoll
	}
	// A box: the alerts too; a failure leaves them unknown (§26.5.4).
	cx, cancel = context.WithTimeout(ctx, alertsTimeout)
	al, err := a.api.Alerts(cx)
	cancel()
	a.alerts = nil
	if err == nil {
		a.alerts = &al
	}
	return boxPoll
}

// firstRun opens bwf in the browser, once, at the first answer from
// bwfd, when Config.OpenSetup is set and the web UI's first-run setup is
// not complete; on first run the link is a setup link, so the browser
// asks for a new password. A finished setup, a status-only account, web
// pages turned off or any error leave the browser closed.
func (a *App) firstRun(ctx context.Context) {
	if !a.openSetup || a.status == nil {
		return
	}
	a.openSetup = false
	if a.statusOnly {
		return
	}
	cx, cancel := context.WithTimeout(ctx, webTimeout)
	web, err := a.api.Web(cx)
	cancel()
	switch {
	case err != nil:
		a.log.Info("tray: not opening the first-run page", "err", err)
		return
	case web.SetupComplete:
		a.log.Info("tray: setup is complete; not opening the first-run page")
		return
	}
	n := a.openBWF(ctx)
	a.log.Info("tray: opened the first-run page", "result", n)
	a.setNotice(n)
}

// noteReachable logs each change between reachable and unreachable.
func (a *App) noteReachable(up bool, err error) {
	if a.wasUp != nil && *a.wasUp == up {
		return
	}
	a.wasUp = &up
	if up {
		a.log.Info("tray: bwfd answers", "role", a.role)
	} else {
		a.log.Info("tray: bwfd does not answer", "err", err)
	}
}

// act runs a clicked item's action and sets the notice (§26.6).
func (a *App) act(ctx context.Context, id ItemID) {
	var notice string
	switch id {
	case ItemBackupNow:
		notice = a.backupNow(ctx)
	case ItemPause:
		notice = a.togglePause(ctx)
	case ItemOpen:
		notice = a.openBWF(ctx)
	case ItemConnect:
		notice = a.openPage(ctx, a.connectPage())
	case ItemFolders:
		notice = a.openPage(ctx, pageFolders)
	case ItemRestore:
		notice = a.openPage(ctx, pageRestore)
	case ItemAutostart:
		notice = a.toggleAutostart()
	case ItemNotify:
		notice = a.toggleNotify()
	case ItemStartStop:
		notice = a.startStop(ctx)
	default:
		return
	}
	a.log.Info("tray: action", "item", itemName(id), "result", notice)
	if strings.HasSuffix(notice, localapi.AdminOnlyText) {
		// 403 admin_only (its fixed message, contracts §35.4): this
		// account sees the status only; the items that need an
		// administrator go with the next model.
		if !a.statusOnly {
			a.log.Info("tray: bwfd answers this account the status only: it is not an administrator of this computer")
		}
		a.statusOnly = true
		notice = localapi.AdminOnlyText
	}
	a.notice, a.noticeAt = notice, a.clock.Now()
}

// connectPage is the page of "Connect to a server…" or "Connecting
// to SERVER…", read from the model last applied (contracts §28.4.2).
func (a *App) connectPage() string {
	if a.shown.Items[ItemConnect].Title == titleConnect {
		return pageWelcome
	}
	return pageConnect
}

// setNotice shows a launcher notice; "" leaves the current one.
func (a *App) setNotice(n string) {
	if n != "" {
		a.notice, a.noticeAt = n, a.clock.Now()
	}
}

func itemName(id ItemID) string {
	switch id {
	case ItemBackupNow:
		return "back up now"
	case ItemPause:
		return "pause or resume"
	case ItemOpen:
		return "open bwf"
	case ItemConnect:
		return "connect"
	case ItemFolders:
		return "choose folders"
	case ItemRestore:
		return "restore"
	case ItemAutostart:
		return "start at login"
	case ItemNotify:
		return "notifications"
	case ItemStartStop:
		return "stop or start bwf"
	}
	return "other"
}

// startStop is "Stop bwf" (bwfd answers) or "Start bwf" (it does not).
// A stop, and a start through the unit, run on a goroutine of their own
// (a stop may take StopGrace); their notice comes back on ctlDone. Only
// the loop's goroutine touches the launcher.
func (a *App) startStop(ctx context.Context) string {
	if !a.manages() || a.ctlBusy != "" {
		return ""
	}
	if !offersStop(a.input(a.clock.Now())) { // "Start bwf"
		a.userStopped = false
		if a.launch != nil {
			// The poll right after this action starts it.
			a.launch.Release()
			return ""
		}
		a.ctlBusy = busyStarting
		unit := a.unit
		go func() {
			if err := unit.Start(ctx); err != nil {
				a.ctlDone <- ctlResult{notice: "Could not start bwf: " + err.Error()}
				return
			}
			a.ctlDone <- ctlResult{notice: "Starting bwf."}
		}()
		return ""
	}
	// "Stop bwf".
	a.ctlBusy = busyStopping
	a.userStopped = true
	var end func() error // ends the launcher's child (taken here: the launcher is the loop's)
	if a.launch != nil {
		a.launch.Hold()
		end = a.launch.Ender()
	}
	unit, stop, api, notByUnit := a.unit, a.stop, a.api, a.notByUnit
	go func() { a.ctlDone <- stopBwfd(ctx, unit, stop, api, end, notByUnit) }()
	return ""
}

// ctlResult is a finished stop or start: its notice, and whether a stop
// failed (bwfd may still run).
type ctlResult struct {
	notice     string
	stopFailed bool
}

// Notices of "Stop bwf".
const (
	noticeStopped    = "bwf is stopped."
	noticeEnded      = "bwf did not answer and was ended."
	noticeNotByUnit  = "bwfd still runs: it was not started by systemctl --user; stop it where it was started."
	stopFailedPrefix = "Could not stop bwf: "
)

// stopBwfd stops bwfd (through unit when there is one) and says how it
// went. Without a unit, a bwfd that does not answer is ended with end
// (the launcher's child; nil: none). Run off the loop's goroutine.
func stopBwfd(ctx context.Context, unit Unit, stop func(context.Context) (StopResult, error), api *localapi.Client, end func() error, notByUnit string) ctlResult {
	if unit != nil {
		if err := unit.Stop(ctx); err != nil {
			return ctlResult{stopFailedPrefix + err.Error(), true}
		}
		// The unit stopped, yet bwfd answers: it was started some other
		// way (by hand), and the tray does not stop that one.
		cx, cancel := context.WithTimeout(ctx, deviceStatusTimeout)
		_, err := api.Status(cx)
		cancel()
		if err == nil || Classify(err) == NotAnswering {
			return ctlResult{notByUnit, true}
		}
		return ctlResult{notice: noticeStopped}
	}
	res, err := stop(ctx)
	if err != nil && end != nil && Classify(err) == NotAnswering {
		// It does not answer even the request to stop: end it.
		if kerr := end(); kerr != nil {
			return ctlResult{stopFailedPrefix + kerr.Error(), true}
		}
		return ctlResult{notice: noticeEnded}
	}
	var ae *localapi.APIError
	switch {
	case errors.As(err, &ae):
		return ctlResult{stopFailedPrefix + ae.Error(), true}
	case err != nil:
		return ctlResult{stopFailedPrefix + err.Error(), true}
	case res == StopKilled:
		return ctlResult{notice: "bwf did not stop within " + StopGrace.String() + " and was ended."}
	}
	return ctlResult{notice: noticeStopped}
}

// boxName is the device's box as the menu names it.
func (a *App) boxName() string {
	if a.status != nil && a.status.Device != nil {
		if n := clean(a.status.Device.Link.BoxName, maxName); n != "" {
			return n
		}
		if n := clean(a.status.Device.Box.Name, maxName); n != "" {
			return n
		}
	}
	return "your server"
}

// failed is the notice for an action's error: the daemon's message
// after prefix, or "bwfd does not answer" for a transport error.
func failed(err error, prefix string) string {
	var ae *localapi.APIError
	if errors.As(err, &ae) {
		return prefix + ae.Error()
	}
	return "bwfd does not answer"
}

// backupNow is "Back up now": POST /v1/device/run {}.
func (a *App) backupNow(ctx context.Context) string {
	if a.role != roleDevice {
		return "" // not reached: the item is hidden on a box
	}
	cx, cancel := context.WithTimeout(ctx, actionTimeout)
	run, err := a.api.DeviceRunNow(cx)
	cancel()
	if err != nil {
		var ae *localapi.APIError
		if errors.As(err, &ae) && ae.Status == http.StatusConflict {
			return ae.Error()
		}
		return failed(err, "Could not start the backup: ")
	}
	if run.State == "waiting" { // 202: the box is out of reach
		return a.boxName() + " is not reachable now: the backup starts when it is."
	}
	return "Backup started."
}

// togglePause is "Pause backups" / "Resume backups": PUT /v1/device with
// exactly {"paused": bool}.
func (a *App) togglePause(ctx context.Context) string {
	if a.role != roleDevice || a.status == nil || a.status.Device == nil {
		return ""
	}
	pause := !a.status.Device.Paused
	cx, cancel := context.WithTimeout(ctx, actionTimeout)
	_, err := a.api.UpdateDeviceSettings(cx, localapi.DeviceSettingsRequest{Paused: &pause})
	cancel()
	switch {
	case err != nil:
		return failed(err, "Could not change it: ")
	case pause:
		return "Backups paused. Back up now still works."
	}
	return "Backups resumed."
}

// toggleAutostart is "Start at login".
func (a *App) toggleAutostart() string {
	var err error
	if a.autoOn {
		err = a.auto.Disable()
	} else {
		err = a.auto.Enable()
	}
	on, rerr := a.auto.Enabled()
	if rerr == nil {
		a.autoOn = on
	}
	switch {
	case err != nil:
		return "Could not change it: " + err.Error()
	case rerr != nil:
		return "Could not change it: " + rerr.Error()
	case on:
		return "bwf-tray will start when you log in."
	}
	return "bwf-tray will no longer start when you log in."
}

// notifyStatus decides the notifications for a device's status, keeps
// the new memory and queues them (contracts §28.6.1).
func (a *App) notifyStatus(st *localapi.Status) {
	if a.notifier == nil || st.Device == nil {
		return
	}
	cur := a.settings.cur
	var mem NotifyMemory
	if cur.Memory != nil {
		mem = *cur.Memory
	}
	notes, mem := Decide(st, a.clock.Now(), a.loc, cur.Notify, mem, cur.Memory == nil)
	a.settings.setMemory(mem)
	for _, n := range notes {
		a.enqueue(n)
	}
}

// enqueue gives n to notifyLoop without waiting: with notifyQueue
// notifications already waiting, n is dropped.
func (a *App) enqueue(n Notification) {
	select {
	case a.notifyCh <- n:
		a.log.Info("tray: notification", "kind", string(n.Kind))
	default:
		a.log.Warn("tray: a notification was dropped: too many are waiting", "kind", string(n.Kind))
	}
}

// notifyLoop shows the queued notifications, one at a time, until ctx
// ends. A failure is logged at most once per notifyWarnPeriod, with the
// error and never the text.
func (a *App) notifyLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case n := <-a.notifyCh:
			err := a.notifier.Notify(n.Title, n.Body)
			if err == nil {
				continue
			}
			now := a.clock.Now()
			if a.notifyWarned.IsZero() || now.Sub(a.notifyWarned) >= notifyWarnPeriod {
				a.notifyWarned = now
				a.log.Warn("tray: cannot show a notification", "kind", string(n.Kind), "err", err)
			}
		}
	}
}

// toggleNotify is the "Notifications" checkbox: it turns them on or off
// and saves the file; on failure the setting stays as it was.
func (a *App) toggleNotify() string {
	a.settings.reload()
	n := a.settings.cur.Notify
	n.On = !n.On
	if err := a.settings.setNotify(n); err != nil {
		return "Could not change it: " + err.Error()
	}
	if n.On {
		return "Notifications on."
	}
	return "Notifications off."
}
