//go:build !unix && !windows

package diskfree

import "errors"

func freeSpace(string) (free, total uint64, err error) {
	return 0, 0, errors.New("disk space cannot be read on this system")
}
