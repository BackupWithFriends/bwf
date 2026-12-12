// Command bwf is the Backup With Friends command line tool. It talks to the
// local bwfd over its unix socket and covers what the web UI does (plan
// §12.2, contracts §11.4).
//
// Global flags, accepted before or after the command:
//
//	--data DIR     data directory of bwfd, used to find the socket (env BWF_DATA)
//	--socket PATH  the socket itself (env BWF_SOCKET)
//
// Exit codes: 0 success, 1 error (message on stderr), 2 usage.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"reflect"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/version"
)

const usage = `usage: bwf [--data DIR] [--socket PATH] COMMAND [ARGS]

Commands:
  status [--json]                    this server, its friends and pending invites
  setup                              the first-run interview in the terminal (for a person,
                                     over SSH): name, folders, recovery sheet, a friend;
                                     each step can be skipped; needs a terminal. Scripts
                                     and agents use the commands below instead
  invite --quota SIZE [--json|--message] [--wait [--timeout DURATION]]
                                     make an invite string offering SIZE (e.g. 500G),
                                     with a link and a message to send your friend;
                                     --json prints one JSON object and nothing else;
                                     --message prints only the message;
                                     --wait prints the invite, then waits (status 124
                                     when --timeout ends the wait)
                                     at a terminal without --quota it asks, with
                                     the space your backups need as the default
  invite --cancel ID                 cancel a pending invite
  accept [INVITE|-] --quota SIZE [--no-wait] [--without-proof] [--json]
                                     pair using a friend's invite; with no INVITE
                                     or "-", the invite is read from standard input;
                                     a replace invite needs the recovery sheet
                                     imported first (or --without-proof when the
                                     friend's server cannot check it)
                                     at a terminal it shows the free space here
  friend REF [--json]                details, verification phrase, restic commands
  friend REF replace|unpair          the same as bwf replace|unpair REF
  friend rename FRIEND NEW [--json]  call a friend NEW on this server (their own
                                     name for themselves is not changed; FRIEND
                                     is a name or an id; the id stays the same)
  friend REF dismiss-removal         hide the notice that the friend removed
                                     your data on their server
  unpair FRIEND [--yes] [--json]     end the pairing (the data on both servers is
                                     kept read-only for a grace period)
  unpair FRIEND --undo               resume a pairing you ended
  unpair FRIEND --delete-now [--override-freeze] [--confirm-name NAME] [--json]
                                     delete the friend's data here now; an
                                     active pairing ends first; asks for the
                                     friend's name; the friend's server is told
  unpair FRIEND --forget             remove an ended pairing after the deletion
  replace FRIEND [--without-proof] [--json]
                                     make an invite for the friend's new server
  replace FRIEND --confirm|--decline confirm (after the six words) or decline
                                     the waiting replacement
  replace FRIEND --cancel            cancel the pending replace invite
  block FRIEND [--yes] [--json]      refuse the friend's server (lost or stolen);
                                     its data here is kept
  unblock FRIEND [--json]
  hold [FRIEND] [--json]             delete protection: how long each friend's
                                     server holds what you delete there (and you
                                     theirs), what is held, frozen, pending
  hold FRIEND set DAYS|until-approved
                                     your setting for FRIEND (7 to 365 days)
  hold FRIEND approve [--override-freeze] [--confirm-name NAME]
                                     delete what is held for FRIEND here now
                                     (also over a freeze with --override-freeze);
                                     asks for the friend's name; the friend's
                                     server is told
  hold FRIEND put-back [--there] [--set SET_ID]...
                                     put held files back (needs a freeze)
  freeze FRIEND [--here|--there] [--json]
                                     stop every deletion of held files (default
                                     both: their data here, your data there)
  unfreeze FRIEND [--here|--there] [--json]
                                     clear your own freeze
  settings [--display-name S] [--manual-endpoint HOST:PORT]
           [--forwarder-bind IP] [--rendezvous ADDR] [--udp-port N]
           [--web-listen ADDR|off] [--web-allowed-hosts a,b]
           [--unpair-grace DAYS] [--sets-per-friend N] [--forwarder-port N]
           [--local-endpoint IP:PORT|none] [--client-cap SIZE|none]
           [--client-default-quota SIZE|none]
           [alert flags, see below] [--test-alert]
  alerts [--json]                    active alerts and alert delivery
  set create --label L --source P [--source P]... [--exclude PAT]...
             [--to FRIEND]... [--all-friends] [--home-only]
             [--every D] [--at HH:MM]
             [--jitter D] [--keep-daily N] [--keep-weekly N]
             [--keep-monthly N] [--keep-yearly N] [--paused] [--json]
                                     define a backup set (what to back up, to
                                     which friends, when, how long to keep);
                                     with no friend chosen it is asked at a
                                     terminal, else the set stays home only
  set create --label L --preset photos|documents|home|docker
             [--keep standard|lean] [other flags of create]
                                     the folders of that kind on this server,
                                     with their exclusions; at a terminal the
                                     folders' size is shown first
  set list [--json]                  the backup sets
  set show REF [--json]              one set (REF: label, ID or ID prefix)
  set edit REF [flags of create] [--no-excludes] [--home-only]
           [--all-friends=false] [--pause] [--resume] [--json]
                                     change a set; --source, --exclude and --to
                                     replace their lists; --preset replaces the
                                     folders and exclusions with the preset's
  set delete REF [--purge-friends] [--json]
                                     remove a set's definition (no data is
                                     deleted here; with --purge-friends the
                                     copies on friends' servers are deleted
                                     through their delete hold)
  set purge SET_ID [--from FRIEND]... [--cancel] [--json]
                                     delete an old set's copies on friends
  set purges [--json]                the sets being deleted from friends
  set run REF [--wait [--timeout DURATION]] [--json]
                                     back the set up now; --wait follows it and
                                     exits 1 if it failed
  set fetch SET --from FRIEND [--wait [--timeout DURATION]] [--json]
                                     bring an adopted set's copy home from a
                                     friend (or merge it into the local one)
  snapshots SET [--from local|FRIEND] [--json]
                                     the set's snapshots, here or on a friend
  restore SET [--from local|FRIEND] [--snapshot ID] --target DIR
          [--to FOLDER=DEST]... [--include PATH]... [--plan]
          [--wait [--timeout DURATION]] [--json]
                                     restore a snapshot (default the latest):
                                     each backed-up folder goes to DIR/<its
                                     name>, or to its --to DEST, which must be
                                     new or empty (--plan: only show where);
                                     from a friend it reads their copy,
                                     read-only; in a container the folder must
                                     be mounted into it (--force: restore there
                                     anyway)
  restore --cancel JOB               stop a running restore
  restore status [JOB] [--json]      the restores bwfd remembers (the last 20, until
                                     it restarts), or one
  recovery [status] [--json]         the household key and its recovery sheet
  recovery init                      create the household key, print the sheet
  recovery show [--json]             print the recovery sheet
  recovery confirm [--json]          type 4 words from the sheet (read from
                                     standard input) to confirm you saved it
  recovery import [--json]           bring the household key back from the
                                     sheet's 42 words (standard input)
  recovery remote-sets [--json]      backup sets of this server that friends
                                     hold and this server no longer knows
  recovery adopt SET_ID [--from FRIEND] [--to FRIEND,...]
                                     bring such a set's definition back (going
                                     to --to, default every friend holding it);
                                     the older form FRIEND SET_ID still works
  recovery password SET_ID           print a set's restic password from the
                                     sheet (standard input); needs no bwfd
  web [status] [--json]              the web UI: address, certificate fingerprint,
                                     password, sessions
  web token                          print the one-time setup token (before the
                                     admin password is set)
  web password                       set a new admin password (read from
                                     standard input); signs every session out
  web logout-all                     sign every web session out
  web open [PAGE]                    open the web UI in your browser, signed
                                     in (a one-time link, never printed), at
                                     PAGE such as /snapshots; before a
                                     password exists, it asks for one
  web acme NAME [--email A] [--challenge tls-alpn-01|http-01]
           [--directory URL] --accept-terms
                                     get a browser-trusted certificate from
                                     Let's Encrypt for this server's public DNS
                                     name (forward public port 443, or 80 with
                                     http-01, to the web UI's port)
  web acme off                       stop using Let's Encrypt

Clients (on a server):
  client add NAME [--to FRIEND]... [--all-friends] [--home-only] [--set REF]
             [--quota SIZE|none] [--expires DURATION] [--wait|--no-wait]
             [--timeout DURATION] [--json]
                                     make a connection code for a client and return
                                     (--no-wait, the default); the code lasts 24h
                                     (--expires 10m to 24h); the client joins as
                                     soon as it uses it; --wait waits for that;
                                     with no friend chosen its backups stay here
                                     only (a line on stderr says so when nobody
                                     could be asked)
  client cancel REF                  cancel a code nobody has used yet
  client dismiss REF                 hide the notice that a client joined
  client confirm REF                 confirm a client that continues an earlier set
  client list [--json]               the clients
  client show REF [--json]           one client, its last runs
  client rename REF NEW_NAME         rename a client (its set too)
  client edit REF [--backup-old-days N|off|default] [--quota SIZE|none] [--json]
  client revoke REF [--confirm-name NAME] [--json]
                                     remove a client; its backups stay as a set

On a client (bwfd --mode client):
  connect CODE|-                     connect this computer to a server, with the
                                     connection code the server made for it; "-",
                                     or no CODE and input that is not a terminal,
                                     reads the code from standard input (it is then
                                     not in the process list)
  connect status [--json]            how the connection is going
  connect --cancel                   cancel a connection in progress
  connect --forget                   forget the server (after the server removed
                                     this client, or to connect to another one)
  backup [show] [--json]             folders, schedule, last backup, the server's view
  backup now [--wait [--timeout DURATION]] [--json]
                                     back up now; --wait says at once (exit 1) when
                                     this computer is not connected or not yet
                                     confirmed by its server
  backup edit [--source P]... [--exclude PAT]... [--no-excludes] [--every D]
              [--window HH:MM-HH:MM | --at HH:MM [--jitter D]]
              [--pause] [--resume] [--json]
  backup edit --suggested            back up the folders suggested for this
                                     computer (see them with: bwf backup)
  backup history [--json]            the last 50 runs
  snapshots [--json]                 the client's snapshots on the server
  ls SNAPSHOT [PATH] [--json]        one directory level of a snapshot
  restore [--snapshot ID] --target DIR [--to FOLDER=DEST]...
          [--include PATH]... [--plan] [--wait [--timeout DURATION]] [--json]
                                     restore from the server (never from a
                                     friend): each backed-up folder goes to
                                     DIR/<its name>, or to its --to DEST
  restore status [JOB] [--json]      restores started on this computer

  doctor [--fix [--yes]] [--json]    check that bwf works: bwfd, restic, the server
                                     or friends, folders, the last backup, the web
                                     pages and disk space; says what to do about
                                     each problem; exit status 1 if one fails.
                                     --fix makes the safe fixes: the first backup
                                     of a set that never ran, a retry of a copy
                                     that is stuck. It asks first at a terminal;
                                     --yes does not ask; with no terminal and no
                                     --yes it only lists them. It never restarts
                                     bwfd, changes a firewall or deletes anything
  diagnose [--json]                  check the meeting point and this computer's
                                     network, explain friends that are not connected,
                                     and list recent connection events
  service account [NAME]             a system install: the account bwfd runs as; with
                                     NAME, run it as NAME (it restarts bwfd). macOS: root
                                     or an account, with sudo. Windows: LocalSystem only
                                     (to move bwfd back to it), as an administrator
  service role [client]              a system install: whether this computer is a server
                                     or a client; with client, make a new, empty server
                                     a client (it restarts bwfd), as an administrator
  completion bash|zsh|fish|powershell
                                     print a script that completes commands,
                                     subcommands and flags (see docs/user-guide.md)
  version                            print the version

Alert flags of settings (alerts go to a webhook, by email, or both):
  --alert-webhook URL|-              webhook URL ("-": read it from standard
                                     input; "" turns the webhook off)
  --alert-smtp-host H                SMTP server ("" turns email off)
  --alert-smtp-port N                587 (STARTTLS, the default) or 465 (TLS)
  --alert-smtp-user U
  --alert-smtp-password -            read the password from standard input
  --alert-smtp-from ADDR
  --alert-smtp-to ADDR[,ADDR]
  --alert-smtp-insecure=true|false   no TLS; only for a server on this machine
  --alert-unreachable D              friend unreachable for D (default 3d)
  --alert-snapshot-age D             your last backup on a friend older than
                                     D (default 7d)
  --alert-client-backup-old DAYS     a client not backed up for DAYS days (1 to 365,
                                     or off; default: the server's setting)
  --alert-quota-percent N            a repository above N% of its quota
                                     (default 90)
  --alert-hold-burst N               more than N% of a backup deleted within a
                                     day (default 20; 0 = off)
  --alert-hold-burst-size SIZE       also more than SIZE of a backup deleted
                                     within a day (default 10GiB; 0 = off)
  --alert-hold-burst-snapshots N     also N snapshot files of one backup
                                     deleted within a day (default 100; 0 = off)
  --alert-hold-burst-week N          also more than N% of a backup deleted
                                     within 7 days (default 20; 0 = off)
  --alert-grace-lead DAYS            warn DAYS before an ended pairing's data
                                     is deleted (1 to 365, default 7)
  D is a duration such as 3d, 36h or 90m; 0 turns that alert off.
  --test-alert                       send a test alert to every destination

Sizes: 500G = 500 GB = 500,000,000,000 bytes (decimal units, like disk
labels); 200GiB = 200 x 2^30 bytes; 1.5T is allowed.
`

