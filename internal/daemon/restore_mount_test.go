package daemon

import (
	"errors"
	"io"
	"runtime"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/browse"
	"github.com/backupwithfriends/bwf/internal/localapi"
)

// A restore target inside a container must be on a mounted folder unless
// forced (contracts §32.8). The mounts are a fake mountinfo.
func TestRestoreTargetMustBeMounted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a Linux server or container (mount table, Unix paths); Windows places are tested on their own")
	}
	const mountinfo = `22 1 0:21 / / rw,relatime - overlay overlay rw,lowerdir=/x
23 22 0:22 / /proc rw - proc proc rw
30 22 8:1 /var/lib/docker/volumes/bwf-data/_data /data rw - ext4 /dev/sda1 rw
31 22 8:1 /srv/photos /srv/photos ro - ext4 /dev/sda1 rw
33 22 8:1 /srv/restore /restore rw - ext4 /dev/sda1 rw
`
	dir := t.TempDir()
	d := &Daemon{cfg: Config{DataDir: dir}}
	inContainer := true
	d.browse.placeEnv = func() browse.PlaceEnv {
		return browse.PlaceEnv{GOOS: "linux", DataDir: dir, InContainer: inContainer,
			MountInfo: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(mountinfo)), nil }}
	}
	// Not mounted: refused with the mounted folders named.
	_, err := d.checkTarget("/nonexistent-restore-target/x", false)
	var ae *apiError
	if !errors.As(err, &ae) || ae.code != localapi.CodeNotMounted {
		t.Fatalf("unmounted target: %v", err)
	}
	for _, want := range []string{"/restore", "lost when the container is recreated", "--force"} {
		if !strings.Contains(ae.msg, want) {
			t.Errorf("message lacks %q: %s", want, ae.msg)
		}
	}
	if strings.Contains(ae.msg, "/srv/photos") {
		t.Errorf("a read-only mount is offered: %s", ae.msg)
	}
	// Forced: accepted.
	if _, err := d.checkTarget("/nonexistent-restore-target/x", true); err != nil {
		t.Errorf("forced: %v", err)
	}
	// On a mounted folder: accepted.
	if _, err := d.checkTarget("/restore/set1", false); err != nil {
		t.Errorf("mounted: %v", err)
	}
	// Not in a container: accepted.
	inContainer = false
	if _, err := d.checkTarget("/nonexistent-restore-target/x", false); err != nil {
		t.Errorf("not in a container: %v", err)
	}
}
