// Package daemon is bwfd: it ties the state file, the WireGuard tunnel, the
// rendezvous client, the pairing flows, the in-tunnel control API and the
// local API together (plan §3, contracts §11 and §12).
//
// The daemon owns these long-running parts, all stopped when Run's context
// ends:
//
//   - the state store (internal/state);
//   - one tunnel (internal/tunnel) on the box's UDP port;
//   - the control API server inside the tunnel, on [tunnel address]:8001;
//   - the local API server on a unix socket in the data directory;
//   - one inviter worker per pending invite (invite.go);
//   - one background retry per acceptor pairing whose reply is not yet
//     posted (accept.go);
//   - one pairing manager per pairing: endpoint publishing, partner blob
//     fetching, peer address updates and the connectivity check
//     (manager.go);
//   - one discovery loop: the rendezvous echo probes from the WireGuard
//     socket that find this box's public addresses and classify its NAT
//     (netwatch.go, internal/discovery).
//
// Secrets never reach the logs: invite strings, mailbox and pair IDs, keys
// and blobs are only handled through the redacting types of
// internal/pairing, internal/state and internal/tunnel. The daemon logs
// partner display names, public keys, tunnel addresses and UDP addresses,
// which are the user's own information (contracts §0.5).
package daemon

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/backupwithfriends/bwf/internal/control"
	"github.com/backupwithfriends/bwf/internal/discovery"
	"github.com/backupwithfriends/bwf/internal/folders"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/pairing"
	"github.com/backupwithfriends/bwf/internal/rendezvous"
	"github.com/backupwithfriends/bwf/internal/state"
	"github.com/backupwithfriends/bwf/internal/storage"
	"github.com/backupwithfriends/bwf/internal/tunnel"
	"github.com/backupwithfriends/bwf/internal/version"
	"github.com/backupwithfriends/bwf/internal/web"
)

// Timing constants from contracts §1.
const (
	// ConnectCheckTimeout is how long a new or restarted pairing tries to
	// complete a handshake and a hello before it reports "not connected"
	// (plan §6.3). It keeps trying in the background after that.
	ConnectCheckTimeout = 90 * time.Second
	// TunnelUpWindow: a handshake within this window means the tunnel is
	// up. WireGuard rekeys every two minutes while packets flow, and the
	// 25 s keepalive keeps packets flowing, so a live tunnel always has a
	// handshake younger than this.
	TunnelUpWindow = 180 * time.Second
	// PublishInterval is how often each pairing republishes its endpoint
	// blob (plan §7.3).
	PublishInterval = 10 * time.Minute
)

// Other limits and intervals (contracts §12). They are variables only so
// that tests in this package can shorten them.
var (
	maxPendingInvites   = 10
	inviteSweepInterval = 30 * time.Second
	outcomeTTL          = 24 * time.Hour
	apiShutdownTimeout  = 2 * time.Second
)