// flagT is flag.Flag, for fs.Visit callbacks.
type flagT = flag.Flag

// pollInterval is how often invite --wait and accept poll the daemon.
var pollInterval = 2 * time.Second

// acceptWait is how long accept waits for the connection check.
var acceptWait = 95 * time.Second

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdin, os.Stdout, os.Stderr))
}

// cli holds one invocation's streams and the daemon client.
type cli struct {
	getenv func(string) string
	stdin  io.Reader
	out    io.Writer
	errw   io.Writer
	api    *localapi.Client
	socket string
	// doc replaces bwf doctor's system calls in tests (nil: the real ones).
	doc *doctorHooks
	// onFlagSet, when set, sees every flag set a command makes (the
	// completion test reads the flags from them).
	onFlagSet func(name string, fs *flag.FlagSet)
	// svc replaces bwf service account's system in tests (nil: this one).
	svc *svcHost
}

// globals are the flags every command accepts.
type globals struct {
	data, socket string
}

// register adds the global flags to fs. The current values are the
// defaults, so that flags given before the command survive when the
// command's own flag set registers them again.
func (g *globals) register(fs *flag.FlagSet) {
	fs.StringVar(&g.data, "data", g.data, "bwfd data directory (env BWF_DATA)")
	fs.StringVar(&g.socket, "socket", g.socket, "bwfd socket (env BWF_SOCKET)")
}

