package browser

import (
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	for _, bad := range []string{
		"", "-x", "--help", "file:///etc/passwd", "javascript:alert(1)", "ftp://h/", "http://", "127.0.0.1:8420",
		"-http://127.0.0.1/", "http://127.0.0.1/ x",
	} {
		if err := check(bad); err == nil {
			t.Errorf("check(%q) accepted it", bad)
		}
		// Open refuses it through check, before any opener runs: the
		// error is check's (not "no desktop session" of a headless
		// host) and does not repeat the address.
		if err := Open(bad); err == nil || err.Error() != errNotWeb.Error() || strings.Contains(err.Error(), bad) && bad != "" {
			t.Errorf("Open(%q) = %v", bad, err)
		}
	}
	for _, good := range []string{"http://127.0.0.1:8420/signin?token=abc", "https://[::1]:8420/"} {
		if err := check(good); err != nil {
			t.Errorf("check(%q) = %v", good, err)
		}
	}
}
