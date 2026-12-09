package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/version"
)

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{
		"256MiB": 256 << 20,
		"256mib": 256 << 20,
		"1G":     1e9,
		"1GB":    1e9,
		"2GiB":   2 << 30,
		"500K":   500e3,
		"1000":   1000,
		"64B":    64,
	} {
		got, err := parseSize(in)
		if err != nil || got != want {
			t.Errorf("%q: %d %v, want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "0", "-1M", "MiB", "1.5G", "1T", "99999999999999999999"} {
		if _, err := parseSize(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestOptionsEnv(t *testing.T) {
	env := map[string]string{
		"BWF_RV_HTTP":            "127.0.0.1:1",
		"BWF_RV_RATE":            "7",
		"BWF_RV_TRUSTED_PROXIES": "10.0.0.0/8, ::ffff:192.0.2.0/120",
	}
	o, err := parseOptions([]string{"--rate", "3"}, func(k string) string { return env[k] }, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if o.httpAddr != "127.0.0.1:1" || o.rate != 3 {
		t.Fatalf("env/flag precedence: %+v", o)
	}
	cfg, err := buildConfig(o, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.TrustedProxies) != 2 || cfg.TrustedProxies[1].String() != "192.0.2.0/24" {
		t.Fatalf("trusted proxies %v", cfg.TrustedProxies)
	}
	if cfg.MaxMemoryBytes != 256<<20 || len(cfg.EchoAddrs) != 2 || cfg.EchoAddrs[0] != ":41821" {
		t.Fatalf("defaults: %+v", cfg)
	}

	none := func(string) string { return "" }
	if _, err := parseOptions(nil, none, io.Discard); err == nil {
		t.Fatal("no listener accepted")
	}
	if _, err := parseOptions([]string{"--http", ":1"}, func(k string) string {
		if k == "BWF_RV_BURST" {
			return "lots"
		}
		return ""
	}, io.Discard); err == nil || !strings.Contains(err.Error(), "BWF_RV_BURST") {
		t.Fatalf("bad env value: %v", err)
	}
	for _, bad := range [][]string{
		{"--http", ":1", "--echo-ports", "1"},
		{"--http", ":1", "--echo-ports", "5,5"},
		{"--http", ":1", "--advertise-echo-ports", "0,1"},
		{"--http", ":1", "--trusted-proxies", "10.0.0.1"},
		{"--http", ":1", "--max-memory", "lots"},
	} {
		o, err := parseOptions(bad, none, io.Discard)
		if err == nil {
			_, err = buildConfig(o, nil)
		}
		if err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// TestSmoke builds the binary, starts it on random ports and calls
// /v1/info (contracts §14.2).
func TestSmoke(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a binary")
	}
	bin := filepath.Join(t.TempDir(), "bwf-rendezvous")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	cmd := exec.Command(bin, "--http", "127.0.0.1:0", "--echo-ports", "0,0")
	cmd.Env = os.Environ()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("no address on stdout: %v\nstderr: %s", err, stderr.String())
	}
	addr, ok := strings.CutPrefix(strings.TrimSpace(line), "http ")
	if !ok {
		t.Fatalf("stdout %q", line)
	}

	resp, err := http.Get("http://" + addr + "/v1/info")
	if err != nil {
		t.Fatal(err)
	}
	var info struct {
		Software    string   `json:"software"`
		APIVersions []int    `json:"api_versions"`
		EchoPorts   []uint16 `json:"echo_ports"`
	}
	err = json.NewDecoder(resp.Body).Decode(&info)
	resp.Body.Close()
	if err != nil || info.Software != "bwf-rendezvous" || len(info.APIVersions) != 1 || len(info.EchoPorts) != 2 || info.EchoPorts[0] == 0 {
		t.Fatalf("info %+v %v", info, err)
	}

	if runtime.GOOS == "windows" {
		return // no SIGINT to send
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("exit: %v\nstderr: %s", err, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("did not exit after SIGINT")
	}
	log := stderr.String()
	if !strings.Contains(log, "starting") || !strings.Contains(log, "shutting down") {
		t.Fatalf("stderr: %s", log)
	}
	if strings.Contains(log, "/v1/") {
		t.Fatalf("a request path was logged: %s", log)
	}
}

// TestVersionFlag: --version prints the software string, with the commit
// when it is stamped, and needs no other flag (contracts §27.4.6). Serial:
// it sets the version package's variables.
func TestVersionFlag(t *testing.T) {
	oldV, oldC := version.Version, version.Commit
	t.Cleanup(func() { version.Version, version.Commit = oldV, oldC })
	for _, c := range []struct{ commit, want string }{
		{"", "bwf/9.8.7\n"},
		{"fedcba9876543210fedcba9876543210fedcba98", "bwf/9.8.7 (commit fedcba987654)\n"},
	} {
		version.Version, version.Commit = "9.8.7", c.commit
		var out, errs bytes.Buffer
		err := run(context.Background(), []string{"--version"}, func(string) string { return "" }, &out, &errs)
		if err != nil || out.String() != c.want {
			t.Errorf("--version (commit %q): %v, %q, stderr %q", c.commit, err, out.String(), errs.String())
		}
	}
}