// usageError is a command line mistake (exit code 2).
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func usagef(format string, args ...any) error {
	return &usageError{fmt.Sprintf(format, args...)}
}

// run is main without the process exit, for tests.
func run(args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	return (&cli{getenv: getenv, stdin: stdin, out: stdout, errw: stderr}).exec(args)
}

// exitTimeout is the exit status of a --wait that ran out of time
// (--timeout), the same as timeout(1) uses; 1 stays for failures and 2 for
// usage mistakes.
const exitTimeout = 124

// timeoutError is a --wait that reached its --timeout.
type timeoutError struct{ msg string }

func (e *timeoutError) Error() string { return e.msg }

// timeoutFlag registers --timeout DURATION on a command with --wait.
func timeoutFlag(fs *flag.FlagSet) *string {
	return fs.String("timeout", "", "with --wait: stop waiting after DURATION (like 10m) and exit with status 124 (default: no limit)")
}

// waitLimit is the end of a --wait: the zero Time when there is no limit.
type waitLimit struct {
	end time.Time
	d   time.Duration
}

// parseTimeout reads --timeout ("" or "0": no limit). It is only valid
// together with --wait.
func parseTimeout(v string, wait bool) (waitLimit, error) {
	v = strings.TrimSpace(v)
	if v == "" || v == "0" {
		return waitLimit{}, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return waitLimit{}, usagef("--timeout: give a time like 90s, 10m or 2h")
	}
	if !wait {
		return waitLimit{}, usagef("--timeout is for --wait")
	}
	return waitLimit{end: time.Now().Add(d), d: d}, nil
}

// expired reports whether the limit is reached.
func (l waitLimit) expired() bool { return !l.end.IsZero() && !time.Now().Before(l.end) }

// err is the error of a wait that timed out; what is what was waited for.
func (l waitLimit) err(what string) error {
	return &timeoutError{fmt.Sprintf("timed out after %s waiting for %s; it may still finish in the background", l.d, what)}
}

// errExit1 ends a command with exit status 1 after it printed its own
// report (bwf doctor with a failing check).
var errExit1 = errors.New("exit status 1")

// exec runs one command line and returns the exit status.
func (c *cli) exec(args []string) int {
	stdout, stderr := c.out, c.errw
	err := c.dispatch(args)
	var ue *usageError
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errExit1):
		return 1
	case errors.As(err, new(*timeoutError)):
		fmt.Fprintln(stderr, "bwf:", err)
		return exitTimeout
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(stdout, usage)
		return 0
	case errors.As(err, &ue):
		fmt.Fprintln(stderr, "bwf:", ue.msg)
		fmt.Fprint(stderr, "\n"+usage)
		return 2
	default:
		fmt.Fprintln(stderr, "bwf:", explain(err))
		return 1
	}
}

// explain turns daemon errors into text for the user.
func explain(err error) string {
	var ae *localapi.APIError
	if errors.As(err, &ae) {
		if ae.Code == localapi.CodeUnknownAPI {
			return "bwfd does not understand this request; bwf (" + version.Software() +
				") and bwfd are probably different versions"
		}
		if ae.Status == 501 {
			return ae.Message + " (not available in this version yet)"
		}
		return ae.Message
	}
	return err.Error()
}

// parseArgs parses flags that may come before or after positional
// arguments. Go's flag package stops at the first positional argument, so
// this parses again after each one. Everything after "--" is positional.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	var rest []string
	for i, a := range args {
		if a == "--" {
			rest = args[i+1:]
			args = args[:i]
			break
		}
	}
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, usagef("%v", err)
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
	return append(pos, rest...), nil
}

// newFlagSet returns a flag set for one command, with the global flags.
func (c *cli) newFlagSet(name string, g *globals) *flag.FlagSet {
	fs := flag.NewFlagSet("bwf "+name, flag.ContinueOnError)
	fs.SetOutput(io.Discard) // errors are reported by run
	g.register(fs)
	if c.onFlagSet != nil {
		c.onFlagSet(name, fs)
	}
	return fs
}

// connect resolves the socket path (contracts §11.4: --socket, BWF_SOCKET,
// then <data>/bwfd.sock with --data, BWF_DATA or the default directory).
func (c *cli) connect(g globals) error {
	socket, err := localapi.ResolveSocket(g.socket, g.data, c.getenv)
	if err != nil {
		return err
	}
	c.socket = socket
	c.api = localapi.NewClient(socket)
	return nil
}

func (c *cli) dispatch(args []string) error {
	// Global flags before the command.
	var g globals
	top := c.newFlagSet("", &g)
	if err := top.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return usagef("%v", err)
	}
	if top.NArg() == 0 {
		return usagef("no command given")
	}
	cmd, rest := top.Arg(0), top.Args()[1:]
	switch cmd {
	case "status":
		return c.status(g, rest)
	case "setup":
		return c.setup(g, rest)
	case "invite":
		return c.invite(g, rest)
	case "accept":
		return c.accept(g, rest)
	case "friend", "partner": // "partner" is the older name, still accepted
		return c.partner(g, rest)
	case "unpair":
		return c.unpair(g, rest)
	case "replace":
		return c.replace(g, rest)
	case "block":
		return c.block(g, rest, true)
	case "unblock":
		return c.block(g, rest, false)
	case "settings":
		return c.settings(g, rest)
	case "diagnose":
		return c.diagnose(g, rest)
	case "doctor":
		return c.doctor(g, rest)
	case "alerts":
		return c.alerts(g, rest)
	case "set", "sets":
		return c.set(g, rest)
	case "hold":
		return c.hold(g, rest)
	case "freeze":
		return c.freeze(g, rest, true)
	case "unfreeze":
		return c.freeze(g, rest, false)
	case "recovery":
		return c.recovery(g, rest)
	case "snapshots":
		return c.snapshots(g, rest)
	case "restore":
		return c.restore(g, rest)
	case "web":
		return c.web(g, rest)
	case "client", "device": // "device" is the older name, still accepted
		return c.device(g, rest)
	case "clients", "devices":
		return c.device(g, append([]string{"list"}, rest...))
	case "connect", "enrol", "enroll": // "enrol" is the older name, still accepted
		return c.enrol(g, rest)
	case "backup":
		return c.backup(g, rest)
	case "ls":
		return c.ls(g, rest)
	case "version":
		fmt.Fprintln(c.out, version.Describe())
		return nil
	case "help":
		return flag.ErrHelp
	case "completion":
		return c.completion(g, rest)
	case "service":
		return c.service(g, rest)
	default:
		return usagef("unknown command %q", cmd)
	}
}

func ctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 3*time.Minute)
}

// ---- status

// homeOnlyLine names the sets (the box's and devices') kept on this box
// only, while the box has an active friend (contracts §26.2.3); "" else.
func homeOnlyLine(s localapi.Status) string {
	active := false
	for _, p := range s.Partners {
		active = active || p.Status == localapi.StatusActive
	}
	var labels []string
	for _, set := range s.Sets {
		if !set.AllFriends && len(set.Destinations) == 0 {
			labels = append(labels, set.Label)
		}
	}
	if !active || len(labels) == 0 {
		return ""
	}
	return fmt.Sprintf("Kept on this server only (no friend): %s. Choose friends with: bwf set edit %q --to FRIEND",
		strings.Join(labels, ", "), labels[0])
}