// Config configures a Daemon. Zero values mean production behaviour.
type Config struct {
	// DataDir holds state.json and, by default, the socket. Required.
	DataDir string
	// SocketPath is the local API socket; "" means <DataDir>/bwfd.sock.
	SocketPath string
	// SocketGroup, when set, makes the socket mode 0660 with this group,
	// so that the group's members may use the local API (bwfd
	// --socket-group, contracts §27.4.1). nil: mode 0600, bwfd's own
	// account only. Never stored. cmd/bwfd checks it (the group exists,
	// the socket is outside the data directory, not Windows).
	SocketGroup *SocketGroup
	// SystemInstall is a system install (bwfd --service on Windows or
	// macOS, contracts §35): only administrators of the computer and the
	// service account may use more than the status routes of the local
	// API (§35.4), the friends' restic forwarders need a token (§35.4),
	// and the data directory and socket are protected at start (§35.5).
	// cmd/bwfd sets it only on Windows and macOS; tests set it anywhere
	// (on Linux the protection of §35.5 does nothing).
	SystemInstall bool
	// PeerAdmin, in a system install, decides whether the process at the
	// other end of a local API connection is an administrator of the
	// computer or the service account; nil means this system's own check
	// (access_*.go). A test hook: no flag or variable sets it.
	PeerAdmin func(net.Conn) bool
	// Ready, when set, is called once by Run when the local API listens
	// (its socket protected, contracts §35.5) and answers: a Windows
	// service reports Running then (§35.2.1). It must not block.
	Ready func()
	// UDPPort overrides the state setting for this run; nil means the
	// state setting. 0 means a random port (tests).
	UDPPort *uint16
	// Rendezvous overrides the state setting for this run: host[:port],
	// https://... or http://... (contracts §3.3). "" means the setting.
	Rendezvous string
	// RendezvousSource says where Rendezvous came from, for the status
	// output: "flag" or "env". "" with a non-empty Rendezvous means
	// "config" (the program embedding the daemon set it).
	RendezvousSource string
	// WebUI makes Run serve the web UI (contracts §20). cmd/bwfd sets it.
	// Programs that embed the daemon, such as tests, leave it false unless
	// they test the UI, so several daemons on one host never compete for
	// port 8420 and no existing test changes. (A departure from "zero
	// values mean production", contracts §20.3.)
	WebUI bool
	// WebAddr overrides settings.web.listen for this run: "host:port" or
	// "off"; "" means the setting. Port 0 picks a free port (tests).
	WebAddr string
	// WebAddrSource is "flag" or "env" (cmd/bwfd); "" with a non-empty
	// WebAddr reports "config".
	WebAddrSource string
	// WebAllowRemote (bwfd --web-allow-remote, BWF_WEB_ALLOW_REMOTE=1)
	// lets a device's web UI listen on a WebAddr that is not loopback,
	// over HTTPS, with a warning at every start (contracts §25.1.1). It is
	// never stored. On a box it is refused at start.
	WebAllowRemote bool
	// WebHostname and WebKDF are web.Config's test hooks (the host name
	// for the Host allow-list, cheap Argon2id parameters); zero values
	// mean production.
	WebHostname string
	WebKDF      *web.KDFParams
	// WebACMEOverride are the Let's Encrypt fields bwfd flags or variables
	// set for this run (contracts §21.12.5; web_acme.go).
	WebACMEOverride WebACMEOverride
	// ACMEDirectoryURL and ACMERoots are test hooks (bwfd:
	// BWF_TEST_ACME_DIRECTORY, BWF_TEST_ACME_ROOTS): an ACME directory in
	// place of the setting's, and the roots its HTTPS is trusted with.
	ACMEDirectoryURL string
	ACMERoots        *x509.CertPool
	// Logger receives the daemon's logs; nil discards them.
	Logger *slog.Logger
	// Software is sent to partners and the rendezvous; "" means
	// version.Software().
	Software string

	// ResticPath is the restic binary (bwfd --restic); "" means
	// BWF_RESTIC, then the copy bundled next to bwfd, then restic on
	// PATH (contracts §19.9, §27.4.4).
	ResticPath string

	// Timing is the connection schedule; nil means DefaultTiming. Zero
	// fields take their DefaultTiming value. bwfd sets FastTiming when
	// BWF_TEST_FAST_TIMERS=1.
	Timing *Timing

	// AcceptLoopbackPeers lets partner addresses on loopback be installed,
	// for tests that run several boxes on one host. Production never sets
	// it: a partner's blob must not point this box's handshakes at its own
	// services (candidateSet). No flag or environment variable sets it.
	AcceptLoopbackPeers bool

	// TunnelConnHook, if set, wraps every TCP connection inside the
	// tunnel: those this daemon dials (control client, liveness, status
	// polls, forwarder splices) and those it accepts (control server on
	// 8001, storage service on 8000), so that a test can record every
	// plaintext byte the box sends to its partners (contracts §19.8). The
	// returned connection must keep RemoteAddr, and should pass on
	// CloseWrite (the storage service half-closes early answers). A test
	// hook: no flag or environment variable sets it.
	TunnelConnHook func(partner netip.AddrPort, c net.Conn, dialed bool) net.Conn

	// Test hooks.
	ProtoVersions   []int            // overrides pairing.ProtoVersions (version-mismatch test)
	ControlVersions []int            // overrides control.Versions
	ConnectCheck    time.Duration    // overrides Timing.ConnectCheck
	HTTPClient      *http.Client     // for the rendezvous client
	Now             func() time.Time // default time.Now; invite expiry tests
	// HoldUnsupported plays a box without the delete hold (tests only,
	// contracts §21.13): the control server reports no hold and answers
	// the hold endpoints 404, and the storage service refuses object
	// deletes with 403, as an M6 box does.
	HoldUnsupported bool
	// LifecycleUnsupported plays a box older than M7 (tests only,
	// contracts §22.14): no lifecycle in its status answer, 501 on POST
	// /v1/unpair and 404 on the other lifecycle endpoints, and no
	// recovery identity push.
	LifecycleUnsupported bool
	// M7Wire plays an M7 box on the wire (tests only, contracts §23.14):
	// no POST /v1/removal (404), the status answer without removals and
	// week fields and with at most 16 entries, a status client that sends
	// no max_repositories and accepts M7's limits, a cap of 15 sets per
	// friend, partner removals in reports ignored and none pushed, and a
	// partner's first hold value learned through Change.
	M7Wire bool

	// ForwarderFirstPort overrides settings.forwarder_first_port for this
	// run (bwfd --forwarder-port, BWF_FORWARDER_PORT); nil means the
	// setting. It is never written to state.json; a port chosen with it
	// is persisted with its pairing (contracts §23.6.3).
	ForwarderFirstPort       *uint16
	ForwarderFirstPortSource string // "flag" or "env"
	// AlertOverrides are the alert thresholds bwfd's flags or variables
	// set for this run (followups.go).
	AlertOverrides AlertOverrides

	// Mode is the role asked for (contracts §24.2.1, bwfd --mode,
	// BWF_MODE): "" = from the state (a new state: box), "box" or
	// "device". A mode that differs from an existing state's role is
	// refused, except --mode device on an empty box state, which converts
	// it.
	Mode string
	// ModeSource is how Mode was asked for, "flag" or "env" (for the
	// message of a data directory of the other role, contracts §28.1.2).
	ModeSource string
	// OldBoxWire plays a box older than device support towards devices
	// (tests only, contracts §24.18): the device routes of the control API
	// answer 404 unknown_api, while the device's hello still answers.
	OldBoxWire bool

	// hooks are crash-injection points, set only by tests in this package.
	hooks testHooks
}

