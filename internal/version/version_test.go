package version

import "testing"

// TestDescribe: --version shows the commit's first 12 characters when it
// is set, nothing more when it is not, and Software() never shows it
// (contracts §27.4.6).
func TestDescribe(t *testing.T) {
	oldV, oldC := Version, Commit
	t.Cleanup(func() { Version, Commit = oldV, oldC })

	Version, Commit = "1.2.3", ""
	if got := Describe(); got != "bwf/1.2.3" {
		t.Errorf("without commit: %q", got)
	}
	Commit = "0123456789abcdef0123456789abcdef01234567"
	if got := Describe(); got != "bwf/1.2.3 (commit 0123456789ab)" {
		t.Errorf("with commit: %q", got)
	}
	if got := Software(); got != "bwf/1.2.3" {
		t.Errorf("Software() = %q, must not carry the commit", got)
	}
}