func (c *cli) status(g globals, args []string) error {
	fs := c.newFlagSet("status", &g)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("status takes no arguments")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	s, err := c.api.Status(cx)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, s)
	}
	b := s.Box
	if s.Role == "device" && s.Device != nil {
		// A device (contracts §24.12): its box, the run and warnings.
		fmt.Fprintf(c.out, "This client: %s\n", b.DisplayName)
		fmt.Fprintf(c.out, "  public key      %s\n", b.PublicKey)
		fmt.Fprintf(c.out, "  UDP port        %d\n", b.UDPPort)
		fmt.Fprintf(c.out, "  software        %s\n", b.Software)
		fmt.Fprintln(c.out)
		c.printDeviceSelf(*s.Device)
		c.printSuggestions(cx, *s.Device)
		return nil
	}
	fmt.Fprintf(c.out, "This server: %s\n", b.DisplayName)
	fmt.Fprintf(c.out, "  public key      %s\n", b.PublicKey)
	fmt.Fprintf(c.out, "  tunnel address  %s\n", b.TunnelAddress)
	fmt.Fprintf(c.out, "  UDP port        %d\n", b.UDPPort)
	fmt.Fprintf(c.out, "  meeting point   %s (%s)\n", b.Rendezvous, sourceWord(b.RendezvousSource))
	fmt.Fprintf(c.out, "  software        %s\n", b.Software)
	fmt.Fprintln(c.out)
	fmt.Fprintln(c.out, setsLine(s.Sets))
	for _, set := range s.Sets {
		fmt.Fprintf(c.out, "  %s (%s): %s\n", set.Label, shortRef(set), runLine(set))
		if p := set.Run.Progress; p != nil && set.Run.State == localapi.RunRunning {
			fmt.Fprintf(c.out, "    progress: %s\n", localapi.ProgressText(*p))
		}
		for _, d := range set.Destinations {
			fmt.Fprintf(c.out, "    copy on %s: %s\n", d.Partner, mirrorLine(d.Mirror))
		}
		for _, w := range set.Warnings {
			switch w.Code {
			case localapi.WarnMirrorsGrow, localapi.WarnResticUnavailable, localapi.WarnMirrorDamaged, localapi.WarnSetLimitReached:
				continue // a box-wide line, or in the copy's line
			}
			fmt.Fprintf(c.out, "    warning: %s\n", w.Message)
		}
	}
	if l := homeOnlyLine(s); l != "" {
		fmt.Fprintln(c.out, l)
	}
	if len(s.Devices) > 0 || len(s.PendingEnrolments) > 0 {
		ok := 0
		var late []string
		for _, d := range s.Devices {
			bad := false
			for _, w := range d.Warnings {
				bad = bad || w.Code == localapi.WarnDeviceNeverConnected
			}
			for _, set := range s.Sets {
				if set.ID != d.SetID {
					continue
				}
				for _, w := range set.Warnings {
					bad = bad || w.Code == localapi.WarnDeviceBackupOld
				}
			}
			if bad {
				late = append(late, fmt.Sprintf("  %s: last backup %s, last seen %s", d.Name, formatTime(d.LastBackupAt), formatTime(d.LastSeenAt)))
			} else {
				ok++
			}
		}
		fmt.Fprintf(c.out, "Clients: %d (%d backed up within their alert period)\n", len(s.Devices), ok)
		for _, l := range late {
			fmt.Fprintln(c.out, l)
		}
		for _, d := range s.Devices {
			switch {
			case d.ConfirmNeeded:
				fmt.Fprintf(c.out, "  waiting: %s.\n", d.JoinNotice)
			case d.JoinNotice != "":
				fmt.Fprintf(c.out, "  notice: %s. Yours? Hide this: bwf client dismiss %q\n", d.JoinNotice, d.Name)
			}
		}
		for _, e := range s.PendingEnrolments {
			fmt.Fprintf(c.out, "  pending: %s (%s)\n", e.Name, enrolWords(e.State))
		}
	}
	if s.Recovery.Warning != "" {
		fmt.Fprintln(c.out, "warning: "+s.Recovery.Warning)
	}
	for _, w := range s.Warnings {
		if w.Code == localapi.WarnMirrorsGrow {
			fmt.Fprintln(c.out, "note: "+w.Message)
		} else {
			fmt.Fprintln(c.out, "warning: "+w.Message)
		}
	}

	fmt.Fprintln(c.out)
	if len(s.Partners) == 0 {
		fmt.Fprintln(c.out, "No friends yet. Make an invite with: bwf invite --quota 500G")
	} else {
		fmt.Fprintln(c.out, "Friends:")
		tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "  NAME\tCONNECTION\tLAST SEEN\tMY DATA THERE\tTHEIR DATA HERE\tREPOSITORY")
		for _, p := range s.Partners {
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\t%s\n", p.Name, p.Connection,
				formatTime(p.LastLivenessReplyAt), myDataCell(p.MyData), theirDataCell(p.TheirData), p.RepoURL)
		}
		tw.Flush()
		for _, p := range s.Partners {
			var lines []string
			if l := lifecycleLine(p); l != "" {
				lines = append(lines, l)
			}
			if l := holdLine(p.Name, p.Hold); l != "" {
				lines = append(lines, l)
			}
			for _, w := range p.Warnings {
				lines = append(lines, "warning: "+w.Message)
			}
			for _, a := range p.Alerts {
				lines = append(lines, fmt.Sprintf("ALERT (%s, since %s): %s", a.Condition, formatTime(a.Since), a.Message))
			}
			if p.MyData.Error != "" {
				lines = append(lines, "status of my data there: "+p.MyData.Error)
			}
			if p.ForwarderError != "" {
				lines = append(lines, "forwarder: "+p.ForwarderError)
			}
			if p.StorageError != "" {
				lines = append(lines, "storage here: "+p.StorageError)
			}
			// A partner that is not connected gets its explanation (plan
			// §7.4), set once the connectivity check has given up.
			if p.Connection != localapi.Connected && p.LastError != "" {
				lines = append(lines, p.LastError)
			}
			if len(lines) > 0 {
				fmt.Fprintln(c.out)
				for _, l := range lines {
					fmt.Fprintf(c.out, "%s: %s\n", p.Name, l)
				}
			}
		}
	}
	if len(s.PendingInvites) > 0 {
		fmt.Fprintln(c.out)
		fmt.Fprintln(c.out, "Pending invites:")
		tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "  ID\tQUOTA\tEXPIRES")
		for _, ii := range s.PendingInvites {
			fmt.Fprintf(tw, "  %s\t%s\t%s\n", ii.ID, localapi.FormatQuota(ii.QuotaBytes), formatTime(ii.ExpiresAt))
		}
		tw.Flush()
	}
	return nil
}

// ---- invite