// testHooks are failure-injection points for tests in this package.
type testHooks struct {
	// stopAfterAcceptPersist makes an accept stop right after it stored
	// the pairing (contracts §12.3 step 8), as if the daemon had crashed
	// before its slot b PUT.
	stopAfterAcceptPersist bool
	// publishLoopback publishes loopback addresses seen by the echo, which
	// production never does (discovery.Usable), so that tests on one host
	// can connect through observed addresses alone. Use it together with
	// Config.AcceptLoopbackPeers.
	publishLoopback bool
	// upWindow, if set, replaces TunnelUpWindow, so that a test can see a
	// tunnel go down in seconds.
	upWindow time.Duration
	// refuseRemovalPush makes this box answer every POST /v1/removal with
	// 503, so that a test sees the notice arrive through the status
	// report instead (contracts §23.2.5).
	refuseRemovalPush bool
	// interfaces fakes the interface list for local candidates and the
	// device's net watch (contracts §24.18): names with their addresses.
	interfaces func() ([]net.Interface, map[string][]netip.Prefix, error)
	// clock fakes the device's wall and monotonic readings (the wake rule).
	clock devClock
	// ports replaces the probe that finds a new device's free ports.
	ports *portProbe
}

// upWindow is TunnelUpWindow, or a test's replacement.
func (d *Daemon) upWindow() time.Duration {
	if v := d.upWindowNow.Load(); v > 0 {
		return time.Duration(v)
	}
	if d.cfg.hooks.upWindow > 0 {
		return d.cfg.hooks.upWindow
	}
	return TunnelUpWindow
}

// errTestStop is returned where a test hook stops a flow.
var errTestStop = errors.New("stopped by a test hook")

