package diskfree

import "testing"

// TestFree: the temporary directory has free space, no more than the
// disk's size.
func TestFree(t *testing.T) {
	free, total, err := Free(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if free == 0 || total == 0 || free > total {
		t.Errorf("free %d, total %d: want 0 < free <= total", free, total)
	}
	if _, _, err := Free(t.TempDir() + "/missing"); err == nil {
		t.Error("a missing path: no error")
	}
}