func (c *cli) invite(g globals, args []string) error {
	fs := c.newFlagSet("invite", &g)
	quotaStr := fs.String("quota", "", "space offered to the friend, e.g. 500G")
	wait := fs.Bool("wait", false, "wait for the friend to accept")
	cancelID := fs.String("cancel", "", "cancel the pending invite with this ID")
	asJSON := fs.Bool("json", false, "print one JSON object (the invite, its id, expiry, link and message) and nothing else")
	asMessage := fs.Bool("message", false, "print only the message to send your friend (the invite, its link, the space and the expiry)")
	tmo := timeoutFlag(fs)
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("invite takes no arguments")
	}
	limit, err := parseTimeout(*tmo, *wait)
	if err != nil {
		return err
	}
	if *asJSON && *wait {
		return usagef("--json prints the invite and returns; leave out --wait and watch bwf friend NAME --json (or bwf status --json)")
	}
	if *asJSON && *cancelID != "" {
		return usagef("--cancel cannot be combined with --json")
	}
	if *asMessage && (*asJSON || *wait || *cancelID != "") {
		return usagef("--message prints only the message; it cannot be combined with --json, --wait or --cancel")
	}
	if *cancelID != "" {
		if *quotaStr != "" || *wait {
			return usagef("--cancel cannot be combined with --quota or --wait")
		}
		if err := c.connect(g); err != nil {
			return err
		}
		cx, cancel := ctx()
		defer cancel()
		if err := c.api.CancelInvite(cx, *cancelID); err != nil {
			return err
		}
		fmt.Fprintln(c.out, "Invite cancelled.")
		return nil
	}
	if *quotaStr == "" {
		// At a terminal, ask with the suggested space (contracts §32.4).
		q, err := c.askQuota(g, *asJSON || *asMessage)
		if err != nil {
			return err
		}
		if q == "" {
			return usagef("invite needs --quota, the space you offer the friend (for example --quota 500G)")
		}
		*quotaStr = q
	}
	quota, err := localapi.ParseQuota(*quotaStr)
	if err != nil {
		return usagef("--quota: %v", err)
	}
	if err := c.connect(g); err != nil {
		return err
	}
	if sp, ok := c.spaceAtTerminal(*asJSON || *asMessage); ok {
		c.printFreeSpace(sp, quota)
	}
	cx, cancel := ctx()
	defer cancel()
	ii, err := c.api.CreateInvite(cx, quota)
	if err != nil {
		return err
	}
	// The link and the message (contracts §34).
	link := localapi.InviteLink(ii.Invite)
	message := localapi.InviteMessage(ii.Invite, ii.QuotaBytes, "on "+formatTime(ii.ExpiresAt))
	if *asJSON {
		return printJSON(c.out, inviteJSON{InviteInfo: ii, Link: link, Message: message})
	}
	if *asMessage {
		fmt.Fprintln(c.out, message)
		return nil
	}
	fmt.Fprintf(c.out, "Send this invite to your friend (it works once, until %s):\n\n", formatTime(ii.ExpiresAt))
	fmt.Fprintln(c.out, ii.Invite)
	fmt.Fprintf(c.out, "\nYou offer %s. Invite ID: %s (cancel with: bwf invite --cancel %s)\n",
		localapi.FormatQuota(ii.QuotaBytes), ii.ID, ii.ID)
	fmt.Fprintf(c.out, "\nOr send this link; its page tells your friend what the invite is and what to do:\n\n%s\n", link)
	fmt.Fprintf(c.out, "\nA message ready to send (bwf invite --message prints only this):\n\n%s\n", message)
	if !*wait {
		return nil
	}

	// The invite is printed and flushed before the wait starts, so a caller
	// that reads our output as it comes (or a person) has it at once.
	fmt.Fprintln(c.out, "\nWaiting for your friend to accept...")
	flushOut(c.out)
	for {
		if limit.expired() {
			return limit.err("your friend to accept the invite " + ii.ID + " (it stays valid; cancel it with: bwf invite --cancel " + ii.ID + ")")
		}
		time.Sleep(pollInterval)
		cx, cancel := ctx()
		cur, err := c.api.Invite(cx, ii.ID)
		cancel()
		if err != nil {
			return err
		}
		switch cur.State {
		case localapi.InviteWaiting:
			continue
		case localapi.InvitePaired:
			return c.showNewPartner(cur.PartnerID, false)
		case localapi.InviteFailed:
			return errors.New("pairing failed: " + cur.Error)
		default:
			return fmt.Errorf("the invite %s", cur.State)
		}
	}
}

// inviteJSON is invite --json: the InviteInfo with the link and the
// message (contracts §31.2, §34; additive).
type inviteJSON struct {
	localapi.InviteInfo
	Link    string `json:"link"`
	Message string `json:"message"`
}

// flushOut flushes w if it buffers (standard output of bwf does not: every
// write reaches the pipe or the terminal at once).
func flushOut(w io.Writer) {
	switch f := w.(type) {
	case interface{ Flush() error }:
		f.Flush()
	case interface{ Flush() }:
		f.Flush()
	}
}

// ---- accept

func (c *cli) accept(g globals, args []string) error {
	fs := c.newFlagSet("accept", &g)
	quotaStr := fs.String("quota", "", "space offered to the friend, e.g. 500G")
	noWait := fs.Bool("no-wait", false, "do not wait for the connection check")
	withoutProof := fs.Bool("without-proof", false, "accept a replace invite without the recovery sheet check")
	asJSON := fs.Bool("json", false, "print one JSON object (the friend, its verification phrase and connection state) and nothing else")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return usagef("accept takes one invite")
	}
	if *quotaStr == "" {
		return usagef("accept needs --quota, the space you offer the friend (for example --quota 500G)")
	}
	quota, err := localapi.ParseQuota(*quotaStr)
	if err != nil {
		return usagef("--quota: %v", err)
	}
	invite := ""
	if len(pos) == 1 {
		invite = pos[0]
	}
	if invite == "" || invite == "-" {
		// Reading from stdin keeps the invite out of the process list.
		r := bufio.NewReader(io.LimitReader(c.stdin, 64<<10))
		b, err := io.ReadAll(r)
		if err != nil {
			return fmt.Errorf("reading the invite from standard input: %w", err)
		}
		invite = strings.TrimSpace(string(b))
		if invite == "" {
			return usagef("no invite given on the command line or standard input")
		}
	}
	if err := c.connect(g); err != nil {
		return err
	}
	if sp, ok := c.spaceAtTerminal(*asJSON); ok {
		c.printFreeSpace(sp, quota)
	}
	cx, cancel := ctx()
	defer cancel()
	p, err := c.api.AcceptWith(cx, localapi.AcceptRequest{Invite: invite, QuotaBytes: quota, WithoutProof: *withoutProof})
	if err != nil {
		return err
	}
	if p.Kind == "replace" {
		// The friend confirms on its box (contracts §22.5.4).
		if *asJSON {
			if *noWait {
				return printJSON(c.out, p)
			}
			return c.showNewPartner(p.ID, true)
		}
		fmt.Fprintf(c.out, "Waiting for %s to confirm the replacement; read %s these six words:\n  %s\n", p.Name, p.Name, p.VerificationPhrase)
		if *noWait {
			return nil
		}
		return c.showNewPartner(p.ID, false)
	}
	if *noWait {
		if *asJSON {
			return printJSON(c.out, p)
		}
		c.printPairing(p)
		return nil
	}
	return c.showNewPartner(p.ID, *asJSON)
}

