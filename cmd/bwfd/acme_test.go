package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestParseConfigACME: --web-acme, --web-acme-email, --web-acme-challenge
// and their variables (flag over variable), "off", the checks, and the
// test hooks BWF_TEST_ACME_DIRECTORY and BWF_TEST_ACME_ROOTS.
func TestParseConfigACME(t *testing.T) {
	cfg, _, err := parseConfig(nil, env(nil), io.Discard)
	if err != nil || cfg.WebACMEOverride.Domain != nil || cfg.WebACMEOverride.Email != nil ||
		cfg.WebACMEOverride.Challenge != nil || cfg.ACMEDirectoryURL != "" || cfg.ACMERoots != nil {
		t.Fatalf("default: %+v %v", cfg.WebACMEOverride, err)
	}
	cfg, _, err = parseConfig([]string{"--web-acme", "Box.Example.org."},
		env(map[string]string{"BWF_WEB_ACME": "env.example.org", "BWF_WEB_ACME_EMAIL": "me@example.org", "BWF_WEB_ACME_CHALLENGE": "http-01"}), io.Discard)
	o := cfg.WebACMEOverride
	if err != nil || *o.Domain != "box.example.org" || *o.Email != "me@example.org" || *o.Challenge != "http-01" {
		t.Fatalf("flag and env: %v %+v", err, o)
	}
	cfg, _, err = parseConfig([]string{"--web-acme", "off"}, env(nil), io.Discard)
	if err != nil || *cfg.WebACMEOverride.Domain != "" {
		t.Fatalf("off: %v", err)
	}
	for _, args := range [][]string{
		{"--web-acme", "localhost"}, {"--web-acme", ""}, {"--web-acme", "192.0.2.1"},
		{"--web-acme-email", "not an address"}, {"--web-acme-challenge", "dns-01"},
	} {
		if _, _, err := parseConfig(args, env(nil), io.Discard); err == nil {
			t.Errorf("%q accepted", args)
		}
	}

	if _, _, err := parseConfig(nil, env(map[string]string{"BWF_TEST_ACME_DIRECTORY": "http://ca.example/"}), io.Discard); err == nil {
		t.Error("a plain-http test directory accepted")
	}
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.pem")
	os.WriteFile(bad, []byte("nothing"), 0o600)
	if _, _, err := parseConfig(nil, env(map[string]string{"BWF_TEST_ACME_ROOTS": bad}), io.Discard); err == nil ||
		!strings.Contains(err.Error(), "no PEM certificate") {
		t.Errorf("bad roots: %v", err)
	}
	if _, _, err := parseConfig(nil, env(map[string]string{"BWF_TEST_ACME_ROOTS": filepath.Join(dir, "missing")}), io.Discard); err == nil {
		t.Error("a missing roots file accepted")
	}
}
