//go:build windows

package daemon

import (
	"testing"

	"golang.org/x/sys/windows"
)

// TestSDDLParses: Windows accepts the descriptors as written.
func TestSDDLParses(t *testing.T) {
	t.Parallel()
	for _, s := range []string{
		dataDirSDDL(sidLocalSystem), socketSDDL(sidLocalSystem),
		dataDirSDDL(testVirtualSID), socketSDDL(testVirtualSID),
	} {
		sd, err := windows.SecurityDescriptorFromString(s)
		if err != nil {
			t.Errorf("%s: %v", s, err)
			continue
		}
		if _, _, err := sd.DACL(); err != nil {
			t.Errorf("%s: DACL: %v", s, err)
		}
	}
}