// Daemon is one bwfd instance. Make it with New and start it with Run. A
// Daemon runs once; to restart, make a new one.
type Daemon struct {
	// suggestFolders replaces folders.Suggest in tests (contracts §28.3.2).
	suggestFolders func() folders.Suggestion
	// doctorStat and doctorFree replace os.Stat and diskfree.Free in the
	// checklist of GET /v1/doctor (contracts §28.7.2), for tests.
	doctorStat func(string) error
	doctorFree func(string) (free, total uint64, err error)
	// doctorGOOS, doctorProtection and doctorFDA replace the system's in
	// tests (doctor_system.go).
	doctorGOOS       string
	doctorProtection func(dir string) (string, error)
	doctorFDA        func() error

	cfg             Config
	log             *slog.Logger
	lock            *state.DirLock // held from New until Run returns
	store           *state.Store
	socketPath      string
	software        string
	protoVersions   []int
	controlVersions []int
	timing          Timing
	now             func() time.Time
	net             *netState
	events          eventLog
	alerts          *alertState       // alert delivery state (alerts.go)
	recovery        recoveryChallenge // the recovery sheet confirmation in progress (recovery.go)
	runner          *runner           // backup sets' live state and restic (runner.go, mirror.go)
	scrub           scrubState        // scrub results (scrub.go)
	holdKick        chan struct{}     // capacity 1: "run a hold pass now" (hold.go)
	retiredKick     chan struct{}     // capacity 1: "publish the retired blobs now" (lifecycle.go)
	fetches         fetchState        // fetch and merge jobs (fetch.go)
	identityWarned  map[string]bool   // pairings whose identity conflict was logged in this run
	restores        restoreState      // restore jobs (restore.go)
	browse          browseState       // folder picker, sizes and presets (browse.go)
	web             webState          // the web UI (web.go)
	limits          setLimits         // the partners' status requests (followups.go)
	removals        removalState      // the partners' removal notices (removal.go)
	devs            boxDevState       // box role: enrolments, devices, sessions (devices_box.go)
	dev             deviceSide        // device role: the link, its runs (device_role.go)
	// convertedToDevice: New converted an empty box state (--mode device).
	convertedToDevice bool
	// restartAs is the role chosen over the local API (POST /v1/role,
	// role_choice.go); when set, Run returns a *RestartError.
	restartAs atomic.Value // string
	// stopReq is closed (once, stopOnce) when POST /v1/shutdown asks the
	// daemon to stop (shutdown.go).
	stopReq  chan struct{}
	stopOnce sync.Once
	// upWindowNow, if positive, replaces the up window while the daemon
	// runs; set only by tests in this package (see testHooks.upWindow).
	upWindowNow atomic.Int64

	// Set at the start of Run and constant afterwards.
	runCtx  context.Context
	tun     *tunnel.Tunnel
	prober  *discovery.Prober
	control *control.Client
	ownPub  tunnel.PublicKey
	storage *storage.Service // partners' repositories, served on [tunnel address]:8000

	mu       sync.Mutex
	started  bool
	stopping bool                          // set once shutdown begins; no new goroutines after that
	wg       sync.WaitGroup                // every goroutine started with spawn
	clients  map[string]*rendezvous.Client // by Address.String()
	invites  map[string]*inviteWorker      // by pending invite ID
	outcomes map[string]inviteOutcome      // finished invites, by ID
	managers map[string]*manager           // by pairing ID
	setups   map[string]*setupRetry        // acceptor pairings still posting slot b, by pairing ID

	// inviteMu makes "remove the pending invite from state" and "record
	// its outcome" one step for readers of invite state, so that an invite
	// is never seen as neither pending nor finished. Lock order: inviteMu,
	// then mu.
	inviteMu sync.Mutex

	// acceptMu makes accepts run one at a time, so that two accepts of
	// invites from the same box cannot both store a pairing.
	acceptMu sync.Mutex
}