// showNewPartner prints a new partner and waits for the connection check.
// With asJSON it prints nothing until the end: the partner as one JSON
// object, in whatever state the connection is by then.
func (c *cli) showNewPartner(id string, asJSON bool) error {
	cx, cancel := ctx()
	p, err := c.api.Partner(cx, id)
	cancel()
	if err != nil {
		return err
	}
	if !asJSON {
		c.printPairing(p)
		fmt.Fprintf(c.out, "\nConnecting to %s...\n", p.Name)
	}
	deadline := time.Now().Add(acceptWait)
	for {
		if p.Connection == localapi.Connected {
			if asJSON {
				return printJSON(c.out, p)
			}
			fmt.Fprintf(c.out, "Connected. Your restic repository on %s:\n  restic -r %s init\n", p.Name, p.RepoURL)
			return nil
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(pollInterval)
		cx, cancel := ctx()
		p, err = c.api.Partner(cx, id)
		cancel()
		if err != nil {
			return err
		}
	}
	if asJSON {
		return printJSON(c.out, p)
	}
	msg := p.LastError
	if msg == "" {
		msg = "not connected yet; bwfd keeps trying in the background. Check with: bwf status"
	}
	fmt.Fprintln(c.out, msg)
	return nil
}

// printPairing prints what both people should compare.
func (c *cli) printPairing(p localapi.Partner) {
	fmt.Fprintf(c.out, "Paired with %s.\n", p.DisplayName)
	fmt.Fprintf(c.out, "Verification phrase: %s\n", p.VerificationPhrase)
	fmt.Fprintln(c.out, "  (compare it with your friend, for example on the phone; it should be the same on both servers)")
	fmt.Fprintf(c.out, "They store %s for you; you store %s for them.\n",
		localapi.FormatQuota(p.QuotaReceivedBytes), localapi.FormatQuota(p.QuotaOfferedBytes))
}

// ---- partner

func (c *cli) partner(g globals, args []string) error {
	// bwf partner REF unpair|replace [flags]: aliases of bwf unpair|replace
	// REF [flags] (contracts §22.12).
	if len(args) >= 1 && args[0] == "rename" {
		if countPositional(args[1:]) == 2 {
			return c.friendRename(g, args[1:])
		}
	}
	if len(args) >= 2 && !strings.HasPrefix(args[0], "-") {
		rest := append([]string{args[0]}, args[2:]...)
		switch args[1] {
		case "unpair":
			return c.unpair(g, rest)
		case "replace":
			return c.replace(g, rest)
		}
	}
	fs := c.newFlagSet("friend", &g)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 || len(pos) > 2 {
		return usagef("usage: bwf friend REF [replace|unpair|dismiss-removal] [--json]")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	if len(pos) == 2 {
		action := pos[1]
		switch action {
		case "unpair":
			return c.unpair(g, pos[:1])
		case "replace":
			return c.replace(g, pos[:1])
		case "dismiss-removal":
			return c.dismissRemoval(cx, pos[0], *asJSON)
		case "allow-prune":
		default:
			return usagef("unknown friend action %q; use replace, unpair or dismiss-removal", action)
		}
		raw, err := c.api.PartnerAction(cx, pos[0], action, nil)
		if err != nil {
			return err
		}
		_, err = c.out.Write(append(raw, '\n'))
		return err
	}
	p, err := c.api.Partner(cx, pos[0])
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, p)
	}
	fmt.Fprintf(c.out, "%s\n", p.Name)
	if p.Name != p.DisplayName {
		fmt.Fprintf(c.out, "  display name         %s\n", p.DisplayName)
	}
	fmt.Fprintf(c.out, "  id                   %s\n", p.ID)
	if l := lifecycleLine(p); l != "" {
		fmt.Fprintf(c.out, "  pairing              %s\n", l)
	}
	for _, l := range removalLines(p) {
		fmt.Fprintf(c.out, "  removal              %s\n", l)
	}
	fmt.Fprintf(c.out, "  connection           %s\n", p.Connection)
	if !p.LastHandshakeAt.IsZero() {
		fmt.Fprintf(c.out, "  last handshake       %s\n", formatTime(p.LastHandshakeAt))
	}
	if p.Endpoint != "" {
		fmt.Fprintf(c.out, "  address              %s\n", p.Endpoint)
	}
	if !p.LastLivenessReplyAt.IsZero() {
		fmt.Fprintf(c.out, "  last reply           %s\n", formatTime(p.LastLivenessReplyAt))
	}
	fmt.Fprintf(c.out, "  verification phrase  %s\n", p.VerificationPhrase)
	switch ri := p.RecoveryIdentity; {
	case ri.Here:
		fmt.Fprintf(c.out, "  recovery identity    %s registered its recovery identity here on %s\n", p.Name, formatTime(ri.RegisteredAt))
	default:
		fmt.Fprintf(c.out, "  recovery identity    %s has not registered a recovery identity here\n", p.Name)
	}
	switch p.RecoveryIdentity.There {
	case localapi.IdentityRegistered:
		fmt.Fprintf(c.out, "  your identity there  registered: %s can check your recovery sheet if this server is lost\n", p.Name)
	case localapi.IdentityPending:
		fmt.Fprintln(c.out, "  your identity there  not registered yet (bwf retries)")
	case localapi.IdentityNoKey:
		fmt.Fprintln(c.out, "  your identity there  none: this server has no household key yet")
	}
	fmt.Fprintf(c.out, "  they store for us    %s\n", localapi.FormatQuota(p.QuotaReceivedBytes))
	fmt.Fprintf(c.out, "  we store for them    %s\n", localapi.FormatQuota(p.QuotaOfferedBytes))
	fmt.Fprintf(c.out, "  stored here          %s\n", localapi.FormatQuota(p.StorageUsedBytes))
	if p.StorageError != "" {
		fmt.Fprintf(c.out, "  storage problem      %s\n", p.StorageError)
	}
	if p.StorageAppendOnly {
		fmt.Fprintln(c.out, "  append-only          yes (they cannot delete or prune)")
	}
	fmt.Fprintf(c.out, "  forwarder            %s\n", p.Forwarder)
	if p.ForwarderError != "" {
		fmt.Fprintf(c.out, "  forwarder problem    %s\n", p.ForwarderError)
	}
	fmt.Fprintf(c.out, "  public key           %s\n", p.PublicKey)
	fmt.Fprintf(c.out, "  tunnel address       %s\n", p.TunnelAddress)
	if p.PartnerSoftware != "" {
		fmt.Fprintf(c.out, "  friend software      %s\n", p.PartnerSoftware)
	}
	if p.LastError != "" {
		fmt.Fprintf(c.out, "  problem              %s\n", p.LastError)
	}
	c.printDataView(fmt.Sprintf("My data on %s", p.Name), p.MyData, true)
	c.printDataView("Their data on this server", p.TheirData, false)
	fmt.Fprintln(c.out, "\nDelete protection:")
	c.printHold(p.Name, p.Hold, "  ")
	if len(p.Warnings) > 0 {
		fmt.Fprintln(c.out, "\nWarnings:")
		for _, w := range p.Warnings {
			fmt.Fprintf(c.out, "  %s\n", w.Message)
		}
	}
	if len(p.Alerts) > 0 {
		fmt.Fprintln(c.out, "\nActive alerts:")
		for _, a := range p.Alerts {
			fmt.Fprintf(c.out, "  %s (since %s): %s\n", a.Condition, formatTime(a.Since), a.Message)
		}
	}
	fmt.Fprintf(c.out, "\nYour restic repository on this friend's server: %s\n", p.RepoURL)
	if p.Kind == "replace" {
		fmt.Fprintf(c.out, "Restore your data with:\n  restic -r %s restore latest --target /path/to/restore\n", p.RepoURL)
	} else {
		fmt.Fprintf(c.out, "Set it up once with:\n  restic -r %s init\nThen back up with:\n  restic -r %s backup /path/to/data\n", p.RepoURL, p.RepoURL)
	}
	return nil
}

// ---- settings

