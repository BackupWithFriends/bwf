package tray

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
)

// sleeperEnv switches the test executable into a stand-in for a running
// bwfd (TestMain): "term" exits on SIGTERM, "ignore" ignores it (a bwfd
// that does not stop in time). It exits by itself after a minute.
const sleeperEnv = "BWF_TRAY_TEST_SLEEPER"

func sleeper(mode string) {
	if mode == "ignore" {
		signal.Ignore(syscall.SIGTERM)
	}
	os.Stdout.WriteString("ready\n")
	time.Sleep(time.Minute)
	os.Exit(0)
}

// startSleeper runs a sleeper and reaps it when it exits (as the
// launcher's goroutine reaps the bwfd it started).
func startSleeper(t *testing.T, mode string) *os.Process {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), sleeperEnv+"="+mode)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 6)
	if _, err := out.Read(buf); err != nil || string(buf) != "ready\n" { // signals set up
		t.Fatalf("sleeper: %q %v", buf, err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { cmd.Wait(); wg.Done() }()
	t.Cleanup(func() { cmd.Process.Kill(); wg.Wait() })
	return cmd.Process
}

// TestStopBwfd: POST /v1/shutdown, then waiting for the process it names;
// one that does not exit in the grace time is ended; nothing on the
// socket is "not running"; an older bwfd and a box are errors.
func TestStopBwfd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the sleeper uses SIGTERM")
	}
	t.Parallel()
	ctx := context.Background()

	// A bwfd that stops when asked.
	p := startSleeper(t, "term")
	api := localapitest.New(t)
	api.Handle("POST /v1/shutdown", func(w http.ResponseWriter, r *http.Request, body []byte) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"pid":` + strconv.Itoa(p.Pid) + `}`))
		go p.Signal(syscall.SIGTERM) // it stops after the answer, as bwfd does
	})
	start := time.Now()
	res, err := StopBwfd(ctx, api.Client(), 20*time.Second, nil)
	if err != nil || res != StopClean {
		t.Fatalf("stop: %v %v", res, err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("a clean stop took %v", d)
	}
	if c := api.Calls(); len(c) != 1 || c[0].Body != "{}" {
		t.Errorf("calls %+v", c)
	}

	// A bwfd that does not stop: ended after the grace time.
	stuck := startSleeper(t, "ignore")
	api.Handle("POST /v1/shutdown", func(w http.ResponseWriter, r *http.Request, body []byte) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"pid":` + strconv.Itoa(stuck.Pid) + `}`))
		go stuck.Signal(syscall.SIGTERM)
	})
	start = time.Now()
	res, err = StopBwfd(ctx, api.Client(), 500*time.Millisecond, nil)
	if err != nil || res != StopKilled {
		t.Fatalf("stuck: %v %v", res, err)
	}
	if d := time.Since(start); d < 500*time.Millisecond {
		t.Errorf("ended after %v, before the grace time", d)
	}

	// Nothing listens.
	res, err = StopBwfd(ctx, localapi.NewClient(filepath.Join(t.TempDir(), "none.sock")), time.Second, nil)
	if err != nil || res != StopNotRunning {
		t.Errorf("not running: %v %v", res, err)
	}

	// An older bwfd (404 unknown_api) and a box (409 wrong_role).
	old := localapitest.New(t)
	if _, err := StopBwfd(ctx, old.Client(), time.Second, nil); !errors.Is(err, ErrStopTooOld) {
		t.Errorf("older bwfd: %v", err)
	}
	box := localapitest.New(t)
	box.SetError("POST /v1/shutdown", 409, localapi.CodeWrongRole, "This is a server")
	var ae *localapi.APIError
	if _, err := StopBwfd(ctx, box.Client(), time.Second, nil); !errors.As(err, &ae) || ae.Code != localapi.CodeWrongRole {
		t.Errorf("server: %v", err)
	}
}

// TestStopBwfdStuck: a bwfd that does not answer the stop request gives
// an error the tray classifies as NotAnswering, so "Stop bwf" ends the
// launcher's child (stopBwfd).
func TestStopBwfdStuck(t *testing.T) {
	t.Parallel()
	api := localapitest.New(t)
	api.Handle("POST /v1/shutdown", func(_ http.ResponseWriter, r *http.Request, _ []byte) { <-r.Context().Done() })
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err := StopBwfd(ctx, api.Client(), time.Second, nil)
	if err == nil || Classify(err) != NotAnswering {
		t.Fatalf("StopBwfd: %v (%v)", err, Classify(err))
	}
	ended := false
	r := stopBwfd(context.Background(), nil, func(context.Context) (StopResult, error) { return 0, err }, api.Client(),
		func() error { ended = true; return nil }, noticeNotByUnit)
	if !ended || r.stopFailed || r.notice != noticeEnded {
		t.Errorf("stopBwfd: %+v, ended %v", r, ended)
	}
	// Without a child of the launcher it is a failed stop.
	r = stopBwfd(context.Background(), nil, func(context.Context) (StopResult, error) { return 0, err }, api.Client(), nil, noticeNotByUnit)
	if !r.stopFailed || !strings.HasPrefix(r.notice, stopFailedPrefix) {
		t.Errorf("no child: %+v", r)
	}
}