// New checks the configuration, checks that no other bwfd uses the socket
// or the data directory (it takes the directory's lock, held until Run
// returns), and opens the state store (creating the box key on first run,
// migrating an older file). It starts nothing.
func New(cfg Config) (*Daemon, error) {
	if cfg.DataDir == "" {
		return nil, errors.New("no data directory configured")
	}
	// An absolute data directory: a relative one would also become a
	// relative restic exclude pattern, which matches a directory of that
	// name anywhere in a backup set's sources (contracts §19.9.1).
	abs, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("data directory %s: %w", cfg.DataDir, err)
	}
	cfg.DataDir = abs
	d := &Daemon{
		cfg:             cfg,
		log:             cfg.Logger,
		socketPath:      cfg.SocketPath,
		software:        cfg.Software,
		protoVersions:   cfg.ProtoVersions,
		controlVersions: cfg.ControlVersions,
		timing:          DefaultTiming(),
		now:             cfg.Now,
		net:             newNetState(),
		alerts:          newAlertState(),
		runner:          newRunner(),
		clients:         make(map[string]*rendezvous.Client),
		invites:         make(map[string]*inviteWorker),
		outcomes:        make(map[string]inviteOutcome),
		managers:        make(map[string]*manager),
		setups:          make(map[string]*setupRetry),
		holdKick:        make(chan struct{}, 1),
		stopReq:         make(chan struct{}),
		retiredKick:     make(chan struct{}, 1),
		identityWarned:  make(map[string]bool),
		limits:          newSetLimits(),
		removals:        newRemovalState(),
	}
	d.devs.init()
	// The device's channels exist before any API request can use them.
	d.dev.fetchEvent = make(chan struct{}, 1)
	d.dev.helloEvent = make(chan struct{}, 1)
	d.dev.downKick = make(chan struct{}, 1)
	d.dev.runKick = make(chan string, 1)
	if d.log == nil {
		d.log = slog.New(slog.DiscardHandler)
	}
	if d.socketPath == "" {
		d.socketPath = localapi.DefaultSocketPath(cfg.DataDir)
	}
	if d.software == "" {
		d.software = version.Software()
	}
	if d.protoVersions == nil {
		d.protoVersions = pairing.ProtoVersions
	}
	if d.controlVersions == nil {
		d.controlVersions = control.Versions
	}
	if cfg.Timing != nil {
		d.timing = cfg.Timing.withDefaults()
	}
	if cfg.ConnectCheck > 0 {
		d.timing.ConnectCheck = cfg.ConnectCheck
	}
	if d.now == nil {
		d.now = time.Now
	}
	if err := checkOverrides(cfg); err != nil {
		return nil, err
	}
	if cfg.Rendezvous != "" {
		if _, err := rendezvous.ParseAddress(cfg.Rendezvous); err != nil {
			return nil, err
		}
	}
	if err := checkWebAddr(cfg.WebAddr); err != nil {
		return nil, err
	}
	// A system install's data directory and socket directory are made
	// and protected before anything is written there (contracts §35.5);
	// a failure stops the start (plan §15.10).
	if cfg.SystemInstall {
		if err := protectDataDir(cfg.DataDir); err != nil {
			return nil, fmt.Errorf("cannot protect the data directory %s: %w", cfg.DataDir, err)
		}
		if err := prepareSocketDir(d.socketPath); err != nil {
			return nil, fmt.Errorf("cannot make the socket's directory for %s: %w", d.socketPath, err)
		}
	}
	if err := checkSocket(d.socketPath); err != nil {
		return nil, err
	}
	// The socket check alone misses a second daemon started with another
	// --socket on the same data directory.
	lock, err := state.LockDir(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	switch cfg.Mode {
	case "", state.RoleBox, state.RoleDevice:
	default:
		lock.Unlock()
		return nil, fmt.Errorf("unknown mode %q: use server or client", cfg.Mode)
	}
	_, statErr := os.Stat(filepath.Join(cfg.DataDir, state.FileName))
	existed := statErr == nil
	store, err := state.Open(cfg.DataDir, state.Options{Logger: d.log, Now: d.now, Role: cfg.Mode})
	if err != nil {
		lock.Unlock()
		return nil, err
	}
	if err := d.checkRole(store, existed); err != nil {
		lock.Unlock()
		return nil, err
	}
	// A data directory that became a device just now picks its own ports
	// (ports.go); an existing one keeps what it has.
	if store.Get().IsDevice() && (!existed || d.convertedToDevice) {
		if err := d.chooseDevicePorts(store); err != nil {
			lock.Unlock()
			return nil, err
		}
	}
	if err := checkDeviceWebAddr(cfg, store.Get().IsDevice()); err != nil {
		lock.Unlock()
		return nil, err
	}
	if store.Get().IsDevice() {
		// Box-only overrides are refused at start (contracts §24.18).
		o := cfg.AlertOverrides
		var flags []string
		if cfg.ForwarderFirstPort != nil {
			flags = append(flags, "--forwarder-port")
		}
		if o.UnreachableAfter != nil || o.SnapshotMaxAge != nil || o.GraceLeadDays != nil {
			flags = append(flags, "the --alert-* options")
		}
		if len(flags) > 0 {
			lock.Unlock()
			return nil, fmt.Errorf("%s: not used on a client", strings.Join(flags, " and "))
		}
	}
	d.lock = lock
	d.store = store
	return d, nil
}

// checkSocket refuses a socket path that is too long or that another bwfd
// is listening on, and removes a stale socket file left by a crash.
func checkSocket(path string) error {
	// On Unix the socket is made under a temporary name first
	// (listenSocket), which must fit too; with the default name it is no
	// longer than the final path.
	if n := socketPathLen(path); n > localapi.MaxSocketPath {
		return fmt.Errorf("the socket path %s is %d bytes long; the limit is %d. Use --socket to choose a shorter path",
			path, n, localapi.MaxSocketPath)
	}
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check socket %s: %w", path, err)
	}
	if runtime.GOOS != "windows" && fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s exists and is not a socket; remove it or use --socket", path)
	}
	if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
		c.Close()
		return errors.New("another bwfd is already running with this data directory (its socket " + path + " answers)")
	}
	// Nobody answers: a leftover from a crash.
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove stale socket %s: %w", path, err)
	}
	return nil
}