func (c *cli) settings(g globals, args []string) error {
	fs := c.newFlagSet("settings", &g)
	var s localapi.Settings
	str := func(name, help string, dst **string) {
		fs.Func(name, help, func(v string) error { *dst = &v; return nil })
	}
	str("display-name", "name friends see", &s.DisplayName)
	str("manual-endpoint", "public HOST:PORT friends should use; \"\" to clear", &s.ManualEndpoint)
	str("forwarder-bind", "IP address the restic forwarders listen on", &s.ForwarderBind)
	str("rendezvous", "meeting point address", &s.Rendezvous)
	fs.Func("unpair-grace", "days an ended pairing's data is kept (7 to 365)", func(v string) error {
		n, err := strconv.Atoi(v)
		if err != nil {
			return errors.New("use a number of days from 7 to 365")
		}
		s.UnpairGraceDays = &n
		return nil
	})
	fs.Func("sets-per-friend", "backup sets you accept from each friend (1 to 1024)", func(v string) error {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1024 {
			return errors.New("use a number from 1 to 1024")
		}
		s.MaxSetsPerFriend = &n
		return nil
	})
	fs.Func("forwarder-port", "first forwarder port for new friends (1024 to 65535)", func(v string) error {
		n, err := strconv.ParseUint(v, 10, 16)
		if err != nil || n < 1024 {
			return errors.New("use a port from 1024 to 65535")
		}
		p := uint16(n)
		s.ForwarderFirstPort = &p
		return nil
	})
	fs.Func("web-listen", "web UI listen address: host:port, off, or \"\" for the default (next start)", func(v string) error {
		if s.Web == nil {
			s.Web = &localapi.WebSettings{}
		}
		s.Web.Listen = &v
		return nil
	})
	fs.Func("web-allowed-hosts", "other host names the web UI answers to, comma-separated; \"\" clears", func(v string) error {
		if s.Web == nil {
			s.Web = &localapi.WebSettings{}
		}
		hosts := []string{}
		for _, h := range strings.Split(v, ",") {
			if h = strings.TrimSpace(h); h != "" {
				hosts = append(hosts, h)
			}
		}
		s.Web.AllowedHosts = &hosts
		return nil
	})
	// Clients (contracts §24.12). --device-cap and the like are the older
	// names of the --client-... settings: accepted, not in the usage.
	fn := func(name, oldName, help string, set func(string) error) {
		fs.Func(name, help, set)
		fs.Func(oldName, help, set)
	}
	fs.Func("local-endpoint", "this server's LAN address for its clients and for friends' servers on the same network, IP:PORT, or none", func(v string) error {
		if v == "none" {
			v = ""
		}
		s.LocalEndpoint = &v
		return nil
	})
	fn("client-cap", "device-cap", "the most all clients' sets together may hold here: SIZE or none", func(v string) error {
		var n uint64
		if v != "none" && v != "0" {
			var err error
			if n, err = localapi.ParseQuota(v); err != nil {
				return err
			}
		}
		s.DeviceStoreCapBytes = &n
		return nil
	})
	fn("client-default-quota", "device-default-quota", "the storage limit a new client gets here: SIZE or none (contracts §25.2)", func(v string) error {
		var n uint64
		if v != "none" && v != "0" {
			var err error
			if n, err = localapi.ParseQuota(v); err != nil {
				return err
			}
		}
		s.DeviceDefaultQuotaBytes = &n
		return nil
	})
	fn("alert-client-backup-old", "alert-device-backup-old", "alert when a client has not backed up for D days (1 to 365), or off", func(v string) error {
		n := 0
		if v != "off" && v != "0" {
			var err error
			if n, err = strconv.Atoi(strings.TrimSuffix(v, "d")); err != nil || n < 1 || n > 365 {
				return errors.New("use a number of days from 1 to 365, or off")
			}
		}
		if s.Alerts == nil {
			s.Alerts = &localapi.AlertSettings{}
		}
		s.Alerts.DeviceBackupOldDays = &n
		return nil
	})
	alertFlags := c.registerAlertFlags(fs)
	testAlert := fs.Bool("test-alert", false, "send a test alert to every destination")
	fs.Func("udp-port", "UDP port (takes effect when bwfd restarts)", func(v string) error {
		n, err := strconv.ParseUint(v, 10, 16)
		if err != nil {
			return errors.New("use a number from 0 to 65535")
		}
		p := uint16(n)
		s.UDPPort = &p
		return nil
	})
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("settings takes no arguments, only flags")
	}
	if err := alertFlags.finish(c.stdin, &s); err != nil {
		return err
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	var cur localapi.Settings
	if reflect.ValueOf(s).IsZero() {
		cur, err = c.api.Settings(cx)
	} else {
		cur, err = c.api.UpdateSettings(cx, s)
	}
	if err != nil {
		return err
	}
	deref := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	fmt.Fprintf(c.out, "display name     %s\n", deref(cur.DisplayName))
	printEffectiveSettings(c.out, cur)
	manual := deref(cur.ManualEndpoint)
	if manual == "" {
		manual = "(none)"
	}
	fmt.Fprintf(c.out, "manual endpoint  %s\n", manual)
	fmt.Fprintf(c.out, "forwarder bind   %s\n", deref(cur.ForwarderBind))
	if cur.UnpairGraceDays != nil {
		fmt.Fprintf(c.out, "unpair grace     %d days\n", *cur.UnpairGraceDays)
	}
	if le := deref(cur.LocalEndpoint); le != "" {
		fmt.Fprintf(c.out, "local endpoint   %s (for clients and same-network friends)\n", le)
	}
	if cur.DeviceStoreCapBytes != nil && *cur.DeviceStoreCapBytes > 0 {
		fmt.Fprintf(c.out, "client cap       %s\n", localapi.FormatQuota(*cur.DeviceStoreCapBytes))
	}
	if q := cur.DeviceDefaultQuotaBytes; q != nil {
		limit := "none"
		if *q > 0 {
			limit = localapi.FormatQuota(*q)
		}
		fmt.Fprintf(c.out, "new client limit %s\n", limit)
	}
	if cur.MaxSetsPerFriend != nil {
		fmt.Fprintf(c.out, "sets per friend  %d\n", *cur.MaxSetsPerFriend)
	}
	if cur.ForwarderFirstPort != nil {
		fmt.Fprintf(c.out, "forwarder port   %d (first port for new friends)%s\n", *cur.ForwarderFirstPort, overrideNote(cur.Overridden, "forwarder_first_port"))
	}
	if s.ForwarderFirstPort != nil {
		fmt.Fprintf(c.out, "New friends get ports from %d; existing friends keep theirs.\n", *s.ForwarderFirstPort)
	}
	// A stored value that an override hides (contracts §23.6.3).
	for _, path := range storedOverridden(s, cur.Overridden) {
		fmt.Fprintf(c.out, "%s: stored; bwfd's %s applies until it is removed.\n", path, overrideFlags[path])
	}
	if s.ForwarderBind != nil && !isLoopback(deref(cur.ForwarderBind)) {
		// Plan §8.3: the forwarders carry no password of their own.
		fmt.Fprintln(c.out, "Warning: the restic forwarders now accept connections from other machines.")
		fmt.Fprintln(c.out, "Anyone who can reach this address can write (encrypted) data into the space")
		fmt.Fprintln(c.out, "your friends give you, and read what is there (it stays encrypted by restic).")
	}
	if s.UDPPort != nil {
		fmt.Fprintln(c.out, "The new UDP port takes effect when bwfd restarts.")
	}
	if cur.Web != nil {
		printWebListen(c.out, cur.Web)
		if cur.Web.AllowedHosts != nil && len(*cur.Web.AllowedHosts) > 0 {
			fmt.Fprintf(c.out, "web UI names     %s\n", strings.Join(*cur.Web.AllowedHosts, ", "))
		}
	}
	if s.Web != nil && s.Web.Listen != nil {
		fmt.Fprintln(c.out, "The new web UI address takes effect when bwfd restarts.")
	}
	c.printAlertSettings(cur.Alerts, cur.Overridden)
	if *testAlert {
		res, err := c.api.TestAlert(cx)
		if err != nil {
			return err
		}
		fmt.Fprintln(c.out)
		failed := false
		for _, r := range res.Results {
			if r.OK {
				fmt.Fprintf(c.out, "test alert sent by %s to %s\n", r.Kind, r.Target)
			} else {
				failed = true
				fmt.Fprintf(c.out, "test alert by %s to %s FAILED: %s\n", r.Kind, r.Target, r.Error)
			}
		}
		if failed {
			return errors.New("a test alert could not be delivered")
		}
	}
	return nil
}