// Run starts every component and blocks until ctx is done or a fatal error
// occurs. It returns only after everything has stopped: the tunnel is
// closed (its UDP port is free again) and the socket is removed.
func (d *Daemon) Run(ctx context.Context) (err error) {
	d.mu.Lock()
	if d.started {
		d.mu.Unlock()
		return errors.New("daemon: Run called twice; make a new Daemon to restart")
	}
	d.started = true
	d.mu.Unlock()

	// Deferred first, so it runs last: the data directory stays locked
	// until everything below has stopped writing to it.
	defer d.lock.Unlock()

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	d.runCtx = runCtx

	st := d.store.Get()
	d.ownPub = st.PrivateKey.PublicKey()
	port := st.Settings.UDPPort
	if d.cfg.UDPPort != nil {
		port = *d.cfg.UDPPort
	}
	rv, rvSource, err := d.rendezvous()
	if err != nil {
		return err
	}

	// The socket may have become stale since New.
	if err := checkSocket(d.socketPath); err != nil {
		return err
	}

	tun, err := tunnel.New(tunnel.Config{PrivateKey: st.PrivateKey, ListenPort: port, Logger: d.log})
	if err != nil {
		return fmt.Errorf("cannot start the tunnel on UDP port %d (is another program using it? choose another with --udp-port): %w", port, err)
	}
	d.tun = tun
	// The prober is the only user of the bind's probe handler (contracts
	// §13.4). Deferred after tun.Close, so it is closed before the tunnel.
	d.prober = discovery.NewProber(tun.Bind(), d.log)
	d.control = control.NewClient(control.ClientConfig{
		Software: d.software,
		Versions: d.controlVersions,
		Dial: func(ctx context.Context, ap netip.AddrPort) (net.Conn, error) {
			c, err := tun.Net().DialContextTCPAddrPort(ctx, ap)
			if err != nil {
				return nil, err // not a typed nil in the interface
			}
			return d.hookConn(c, true), nil
		},
		// A box playing M7 asks as M7 did (contracts §23.14).
		Legacy: d.cfg.M7Wire,
	})
	// From here on, everything started is stopped in reverse order.
	defer tun.Close()
	defer d.prober.Close()

	// A device (contracts §24.2) has no partners, storage or control
	// server: it listens on nothing inside the tunnel.
	device := d.isDevice()

	// Peers for every pairing, including those whose reply is still being
	// posted: their keys are final (contracts §11.2 step 4).
	for _, p := range st.Pairings {
		if !p.BlockedAt.IsZero() {
			continue // blocked: no peer until unblocked (contracts §22.5.9)
		}
		if err := d.addPeer(p); err != nil {
			return err
		}
	}

	// Storage for the partners (contracts §17.2): the only other port a
	// partner can reach. Repositories are added as the managers start.
	// Started before the control server, whose GET /v1/status reads it.
	var ctrlSrv *http.Server
	if !device {
		if err := d.startStorage(); err != nil {
			return err
		}
		defer d.storage.Close()
		// Deletions cut off by a stop are finished before any area is
		// served (contracts §22.3.5 step 4).
		d.reconcileDeletions()
		// The enrolled devices: peers, storage areas, link managers
		// (contracts §24.5.1).
		if err := d.startDevices(st); err != nil {
			return err
		}
		if ctrlSrv, err = d.startControl(tun); err != nil {
			return err
		}
		defer ctrlSrv.Close()
	}

	apiLn, err := listenSocketFor(d.socketPath, d.cfg.SocketGroup, d.cfg.SystemInstall)
	if err != nil {
		return err
	}
	d.log.Info("local API socket " + d.socketPath + " (" + socketModeTextFor(d.cfg.SocketGroup, d.cfg.SystemInstall) + ")")
	return d.serve(ctx, runCtx, cancelRun, apiLn, st, rv, rvSource, device)
}

// startControl serves the control API inside the tunnel (a box).
func (d *Daemon) startControl(tun *tunnel.Tunnel) (*http.Server, error) {
	ctrlLn, err := tun.Net().ListenTCPAddrPort(netip.AddrPortFrom(tun.Address(), control.Port))
	if err != nil {
		return nil, fmt.Errorf("cannot listen for the control API inside the tunnel: %w", err)
	}
	cfg := control.ServerConfig{
		Software: d.software,
		Versions: d.controlVersions,
		Identify: d.identifyPartner,
		OnHello:  d.onHello,
		Status:   d.controlStatus,
		// A box playing M7 ignores max_repositories and has no
		// POST /v1/removal (contracts §23.14).
		LegacyStatus: d.cfg.M7Wire,
		Removal:      d.controlRemovalFunc(),
		Hold:         d.controlHoldFunc(),
		PutBack:      d.controlPutBackFunc(),
		// The lifecycle endpoints (contracts §22.7.4); nil plays an
		// older box.
		Unpair:           d.lifecycleFunc(d.controlUnpair),
		CancelUnpair:     d.cancelUnpairFunc(),
		RegisterIdentity: d.registerIdentityFunc(),
		Logger:           d.log,
	}
	// Devices (contracts §24.6). A box playing the previous protocol
	// (OldBoxWire) knows its devices' peers but has no device routes:
	// they answer 404 unknown_api, as an older bwf does.
	cfg.IdentifyDevice = d.identifyDevice
	if !d.cfg.OldBoxWire {
		cfg.OnDeviceHello = d.onDeviceHello
		cfg.DeviceConfig = d.controlDeviceConfig
		cfg.DeviceStatus = d.controlDeviceStatus
		cfg.DeviceSession = d.controlDeviceSession
		cfg.DeviceRenew = d.controlDeviceRenew
		cfg.DeviceEnd = d.controlDeviceEnd
	}
	ctrlSrv := &http.Server{
		Handler:           control.NewServer(cfg),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		ErrorLog:          discardLog,
	}
	go ctrlSrv.Serve(d.hookListener(ctrlLn))
	return ctrlSrv, nil
}