// printEffectiveSettings prints the meeting point and UDP port as in
// force, with the meeting point's source like bwf status, and the stored
// value only when something else is in force (a bwfd flag or variable, a
// connection code).
func printEffectiveSettings(w io.Writer, cur localapi.Settings) {
	stored := ""
	if cur.Rendezvous != nil {
		stored = *cur.Rendezvous
	}
	if cur.RendezvousEffective == nil { // an older bwfd
		fmt.Fprintf(w, "meeting point    %s\n", stored)
	} else {
		fmt.Fprintf(w, "meeting point    %s (%s)\n", *cur.RendezvousEffective, sourceWord(cur.RendezvousSource))
		if cur.RendezvousSource != "state" && stored != "" {
			fmt.Fprintf(w, "  stored setting %s (not in use now)\n", stored)
		}
	}
	if cur.UDPPort != nil {
		if cur.UDPPortInUse != nil && *cur.UDPPortInUse != *cur.UDPPort {
			fmt.Fprintf(w, "UDP port         %d (in use now; stored setting %d, used after bwfd restarts)\n", *cur.UDPPortInUse, *cur.UDPPort)
		} else {
			fmt.Fprintf(w, "UDP port         %d\n", *cur.UDPPort)
		}
	}
}

// printWebListen prints the web UI's listen address as in force and its
// source, and the stored one when a flag or variable overrides it.
func printWebListen(w io.Writer, ws *localapi.WebSettings) {
	stored := ""
	if ws.Listen != nil {
		stored = *ws.Listen
	}
	if ws.ListenEffective == nil { // an older bwfd
		if stored == "" {
			stored = "(default, :8420)"
		}
		fmt.Fprintf(w, "web UI listen    %s\n", stored)
		return
	}
	fmt.Fprintf(w, "web UI listen    %s (%s)\n", *ws.ListenEffective, sourceWord(ws.ListenSource))
	if ws.ListenSource != "state" && ws.ListenSource != "default" && stored != "" && stored != *ws.ListenEffective {
		fmt.Fprintf(w, "  stored setting %s (not in use now)\n", stored)
	}
}

// storedOverridden lists the overridden settings the request set.
func storedOverridden(req localapi.Settings, overridden []string) []string {
	var out []string
	set := map[string]bool{"forwarder_first_port": req.ForwarderFirstPort != nil}
	if a := req.Alerts; a != nil {
		set["alerts.unreachable_after_s"] = a.UnreachableAfterS != nil
		set["alerts.snapshot_max_age_s"] = a.SnapshotMaxAgeS != nil
		set["alerts.grace_ending_lead_days"] = a.GraceEndingLeadDays != nil
	}
	for _, p := range overridden {
		if set[p] {
			out = append(out, p)
		}
	}
	return out
}

// isLoopback reports whether s is a loopback IP address.
func isLoopback(s string) bool {
	ip, err := netip.ParseAddr(s)
	return err == nil && ip.IsLoopback()
}

// ---- diagnose

func (c *cli) diagnose(g globals, args []string) error {
	fs := c.newFlagSet("diagnose", &g)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("diagnose takes no arguments")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	d, err := c.api.Diagnose(cx)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, d)
	}
	fmt.Fprintln(c.out, d.Summary)
	for _, p := range d.Partners {
		if p.Message != "" {
			fmt.Fprintln(c.out)
			fmt.Fprintf(c.out, "%s: %s\n", p.Name, p.Message)
		}
	}
	fmt.Fprintln(c.out)
	fmt.Fprintf(c.out, "meeting point    %s (reachable: %v)\n", d.Rendezvous.Address, d.Rendezvous.Reachable)
	if d.Rendezvous.Error != "" {
		fmt.Fprintf(c.out, "  error          %s\n", d.Rendezvous.Error)
	}
	fmt.Fprintf(c.out, "UDP port         %d\n", d.UDPPort)
	if d.ManualEndpoint != "" {
		fmt.Fprintf(c.out, "manual endpoint  %s\n", d.ManualEndpoint)
	}
	if d.Network != "" {
		fmt.Fprintf(c.out, "network          %s\n", d.Network)
	}
	family := func(name string, f localapi.FamilyDiagnosis) {
		fmt.Fprintf(c.out, "%-16s available: %v, NAT mapping: %s", name, f.Available, f.Mapping)
		if f.Direct {
			fmt.Fprint(c.out, ", no NAT")
		}
		if len(f.Observed) > 0 {
			fmt.Fprintf(c.out, ", seen as %s", strings.Join(f.Observed, " and "))
		}
		fmt.Fprintln(c.out)
	}
	family("IPv4", d.IPv4)
	family("IPv6", d.IPv6)
	if len(d.Partners) > 0 {
		fmt.Fprintln(c.out)
		fmt.Fprintln(c.out, "Friends:")
		for _, p := range d.Partners {
			line := fmt.Sprintf("  %s: %s", p.Name, p.Connection)
			if p.Endpoint != "" {
				line += " (" + p.Endpoint + ")"
			}
			fmt.Fprintln(c.out, line)
		}
	}
	if len(d.Events) > 0 {
		fmt.Fprintln(c.out)
		fmt.Fprintln(c.out, "Recent events:")
		for _, e := range d.Events {
			who := ""
			if e.Partner != "" {
				who = e.Partner + ": "
			}
			fmt.Fprintf(c.out, "  %s  %s%s\n", formatLayout(e.At, "2006-01-02 15:04:05"), who, e.Message)
		}
	}
	return nil
}

// ---- helpers

func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// formatTime is a time for a person: "never" for a zero time, else local
// time (contracts §28.1.1).
func formatTime(t time.Time) string { return formatTimeOr(t, "never") }

// formatTimeOr is formatTime with another word for a zero time.
func formatTimeOr(t time.Time, word string) string {
	return formatLayout(t, "2006-01-02 15:04 MST", word)
}

// formatLayout is the zero-safe form of t.Local().Format(layout): a zero
// time gives "never". Other code must use the three helpers (a test
// checks it).
func formatLayout(t time.Time, layout string, zero ...string) string {
	if t.IsZero() {
		if len(zero) > 0 {
			return zero[0]
		}
		return "never"
	}
	if displayZone != nil {
		return t.In(displayZone).Format(layout)
	}
	return t.Local().Format(layout)
}

// displayZone, when set, replaces the local zone in formatLayout. Only
// tests set it: changing time.Local races with other goroutines that
// read the clock.
var displayZone *time.Location

// sourceWord is where a setting came from, in words: the API's value
// "enrolment" (a connection code named the meeting point) reads
// "connection code", "state" reads "stored setting".
func sourceWord(s string) string {
	switch s {
	case "enrolment":
		return "connection code"
	case "state":
		return "stored setting"
	}
	return s
}