// serve runs the local API and the workers until ctx ends.
func (d *Daemon) serve(ctx, runCtx context.Context, cancelRun context.CancelFunc, apiLn net.Listener, st *state.State,
	rv rendezvous.Address, rvSource string, device bool) (err error) {
	tun := d.tun
	// Closing the listener normally unlinks the socket; make sure, but
	// only for a socket this daemon created.
	defer func() {
		if rerr := os.Remove(d.socketPath); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			d.log.Warn("could not remove the socket", "path", d.socketPath, "err", rerr)
		}
	}()
	apiSrv := &http.Server{
		Handler:           d.roleGate(d.apiHandler()),
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          discardLog,
		// The caller's account, for a sign-in link bound to it, and in a
		// system install whether it is an administrator.
		ConnContext: d.apiConnContext,
	}
	// The web UI, once the local API's socket listens (contracts §20.3)
	// and before it answers, so that the first /v1/web call already sees
	// the server (bwf web token right after start). It is stopped before
	// the local API.
	// A restore interrupted by a stop left a staging folder: its files
	// go into place, as a cancelled restore's do (contracts §19.12.1).
	// Before the API answers, so that no restore runs meanwhile.
	d.restores.staged.path = filepath.Join(d.cfg.DataDir, "restore-staging.json")
	recovered := d.restores.staged.recoverStaging()
	stopWeb := d.startWeb(runCtx)
	fatal := make(chan error, 1)
	go func() {
		if err := apiSrv.Serve(apiLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fatal <- fmt.Errorf("local API server: %w", err)
		}
	}()

	d.log.Info("bwfd started",
		"software", d.software,
		"public_key", d.ownPub,
		"tunnel_address", tun.Address(),
		"udp_port", tun.LocalPort(),
		"rendezvous", rv.String(),
		"rendezvous_source", rvSource,
		"socket", d.socketPath,
		"partners", len(st.Pairings),
		"role", roleName(st))

	d.event(evStarted, "", "", "bwfd started on UDP port %d.", tun.LocalPort())
	for _, m := range recovered {
		d.log.Warn(m)
		d.event(evRestore, "", "", "%s", m)
	}

	if d.cfg.Ready != nil {
		d.cfg.Ready()
	}
	d.spawn(func() { d.discoveryLoop(runCtx) })
	if device {
		d.startDeviceRole(runCtx)
	} else {
		d.startBoxRole(runCtx, st)
	}

	select {
	case <-ctx.Done():
	case <-d.stopReq:
		d.log.Info("stopping: asked over the local API")
	case err = <-fatal:
		d.log.Error("fatal error; stopping", "err", err)
	}
	err = d.shutdown(apiSrv, stopWeb, cancelRun, err)
	if mode, _ := d.restartAs.Load().(string); err == nil && mode != "" && ctx.Err() == nil {
		return &RestartError{Mode: mode}
	}
	return err
}

// startBoxRole starts a box's workers.
func (d *Daemon) startBoxRole(runCtx context.Context, st *state.State) {
	d.resumeInvites(runCtx, st)
	d.spawn(func() { d.inviteSweepLoop(runCtx) })
	d.spawn(func() { d.storageRescanLoop(runCtx) })
	d.spawn(func() { d.alertLoop(runCtx) })
	d.spawn(func() { d.runnerLoop(runCtx) })
	d.spawn(func() { d.scrubLoop(runCtx) })
	d.spawn(func() { d.holdLoop(runCtx) })
	d.spawn(func() { d.retiredLoop(runCtx) })
	for _, kind := range alertDests {
		d.spawn(func() { d.deliveryLoop(runCtx, kind) })
	}
	for _, p := range st.Pairings {
		if p.Setup != nil {
			d.startSetupRetry(p)
		}
		d.startManager(p)
	}
	// Devices (contracts §24.7): sessions and enrolments expire; the local
	// candidates are watched for the device links.
	d.spawn(func() { d.sessionSweepLoop(runCtx) })
	d.spawn(func() { d.localAddrLoop(runCtx) })
	// Enrolments waiting for the device's reply keep waiting.
	for _, pe := range st.PendingEnrolments {
		if pe.Candidate == nil {
			d.startEnrolWorker(pe)
		}
	}
}

// roleName is the data directory's role for the log.
func roleName(st *state.State) string {
	if st.IsDevice() {
		return state.RoleDevice
	}
	return state.RoleBox
}

// shutdown stops the daemon (contracts §11.2).
func (d *Daemon) shutdown(apiSrv *http.Server, stopWeb func(), cancelRun context.CancelFunc, err error) error {
	// Shutdown (contracts §11.2): the local API first, so no new work
	// starts, then every worker and manager, then (deferred above) the
	// control server, the tunnel and the socket file.
	d.log.Info("bwfd stopping")
	stopWeb()
	shutCtx, cancelShut := context.WithTimeout(context.Background(), apiShutdownTimeout)
	_ = apiSrv.Shutdown(shutCtx)
	cancelShut()
	apiSrv.Close()

	d.mu.Lock()
	d.stopping = true
	d.mu.Unlock()
	cancelRun()
	d.wg.Wait()
	return err
}

// hookConn passes a tunnel connection through Config.TunnelConnHook, if
// set (a test hook, contracts §19.8).
func (d *Daemon) hookConn(c net.Conn, dialed bool) net.Conn {
	if d.cfg.TunnelConnHook == nil {
		return c
	}
	ap, _ := netip.ParseAddrPort(c.RemoteAddr().String())
	return d.cfg.TunnelConnHook(ap, c, dialed)
}

// hookListener wraps ln so that every accepted connection passes through
// hookConn; without a hook it returns ln.
func (d *Daemon) hookListener(ln net.Listener) net.Listener {
	if d.cfg.TunnelConnHook == nil {
		return ln
	}
	return &hookedListener{Listener: ln, d: d}
}

type hookedListener struct {
	net.Listener
	d *Daemon
}

func (l *hookedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return l.d.hookConn(c, false), nil
}

// spawn runs fn in a goroutine that Run waits for at shutdown. It returns
// false, and does not run fn, once shutdown has begun.
func (d *Daemon) spawn(fn func()) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopping {
		return false
	}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		fn()
	}()
	return true
}

// rendezvous returns the effective rendezvous address and where it came
// from (contracts §11.1: flag or environment, else the state setting).
func (d *Daemon) rendezvous() (rendezvous.Address, string, error) {
	s, source := d.cfg.Rendezvous, d.cfg.RendezvousSource
	if l := d.store.Get().DeviceLink; s == "" && l != nil && l.Rendezvous != "" {
		// A device uses the rendezvous its enrolment code named
		// (contracts §24.4).
		s, source = l.Rendezvous, "enrolment"
	} else if s == "" {
		s, source = d.store.Get().Settings.Rendezvous, "state"
	} else if source == "" {
		source = "config"
	}
	addr, err := rendezvous.ParseAddress(s)
	if err != nil {
		where := source
		switch source {
		case "enrolment":
			where = "from the connection code"
		case "state":
			where = "the stored setting"
		}
		return rendezvous.Address{}, "", fmt.Errorf("meeting point address (%s): %w", where, err)
	}
	return addr, source, nil
}

// client returns the cached rendezvous client for addr.
func (d *Daemon) client(addr rendezvous.Address) *rendezvous.Client {
	key := addr.String()
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.clients[key]
	if !ok {
		c = rendezvous.NewClient(addr, rendezvous.ClientOptions{
			HTTPClient: d.cfg.HTTPClient,
			UserAgent:  d.software,
		})
		d.clients[key] = c
	}
	return c
}

// clientFor parses a stored rendezvous address (state.Pairing.Rendezvous or
// PendingInvite.Rendezvous) and returns its client.
func (d *Daemon) clientFor(stored string) (*rendezvous.Client, error) {
	addr, err := rendezvous.ParseAddress(stored)
	if err != nil {
		return nil, err
	}
	return d.client(addr), nil
}

// addPeer configures the WireGuard peer for a pairing: the partner's key,
// the pairing's wg_psk, and (inside AddPeer) exactly the partner's /128.
// The address is filled in later by the pairing manager.
//
// The peer starts with its persistent keepalive off, so that WireGuard
// stays silent until it has an address. Otherwise it would try a handshake
// at once, fail for lack of an address, and then (wireguard-go sends at
// most one initiation per 5 s RekeyTimeout, counting failed sends) hold
// back the real first handshake for 5 s. The manager turns the keepalive
// on when it installs the first address (manager.install) or after the
// first hello.
func (d *Daemon) addPeer(p state.Pairing) error {
	keys := pairing.DerivePairKeys(pairing.PairSecret(p.PairSecret))
	if err := d.tun.AddPeer(tunnel.PeerConfig{
		PublicKey:           p.PartnerPublicKey,
		PresharedKey:        keys.WireGuardPSK,
		PersistentKeepalive: -1,
	}); err != nil {
		return fmt.Errorf("configure WireGuard peer for %s: %w", p.Name(), err)
	}
	return nil
}

// sleep waits for d or until ctx ends. It reports whether the full time
// passed.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
